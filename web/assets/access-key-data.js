import {
  formatAccessKeyTokens, formatAmount, formatCompactInt, formatPercent, parseNanoUsd, toFiniteNum,
} from "./format.js";

/** @import * as Wire from "../contract" */
/** @import { Preset } from "./time.js" */
/** @typedef {Wire.AccessKeyRow & {stale?: boolean}} KeyRow */
/** @typedef {Omit<Wire.AccessKeyData, "items"> & {items: KeyRow[] | null}} KeyData */
/** @typedef {{startMs: number, endMs: number | null}} TimeBucket */
/** @typedef {{read: (point: Wire.AccessKeyUsagePoint) => number | null, format: (value: number) => string}} Metric */

/** @type {Record<string, Metric>} */
const metrics = {
  requests: { read: (point) => toFiniteNum(point.request_count), format: formatCompactInt },
  tokens: { read: (point) => toFiniteNum(point.total_tokens), format: formatAccessKeyTokens },
  cache: { read: (point) => toFiniteNum(point.cache_hit_rate), format: formatPercent },
  cost: { read: (point) => parseNanoUsd(point.estimated_cost_nano_usd), format: formatAccessKeyTrendCost },
};

/** @param {KeyRow} item */
export function getAccessKeyDisplayName(item) {
  const rawName = item && item.name != null ? String(item.name).trim() : "";
  if (rawName) return rawName;
  if (item?.id != null) return `AccessKey #${item.id}`;
  return "未命名 AccessKey";
}

/** @param {string} id @param {number} paletteSize */
function preferredColor(id, paletteSize) {
  const num = toFiniteNum(id);
  if (num !== null) {
    return Math.abs(Math.trunc(num)) % paletteSize;
  }
  const str = String(id == null ? "" : id);
  let hash = 0;
  for (let i = 0; i < str.length; i++) {
    hash = ((hash * 31) + str.charCodeAt(i)) >>> 0;
  }
  return hash % paletteSize;
}

/**
 * @param {Array<{keyId: string, colorIndex: number}>} rows
 * @param {Map<string, number>} previous
 * @param {number} paletteSize
 */
function assignAccessKeyColors(rows, previous, paletteSize) {
  /** @type {Set<number>} */
  const assigned = new Set();
  const pending = [];
  for (const row of rows) {
    const color = previous.get(row.keyId);
    if (color === undefined || assigned.has(color)) {
      pending.push(row);
    } else {
      row.colorIndex = color;
      assigned.add(color);
    }
  }
  for (const row of pending) {
    let color = preferredColor(row.keyId, paletteSize);
    while (assigned.size < paletteSize && assigned.has(color)) {
      color = (color + 1) % paletteSize;
    }
    row.colorIndex = color;
    assigned.add(color);
  }
}

/** @param {number} value */
function formatAccessKeyTrendCost(value) {
  if (value > 0 && value < 0.0001) return `$${value.toFixed(9).replace(/0+$/, "")}`;
  return formatAmount(value);
}

/** @param {string} metric @param {number | null | undefined} value */
export function formatMetric(metric, value) {
  return value == null ? "无数据" : metrics[metric].format(value);
}

/** @param {string} metric @param {Array<{points: Array<number | null | undefined>}>} series */
export function metricCeiling(metric, series) {
  if (metric === "cache") return 1;
  let peak = 0;
  for (const { points } of series) {
    for (const point of points) peak = Math.max(peak, point ?? 0);
  }
  const minimumStep = metric === "cost" ? 0.0001 : 1;
  // Decimal parsing is consistent across JS engines. Some implementations
  // round 10 ** -4 down, making an exact $0.0004 peak need a second step.
  const exponent = Math.floor(Math.log10(Math.max(peak / 4, minimumStep)));
  const step = Number(`1e${exponent}`);
  return 4 * step * Math.max(1, Math.ceil(peak / (4 * step)));
}

/**
 * @param {KeyData | null} data
 * @param {Preset} range
 * @param {string} metric
 * @param {Map<string, number>} previous
 * @param {number} paletteSize
 */
export function accessKeyTrend(data, range, metric, previous, paletteSize) {
  const items = data?.items ?? [];
  const eligibleRows = [];
  /** @type {Map<number, TimeBucket>} */
  const bucketMap = new Map();
  const { read } = metrics[metric];

  for (const item of items) {
    if (item.stale || !item.series?.length) continue;

    /** @type {Map<number, number | null>} */
    const pointsByStart = new Map();
    const rowBuckets = [];
    let hasValidPoint = false;

    for (const pt of item.series) {
      const startMs = toFiniteNum(pt.bucket_start_ms);
      if (startMs === null) continue;
      const endMs = toFiniteNum(pt.bucket_end_ms);
      const value = read(pt);
      const pricingIncomplete = metric === "cost" && pt.pricing_incomplete === true;
      if (value !== null || pricingIncomplete) hasValidPoint = true;
      pointsByStart.set(startMs, value);
      rowBuckets.push({ startMs, endMs });
    }

    if (!hasValidPoint) continue;

    for (const b of rowBuckets) {
      const existing = bucketMap.get(b.startMs);
      if (!existing || (existing.endMs === null && b.endMs !== null)) {
        bucketMap.set(b.startMs, b);
      }
    }

    const name = getAccessKeyDisplayName(item);
    const hasId = item.id != null;
    const keyId = hasId ? String(item.id) : name;
    eligibleRows.push({
      keyId,
      name,
      deleted: Boolean(item.deleted),
      pointsByStart,
      colorIndex: -1,
    });
  }

  const buckets = Array.from(bucketMap.values()).sort((a, b) => a.startMs - b.startMs);
  assignAccessKeyColors(eligibleRows, previous, paletteSize);
  const series = eligibleRows.map((row) => ({
    keyId: row.keyId,
    name: row.name,
    deleted: row.deleted,
    colorIndex: row.colorIndex,
    points: buckets.map((b) => row.pointsByStart.get(b.startMs)),
  }));

  const bucketWidthMs = bucketWidth(buckets);
  const isDay = bucketWidthMs !== null ? bucketWidthMs >= 20 * 3600 * 1000 : (range.hours ?? 0) >= 30 * 24;
  const last = buckets.at(-1);
  const fromMs = toFiniteNum(data?.from_ms) ?? buckets[0]?.startMs ?? null;
  const toMs = toFiniteNum(data?.to_ms) ?? last?.endMs ?? last?.startMs ?? null;
  return { range, metric, buckets, series, bucketWidthMs, isDay, fromMs, toMs };
}

// Prefer the widest complete interval. Older samples may only have starts.
/** @param {TimeBucket[]} buckets */
function bucketWidth(buckets) {
  let bucketWidthMs = null;
  for (const b of buckets) {
    if (b.endMs !== null && b.endMs > b.startMs) {
      const span = b.endMs - b.startMs;
      if (bucketWidthMs === null || span > bucketWidthMs) {
        bucketWidthMs = span;
      }
    }
  }
  if (bucketWidthMs === null && buckets.length > 1) {
    const diffs = [];
    for (let i = 1; i < buckets.length; i++) {
      const d = buckets[i].startMs - buckets[i - 1].startMs;
      if (d > 0) diffs.push(d);
    }
    if (diffs.length > 0) {
      diffs.sort((a, b) => a - b);
      bucketWidthMs = diffs[Math.floor(diffs.length / 2)];
    }
  }

  return bucketWidthMs;
}
