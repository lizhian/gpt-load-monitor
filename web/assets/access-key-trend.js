import { bindChoice, byId, createEl } from "./dom.js";
import { toFiniteNum } from "./format.js";
import { formatBucketAxisLabel, formatBucketSpan, formatBucketWidthLabel, formatLocalShortTime } from "./time.js";
import { drawPlot, moveChartFocus, observeSize } from "./chart.js";
import {
  accessKeyTrend, formatMetric, metricCeiling,
} from "./access-key-data.js";

const ALL_HIDDEN = "已隐藏全部 AccessKey 曲线，点击上方图例可重新显示。";
const ACCESS_KEY_FALLBACK_COLORS = [
  "#7ab3f0",
  "#5ec2ba",
  "#e5b95c",
  "#e47c67",
  "#b78ef0",
  "#6cc98a",
  "#e67ba8",
  "#64c9e0",
  "#b9cc5e",
  "#8e9df0",
  "#e89e64",
  "#d68de0",
];

function accessKeyPalette() {
  const styles = getComputedStyle(document.documentElement);
  return ACCESS_KEY_FALLBACK_COLORS.map((color, i) =>
    styles.getPropertyValue(`--ak-series-${i}`).trim() || color);
}

function bucketSpan(bucket, range) {
  if (!bucket) return "—";
  return formatBucketSpan(bucket.startMs, bucket.endMs, range, "hour");
}

function setLiveText(text) {
  const liveEl = byId("access-keys-trend-live");
  if (!liveEl) return;
  liveEl.textContent = text || "";
}

function drawTimeLabels(plot, chart, spanMs) {
  const { ctx, colors, cssWidth, padLeft, padRight, plotW, baseY } = plot;
  const { pointsX } = chart;
  const count = chart.buckets.length;
  // Non-overlapping Asia/Shanghai X-axis time labels
  const firstBucket = chart.buckets[0];
  ctx.fillStyle = colors.axisText;
  ctx.textAlign = "center";
  ctx.textBaseline = "top";

  const sampleLabel = formatBucketAxisLabel(firstBucket.startMs, chart.range, chart.isDay, spanMs);
  const sampleWidth = Math.max(32, ctx.measureText(sampleLabel).width);
  const minLabelGap = 14;
  const maxLabels = count === 1
    ? 1
    : Math.min(count, Math.max(2, 1 + Math.floor(plotW / (sampleWidth + minLabelGap))));

  let prevRight = -Infinity;
  for (let k = 0; k < maxLabels; k++) {
    const idx = maxLabels === 1 ? 0 : Math.round((k * (count - 1)) / (maxLabels - 1));
    const label = formatBucketAxisLabel(chart.buckets[idx].startMs, chart.range, chart.isDay, spanMs);
    if (!label) continue;
    const w = ctx.measureText(label).width;
    const half = w / 2;
    const minCenter = padLeft + half;
    const maxCenter = cssWidth - padRight - half;
    const cx = maxCenter >= minCenter
      ? Math.max(minCenter, Math.min(maxCenter, pointsX[idx]))
      : padLeft + plotW / 2;
    const left = cx - half;
    const right = cx + half;
    if (left < prevRight + 10) continue;
    ctx.fillText(label, cx, baseY + 8);
    prevRight = right;
  }
}

export function createAccessKeyTrend() {
  const chart = {
    metric: null,
    range: null,
    fromMs: null,
    toMs: null,
    buckets: [],
    series: [],
    bucketWidthMs: null,
    isDay: false,
    hiddenKeyIds: new Set(),
    colorByKeyId: new Map(),
    hoveredIndex: -1,
    focusedIndex: -1,
    interactionSource: null,
    pointsX: [],
    plotLeft: 0,
    plotRight: 0,
    legendSignature: "",
  };
  let current;
  const metrics = bindChoice(byId("access-keys-trend-metrics"), "metric", () => {
    const label = metrics.label(metrics.value);
    byId("access-keys-trend-selected-metric").textContent = label;
    byId("access-keys-trend-details-summary").textContent = `查看${label}分桶明细`;
    byId("access-keys-trend-table-caption").textContent = `AccessKey ${label}分桶明细`;
    setLiveText("");
    render(current);
  });

  function visibleSeriesForChart() {
    return chart.series.filter((s) => !chart.hiddenKeyIds.has(s.keyId));
  }

  function render(view) {
    current = view;
    chart.metric = metrics.value;
    const { range: activeRange, section: { data } } = view;
    const model = accessKeyTrend(data, activeRange, chart.metric, chart.colorByKeyId, ACCESS_KEY_FALLBACK_COLORS.length);
    for (const row of model.series) chart.colorByKeyId.set(row.keyId, row.colorIndex);

    const rangeChanged = chart.range !== activeRange;
    const focusedBucket = rangeChanged ? null : chart.buckets[chart.focusedIndex];
    const first = model.buckets[0];
    const last = model.buckets[model.buckets.length - 1];
    chart.range = activeRange;
    chart.fromMs = toFiniteNum(data?.from_ms) ?? first?.startMs ?? null;
    chart.toMs = toFiniteNum(data?.to_ms) ?? last?.endMs ?? last?.startMs ?? null;
    chart.buckets = model.buckets;
    chart.series = model.series;
    chart.bucketWidthMs = model.bucketWidthMs;
    chart.isDay = model.isDay;
    chart.hoveredIndex = -1;

    chart.focusedIndex = focusedBucket ? chart.buckets.findIndex((bucket) =>
      bucket.startMs === focusedBucket.startMs ||
      (focusedBucket.endMs !== null && bucket.endMs === focusedBucket.endMs)
    ) : -1;
    if (chart.focusedIndex < 0) {
      chart.interactionSource = null;
      setLiveText("");
    }

    const winLabelEl = byId("access-keys-trend-window-label");
    if (winLabelEl) {
      const { fromMs, toMs } = chart;
      if (fromMs !== null && toMs !== null && toMs >= fromMs) {
        const granText = formatBucketWidthLabel(chart.bucketWidthMs);
        const gran = granText ? `（${granText}）` : "";
        winLabelEl.textContent = `${formatLocalShortTime(fromMs)} 至 ${formatLocalShortTime(toMs)}${gran}`;
      } else {
        winLabelEl.textContent = current.range.label;
      }
    }

    renderLegend();
    draw(false);
    renderTable();
  }

  function renderLegend() {
    const legendEl = byId("access-keys-trend-legend");
    if (!legendEl) return;

    if (chart.series.length === 0) {
      legendEl.replaceChildren();
      legendEl.hidden = true;
      chart.legendSignature = "";
      return;
    }

    legendEl.hidden = false;
    const nextSignature = JSON.stringify(chart.series.map(s => [s.keyId, s.name, s.colorIndex, s.deleted]));

    if (nextSignature === chart.legendSignature) {
      const buttons = legendEl.querySelectorAll("button[data-trend-key-id]");
      for (const btn of buttons) {
        const isVisible = !chart.hiddenKeyIds.has(btn.getAttribute("data-trend-key-id"));
        btn.setAttribute("aria-pressed", String(isVisible));
      }
      return;
    }

    const activeEl = document.activeElement;
    const focusedKeyId = legendEl.contains(activeEl) ? activeEl.getAttribute("data-trend-key-id") : null;

    legendEl.replaceChildren();
    let buttonToRefocus = null;

    for (const s of chart.series) {
      const isVisible = !chart.hiddenKeyIds.has(s.keyId);
      const children = [
        createEl("span", {
          className: `ak-legend-swatch ak-series-color--${s.colorIndex}`,
          attrs: { "aria-hidden": "true" },
        }),
        createEl("span", {
          className: "ak-legend-name",
          text: s.name,
          attrs: { title: s.name },
        }),
      ];
      if (s.deleted) {
        children.push(createEl("span", { className: "ak-legend-tag", text: "已删除" }));
      }
      const btn = createEl("button", {
        className: "ak-legend-btn",
        attrs: {
          type: "button",
          "aria-pressed": String(isVisible),
        },
        dataset: { trendKeyId: s.keyId },
      }, children);
      legendEl.appendChild(btn);
      if (focusedKeyId && s.keyId === focusedKeyId) {
        buttonToRefocus = btn;
      }
    }

    chart.legendSignature = nextSignature;
    if (buttonToRefocus) {
      buttonToRefocus.focus();
    }
  }

  function updateInspect(visibleSeries, announceLive) {
    const inspectEl = byId("access-keys-trend-inspect");
    if (!inspectEl) return;

    const label = metrics.label(chart.metric);
    inspectEl.replaceChildren();

    if (chart.series.length === 0 || chart.buckets.length === 0) {
      const akState = current.section;
      const msg = current.loading && !akState.data
        ? `正在加载${current.range.label}${label}分桶数据…`
        : `该时间范围内暂无${label}分桶数据。`;
      inspectEl.textContent = msg;
      return;
    }

    if (visibleSeries.length === 0) {
      inspectEl.textContent = ALL_HIDDEN;
      if (announceLive) setLiveText(ALL_HIDDEN);
      return;
    }

    const activeIdx = chart.hoveredIndex >= 0 ? chart.hoveredIndex : chart.focusedIndex;
    if (activeIdx >= 0 && activeIdx < chart.buckets.length) {
      const span = bucketSpan(chart.buckets[activeIdx], chart.range);
      const itemNodes = [];
      const liveParts = [];

      for (const s of visibleSeries) {
        const point = s.points[activeIdx];
        const hasVal = point != null;
        const valText = formatMetric(chart.metric, point);
        liveParts.push(`${s.name} ${valText}`);
        itemNodes.push(
          createEl("span", { className: "ak-inspect-item" }, [
            createEl("span", {
              className: `ak-legend-swatch ak-series-color--${s.colorIndex}`,
              attrs: { "aria-hidden": "true" },
            }),
            createEl("span", {
              className: "ak-inspect-name",
              text: s.name,
              attrs: { title: s.name },
            }),
            createEl("span", {
              className: hasVal ? "ak-inspect-val measured" : "ak-inspect-val ak-inspect-val--empty",
              text: valText,
            }),
          ])
        );
      }

      inspectEl.appendChild(createEl("span", { className: "ak-inspect-time measured", text: span }));
      inspectEl.appendChild(createEl("span", { className: "ak-inspect-list" }, itemNodes));

      if (announceLive) {
        setLiveText(`${label} ${span}：${liveParts.join("，")}`);
      }
      return;
    }

    const summary = `共 ${chart.buckets.length} 个时间分桶，显示 ${visibleSeries.length}/${chart.series.length} 条曲线`;
    inspectEl.textContent = `${summary}（悬停、轻点或聚焦图表按左右方向键查看明细）。`;
    if (announceLive) setLiveText(summary);
  }

  function draw(announceLive) {
    const canvas = byId("access-keys-trend-canvas", "canvas");
    const emptyEl = byId("access-keys-trend-empty");
    if (!canvas) return;

    const visibleSeries = visibleSeriesForChart();
    updateInspect(visibleSeries, Boolean(announceLive));

    if (chart.series.length === 0 || chart.buckets.length === 0) {
      canvas.hidden = true;
      if (emptyEl) {
        const akState = current.section;
        const hasErr = Boolean(akState.error || current.globalError);
        emptyEl.textContent = current.loading && !akState.data
          ? `正在加载${current.range.label}${metrics.label(chart.metric)}趋势…`
          : (hasErr && !akState.data ? `${metrics.label(chart.metric)}趋势加载失败` : `该时间范围内暂无${metrics.label(chart.metric)}趋势数据`);
        emptyEl.hidden = false;
      }
      chart.pointsX = [];
      return;
    }

    if (visibleSeries.length === 0) {
      canvas.hidden = true;
      if (emptyEl) {
        emptyEl.textContent = ALL_HIDDEN;
        emptyEl.hidden = false;
      }
      chart.pointsX = [];
      return;
    }

    canvas.hidden = false;
    if (emptyEl) emptyEl.hidden = true;

    const ceiling = metricCeiling(chart.metric, visibleSeries);
    drawPlot(canvas, { ceiling, format: value => formatMetric(chart.metric, value), minWidth: 200, padRight: 12, dash: [2, 4] }, plot => {
      const { ctx, colors, cssWidth, padLeft, padRight, padTop, plotW, plotH, baseY } = plot;
      const palette = accessKeyPalette();
      const yFor = (value) => baseY - plotH * Math.max(0, Math.min(1, value / ceiling));

      const count = chart.buckets.length;
      const spanMs = chart.toMs - chart.fromMs;
      const pointsX = chart.buckets.map(({ startMs, endMs }) => {
        const midpoint = (startMs + (endMs ?? startMs)) / 2;
        const fraction = spanMs > 0 ? (midpoint - chart.fromMs) / spanMs : 0.5;
        return padLeft + Math.max(0, Math.min(1, fraction)) * plotW;
      });
      chart.pointsX = pointsX;
      chart.plotLeft = padLeft;
      chart.plotRight = cssWidth - padRight;

      // Active bucket vertical guide hairline
      const activeIdx = chart.hoveredIndex >= 0 ? chart.hoveredIndex : chart.focusedIndex;
      if (activeIdx >= 0 && activeIdx < count) {
        const gx = Math.round(pointsX[activeIdx]) + 0.5;
        ctx.strokeStyle = colors.crosshair;
        ctx.lineWidth = 1;
        ctx.setLineDash([3, 3]);
        ctx.beginPath();
        ctx.moveTo(gx, padTop);
        ctx.lineTo(gx, baseY);
        ctx.stroke();
        ctx.setLineDash([]);
      }

      // Draw straight chronological line segments (break on null/missing, no interpolation)
      for (const s of visibleSeries) {
        const strokeColor = palette[s.colorIndex % palette.length];
        ctx.strokeStyle = strokeColor;
        ctx.lineWidth = 2;
        ctx.lineJoin = "round";
        ctx.lineCap = "round";
        ctx.beginPath();

        let inSegment = false;
        for (let i = 0; i < count; i++) {
          const val = s.points[i];
          if (val == null) {
            inSegment = false;
            continue;
          }
          const x = pointsX[i];
          const y = yFor(val);
          if (!inSegment) {
            ctx.moveTo(x, y);
            inSegment = true;
          } else {
            ctx.lineTo(x, y);
          }
        }
        ctx.stroke();
      }

      // Draw point markers, including isolated buckets and zero values.
      const baseRadius = count > 36 ? 2.25 : 2.75;
      for (const s of visibleSeries) {
        const fillColor = palette[s.colorIndex % palette.length];
        for (let i = 0; i < count; i++) {
          const val = s.points[i];
          if (val == null) continue;
          const x = pointsX[i];
          const y = yFor(val);
          const isIsolated = s.points[i - 1] == null && s.points[i + 1] == null;
          const isActive = i === activeIdx;
          const r = isActive ? 4.5 : (isIsolated ? 3.5 : baseRadius);

          ctx.beginPath();
          ctx.arc(x, y, r, 0, Math.PI * 2);
          ctx.fillStyle = fillColor;
          ctx.fill();
          ctx.lineWidth = isActive ? 1.5 : 1.25;
          ctx.strokeStyle = colors.pointRing;
          ctx.stroke();
        }
      }

      drawTimeLabels(plot, chart, spanMs);
    });
  }

  function renderTable() {
    const detailsEl = byId("access-keys-trend-details", "details");
    const thead = byId("access-keys-trend-table-head");
    const tbody = byId("access-keys-trend-table-body", "tbody");
    if (!detailsEl || !thead || !tbody) return;

    if (chart.series.length === 0 || chart.buckets.length === 0) {
      detailsEl.hidden = true;
      return;
    }

    detailsEl.hidden = false;
    if (!detailsEl.open) return;
    thead.replaceChildren();
    tbody.replaceChildren();
    const visibleSeries = visibleSeriesForChart();

    if (visibleSeries.length === 0) {
      thead.appendChild(
        createEl("tr", null, [
          createEl("th", { attrs: { scope: "col" }, text: "状态" }),
        ])
      );
      tbody.appendChild(
        createEl("tr", null, [
          createEl("td", { className: "text-muted", text: ALL_HIDDEN }),
        ])
      );
      return;
    }

    const headerCells = [
      createEl("th", { attrs: { scope: "col" }, className: "col-sticky", text: "时间段" }),
    ];
    for (const s of visibleSeries) {
      headerCells.push(
        createEl("th", {
          attrs: { scope: "col", title: s.name },
          className: "num",
          text: s.name,
        })
      );
    }
    thead.appendChild(createEl("tr", null, headerCells));

    for (let i = 0; i < chart.buckets.length; i++) {
      const rowCells = [
        createEl("th", {
          attrs: { scope: "row" },
          className: "col-sticky measured",
          text: bucketSpan(chart.buckets[i], chart.range),
        }),
      ];
      for (const s of visibleSeries) {
        const point = s.points[i];
        rowCells.push(
          createEl("td", {
            className: point != null ? "num" : "num text-muted",
            text: formatMetric(chart.metric, point),
          })
        );
      }
      tbody.appendChild(createEl("tr", null, rowCells));
    }
  }

  function bucketAt(canvas, clientX) {
    const pointsX = chart.pointsX;
    if (!pointsX || pointsX.length === 0) return -1;
    const rect = canvas.getBoundingClientRect();
    const x = clientX - rect.left;
    if (x < chart.plotLeft - 12 || x > chart.plotRight + 12) return -1;
    let bestIdx = 0;
    let bestDist = Math.abs(x - pointsX[0]);
    for (let i = 1; i < pointsX.length; i++) {
      const dist = Math.abs(x - pointsX[i]);
      if (dist < bestDist) {
        bestDist = dist;
        bestIdx = i;
      }
    }
    return bestIdx;
  }

  // AccessKey trend legend toggles and chart inspection.
  const akLegend = byId("access-keys-trend-legend");
  akLegend.addEventListener("click", function (ev) {
    const btn = ev.target instanceof Element ? ev.target.closest("button[data-trend-key-id]") : null;
    if (!btn) return;
    const keyId = btn.getAttribute("data-trend-key-id");
    if (!keyId) return;

    if (chart.hiddenKeyIds.has(keyId)) {
      chart.hiddenKeyIds.delete(keyId);
      btn.setAttribute("aria-pressed", "true");
    } else {
      chart.hiddenKeyIds.add(keyId);
      btn.setAttribute("aria-pressed", "false");
    }
    if (visibleSeriesForChart().length === 0) {
      chart.hoveredIndex = -1;
      chart.focusedIndex = -1;
      chart.interactionSource = null;
    }
    draw(true);
    renderTable();
  });

  const akDetails = byId("access-keys-trend-details", "details");
  akDetails.addEventListener("toggle", renderTable);

  const akCanvas = byId("access-keys-trend-canvas", "canvas");
  akCanvas.addEventListener("pointermove", function (ev) {
    if (ev.pointerType === "touch") return;
    const idx = bucketAt(akCanvas, ev.clientX);
    if (idx !== chart.hoveredIndex) {
      chart.hoveredIndex = idx;
      draw(false);
    }
  });

  akCanvas.addEventListener("pointerleave", function (ev) {
    if (ev.pointerType === "touch") return;
    if (chart.hoveredIndex !== -1) {
      chart.hoveredIndex = -1;
      draw(false);
    }
  });

  akCanvas.addEventListener("pointerdown", function (ev) {
    if (ev.pointerType === "mouse" && ev.button !== 0) return;
    const idx = bucketAt(akCanvas, ev.clientX);
    if (idx < 0) return;

    chart.focusedIndex = idx;
    chart.interactionSource = "tap";
    if (ev.pointerType !== "mouse") {
      chart.hoveredIndex = -1;
    }
    draw(true);
  });

  akCanvas.addEventListener("keydown", function (ev) {
    const len = chart.buckets.length;
    if (len === 0 || visibleSeriesForChart().length === 0) return;
    if (moveChartFocus(ev, chart, len)) {
      chart.interactionSource = "keyboard";
      draw(true);
    } else if (ev.key === "Escape") {
      if (chart.focusedIndex !== -1) {
        chart.focusedIndex = -1;
        chart.interactionSource = null;
        draw(true);
      }
    }
  });

  akCanvas.addEventListener("blur", function () {
    if (chart.interactionSource === "keyboard" && chart.focusedIndex !== -1) {
      chart.focusedIndex = -1;
      chart.interactionSource = null;
      setLiveText("");
      draw(false);
    }
  });

  observeSize(akCanvas, () => draw(false));

  return { render };
}
