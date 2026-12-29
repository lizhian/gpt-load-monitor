import { byId, createEl } from "./dom.js";
import { formatInt, formatPercent, toFiniteNum } from "./format.js";
import { formatBucketAxisLabel, formatBucketSpan, isDayGranularity, needsDateOnAxis } from "./time.js";
import { drawPlot, moveChartFocus, observeSize } from "./chart.js";

/** @import * as Wire from "../contract" */
/** @import { RangeView } from "./dashboard-data.js" */
/** @import { Preset } from "./time.js" */
/** @import { Plot } from "./chart.js" */
/** @typedef {ReturnType<typeof requestTrend>} Trend */

/** @param {number} maxVal */
function computeNiceMax(maxVal) {
  if (!Number.isFinite(maxVal) || maxVal <= 0) return 4;
  const exp = Math.floor(Math.log10(maxVal));
  const base = Math.pow(10, exp);
  const frac = maxVal / base;
  let niceFrac;
  if (frac <= 1) niceFrac = 1;
  else if (frac <= 2) niceFrac = 2;
  else if (frac <= 4) niceFrac = 4;
  else if (frac <= 5) niceFrac = 5;
  else niceFrac = 10;
  const nice = niceFrac * base;
  return nice < 4 ? 4 : nice;
}

/** @param {number} val */
function formatAxisTick(val) {
  if (val >= 1e6) return (val / 1e6).toFixed(val % 1e6 === 0 ? 0 : 1) + "M";
  if (val >= 1e3) return (val / 1e3).toFixed(val % 1e3 === 0 ? 0 : 1) + "K";
  return String(Math.round(val));
}

/**
 * @param {CanvasRenderingContext2D} ctx
 * @param {number} x
 * @param {number} y
 * @param {number} w
 * @param {number} h
 * @param {number} r
 */
function drawTopRoundedRect(ctx, x, y, w, h, r) {
  const radius = Math.min(r, h, w / 2);
  if (radius <= 0.5) {
    ctx.fillRect(x, y, w, h);
    return;
  }
  ctx.beginPath();
  ctx.moveTo(x, y + h);
  ctx.lineTo(x, y + radius);
  ctx.quadraticCurveTo(x, y, x + radius, y);
  ctx.lineTo(x + w - radius, y);
  ctx.quadraticCurveTo(x + w, y, x + w, y + radius);
  ctx.lineTo(x + w, y + h);
  ctx.closePath();
  ctx.fill();
}

// The canvas, keyboard inspector and accessible table use the same buckets.
/** @param {Wire.Dashboard | null} data @param {Preset} range */
export function requestTrend(data, range) {
  const granularity = data?.granularity;
  let peak = 0;
  let failed = 0;
  let maxFailures = 0;
  const series = (data?.series ?? []).map(bucket => {
    const total = toFiniteNum(bucket.request_count) ?? 0;
    const fail = toFiniteNum(bucket.failure_count) ?? 0;
    const ok = Math.max(0, total - fail);
    peak = Math.max(peak, total);
    maxFailures = Math.max(maxFailures, fail);
    failed += fail;
    return {
      total, fail, ok,
      rate: total > 0 ? formatPercent(ok / total) : "暂无",
      start: bucket.bucket_start_ms,
      span: formatBucketSpan(bucket.bucket_start_ms, bucket.bucket_end_ms, range, granularity),
    };
  });
  return { series, peak, failed, ceiling: computeNiceMax(Math.max(peak, maxFailures)), range, granularity };
}

/** @param {Trend["series"]} series */
function renderBuckets(series) {
  const body = byId("usage-buckets-body", "tbody");
  body.replaceChildren();
  if (!series.length) {
    body.append(createEl("tr", null, [createEl("td", { attrs: { colspan: "4" }, text: "暂无分桶数据" })]));
    return;
  }
  for (const { span, total, fail, rate } of series) {
    body.append(createEl("tr", null, [
      createEl("th", { attrs: { scope: "row" }, className: "col-sticky measured", text: span }),
      createEl("td", { className: "num", text: formatInt(total) }),
      createEl("td", { className: fail > 0 ? "num text-bad" : "num", text: formatInt(fail) }),
      createEl("td", { className: "num", text: rate }),
    ]));
  }
}

/** @param {Trend} trend @param {number} index */
function inspect({ series, peak, failed }, index) {
  if (!series.length) return "该时间范围内暂无请求趋势分桶数据。";
  if (series[index]) {
    const { span, total, fail, ok, rate } = series[index];
    return `${span}  |  总请求 ${formatInt(total)}  |  成功 ${formatInt(ok)}  |  失败 ${formatInt(fail)}  |  成功率 ${rate}`;
  }
  if (peak === 0) return `共 ${series.length} 个时间分桶，当前范围内请求数均为 0。`;
  return `共 ${series.length} 个时间分桶，峰值单桶 ${formatInt(peak)} 次请求，累计失败 ${formatInt(failed)} 次（移动指针或按左右键查看明细）。`;
}

/** @param {Plot} plot @param {Trend} trend @param {number} activeIdx */
function drawBars(plot, trend, activeIdx) {
  const { ctx, colors, cssWidth, padLeft, padRight, padTop, plotW, plotH, baseY } = plot;
  const { series, range, granularity, ceiling: yMax } = trend;
  const count = series.length;
  const slotW = plotW / count;
  const gap = count > 40 ? 1 : (slotW > 14 ? 4 : 2);
  const barW = Math.max(2, Math.min(24, slotW - gap));

  const barRects = [];

  for (let i = 0; i < count; i++) {
    const { total, fail } = series[i];

    const slotX = padLeft + i * slotW;
    const x = slotX + (slotW - barW) / 2;

    barRects.push({ index: i, slotX, slotW });

    // Subtle vertical highlight band for hovered/focused bucket
    if (i === activeIdx) {
      ctx.fillStyle = colors.highlight;
      ctx.fillRect(slotX, padTop, slotW, plotH);
    }

    if (total > 0) {
      const h = Math.max(2, (total / yMax) * plotH);
      const y = baseY - h;
      ctx.fillStyle = i === activeIdx ? colors.totalHover : colors.total;
      drawTopRoundedRect(ctx, x, y, barW, h, Math.min(2, barW / 2));
    }

    if (fail > 0) {
      const fh = Math.max(2, (fail / yMax) * plotH);
      const fy = baseY - fh;
      ctx.fillStyle = colors.failure;
      ctx.fillRect(x, fy, barW, fh);
    }
  }

  // Space labels evenly between both ends so the last two stay readable on mobile.
  const isDay = isDayGranularity(range, granularity);
  const wideAxisLabel = !isDay && needsDateOnAxis(range);
  const minLabelSpacing = wideAxisLabel ? 88 : 64;
  const edgeInset = wideAxisLabel ? 36 : 18;
  const labelCount = Math.min(count, Math.max(2, 1 + Math.floor((plotW - edgeInset * 2) / minLabelSpacing)));
  ctx.fillStyle = colors.axisText;
  ctx.textAlign = "center";
  ctx.textBaseline = "top";

  for (let labelIndex = 0; labelIndex < labelCount; labelIndex++) {
    const i = labelCount === 1 ? 0 : Math.round(labelIndex * (count - 1) / (labelCount - 1));
    const label = formatBucketAxisLabel(series[i].start, range, isDay);
    if (!label) continue;
    const cx = padLeft + i * slotW + slotW / 2;
    const clampedX = Math.max(padLeft + edgeInset, Math.min(cssWidth - padRight - edgeInset, cx));
    ctx.fillText(label, clampedX, baseY + 8);
  }

  return barRects;
}

export function createUsageTrend() {
  const canvas = byId("usage-trend-canvas", "canvas");
  const empty = byId("usage-chart-empty");
  /** @type {{hoveredIndex: number, focusedIndex: number, bars: ReturnType<typeof drawBars>}} */
  const chart = { hoveredIndex: -1, focusedIndex: -1, bars: [] };
  /** @type {Trend} */
  let trend;

  function draw() {
    if (!trend) return;
    const active = chart.hoveredIndex >= 0 ? chart.hoveredIndex : chart.focusedIndex;
    byId("usage-chart-inspect").textContent = inspect(trend, active);
    if (!trend.series.length) return;
    drawPlot(canvas, {
      ceiling: trend.ceiling, format: formatAxisTick, minWidth: 240, padLeft: 46, padRight: 14,
    }, plot => {
      chart.bars = drawBars(plot, trend, active);
    });
  }

  /** @param {RangeView<Wire.Dashboard>} view */
  function render({ range, section, loading, globalError }) {
    trend = requestTrend(section.data, range);
    renderBuckets(trend.series);
    chart.hoveredIndex = chart.focusedIndex = -1;
    chart.bars = [];
    canvas.hidden = !trend.series.length;
    empty.hidden = !canvas.hidden;
    if (canvas.hidden) {
      empty.textContent = loading && !section.data ? `正在加载${range.label}请求趋势…`
        : (section.error || globalError) && !section.data ? "请求趋势加载失败" : "该时间范围内暂无请求趋势数据";
    }
    draw();
  }

  /** @param {number} clientX */
  function findChartIndexAtClientX(clientX) {
    const rect = canvas.getBoundingClientRect();
    const x = clientX - rect.left;
    for (const bar of chart.bars) {
      if (x >= bar.slotX && x <= bar.slotX + bar.slotW) {
        return bar.index;
      }
    }
    return -1;
  }

  canvas.addEventListener("pointermove", function (ev) {
    const idx = findChartIndexAtClientX(ev.clientX);
    if (idx !== chart.hoveredIndex) {
      chart.hoveredIndex = idx;
      draw();
    }
  });

  canvas.addEventListener("pointerleave", function () {
    if (chart.hoveredIndex !== -1) {
      chart.hoveredIndex = -1;
      draw();
    }
  });

  canvas.addEventListener("keydown", function (ev) {
    const len = trend.series.length;
    if (len === 0) return;
    if (moveChartFocus(ev, chart, len)) {
      draw();
    } else if (ev.key === "Escape") {
      chart.focusedIndex = -1;
      draw();
    }
  });

  canvas.addEventListener("blur", function () {
    if (chart.focusedIndex !== -1) {
      chart.focusedIndex = -1;
      draw();
    }
  });

  observeSize(canvas, draw);
  return { render };
}
