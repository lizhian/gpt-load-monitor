import assert from "node:assert/strict";
import test from "node:test";
import { modelCacheQuery } from "../assets/rankings.js";

function usage(names, from_ms) {
  return { from_ms, rankings: { models: names.map(model => ({ model })) } };
}

test("cache requests limit distinct ranked models before canonical sorting", () => {
  const names = ["z", "z", null, "b", "", "a+b", "a", "unused"];
  const result = modelCacheQuery("24h", usage(names), 3);
  assert.deepEqual(result.selected, ["a+b", "b", "z"]);
  assert.equal(result.query.toString(), "range=24h&model=a%2Bb&model=b&model=z");
  assert.equal(result.truncated, true);
  const same = modelCacheQuery("24h", usage(["b", "a+b", "z"]), 3);
  assert.equal(same.truncated, false);
  assert.equal(same.key, result.key);
  assert.notEqual(modelCacheQuery("6h", usage(names), 3).key, result.key);
  assert.equal(modelCacheQuery("6h", usage([null, ""]), 3), null);
});

test("the cache key tracks Beijing calendar days and rejects a previous day's snapshot", () => {
  const first = Date.parse("2026-12-30T16:00:00Z");
  const second = first + 86400000;
  const before = modelCacheQuery("today", usage(["x"], first), 1, second - 1);
  const after = modelCacheQuery("today", usage(["x"], second), 1, second);
  assert.notEqual(before.key, after.key);
  assert.equal(modelCacheQuery("today", usage(["x"], first), 1, second), null);
  assert.equal(modelCacheQuery("yesterday", usage(["x"], first), 1, second).start, first);
});
