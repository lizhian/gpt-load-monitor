import { toFiniteNum } from "./format.js";
import { formatLocalDateTime } from "./time.js";

export function sectionMeta(section, loading, extra = "", label = "更新") {
  const parts = [];
  if (section.updatedAtMs) parts.push(`${label} ${formatLocalDateTime(section.updatedAtMs)}`);
  const observed = toFiniteNum(section.data?.observed_at_ms);
  if (observed) parts.push(`上游观测 ${formatLocalDateTime(observed)}`);
  if (extra) parts.push(extra);
  return parts.length ? parts.join("  |  ") : loading ? "加载中…" : "暂无更新时间";
}

export function sectionError(label, section, scoped = false) {
  if (!section.error) return null;
  const message = `${label}获取失败：${section.error}`;
  if (!section.data) return message;
  return message + (scoped ? "（当前保留该范围上次成功数据）" : "（当前保留上次成功数据）");
}
