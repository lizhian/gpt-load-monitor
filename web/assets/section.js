import { toFiniteNum } from "./format.js";
import { formatLocalDateTime } from "./time.js";

/** @template T @typedef {{data?: T, updated_at_ms?: number, error?: string}} Payload */
/** @template T @typedef {{data: T | null, updatedAtMs: number | null, error: string | null}} Section */

/** @template T @returns {Section<T>} */
export function emptySection() {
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
export function receiveSection(previous, payload, nowMs) {
  if (!payload || typeof payload !== "object") return { ...previous, error: "返回结构缺失" };
  if (payload.error) return { ...previous, error: String(payload.error) };
  if (payload.data == null) return { ...previous, error: "未返回有效数据" };
  return { data: payload.data, updatedAtMs: toFiniteNum(payload.updated_at_ms) || nowMs, error: null };
}

/** @param {Section<object>} section @param {boolean} loading */
export function sectionMeta(section, loading, extra = "", label = "更新") {
  const parts = [];
  if (section.updatedAtMs) parts.push(`${label} ${formatLocalDateTime(section.updatedAtMs)}`);
  const observed = section.data && "observed_at_ms" in section.data ? toFiniteNum(section.data.observed_at_ms) : null;
  if (observed) parts.push(`上游观测 ${formatLocalDateTime(observed)}`);
  if (extra) parts.push(extra);
  return parts.length ? parts.join("  |  ") : loading ? "加载中…" : "暂无更新时间";
}

/** @param {string} label @param {Section<object>} section */
export function sectionError(label, section, scoped = false) {
  if (!section.error) return null;
  const message = `${label}获取失败：${section.error}`;
  if (!section.data) return message;
  return message + (scoped ? "（当前保留该范围上次成功数据）" : "（当前保留上次成功数据）");
}
