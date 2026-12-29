import test from "node:test";
import assert from "node:assert/strict";
import {
  formatAccessKeyTokens, formatAmount, formatCompactInt, formatInt, formatPercent,
  formatSafeLevelPercent, formatTokensPerRequest, formatUsdFixed2, formatUsdFromNano, parseNanoUsd, toFiniteNum,
} from "../assets/format.js";
import {
  calendarUsageStart, formatBucketAxisLabel, formatBucketSpan, formatBucketWidthLabel,
  formatDurationSeconds, formatGranularityLabel, formatLocalDateTime, formatResetCountdown,
  formatWindowDuration, isDayGranularity,
} from "../assets/time.js";

test("formatters keep unknown, zero and fractional values distinct", () => {
  for (const invalid of [false, null, Infinity, NaN, undefined, " ", "empty"]) {
    assert.equal(toFiniteNum(invalid), null);
    assert.equal(formatPercent(invalid, "暂无"), "暂无");
  }
  assert.equal(formatInt(-0), "0");
  assert.equal(formatPercent("0.125"), "12.5%");
  assert.equal(formatPercent(-0), "0%");
  assert.equal(formatPercent(1), "100%");
  assert.equal(formatSafeLevelPercent(1), "1.0%");
  assert.equal(formatCompactInt(1234), "1,234");
  assert.equal(formatAccessKeyTokens(1234), "1.23K");
  assert.equal(formatTokensPerRequest(1234.56), "1,234.6");
});

test("nano-USD parsing and view-specific rounding preserve small and signed amounts", () => {
  for (const invalid of ["", null, "NaN", "1e3", "1.2.3"]) assert.equal(parseNanoUsd(invalid), null);
  assert.equal(parseNanoUsd("-1200000001"), -1.200000001);
  assert.equal(parseNanoUsd("9007199254740993"), 9007199 + 254740993 / 1e9);
  assert.equal(formatUsdFromNano("0"), "$0.00");
  assert.equal(formatAmount(null), "—");
  assert.equal(formatAmount(0.001), "$0.0010");
  assert.equal(formatUsdFixed2(0.001), "$0.00");
  assert.equal(formatAmount(-1200.5, "—", "¥"), "-¥1,200.50");
});

const midnight = Date.parse("2026-12-31T16:00:00Z");
const hour = 3600000;

test("calendar caches and bucket labels agree across the Beijing year boundary", () => {
  assert.equal(calendarUsageStart({ daysAgo: 0 }, midnight), midnight);
  assert.equal(calendarUsageStart({ daysAgo: 1 }, midnight), midnight - 24 * hour);
  assert.equal(calendarUsageStart({ daysAgo: 0 }, midnight - 1), midnight - 24 * hour);
  assert.equal(calendarUsageStart({ hours: 24 }, midnight - 1), null);
  assert.equal(formatLocalDateTime(midnight), "2027-01-01 00:00:00");
  assert.equal(formatBucketSpan(midnight - hour, midnight, { hours: 6 }, "hour"), "12-31 23:00–00:00");
  assert.equal(formatBucketSpan(midnight - hour, midnight, { hours: 168 }, "day"), "12-31");
  assert.equal(formatBucketSpan(midnight - hour, midnight + 1, { hours: 168 }, "day"), "12-31 至 01-01");
  assert.equal(formatBucketAxisLabel(midnight, { hours: 6 }, false), "00:00");
  assert.equal(formatBucketAxisLabel(midnight, { hours: 6 }, false, 37 * hour), "01-01 00:00");
  assert.equal(formatBucketAxisLabel(midnight, { hours: 720 }, true), "01-01");
});

test("named and measured bucket widths share labels and honor explicit granularity", () => {
  for (const [input, width, label, daily] of [
    ["2 DAYS", 48 * hour, "每 2 天", true], ["daily", 24 * hour, "按天", true],
    ["Hourly", hour, "按小时", false], ["3hrs", 3 * hour, "每 3 小时", false],
    ["minutely", 60000, "按分钟", false], ["15 mins", 900000, "每 15 分钟", false],
  ]) {
    assert.equal(formatGranularityLabel(input), label);
    assert.equal(formatBucketWidthLabel(width), label);
    assert.equal(isDayGranularity(daily ? { hours: 6 } : { hours: 720 }, input), daily);
  }
  assert.equal(isDayGranularity({ hours: 168 }, ""), true);
  assert.equal(formatGranularityLabel("future"), "future");
  assert.equal(formatBucketWidthLabel(70000), "");
});

test("uptime, quota windows and reset countdowns use different precision", () => {
  assert.equal(formatDurationSeconds(3661), "1 小时 1 分钟");
  assert.equal(formatWindowDuration(3661), "3661 秒");
  assert.match(formatResetCountdown(midnight, midnight - 61000), /^1 分 1 秒后重置/);
  assert.match(formatResetCountdown(midnight, midnight), /^已到重置时间/);
  assert.equal(formatResetCountdown(0, midnight), "重置时间未知");
});

test("wire names never select calendar or axis behavior", () => {
  const renamedCalendar = { key: "24h", daysAgo: 1 };
  const renamedRolling = { key: "today", hours: 168 };
  assert.equal(calendarUsageStart(renamedCalendar, midnight), midnight - 24 * hour);
  assert.equal(calendarUsageStart(renamedRolling, midnight), null);
  assert.equal(formatBucketAxisLabel(midnight, renamedRolling, false), "01-01 00:00");
  assert.equal(formatBucketAxisLabel(midnight, renamedCalendar, false), "00:00");
});
