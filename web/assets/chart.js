function getChartColors() {
  const styles = getComputedStyle(document.documentElement);
  return {
    grid: styles.getPropertyValue("--chart-grid").trim() || "#3a3e47",
    axisText: styles.getPropertyValue("--chart-axis-text").trim() || "#9ea4b0",
    total: styles.getPropertyValue("--chart-series-total").trim() || "#7fb2f0",
    totalHover: styles.getPropertyValue("--chart-series-total-hover").trim() || "#9cc6f8",
    failure: styles.getPropertyValue("--chart-series-failure").trim() || "#e06c64",
    highlight: styles.getPropertyValue("--chart-highlight-band").trim() || "#2d323b",
    crosshair: styles.getPropertyValue("--chart-crosshair").trim() || "#6f7785",
    pointRing: styles.getPropertyValue("--chart-point-ring").trim() || "#1b1d22",
    monoFont: styles.getPropertyValue("--font-outlier").trim() || "monospace",
  };
}

/**
 * @typedef {{ctx: CanvasRenderingContext2D, colors: ReturnType<typeof getChartColors>,
 *   cssWidth: number, padLeft: number, padRight: number, padTop: number,
 *   plotW: number, plotH: number, baseY: number}} Plot
 * @typedef {{ceiling: number, format: (n: number) => string, minWidth: number,
 *   padLeft?: number, padRight: number, dash?: number[]}} PlotOptions
 */

// The drawing callback works in CSS pixels. Each plot chooses its metric,
// axis format and geometry; both use five ticks on a zero-based grid.
/** @param {HTMLCanvasElement} canvas @param {PlotOptions} options @param {(plot: Plot) => void} draw */
export function drawPlot(canvas, options, draw) {
  const { ceiling, format, minWidth, padRight, dash = [] } = options;
  const rect = canvas.getBoundingClientRect();
  const cssWidth = Math.max(minWidth, Math.floor(rect.width || 600));
  const cssHeight = Math.max(180, Math.floor(rect.height || 220));
  const dpr = Math.min(window.devicePixelRatio || 1, 2);
  const width = Math.floor(cssWidth * dpr);
  const height = Math.floor(cssHeight * dpr);
  if (canvas.width !== width || canvas.height !== height) {
    canvas.width = width;
    canvas.height = height;
  }

  const ctx = canvas.getContext("2d");
  if (!ctx) return;
  const colors = getChartColors();
  ctx.save();
  try {
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, cssWidth, cssHeight);
    ctx.font = `11px ${colors.monoFont}`;
    const ticks = Array.from({ length: 5 }, (_, i) => format(ceiling * (1 - i / 4)));
    const padLeft = options.padLeft ?? Math.max(42, ...ticks.map(label => Math.ceil(ctx.measureText(label).width) + 12));
    const padTop = 12;
    const plotW = Math.max(10, cssWidth - padLeft - padRight);
    const plotH = Math.max(10, cssHeight - padTop - 28);
    const baseY = padTop + plotH;

    ctx.textAlign = "right";
    ctx.textBaseline = "middle";
    ctx.lineWidth = 1;
    ctx.strokeStyle = colors.grid;
    ctx.fillStyle = colors.axisText;
    ctx.setLineDash(dash);
    for (let i = 0; i < ticks.length; i++) {
      const y = Math.round(padTop + plotH * (i / (ticks.length - 1))) + 0.5;
      ctx.beginPath();
      ctx.moveTo(padLeft, y);
      ctx.lineTo(cssWidth - padRight, y);
      ctx.stroke();
      ctx.fillText(ticks[i], padLeft - 8, y);
    }
    ctx.setLineDash([]);
    draw({ ctx, colors, cssWidth, padLeft, padRight, padTop, plotW, plotH, baseY });
  } finally {
    ctx.restore();
  }
}

/**
 * @param {KeyboardEvent} event
 * @param {{hoveredIndex: number, focusedIndex: number}} chart
 * @param {number} length
 */
export function moveChartFocus(event, chart, length) {
  switch (event.key) {
    case "ArrowRight":
      chart.focusedIndex = Math.min(length - 1, chart.focusedIndex + 1);
      break;
    case "ArrowLeft":
      chart.focusedIndex = chart.focusedIndex < 0 ? length - 1 : Math.max(0, chart.focusedIndex - 1);
      break;
    case "Home":
      chart.focusedIndex = 0;
      break;
    case "End":
      chart.focusedIndex = length - 1;
      break;
    default:
      return false;
  }
  // A stationary pointer must not override the bucket selected by keyboard.
  chart.hoveredIndex = -1;
  event.preventDefault();
  return true;
}

/** @param {Element} element @param {() => void} render */
export function observeSize(element, render) {
  if (typeof ResizeObserver === "function") {
    new ResizeObserver(render).observe(element);
  } else {
    window.addEventListener("resize", render);
  }
}
