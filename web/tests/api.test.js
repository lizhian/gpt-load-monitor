import assert from "node:assert/strict";
import test from "node:test";
import * as api from "../assets/api.js";

test("reads use the dashboard session and keep the requested range, query and abort signal", async t => {
  const { signal } = new AbortController();
  const fetch = t.mock.method(globalThis, "fetch", async () => Response.json({ ok: true }));
  const query = new URLSearchParams([["range", "6h"], ["model", "a+b"], ["model", "b/c"]]);
  await api.dashboard("today", signal);
  await api.modelCacheRates(query, signal);
  await api.modelDetect();
  const calls = fetch.mock.calls.map(call => call.arguments);
  assert.deepEqual(calls.map(([url]) => url), [
    "/api/dashboard?range=today", "/api/model-cache-rates?range=6h&model=a%2Bb&model=b%2Fc", "/api/model-detect",
  ]);
  for (const [, options] of calls) {
    assert.equal(options.credentials, "same-origin");
    assert.equal(options.method, "GET");
    assert.deepEqual(options.headers, { Accept: "application/json" });
  }
  assert.equal(calls[0][1].signal, signal);
  assert.equal(calls[1][1].signal, signal);
  assert.equal(calls[1][1].priority, "low");
});

test("writes send only the requested fields and preserve synchronous follow-up errors", async t => {
  const payload = {
    fast_mode: { mode: "auto" }, reset_credit_policy: { mode: "manual" },
    model_detect: { running: true }, sync_error: "已保存，等待重试",
  };
  const fetch = t.mock.method(globalThis, "fetch", async () => Response.json(payload));
  const patches = [
    [api.saveFastMode, "/api/fast-mode", { mode: "auto", threshold_usd: 0 }],
    [api.saveResetPolicy, "/api/reset-credit-policy", { mode: "manual" }],
    [api.saveDetection, "/api/model-detect/config", { enabled: false }],
  ];
  for (const [send, path, input] of patches) {
    assert.deepEqual(await send(input), payload);
    const [url, options] = fetch.mock.calls.at(-1).arguments;
    assert.equal(url, path);
    assert.equal(options.method, "PUT");
    assert.equal(options.credentials, "same-origin");
    assert.equal(options.headers["Content-Type"], "application/json");
    assert.deepEqual(JSON.parse(options.body), input);
  }
  await api.runDetection();
  const [url, options] = fetch.mock.calls.at(-1).arguments;
  assert.equal(url, "/api/model-detect/run");
  assert.equal(options.method, "POST");
  assert.equal(options.body, undefined);
});

test("Fast status can be absent if the last target group disappeared during save", async t => {
  t.mock.method(globalThis, "fetch", async () => Response.json({}));
  assert.deepEqual(await api.saveFastMode({ mode: "always_off" }), {});
});

test("errors distinguish invalid responses, HTTP failures and explicit server messages", async t => {
  const replies = [
    Response.json({ error: "请稍后重试" }, { status: 409 }),
    new Response("proxy", { status: 502 }),
    Response.json(null), Response.json([]), Response.json({ model_detect: null }),
  ];
  t.mock.method(globalThis, "fetch", async () => replies.shift());
  await assert.rejects(api.runDetection(), /请稍后重试/);
  await assert.rejects(api.saveFastMode({}), /保存 Fast 模式配置失败（HTTP 502）/);
  await assert.rejects(api.dashboard("7d"), /返回格式无效/);
  await assert.rejects(api.modelDetect(), /返回格式无效/);
  await assert.rejects(api.saveDetection({}), /返回格式无效/);
});

test("expired sessions return to login, but an abandoned request cannot redirect", async t => {
  const assign = t.mock.fn();
  globalThis.window = { location: { assign } };
  t.after(() => { delete globalThis.window; });
  t.mock.method(globalThis, "fetch", async () => new Response(null, { status: 401 }));
  const request = new AbortController();
  const pending = api.dashboard("today", request.signal);
  request.abort();
  await assert.rejects(pending, { name: "AbortError" });
  assert.equal(assign.mock.callCount(), 0);
  await assert.rejects(api.modelDetect(), /请重新登录/);
  assert.deepEqual(assign.mock.calls[0].arguments, ["/"]);
});

test("preserve int64 identity fields without changing safe IDs or measurements", async t => {
  const raw = `{
    "health":{"data":{"groups":[{"id":9007199254740991},{"id":9223372036854775807}]}},
    "quota":{"data":{"items":[{"credential":{"credential_id":9007199254740993}}]}},
    "model_detect":{"access_key_id":9007199254740995,"config":{"model_id":"9007199254740995"}},
    "usage":{"data":{"summary":{"total_tokens":9007199254740992}}}
  }`;
  t.mock.method(globalThis, "fetch", async () => new Response(raw));
  const report = await api.dashboard("today", new AbortController().signal);
  assert.deepEqual(report.health.data.groups.map(group => group.id), [Number.MAX_SAFE_INTEGER, "9223372036854775807"]);
  assert.equal(report.quota.data.items[0].credential.credential_id, "9007199254740993");
  assert.equal(report.model_detect.access_key_id, "9007199254740995");
  assert.equal(report.model_detect.config.model_id, "9007199254740995");
  assert.equal(typeof report.usage.data.summary.total_tokens, "number");
});
