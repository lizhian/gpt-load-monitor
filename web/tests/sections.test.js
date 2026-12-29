import test from "node:test";
import assert from "node:assert/strict";
import { quotaWindowMetrics } from "../assets/quota.js";
import { emptySection, receiveSection, sectionError, sectionMeta } from "../assets/section.js";

test("a missing observation never becomes zero and actual overuse remains visible", () => {
  const missing = quotaWindowMetrics({ used: 1, limit: 0 });
  assert.equal(missing.tone, "unknown");
  assert.equal(missing.percent, "—");
  assert.equal(missing.safeAmount, null);
  const zero = quotaWindowMetrics({ utilization: 0, used: 1, limit: 10, safe_amount_usd: 0 });
  assert.equal(zero.percent, "0%");
  assert.equal(zero.safeAmount, 0);
  const over = quotaWindowMetrics({ used: 12, limit: 10, remaining: 0, unit: "USD" });
  assert.equal(over.progress, 1);
  assert.equal(over.percent, "120.0%");
  assert.equal(over.tone, "crit");
  assert.equal(over.details, "已用 12 USD / 10 USD，剩余 0 USD");
});

test("reporting a crossed safety line does not invent missing prices", () => {
  const w = { utilization: 0.7, safe_level_percent: 70 };
  assert.equal(quotaWindowMetrics(w).over, false);
  assert.equal(quotaWindowMetrics(w).tone, "warn");
  const ahead = quotaWindowMetrics({ ...w, utilization: 0.8 });
  assert.equal(ahead.over, true);
  assert.equal(ahead.safeAmount, null);
  assert.equal(quotaWindowMetrics({ ...w, safe_amount_usd: -1 }).safeAmount, 1);
  assert.equal(quotaWindowMetrics({ ...w, safe_amount_usd: -1, ahead_amount_usd: 3 }).safeAmount, 3);
});

test("legacy weekly labels remain display hints and do not duplicate durations", () => {
  for (const label of ["7d", "7 天", "窗口 7d"]) {
    assert.equal(quotaWindowMetrics({ label }).limitLabel, "预估周额度");
  }
  assert.equal(quotaWindowMetrics({ label: "17d" }).limitLabel, "预估额度");
  assert.equal(quotaWindowMetrics({ label: "7d", scope: "account", window_seconds: 604800 }).title, "7d [account]");
  assert.equal(quotaWindowMetrics({ label: "5h", window_seconds: 18000 }).title, "5h");
  assert.equal(quotaWindowMetrics({ label: "周", window_seconds: 604800 }).title, "周（7 天）");
});

test("section notices advertise a fallback only when old data exists", () => {
  const section = { data: null, error: "网络错误" };
  assert.equal(sectionError("用量", section, true), "用量获取失败：网络错误");
  assert.equal(sectionMeta(section, true), "加载中…");
  section.data = { observed_at_ms: Date.parse("2026-12-31T16:00:00Z") };
  assert.match(sectionError("用量", section, true), /保留该范围上次成功数据/);
  assert.match(sectionError("服务健康", section), /保留上次成功数据/);
  assert.equal(sectionMeta(section, false, "自动调权已启用"), "上游观测 2027-01-01 00:00:00  |  自动调权已启用");
});

test("the section receiver keeps its last good payload and timestamp across failures", () => {
  const initial = emptySection();
  const good = receiveSection(initial, { data: { count: 0 }, updated_at_ms: 20 }, 30);
  for (const payload of [null, undefined, { error: "offline" }, { data: null }]) {
    const stale = receiveSection(good, payload, 40);
    assert.ok(stale.error);
    assert.equal(stale.updatedAtMs, 20);
    assert.equal(stale.data, good.data);
    assert.equal(good.error, null);
    const recovered = receiveSection(stale, { data: { count: 1 } }, 50);
    assert.deepEqual(recovered, { data: { count: 1 }, updatedAtMs: 50, error: null });
  }
});
