import * as api from "./api.js";
import { toFiniteNum } from "./format.js";
import { calendarUsageStart } from "./time.js";

/** @import * as Wire from "../contract" */
/** @import { Preset } from "./time.js" */
/** @template T @typedef {{data?: T, updated_at_ms?: number, error?: string}} Payload */
/** @template T @typedef {{data: T | null, updatedAtMs: number | null, error: string | null}} Section */
/** @typedef {Wire.AccessKeyRow & {stale?: boolean}} KeyRow */
/** @typedef {Omit<Wire.AccessKeyData, "items"> & {items: KeyRow[] | null}} KeyData */
/** @typedef {{start: number | null, usage: Section<Wire.Dashboard>, accessKeys: Section<KeyData>}} PeriodData */
/** @template T @typedef {{range: Preset, loading: boolean, globalError: string | null, section: Section<T>}} RangeView */

/** @template T @returns {Section<T>} */
function emptySection() {
  return { data: null, updatedAtMs: null, error: null };
}

// A partial failure keeps the last successful payload and its own timestamp.
/**
 * @template T
 * @param {Section<T>} previous
 * @param {Payload<T>} payload
 * @param {number} nowMs
 * @returns {Section<T>}
 */
function section(previous, payload, nowMs) {
  if (!payload || typeof payload !== "object") return { ...previous, error: "返回结构缺失" };
  if (payload.error) return { ...previous, error: String(payload.error) };
  if (payload.data == null) return { ...previous, error: "未返回有效数据" };
  return { data: payload.data, updatedAtMs: toFiniteNum(payload.updated_at_ms) || nowMs, error: null };
}

/**
 * @template {{from_ms: number}} T
 * @param {Section<T>} previous
 * @param {Payload<T>} payload
 * @param {PeriodData} period
 * @param {number} nowMs
 */
function rangedSection(previous, payload, period, nowMs) {
  if (period.start !== null && payload?.data && payload.data.from_ms !== period.start) {
    return { ...previous, error: "统计日期已变更，请刷新。" };
  }
  return section(previous, payload, nowMs);
}

/** @param {Section<KeyData>} previous @param {Wire.DashboardResponse["access_keys"]} payload @param {PeriodData} period @param {number} nowMs */
function accessKeys(previous, payload, period, nowMs) {
  const next = rangedSection(previous, payload, period, nowMs);
  if (next.error || !next.data?.items?.some(row => row.error)) return next;
  const cached = new Map((previous.data?.items || []).map(row => [row.id, row]));
  const items = next.data.items.map(row => {
    if (!row.error) return row;
    const prior = cached.get(row.id);
    return prior?.request_count != null ? { ...prior, error: row.error, stale: true } : row;
  });
  return { ...next, data: { ...next.data, items } };
}

// Per-tab server state. Reads are ordered at dispatch, writes at acknowledgement.
// A late dashboard can still refresh unrelated sections after a policy save.
export class DashboardData {
  /** @type {Section<Wire.Health>} */
  health = emptySection();
  /** @type {Section<Wire.Concurrency>} */
  concurrency = emptySection();
  /** @type {Section<Wire.QuotaData>} */
  quota = emptySection();
  /** @type {Wire.WeightAdjustStatus | null} */
  weightAdjust = null;
  /** @type {Wire.ResetCreditPolicyStatus | null} */
  resetCreditPolicy = null;
  /** @type {string | null} */
  fastSyncError = null;
  /** @type {string | null} */
  resetSyncError = null;
  /** @type {Wire.ModelDetectStatus | null} */
  modelDetect = null;
  /** @type {number | null} */
  lastSyncMs = null;
  /** @type {string | null} */
  globalError = null;

  /** @type {Map<string, PeriodData>} */
  #ranges = new Map();
  /** @type {AbortController | null} */
  #request = null;
  #revision = 0;
  #fastSaved = 0;
  #resetSaved = 0;
  #detectionUpdated = 0;

  get isLoading() {
    return this.#request !== null;
  }

  /** @param {Preset} range */
  period(range, nowMs = Date.now()) {
    const start = calendarUsageStart(range, nowMs);
    let period = this.#ranges.get(range.key);
    if (!period || period.start !== start) {
      period = { start, usage: emptySection(), accessKeys: emptySection() };
      this.#ranges.set(range.key, period);
    }
    return period;
  }

  // Return false only if a newer refresh took ownership of the screen.
  /** @param {Preset} range */
  async refresh(range) {
    this.#request?.abort();
    const controller = new AbortController();
    this.#request = controller;
    const revision = ++this.#revision;
    this.globalError = null;
    try {
      const body = await api.dashboard(range.key, controller.signal);
      if (controller.signal.aborted) return false;
      const now = Date.now();
      const period = this.period(range, now);
      period.usage = rangedSection(period.usage, body.usage, period, now);
      period.accessKeys = accessKeys(period.accessKeys, body.access_keys, period, now);
      this.health = section(this.health, body.health, now);
      this.concurrency = section(this.concurrency, body.concurrency, now);
      this.#updateQuota(body, revision, now);
      this.#updateDetection(body.model_detect, revision);
      this.lastSyncMs = now;
    } catch (err) {
      if (controller.signal.aborted) return false;
      this.globalError = err instanceof Error && err.message ? `拉取监控数据失败：${err.message}` : "拉取监控数据失败，请稍后重试。";
    } finally {
      if (this.#request === controller) this.#request = null;
    }
    return true;
  }

  /** @param {Wire.DashboardResponse} body @param {number} revision @param {number} now */
  #updateQuota(body, revision, now) {
    const next = section(this.quota, body.quota, now);
    if (revision > this.#fastSaved) {
      this.weightAdjust = body.weight_adjust ?? null;
      this.fastSyncError = null;
    } else {
      if (next.data) next.data = { ...next.data, fast_mode: this.quota.data?.fast_mode };
      if (body.weight_adjust) {
        this.weightAdjust = { ...body.weight_adjust, fast_mode_error: this.weightAdjust?.fast_mode_error };
      }
    }
    this.quota = next;
    if (revision > this.#resetSaved) {
      this.resetCreditPolicy = body.reset_credit_policy ?? null;
      this.resetSyncError = null;
    }
  }

  /** @param {Wire.FastModeInput} input */
  async saveFastMode(input) {
    const { fast_mode: status, sync_error } = await api.saveFastMode(input);
    this.#fastSaved = ++this.#revision;
    this.fastSyncError = sync_error || null;
    if (this.weightAdjust) this.weightAdjust = { ...this.weightAdjust, fast_mode_error: "" };
    if (!this.quota.data) return;
    // An omitted status means the last target disappeared. Clear the old
    // controls just as the next successful dashboard refresh would.
    if (status?.mode === "always_on" || status?.mode === "always_off") {
      // Forced modes read only groups, so this response has no new quota totals.
      const previous = this.quota.data.fast_mode;
      status.total_safe_usd = previous?.total_safe_usd;
      status.total_reset_credits = previous?.total_reset_credits;
    }
    this.quota = { ...this.quota, data: { ...this.quota.data, fast_mode: status } };
  }

  /** @param {Wire.ResetCreditPolicyInput} input */
  async saveResetPolicy(input) {
    const body = await api.saveResetPolicy(input);
    this.#resetSaved = ++this.#revision;
    this.resetCreditPolicy = body.reset_credit_policy;
    this.resetSyncError = body.sync_error || null;
  }

  /** @param {Wire.ModelDetectStatus | undefined} status @param {number} revision */
  #updateDetection(status, revision) {
    if (revision < this.#detectionUpdated) return false;
    this.#detectionUpdated = revision;
    this.modelDetect = status ?? null;
    return true;
  }

  async pollDetection() {
    const revision = ++this.#revision;
    return this.#updateDetection(await api.modelDetect(), revision);
  }

  /** @param {Wire.ModelDetectConfigInput} input */
  async saveDetection(input) {
    const body = await api.saveDetection(input);
    this.#updateDetection(body.model_detect, ++this.#revision);
  }

  async runDetection() {
    const body = await api.runDetection();
    this.#updateDetection(body.model_detect, ++this.#revision);
  }
}
