import assert from "node:assert/strict";
import test from "node:test";
import { modelCacheQuery } from "../assets/rankings.js";

const policy = limit => ({ limit, maxBytes: 8, invalid: /!/u });

function usage(names, from_ms) {
  return { from_ms, rankings: { models: names.map(model => ({ model })) } };
}

test("cache requests limit distinct ranked models before canonical sorting", () => {
  const names = ["z", "z", null, "b", "", "bad!", "测测测", "a+b", "a", "unused"];
  const result = modelCacheQuery({ key: "24h", hours: 24 }, usage(names), policy(3));
  assert.deepEqual(result.selected, ["a+b", "b", "z"]);
  assert.equal(result.query.toString(), "range=24h&model=a%2Bb&model=b&model=z");
  assert.equal(result.truncated, true);
  const same = modelCacheQuery({ key: "24h", hours: 24 }, usage(["b", "a+b", "z"]), policy(3));
  assert.equal(same.truncated, false);
  assert.equal(same.key, result.key);
  assert.notEqual(modelCacheQuery({ key: "6h", hours: 6 }, usage(names), policy(3)).key, result.key);
  assert.equal(modelCacheQuery({ key: "6h", hours: 6 }, usage([null, ""]), policy(3)), null);
});

test("the cache key tracks Beijing calendar days and rejects a previous day's snapshot", () => {
  const first = Date.parse("2026-12-30T16:00:00Z");
  const second = first + 86400000;
  const before = modelCacheQuery({ key: "today", daysAgo: 0 }, usage(["x"], first), policy(1), second - 1);
  const after = modelCacheQuery({ key: "today", daysAgo: 0 }, usage(["x"], second), policy(1), second);
  assert.notEqual(before.key, after.key);
  assert.equal(modelCacheQuery({ key: "today", daysAgo: 0 }, usage(["x"], first), policy(1), second), null);
  assert.equal(modelCacheQuery({ key: "yesterday", daysAgo: 1 }, usage(["x"], first), policy(1), second).start, first);
});
