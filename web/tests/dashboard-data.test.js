import test from "node:test";
import assert from "node:assert/strict";
import { DashboardData } from "../assets/dashboard-data.js";

const shortRange = { key: "6h", hours: 6 };
const dayRange = { key: "24h", hours: 24 };
const weekRange = { key: "7d", hours: 168 };
const today = { key: "today", daysAgo: 0 };
const yesterday = { key: "yesterday", daysAgo: 1 };

function requests(t) {
  const pending = [];
  // Simulate a transport that can deliver a response after cancellation.
  t.mock.method(globalThis, "fetch", (url, options) => new Promise((resolve, reject) => {
    pending.push({ url, signal: options.signal, send: body => resolve(Response.json(body)), reject });
  }));
  return pending;
}

function snapshot(count, from_ms = 1) {
  return {
    health: { data: { version: count }, updated_at_ms: 10 },
    concurrency: { data: { current: count } },
    quota: { data: { items: [count], fast_mode: { mode: "auto", threshold_usd: 100, total_safe_usd: 11, total_reset_credits: 0 } } },
    weight_adjust: { last_run_at_ms: count, fast_mode_error: "old error" },
    reset_credit_policy: { mode: "manual" },
    model_detect: { running: false, config: { model_id: "old" } },
    access_keys: { data: { from_ms, items: [{ id: 3, request_count: count }] } },
    usage: { data: { from_ms, summary: { request_count: count } } },
  };
}

test("older dashboard reads cannot revert any acknowledged save, including nested Fast status", async t => {
  const queue = requests(t);
  const app = new DashboardData();
  const first = app.refresh(shortRange);
  queue.shift().send(snapshot(1));
  await first;

  const stale = app.refresh(shortRange);
  const older = queue.shift();
  const fast = app.saveFastMode({ mode: "auto", threshold_usd: 18.25 });
  queue.shift().send({ fast_mode: { mode: "auto", threshold_usd: 18.25 }, sync_error: "retry" });
  const reset = app.saveResetPolicy({ mode: "quota" });
  queue.shift().send({ reset_credit_policy: { mode: "quota" }, sync_error: "not ready" });
  const detect = app.saveDetection({ model_id: "new" });
  queue.shift().send({ model_detect: { config: { model_id: "new" } } });
  await Promise.all([fast, reset, detect]);

  older.send(snapshot(2));
  assert.equal(await stale, true);
  assert.equal(app.quota.data.fast_mode.threshold_usd, 18.25);
  assert.equal(app.fastSyncError, "retry");
  assert.equal(app.weightAdjust.fast_mode_error, "");
  assert.equal(app.resetCreditPolicy.mode, "quota");
  assert.equal(app.resetSyncError, "not ready");
  assert.equal(app.modelDetect.config.model_id, "new");
  assert.deepEqual(app.quota.data.items, [2]);
  assert.equal(app.weightAdjust.last_run_at_ms, 2);
  assert.equal(app.period(shortRange).usage.data.summary.request_count, 2);

  const fresh = app.refresh(shortRange);
  queue.shift().send(snapshot(3));
  await fresh;
  assert.equal(app.quota.data.fast_mode.threshold_usd, 100);
  assert.equal(app.fastSyncError, null);
  assert.equal(app.resetSyncError, null);
});

test("forced Fast saves keep totals until the last target disappears, even across a late refresh", async t => {
  const queue = requests(t);
  const app = new DashboardData();
  const first = app.refresh(dayRange);
  queue.shift().send(snapshot(1));
  await first;
  const forced = app.saveFastMode({ mode: "always_off" });
  queue.shift().send({ fast_mode: { mode: "always_off" } });
  await forced;
  const expected = { mode: "always_off", total_safe_usd: 11, total_reset_credits: 0 };
  assert.deepEqual(app.quota.data.fast_mode, expected);
  const stale = app.refresh(dayRange);
  const old = queue.shift();
  const noTarget = app.saveFastMode({ mode: "auto" });
  queue.shift().send({});
  await noTarget;
  assert.equal(app.quota.data.fast_mode, undefined);
  old.send(snapshot(2));
  await stale;
  assert.equal(app.quota.data.fast_mode, undefined);
  assert.deepEqual(app.quota.data.items, [2]);

  const restored = app.refresh(dayRange);
  queue.shift().send(snapshot(3));
  await restored;
  assert.equal(app.quota.data.fast_mode.mode, "auto");
});

test("polls, dashboard refreshes and manual detections share one ordering", async t => {
  const queue = requests(t);
  const app = new DashboardData();
  const poll = app.pollDetection();
  const oldPoll = queue.shift();
  const run = app.runDetection();
  queue.shift().send({ model_detect: { running: true } });
  await run;
  oldPoll.send({ running: false });
  assert.equal(await poll, false);
  assert.equal(app.modelDetect.running, true);

  const refresh = app.refresh(dayRange);
  const overdue = queue.shift();
  const completion = app.pollDetection();
  queue.shift().send({ running: false, latest: { id: "completed" } });
  assert.equal(await completion, true);
  overdue.send(snapshot(2));
  await refresh;
  assert.equal(app.modelDetect.latest.id, "completed");
  assert.equal(app.health.data.version, 2);
});

test("switching ranges cancels the old refresh and isolates late failures", async t => {
  const queue = requests(t);
  const app = new DashboardData();
  const old = app.refresh(dayRange);
  const next = app.refresh(shortRange);
  const [abandoned, active] = queue;
  assert.equal(abandoned.signal.aborted, true);
  abandoned.reject(new Error("late failure"));
  assert.equal(await old, false);
  assert.equal(app.isLoading, true);
  active.send(snapshot(12));
  assert.equal(await next, true);
  assert.equal(app.isLoading, false);
  assert.equal(app.globalError, null);
  assert.equal(app.period(dayRange).usage.data, null);
  assert.equal(app.period(shortRange).usage.data.summary.request_count, 12);
});

test("partial failures retain successful timestamps and zero-count keys only in their original range", async t => {
  const queue = requests(t);
  const app = new DashboardData();
  const load = async (range, body) => {
    const done = app.refresh(range);
    queue.shift().send(body);
    await done;
  };
  await load(dayRange, snapshot(0));
  const broken = {
    health: { error: "down" }, usage: { error: "down" },
    access_keys: { data: { items: [{ id: 3, error: "retry" }, { id: 7, request_count: 2 }] } },
  };
  await load(dayRange, broken);
  assert.deepEqual(app.health, { data: { version: 0 }, updatedAtMs: 10, error: "down" });
  assert.equal(app.period(dayRange).usage.error, "down");
  assert.equal(app.period(dayRange).usage.data.summary.request_count, 0);
  assert.deepEqual(app.period(dayRange).accessKeys.data.items, [
    { id: 3, error: "retry", stale: true, request_count: 0 }, { id: 7, request_count: 2 },
  ]);
  await load(weekRange, broken);
  assert.equal(app.period(weekRange).usage.data, null);
  assert.equal(app.period(weekRange).accessKeys.data.items[0].stale, undefined);
});

test("midnight invalidates both calendar caches and discards late previous-day rows", async t => {
  const queue = requests(t);
  const app = new DashboardData();
  const start = Date.parse("2026-12-30T16:00:00Z");
  const midnight = start + 86400000;
  let now = midnight - 1;
  t.mock.method(Date, "now", () => now);
  const first = app.refresh(today);
  queue.shift().send(snapshot(1, start));
  await first;
  assert.equal(app.period(today).usage.data.from_ms, start);
  const old = app.refresh(today);
  now = midnight;
  queue.shift().send(snapshot(2, start));
  await old;
  assert.equal(app.period(today).usage.data, null);
  assert.equal(app.period(today).accessKeys.data, null);
  assert.equal(app.period(today).start, midnight);
  assert.equal(app.period(yesterday).start, start);
  assert.equal(app.health.data.version, 2);
});

test("a transport failure keeps the previous snapshot and subsequent refresh recovers", async t => {
  const queue = requests(t);
  const app = new DashboardData();
  const first = app.refresh(dayRange);
  queue.shift().send(snapshot(1));
  await first;
  const lastSync = app.lastSyncMs;
  const rejected = app.saveResetPolicy({ mode: "manual" });
  queue.shift().reject(new Error("offline"));
  await assert.rejects(rejected, /offline/);
  const failure = app.refresh(dayRange);
  queue.shift().reject(new Error("offline"));
  await failure;
  assert.match(app.globalError, /offline/);
  assert.equal(app.lastSyncMs, lastSync);
  assert.equal(app.period(dayRange).usage.data.summary.request_count, 1);
  const recovered = app.refresh(dayRange);
  queue.shift().send(snapshot(3));
  await recovered;
  assert.equal(app.health.data.version, 3);
  assert.equal(app.globalError, null);
});

test("a late response without optional task status preserves the current weight adjustment report", async t => {
  const queue = requests(t);
  const app = new DashboardData();
  const first = app.refresh(dayRange);
  const initial = snapshot(1);
  initial.weight_adjust.enabled = true;
  queue.shift().send(initial);
  await first;
  const stale = app.refresh(dayRange);
  const old = queue.shift();
  const save = app.saveFastMode({ mode: "always_on" });
  queue.shift().send({ fast_mode: { mode: "always_on" } });
  await save;
  const partial = snapshot(2);
  delete partial.weight_adjust;
  old.send(partial);
  await stale;
  assert.deepEqual(app.weightAdjust, { enabled: true, last_run_at_ms: 1, fast_mode_error: "" });
  assert.equal(app.health.data.version, 2);
});

test("failed key readings reuse only the table metrics, never the old identity", async t => {
  const queue = requests(t);
  const app = new DashboardData();
  async function update(row) {
    const done = app.refresh(dayRange);
    const body = snapshot(10);
    body.access_keys.data.items = [row, { id: 4, name: "other", request_count: 7 }];
    queue.shift().send(body);
    await done;
    return app.period(dayRange).accessKeys.data.items[0];
  }
  await update({ id: 3, name: "original", request_count: 5, series: [{ bucket_start_ms: 0, request_count: 5 }] });
  assert.deepEqual(await update({ id: 3, name: "", deleted: true, error: "failed" }), {
    id: 3, name: "", deleted: true, error: "failed", stale: true, request_count: 5,
  });
  assert.deepEqual(await update({ id: 3, name: "restored", error: "again" }), {
    id: 3, name: "restored", error: "again", stale: true, request_count: 5,
  });
  const fresh = { id: 3, name: "renamed", request_count: 0 };
  assert.deepEqual(await update(fresh), fresh);
});

test("adjacent int64 keys retain their own readings across refreshes", async t => {
  const app = new DashboardData();
  const first = "9007199254740992", second = "9007199254740993";
  let items;
  t.mock.method(globalThis, "fetch", async () => new Response(
    `{"access_keys":{"data":{"items":[${items}]}},"health":{"data":{"version":"ok"}}}`
  ));
  items = `{"id":${first},"name":"A","request_count":12},{"id":${second},"name":"B","request_count":75}`;
  await app.refresh(dayRange);
  items = `{"id":${second},"name":"B","error":"offline"},{"id":${first},"name":"A","error":"offline"}`;
  await app.refresh(dayRange);
  const rows = app.period(dayRange).accessKeys.data.items;
  assert.deepEqual(rows.map(row => [String(row.id), row.request_count, row.stale]), [
    [second, 75, true], [first, 12, true],
  ]);
  assert.equal(app.health.data.version, "ok");
});

test("without JSON source context only an unsafe key section falls back", async t => {
  const app = new DashboardData();
  const parse = JSON.parse;
  t.mock.method(JSON, "parse", (raw, revive) => parse(raw, revive && ((k, v) => revive(k, v))));
  let body = JSON.stringify(snapshot(12));
  t.mock.method(globalThis, "fetch", async () => new Response(body));
  await app.refresh(dayRange);
  const previous = app.period(dayRange).accessKeys.data;
  assert.ok(previous);
  body = JSON.stringify(snapshot(75)).replace('"id":3', '"id":9223372036854775807');
  await app.refresh(dayRange);
  const group = app.period(dayRange).accessKeys;
  assert.equal(group.data, previous);
  assert.match(group.error, /浏览器/);
  assert.equal(app.health.data.version, 75);
  assert.equal(app.globalError, null);
});
