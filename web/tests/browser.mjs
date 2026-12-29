// Run through go test -tags browser. The Go fixture owns both loopback servers.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";

let browser;
before(async () => {
  browser = await chromium.launch({ executablePath: process.env.CHROME_BIN || undefined });
});
after(async () => { await browser?.close(); });

async function openDashboard(t, writable) {
  const url = writable ? process.env.DASHBOARD_TEST_WRITABLE : process.env.DASHBOARD_TEST_READONLY;
  const context = await browser.newContext({
    viewport: { width: writable ? 1440 : 390, height: 860 }, hasTouch: true,
    reducedMotion: "reduce", timezoneId: "Asia/Shanghai",
  });
  const page = await context.newPage();
  const failures = [];
  t.after(async () => {
    await context.close();
    assert.deepEqual(failures, []);
  });
  page.setDefaultTimeout(8000);
  page.on("pageerror", error => failures.push(error.message));
  page.on("response", res => {
    if (res.status() >= 400) failures.push(`${res.status()} ${res.url()}`);
  });
  await context.route("**/*", route => {
    if (new URL(route.request().url()).origin === url) return route.continue();
    failures.push("unexpected external request");
    return route.abort();
  });

  await page.clock.setFixedTime(new Date(Number(process.env.DASHBOARD_TEST_NOW_MS)));
  await page.goto(url);
  await page.locator("#password").fill("viewer");
  await page.getByRole("button", { name: "登录" }).click();
  await page.waitForFunction(() => document.querySelector("#usage-requests")?.textContent === "15");
  assert.equal(new URL(page.url()).searchParams.get("range"), "24h");
  return page;
}

test("read-only actions, status hints and embedded label references survive narrow layouts", async t => {
  const page = await openDashboard(t, false);
  await page.locator("#quota-strategy-accordion summary").click();
  for (const id of ["fast-mode-apply-btn", "reset-credit-apply-btn", "model-detect-run-btn", "model-detect-save-btn"]) {
    assert.ok(await page.locator("#" + id).isDisabled());
  }
  assert.ok(await page.locator("#model-detect-enabled-toggle").isChecked());
  assert.equal(await page.locator("#model-detect-status-badge").innerText(), "已暂停");
  assert.match(await page.locator("#model-detect-latest-schedule").innerText(), /只读.*暂停/);
  assert.match(await page.locator("#model-detect-endpoint-info").innerText(), /状态未知/);
  assert.equal(await page.locator("#model-detect-latest-prediction").innerText(), "Previous");
  for (const width of [320, 360, 390, 740, 1440]) {
    await page.setViewportSize({ width, height: 860 });
    await page.emulateMedia({ forcedColors: width === 360 ? "active" : "none" });
    const clipped = await page.locator("[data-form-hint]").evaluateAll(hints => hints.filter(hint => {
      const rect = hint.getBoundingClientRect();
      const form = hint.closest("form").getBoundingClientRect();
      return rect.width === 0 || rect.left < form.left - 1 || rect.right > form.right + 1;
    }).map(hint => hint.id));
    assert.deepEqual(clipped, [], `read-only hints at ${width}px`);
  }
  assert.deepEqual(await page.evaluate(() => {
    const ids = Array.from(document.querySelectorAll("[id]"), el => el.id);
    const errors = ids.filter((id, i) => ids.indexOf(id) !== i);
    for (const attr of ["aria-labelledby", "aria-describedby", "aria-controls", "commandfor", "for"]) {
      for (const el of document.querySelectorAll(`[${attr}]`)) {
        for (const id of el.getAttribute(attr).split(/\s+/)) if (!document.getElementById(id)) errors.push(id);
      }
    }
    return errors;
  }), []);
});

test("the graphs, accessible tables and rankings follow the selected period", async t => {
  const page = await openDashboard(t, false);
  await page.locator("#usage-bucket-details summary").click();
  const rows = await page.locator("#usage-buckets-body tr").evaluateAll(rows =>
    rows.map(row => Array.from(row.cells, cell => cell.textContent)));
  assert.equal(rows.length, 25);
  for (const [i, [span, requests, failures, rate]] of rows.entries()) {
    assert.ok(span && span !== "—");
    assert.deepEqual([requests, failures, rate], i === 0 ? ["15", "0", "100%"] : ["0", "0", "暂无"]);
  }
  const canvas = page.locator("#usage-trend-canvas");
  await canvas.hover();
  await canvas.press("Home");
  assert.match(await page.locator("#usage-chart-inspect").innerText(), /总请求 15/);

  const first = page.locator("#access-keys-body tr").first();
  assert.match(await first.innerText(), /模型检测/);
  await page.locator("#access-keys-table th[aria-sort] button").click();
  assert.match(await first.innerText(), /First <sample>/);
  const originalRow = await first.elementHandle();
  await page.locator("[data-relative-cost]").first().check();
  await page.locator("[data-use-cny]").first().check();
  assert.equal(await page.evaluate(() => localStorage.getItem("useCny")), "true");
  assert.match(await first.innerText(), /¥/);
  assert.ok(await originalRow.evaluate(row => row.isConnected));
  assert.equal(await page.locator("[data-use-cny]:checked").count(), 2);
  await page.locator("[data-metric=requests]").click();
  await page.locator("#access-keys-trend-canvas").tap();
  assert.match(await page.locator("#access-keys-trend-live").textContent(), /First <sample>/);
  await page.locator('[data-trend-key-id="1"]').click();
  await page.locator('[data-trend-key-id="7"]').click();
  const live = page.locator("#access-keys-trend-live");
  const inspect = page.locator("#access-keys-trend-inspect");
  await page.locator("#access-keys-trend-details summary").click();
  assert.match(await page.locator("#access-keys-trend-empty").innerText(), /已隐藏全部/);
  assert.match(await live.textContent(), /已隐藏全部/);
  assert.equal(await live.textContent(), await inspect.textContent());
  assert.equal(await page.locator("#access-keys-trend-table-body td").first().innerText(), await inspect.innerText());
  await page.locator('[data-trend-key-id="7"]').click();
  assert.match(await inspect.innerText(), /显示 1\/2 条曲线/);
  assert.match(await live.textContent(), /显示 1\/2 条曲线/);
  const keyCanvas = page.locator("#access-keys-trend-canvas");
  await keyCanvas.press("Home");
  assert.match(await live.textContent(), /模型检测/);
  assert.doesNotMatch(await live.textContent(), /First <sample>/);
  await keyCanvas.press("Escape");
  assert.match(await live.textContent(), /显示 1\/2 条曲线/);
  await page.locator("#access-keys-trend-table-body tr").first().waitFor();
  assert.equal(await page.locator("#access-keys-trend-table-head th").count(), 2);

  await page.locator("#tab-models").press("ArrowRight");
  assert.equal(await page.locator("#tab-groups").getAttribute("aria-selected"), "true");
  await page.locator("#tab-groups").press("Home");
  await page.waitForFunction(() => document.querySelector("[data-model-cache-rate]")?.textContent === "50.0%");
  await page.locator("[data-rank-expand=models]").click();
  assert.equal(await page.locator("#rank-models-body tr").count(), 12);
  const expand = page.locator("[data-rank-expand=models]");
  assert.equal(await expand.getAttribute("aria-expanded"), "true");
  await page.locator("#tab-models").press("End");
  await page.locator("#tab-groups").press("Home");
  assert.equal(await page.locator("#rank-models-body tr").count(), 12);
  await expand.click();
  assert.equal(await page.locator("#rank-models-body tr").count(), 10);
  assert.equal(await expand.getAttribute("aria-expanded"), "false");
  assert.match(await page.locator("#model-cache-note").innerText(), /前 10 个/);
  await page.locator("#topbar-range-select").selectOption("6h");
  await page.waitForFunction(() => document.querySelectorAll("#usage-buckets-body tr").length === 7);
  await page.goBack();
  await page.waitForFunction(() => document.querySelectorAll("#usage-buckets-body tr").length === 25);
  assert.match(await first.innerText(), /First <sample>/);
});

test("forms retain edits, accept saves ahead of older reads and publish a completed probe", { timeout: 30000 }, async t => {
  const page = await openDashboard(t, true);
  await page.locator("#quota-strategy-accordion summary").click();
  const threshold = page.locator("#fast-mode-threshold-input");
  const presets = page.locator("#fast-mode-presets");
  assert.equal(await presets.locator("[aria-pressed=true]").getAttribute("value"), await threshold.inputValue());
  await presets.getByRole("button", { name: "$150" }).click();
  assert.equal(await threshold.inputValue(), "150");
  assert.equal(await presets.locator("[aria-pressed=true]").textContent(), "$150");
  await threshold.fill("3.1415");
  await page.locator("#fast-mode-apply-btn").click();
  assert.match(await page.locator("#quota-fast-mode-error").innerText(), /两位小数/);
  await threshold.fill("18.25");
  const model = page.locator("#model-detect-model-input");
  await model.fill("  alias-x  ");
  const arrived = Promise.withResolvers();
  const release = Promise.withResolvers();
  await page.route("**/api/dashboard?*", async route => {
    const response = await route.fetch();
    arrived.resolve();
    await release.promise;
    await route.fulfill({ response });
  }, { times: 1 });
  await page.locator("#refresh-btn").click();
  try {
    await arrived.promise;
    await page.locator("#fast-mode-apply-btn").click();
    await page.waitForFunction(() => document.querySelector("#fast-mode-control-hint").hidden);
  } finally {
    release.resolve();
  }
  await page.waitForFunction(() => !document.querySelector("#refresh-btn").disabled);
  assert.equal(await threshold.inputValue(), "18.25");
  assert.match(await page.locator("#quota-fast-mode-badge").getAttribute("title"), /安全额度自动（阈值 \$18\.25）/);
  assert.match(await page.locator("#quota-strategy-summary").innerText(), /Fast：安全额度自动（\$18\.25）/);
  assert.equal(await model.inputValue(), "  alias-x  ");
  await page.locator("#reset-credit-quota-toggle").check();
  await page.locator("#reset-credit-guard-input").fill("0");
  await page.locator("#reset-credit-apply-btn").click();
  await page.waitForFunction(() => document.querySelector("#reset-credit-control-hint").hidden);
  assert.equal(await page.locator("#reset-credit-guard-input").inputValue(), "0");

  await page.locator("[data-detect-protocol=messages]").click();
  await page.locator("#model-detect-save-btn").click();
  await page.locator("#model-detect-run-btn").click();
  await page.locator("#model-detect-latest").waitFor();
  assert.equal(await model.inputValue(), "alias-x");
  assert.equal(await page.locator("#model-detect-latest-prediction").innerText(), "Synthetic");
  assert.equal(await page.locator("#model-detect-history-tbody tr").count(), 1);
  assert.match(await page.locator("#model-detect-endpoint-info").innerText(), /已停用/);
});

test("a successful Fast save without a target clears the old badge and controls", async t => {
  const page = await openDashboard(t, true);
  await page.locator("#quota-strategy-accordion summary").click();
  await page.route("**/api/fast-mode", route => route.fulfill({ json: {} }), { times: 1 });
  await page.locator("[data-fast-mode=always_off]").click();
  await page.locator("#fast-mode-apply-btn").click();
  await page.waitForFunction(() => document.querySelector("#fast-mode-apply-btn").textContent === "应用");
  assert.ok(await page.locator("#quota-fast-mode-controls").isHidden());
  assert.ok(await page.locator("#quota-fast-mode-badge").isHidden());
  assert.doesNotMatch(await page.locator("#quota-strategy-summary").innerText(), /Fast/);
  assert.ok(await page.locator("#quota-reset-credit-controls").isVisible());
  await page.locator("#refresh-btn").click();
  await page.locator("#quota-fast-mode-controls").waitFor();
  assert.ok(await page.locator("#quota-fast-mode-badge").isVisible());
  assert.equal(await page.locator("[data-fast-mode=auto]").getAttribute("aria-pressed"), "true");
});

test("time controls, cache lookups and bucket counts agree for every preset", async t => {
  const page = await openDashboard(t, false);
  const select = page.locator("#topbar-range-select");
  // The clock shared with the Go fixture is 14:30 in Beijing. The first
  // and last buckets of each rolling range are partial hours.
  const counts = { "24h": 25, today: 15, yesterday: 24, "7d": 169, "30d": 721, "12h": 13, "6h": 7 };
  for (const [key, expected] of Object.entries(counts)) {
    if (key !== "24h") await select.selectOption(key);
    await page.waitForFunction(() => !document.querySelector("#refresh-btn").disabled);
    await page.waitForFunction(() => document.querySelector("[data-model-cache-rate]")?.textContent === "50.0%");
    assert.equal(new URL(page.url()).searchParams.get("range"), key);
    assert.equal(await page.locator("#usage-buckets-body tr").count(), expected, key);
    const label = await select.locator("option:checked").textContent();
    for (const id of ["usage", "access-keys", "routes"]) {
      assert.equal(await page.locator(`#${id}-range-badge`).textContent(), label);
    }
    assert.equal(await page.locator("[data-range][aria-pressed=true]").getAttribute("data-range"), key);
    assert.equal(await page.locator("#access-keys-body tr").count(), 2);
  }
  await page.goBack();
  await page.waitForFunction(() => document.querySelectorAll("#usage-buckets-body tr").length === 13);
  await page.goForward();
  await page.waitForFunction(() => document.querySelectorAll("#usage-buckets-body tr").length === 7);
});

test("a deleted key keeps its current identity when statistics fall back", async t => {
  const page = await openDashboard(t, false);
  await page.route("**/api/dashboard?*", async route => {
    const response = await route.fetch();
    const report = await response.json();
    report.access_keys.data.items = report.access_keys.data.items.map(row => row.id === 1
      ? { id: 1, name: "", deleted: true, error: "用量暂时无法更新" } : row);
    await route.fulfill({ response, json: report });
  });
  await page.locator("#refresh-btn").click();
  const key = page.locator("#access-keys-body tr").filter({ hasText: "上次数据" });
  await key.waitFor();
  const text = await key.innerText();
  assert.match(text, /已删除/);
  assert.match(text, /AccessKey #1/);
  assert.doesNotMatch(text, /First <sample>/);
  assert.equal(await page.locator("#access-keys-trend-legend button").count(), 1);
});

test("a focused bucket announces changed values once across automatic refreshes", async t => {
  const page = await openDashboard(t, false);
  const canvas = page.locator("#access-keys-trend-canvas");
  const live = page.locator("#access-keys-trend-live");
  await page.locator("[data-metric=requests]").click();
  await canvas.press("Home");
  assert.match(await live.textContent(), /First <sample> 15/);
  await page.route("**/api/dashboard?*", async route => {
    const response = await route.fetch();
    const report = await response.json();
    report.access_keys.data.items.find(row => row.id === 1).series[0].request_count = 127;
    await route.fulfill({ response, json: report });
  });
  await live.evaluate(el => {
    el.dataset.changes = "0";
    new MutationObserver(() => { el.dataset.changes = String(Number(el.dataset.changes) + 1); })
      .observe(el, { childList: true, characterData: true, subtree: true });
  });
  for (let i = 0; i < 2; i++) {
    // A programmatic refresh preserves keyboard focus like the timer.
    await page.locator("#refresh-btn").evaluate(btn => btn.click());
    await page.waitForFunction(() => !document.querySelector("#refresh-btn").disabled);
    assert.equal(await canvas.evaluate(el => el === document.activeElement), true);
    assert.match(await page.locator("#access-keys-trend-inspect").innerText(), /127/);
    assert.match(await live.textContent(), /First <sample> 127/);
    assert.equal(await live.getAttribute("data-changes"), "1");
  }
});

test("Fast choices expose and submit only the active threshold", async t => {
  const page = await openDashboard(t, true);
  await page.locator("#quota-strategy-accordion summary").click();
  const usd = page.locator("#fast-mode-threshold-input");
  const credits = page.locator("#fast-mode-credit-input");
  for (const [mode, expected, detail] of [
    ["reset_credits", { reset_credit_threshold: 3 }, "至少 3 张"],
    ["always_on", {}, ""],
    ["always_off", {}, ""],
    ["auto", { threshold_usd: 550000000.05 }, "$550,000,000.05"],
    ["auto", { threshold_usd: 12.25 }, "$12.25"],
  ]) {
    const button = page.locator(`[data-fast-mode="${mode}"]`);
    await button.click();
    for (const [input, field] of [[usd, "threshold_usd"], [credits, "reset_credit_threshold"]]) {
      const active = field in expected;
      assert.equal(await input.isVisible(), active);
      assert.equal(await input.isEnabled(), active);
      if (active) await input.fill(String(expected[field]));
    }
    const request = page.waitForRequest("**/api/fast-mode");
    await page.locator("#fast-mode-apply-btn").click();
    assert.deepEqual((await request).postDataJSON(), { mode, ...expected });
    await page.waitForFunction(() => document.querySelector("#fast-mode-control-hint").hidden);
    const label = await button.innerText();
    const title = await page.locator("#quota-fast-mode-badge").getAttribute("title");
    assert.ok(title.includes(label) && title.includes(detail), title);
    assert.ok((await page.locator("#quota-strategy-summary").innerText()).includes(label));
  }
});

test("unqueryable model names stay in the ranking without breaking valid cache readings", async t => {
  const page = await openDashboard(t, false);
  const limit = "测".repeat(85); // 255 UTF-8 bytes
  const models = [" leading", "trailing　", "line\nbreak", limit + "x", "a+b", limit, "real model"];
  await page.route("**/api/dashboard?*", async route => {
    const response = await route.fetch();
    const report = await response.json();
    report.usage.data.rankings.models = models.map(model => ({ model, request_count: 1, total_tokens: 2 }));
    await route.fulfill({ response, json: report });
  });
  const requested = page.waitForRequest(req => {
    const url = new URL(req.url());
    return url.pathname === "/api/model-cache-rates" && url.searchParams.has("model", "a+b");
  });
  await page.locator("#refresh-btn").click();
  const selection = new URL((await requested).url()).searchParams.getAll("model");
  assert.deepEqual(selection, ["a+b", "real model", limit]);
  await page.waitForFunction(() => document.querySelector('[data-model-cache-rate="a+b"]')?.textContent === "50.0%");
  assert.equal(await page.locator("#rank-models-body tr").count(), models.length);
  assert.deepEqual(await page.locator("[data-model-cache-rate]").allTextContents(),
    ["暂无", "暂无", "暂无", "暂无", "50.0%", "50.0%", "50.0%"]);
});

test("model IDs use Unicode code points and never silently truncate the draft", async t => {
  const page = await openDashboard(t, true);
  const input = page.locator("#model-detect-model-input");
  const save = page.locator("#model-detect-save-btn");
  const model = "𠀀".repeat(200);
  await input.fill(model);
  assert.equal(await input.inputValue(), model);
  const saved = page.waitForResponse("**/api/model-detect/config");
  await save.click();
  const response = await saved;
  assert.equal(response.status(), 200);
  assert.equal(response.request().postDataJSON().model_id, model);
  await page.waitForFunction(() => document.querySelector("#model-detect-control-hint").hidden);
  assert.equal(await input.inputValue(), model);

  let extraWrites = 0;
  page.on("request", req => {
    if (new URL(req.url()).pathname === "/api/model-detect/config") extraWrites++;
  });
  await input.fill(model + "x");
  await save.click();
  assert.match(await page.locator("#model-detect-error").innerText(), /200 个字符/);
  assert.equal(await input.inputValue(), model + "x");
  assert.equal(extraWrites, 0);
});

test("large AccessKey IDs keep separate labels, curves and cached counts", async t => {
  const page = await openDashboard(t, false);
  const first = "9007199254740992", second = "9007199254740993";
  let partial = false;
  await page.route("**/api/dashboard?*", async route => {
    const response = await route.fetch();
    const report = await response.json();
    const data = report.access_keys.data;
    const base = data.items.find(row => row.id === 1);
    data.items = [
      partial ? { id: "key-a", name: "", error: "offline" } : { ...base, id: "key-a", name: "", request_count: 12 },
      { ...base, id: "key-b", name: "", request_count: 75 },
    ];
    // Insert the original JSON integer literals without passing them through Number.
    const body = JSON.stringify(report).replace('"key-a"', first).replace('"key-b"', second);
    await route.fulfill({ response, body });
  });
  await page.locator("#refresh-btn").click();
  for (const id of [first, second]) {
    const legend = page.locator(`[data-trend-key-id="${id}"]`);
    await legend.waitFor();
    assert.equal(await legend.count(), 1);
    assert.ok((await legend.innerText()).includes(id));
  }
  partial = true;
  await page.locator("#refresh-btn").click();
  const stale = page.locator("#access-keys-body tr").filter({ hasText: "上次数据" });
  await stale.waitFor();
  assert.ok((await stale.innerText()).includes(first));
  assert.equal(await stale.locator("td").nth(2).innerText(), "12");
  assert.equal(await page.locator(`[data-trend-key-id="${first}"]`).count(), 0);
  assert.equal(await page.locator(`[data-trend-key-id="${second}"]`).count(), 1);
});
