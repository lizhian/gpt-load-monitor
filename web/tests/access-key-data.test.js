import test from "node:test";
import assert from "node:assert/strict";
import { accessKeyTrend, formatMetric, getAccessKeyDisplayName, metricCeiling } from "../assets/access-key-data.js";

test("aligns missing, zero, unpriced and deleted keys without plotting stale fallback rows", () => {
  const items = [
    { id: 1, name: "  key  ", series: [
      { bucket_start_ms: 20, estimated_cost_nano_usd: "5" },
      { bucket_start_ms: 0, bucket_end_ms: 10, estimated_cost_nano_usd: "0" },
    ] },
    { id: 2, name: "", deleted: true, series: [{ bucket_start_ms: 10, pricing_incomplete: true }] },
    { id: 3, name: "", stale: true, series: [{ bucket_start_ms: 30, estimated_cost_nano_usd: "2" }] },
    { id: 4, name: "", series: [{ bucket_start_ms: 40, total_tokens: 12 }] },
  ];
  const model = accessKeyTrend({ items }, { hours: 6 }, "cost", new Map(), 12);
  assert.equal(model.bucketWidthMs, 10);
  assert.deepEqual(model.buckets.map(b => b.startMs), [0, 10, 20]);
  assert.deepEqual(model.series.map(s => s.name), ["key", "AccessKey #2"]);
  assert.deepEqual(model.series[0].points, [0, undefined, 5e-9]);
  assert.deepEqual(model.series[1].points, [undefined, null, undefined]);
  assert.equal(model.series[1].deleted, true);
  assert.equal(formatMetric("cost", null), "无数据");
  assert.equal(formatMetric("cost", 0), "$0.00");
  assert.equal(formatMetric("cost", 5e-9), "$0.000000005");
  assert.equal(formatMetric("cache", 0.5), "50.0%");
  assert.equal(metricCeiling("cache", model.series), 1);
  assert.equal(metricCeiling("cost", model.series), 0.0004);
});

test("colors are stable across reordering, resolving collisions without mutating earlier state", () => {
  const ids = [1, 4, 7];
  const build = (ids, colors) => accessKeyTrend({
    items: ids.map(id => ({ id, name: "", series: [{ bucket_start_ms: 0, request_count: id }] })),
  }, { hours: 24 }, "requests", colors, 3);
  const first = build(ids, new Map());
  assert.deepEqual(first.series.map(s => s.colorIndex), [1, 2, 0]);
  const previous = new Map(first.series.map(s => [s.keyId, s.colorIndex]));
  const next = build([7, 4, 1, 11], previous);
  assert.deepEqual(next.series.map(s => s.colorIndex), [0, 2, 1, 2]);
  assert.equal(previous.size, 3);
  assert.equal(metricCeiling("requests", next.series), 12);
});

test("bucket widths fall back to median spacing and only complete intervals set daily labels", () => {
  const hour = 3600000;
  const series = [0, 1, 25, 49].map(h => ({ bucket_start_ms: hour * h, total_tokens: 0 }));
  const project = () => accessKeyTrend({ items: [{ id: 2, name: "", series }] }, { hours: 168 }, "tokens", new Map(), 12);
  assert.equal(project().bucketWidthMs, 24 * hour);
  assert.equal(project().isDay, true);
  series[0].bucket_end_ms = hour;
  assert.equal(project().isDay, false);
  assert.equal(getAccessKeyDisplayName({ id: 42, name: "  " }), "AccessKey #42");
});

test("an exact decimal peak does not expand the cost axis by another tick", () => {
  const ceiling = peak => metricCeiling("cost", [{ points: [peak] }]);
  assert.equal(ceiling(0.0004), 0.0004);
  assert.equal(ceiling(0.000400001), 0.0008);
  assert.equal(ceiling(0.0008), 0.0008);
  assert.equal(ceiling(0.004), 0.004);
});

test("an isolated point uses monthly labels only for a long range without bucket width", () => {
  const items = [{ id: 1, name: "", series: [{ bucket_start_ms: 0, request_count: 1 }] }];
  const trend = hours => accessKeyTrend({ items }, { hours }, "requests", new Map(), 12);
  assert.equal(trend(7 * 24).isDay, false);
  assert.equal(trend(30 * 24).isDay, true);
});

test("series, labels and inspection share one selected range and time window", () => {
  const range = { hours: 6 };
  const items = [{ id: 1, name: "", series: [
    { bucket_start_ms: 40, request_count: 2 },
    { bucket_start_ms: 10, bucket_end_ms: 20, request_count: 0 },
  ] }];
  const project = data => accessKeyTrend({ items, ...data }, range, "requests", new Map(), 12);
  const explicit = project({ from_ms: 0, to_ms: 50 });
  assert.equal(explicit.range, range);
  assert.equal(explicit.metric, "requests");
  assert.deepEqual([explicit.fromMs, explicit.toMs], [0, 50]);
  const inferred = project({});
  assert.deepEqual([inferred.fromMs, inferred.toMs], [10, 40]);
  const missing = project({ items: [] });
  assert.deepEqual([missing.fromMs, missing.toMs], [null, null]);
});

test("the full int64 value determines an unnamed key label and its color", () => {
  const id = "9223372036854775807";
  const { series } = accessKeyTrend({
    items: [{ id, name: "", series: [{ bucket_start_ms: 0, request_count: 1 }] }],
  }, { hours: 24 }, "requests", new Map(), 12);
  assert.equal(series[0].name, "AccessKey #" + id);
  assert.equal(series[0].keyId, id);
  assert.equal(series[0].colorIndex, 7);
});
