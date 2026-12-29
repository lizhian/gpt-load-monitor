import assert from "node:assert/strict";
import test from "node:test";
import { drawPlot, moveChartFocus } from "../assets/chart.js";
import { requestTrend } from "../assets/usage-trend.js";

test("request trend shares success counts, bounds and time spans across inspection and table views", () => {
  const start = Date.parse("2026-12-31T16:00:00Z");
  const trend = requestTrend({ granularity: "hour", series: [
    { bucket_start_ms: start, bucket_end_ms: start + 3600000, request_count: 15, failure_count: 3 },
    { bucket_start_ms: start + 3600000, request_count: 0, failure_count: 0 },
    { bucket_start_ms: start + 7200000, request_count: 1, failure_count: 2 },
  ] }, { hours: 6 });
  assert.equal(trend.peak, 15);
  assert.equal(trend.failed, 5);
  assert.equal(trend.ceiling, 20);
  assert.deepEqual(trend.series[0], {
    start, span: "01-01 00:00–01:00", total: 15, fail: 3, ok: 12, rate: "80.0%",
  });
  assert.equal(trend.series[1].rate, "暂无");
  assert.equal(trend.series[2].rate, "0%");
  assert.equal(requestTrend(null, { hours: 24 }).ceiling, 4);
});

test("keyboard navigation starts at the correct end and never moves past the chart", () => {
  const chart = { focusedIndex: -1, hoveredIndex: 1 };
  for (const [key, expected] of [["ArrowLeft", 2], ["ArrowRight", 2], ["Home", 0], ["ArrowLeft", 0], ["ArrowRight", 1], ["End", 2], ["Tab", 2]]) {
    chart.hoveredIndex = 1;
    let handled = false;
    const event = { key, preventDefault() { handled = true; } };
    assert.equal(moveChartFocus(event, chart, 3), key !== "Tab");
    assert.equal(chart.focusedIndex, expected);
    assert.equal(chart.hoveredIndex, key === "Tab" ? 1 : -1);
    assert.equal(handled, key !== "Tab");
  }
});

test("fractional density draws a stable zero-based grid and restores the context on failure", t => {
  globalThis.window = { devicePixelRatio: 1.25 };
  globalThis.document = { documentElement: {} };
  globalThis.getComputedStyle = () => ({ getPropertyValue: () => "" });
  t.after(() => {
    delete globalThis.window;
    delete globalThis.document;
    delete globalThis.getComputedStyle;
  });

  let resized = 0;
  let depth = 0;
  const ticks = [];
  const ctx = {
    save() { depth++; }, restore() { depth--; },
    scale(x, y) { assert.equal(x, y); assert(x <= 2); },
    clearRect() {}, setLineDash() {}, beginPath() {}, moveTo() {}, lineTo() {}, stroke() {},
    fillText(text) { ticks.push(text); },
  };
  const canvas = {
    getBoundingClientRect: () => ({ width: 333, height: 205 }),
    get width() { return this.w; }, set width(value) { this.w = value; resized++; },
    get height() { return this.h; }, set height(value) { this.h = value; resized++; },
    getContext: () => ctx,
  };
  const options = { ceiling: 20, format: String, padLeft: 46, padRight: 14, minWidth: 240 };
  drawPlot(canvas, options, plot => assert.equal(plot.plotW, 273));
  assert.deepEqual(ticks, ["20", "15", "10", "5", "0"]);
  assert.equal(canvas.width, 416);
  assert.equal(canvas.height, 256);
  assert.equal(resized, 2);
  assert.throws(() => drawPlot(canvas, options, () => { throw new Error("paint"); }), /paint/);
  assert.equal(resized, 2);
  assert.equal(depth, 0);
  window.devicePixelRatio = 3;
  drawPlot(canvas, options, () => {});
  assert.equal(canvas.width, 666);
});
