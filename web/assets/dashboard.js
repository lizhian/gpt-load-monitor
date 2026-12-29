import { DashboardData } from "./dashboard-data.js";
import { byId, clearChildren, createEl, setAlert } from "./dom.js";
import {
  formatAccessKeyTokens, formatAmount, formatCompactInt, formatInt, formatPercent,
  formatTokensPerRequest, formatUsdFromNano, parseNanoUsd, toFiniteNum,
} from "./format.js";
import {
  formatBucketAxisLabel, formatBucketSpan, formatBucketWidthLabel, formatGranularityLabel,
  formatLocalDateTime, formatLocalShortTime,
} from "./time.js";
import { sectionError, sectionMeta } from "./section.js";
import { createStrategies } from "./strategies.js";
import { createDetection } from "./model-detect.js";
import { createRankings } from "./rankings.js";
import { renderHealth } from "./health.js";
import { renderQuota, tickCountdowns } from "./quota.js";
import { drawPlot, moveChartFocus, observeSize } from "./chart.js";
import { createUsageTrend } from "./usage-trend.js";

const rangeOptions = [...document.querySelectorAll("#topbar-range-select option")];
const RANGE_LABELS = new Map(rangeOptions.map(option => [option.value, option.textContent]));
const DEFAULT_RANGE = rangeOptions.find(option => option.defaultSelected).value;
const REFRESH_INTERVAL_MS = 60000;
const CNY_PER_USD = 6.7;
const ACCESS_KEY_PALETTE_SIZE = 12;
const ACCESS_KEY_TREND_METRICS = {
  requests: { label: "请求数", read: (point) => toFiniteNum(point.request_count), format: formatCompactInt },
  tokens: { label: "Token 用量", read: (point) => toFiniteNum(point.total_tokens), format: formatAccessKeyTokens },
  cache: { label: "缓存率", read: (point) => toFiniteNum(point.cache_hit_rate), format: formatPercent },
  cost: { label: "估算费用", read: (point) => parseNanoUsd(point.estimated_cost_nano_usd), format: formatAccessKeyTrendCost },
};

const dashboard = new DashboardData();
const usageTrend = createUsageTrend();
const rankings = createRankings(costCell, () => dashboard.isLoading);
const detection = createDetection(dashboard);
const strategies = createStrategies(dashboard, renderTopStatus);
const state = {
  range: DEFAULT_RANGE,
  accessKeySort: { column: 1, direction: "descending" },
  useCny: false,
  refreshTimerId: null,
  countdownTimerId: null,
  accessKeyTrend: {
    metric: "cost",
    range: DEFAULT_RANGE,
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
  },
};

function costCell(usd, sortValue, fallback = "暂无") {
  const amount = toFiniteNum(usd);
  const cell = createEl("td", {
    className: amount === null ? "num text-muted" : "num",
    text: formatAmount(amount, fallback),
    dataset: { value: sortValue },
  });
  if (amount !== null) {
    const ratio = dashboard.quota.data?.relative_cost_ratio;
    const relativeUsd = ratio > 0 ? amount * ratio : null;
    const relative = state.useCny && relativeUsd !== null
      ? formatAmount(relativeUsd * CNY_PER_USD, "—", "¥")
      : formatAmount(relativeUsd);
    cell.appendChild(createEl("span", { className: "relative-cost text-muted", text: `（${relative}）` }));
  }
  return cell;
}

function rangeLabel(range) {
  return RANGE_LABELS.get(range) || RANGE_LABELS.get(DEFAULT_RANGE);
}

/* ------------------------------------------------------------------------
   URL Range Management
   ------------------------------------------------------------------------ */

function readRangeFromUrl() {
  try {
    const params = new URLSearchParams(window.location.search);
    const r = params.get("range");
    return RANGE_LABELS.has(r) ? r : DEFAULT_RANGE;
  } catch (_err) {
    return DEFAULT_RANGE;
  }
}

function syncRangeToUrl(range, push) {
  try {
    const url = new URL(window.location.href);
    url.searchParams.set("range", range);
    if (push) {
      window.history.pushState({ range }, "", url.toString());
    } else {
      window.history.replaceState({ range }, "", url.toString());
    }
  } catch (_err) {
    // ignore if History API unavailable
  }
}

function updateRangeControls() {
  const rangeButtons = document.querySelectorAll("[data-range]");
  for (const btn of rangeButtons) {
    btn.setAttribute("aria-pressed", String(btn.dataset.range === state.range));
  }
  byId("topbar-range-select").value = state.range;
  const label = rangeLabel(state.range);
  const usageBadge = byId("usage-range-badge");
  const accessKeysBadge = byId("access-keys-range-badge");
  if (usageBadge) usageBadge.textContent = label;
  byId("routes-range-badge").textContent = label;
  if (accessKeysBadge) accessKeysBadge.textContent = label;
}

/* ------------------------------------------------------------------------
   Section Renderers
   ------------------------------------------------------------------------ */

function renderTopStatus() {
  const statusEl = byId("global-sync-status");
  const refreshBtn = byId("refresh-btn");
  const globalErrEl = byId("global-error-banner");

  if (refreshBtn) {
    refreshBtn.disabled = dashboard.isLoading;
    refreshBtn.setAttribute("aria-busy", String(dashboard.isLoading));
  }

  setAlert(globalErrEl, dashboard.globalError);

  if (!statusEl) return;
  if (dashboard.isLoading) {
    statusEl.textContent = dashboard.lastSyncMs
      ? `正在刷新（上次同步 ${formatLocalDateTime(dashboard.lastSyncMs)}）`
      : "正在加载监控数据…";
    return;
  }

  const { usage: activeUsage, accessKeys: activeAccessKeys } = dashboard.period(state.range);
  const hasAnyError = Boolean(
    dashboard.globalError ||
    dashboard.health.error ||
    dashboard.concurrency.error ||
    dashboard.quota.error ||
    (dashboard.quota.data && dashboard.quota.data.fast_mode && dashboard.quota.data.fast_mode.error) ||
    (dashboard.weightAdjust && (dashboard.weightAdjust.error || dashboard.weightAdjust.fast_mode_error)) ||
    strategies.hasError || dashboard.fastSyncError ||
    (dashboard.resetCreditPolicy && dashboard.resetCreditPolicy.error) ||
    dashboard.resetSyncError ||
    activeUsage.error ||
    activeAccessKeys.error
  );

  if (dashboard.lastSyncMs) {
    statusEl.textContent = hasAnyError
      ? `最近同步 ${formatLocalDateTime(dashboard.lastSyncMs)}，部分模块拉取失败`
      : `最近同步 ${formatLocalDateTime(dashboard.lastSyncMs)}，每 60 秒自动刷新`;
  } else if (hasAnyError) {
    statusEl.textContent = "数据加载失败";
  } else {
    statusEl.textContent = "等待数据";
  }
}

function renderAccessKeysSection() {
  const activeRange = state.range;
  const akState = dashboard.period(activeRange).accessKeys;
  const sectionEl = byId("section-access-keys");
  const countBadgeEl = byId("access-keys-count-badge");
  const metaEl = byId("access-keys-meta");
  const emptyEl = byId("access-keys-empty");
  const scrollEl = byId("access-keys-scroll");
  const bodyEl = byId("access-keys-body");

  if (sectionEl) {
    sectionEl.setAttribute("aria-busy", String(dashboard.isLoading && !akState.data));
  }

  metaEl.textContent = sectionMeta(akState, dashboard.isLoading);
  setAlert(byId("access-keys-error"), sectionError(`${rangeLabel(activeRange)} AccessKey 统计`, akState, true));

  const data = akState.data;
  const items = data && Array.isArray(data.items) ? data.items : [];

  if (countBadgeEl) countBadgeEl.textContent = `${items.length} 项`;
  clearChildren(bodyEl);

  if (!data) {
    if (emptyEl) {
      emptyEl.textContent = akState.error ? "暂无可用 AccessKey 统计数据" : `正在加载${rangeLabel(activeRange)} AccessKey 统计…`;
      emptyEl.hidden = false;
    }
    if (scrollEl) scrollEl.hidden = true;
    renderAccessKeyTrendSection(activeRange, akState);
    return;
  }

  if (items.length === 0) {
    if (emptyEl) {
      emptyEl.textContent = "该时间范围内暂无 AccessKey 统计记录";
      emptyEl.hidden = false;
    }
    if (scrollEl) scrollEl.hidden = true;
    renderAccessKeyTrendSection(activeRange, akState);
    return;
  }

  if (emptyEl) emptyEl.hidden = true;
  if (scrollEl) scrollEl.hidden = false;

  for (const item of items) {
    if (!item || typeof item !== "object") continue;

    const nameText = getAccessKeyDisplayName(item);
    const rowError = item.error ? String(item.error).trim() : "";

    const nameRowChildren = [
      createEl("span", {
        className: "cell-entity-name",
        text: nameText,
        attrs: { title: nameText },
      }),
    ];
    if (item.deleted) {
      nameRowChildren.push(createEl("span", { className: "badge badge--neutral", text: "已删除" }));
    }
    if (rowError) {
      nameRowChildren.push(
        createEl("span", {
          className: "badge badge--bad",
          text: item.stale ? "上次数据" : "统计异常",
          attrs: { title: rowError },
        })
      );
    }

    const identityChildren = [createEl("span", { className: "cell-entity-row" }, nameRowChildren)];
    if (rowError) {
      identityChildren.push(
        createEl("span", {
          className: "cell-entity-error",
          text: rowError,
          attrs: { title: rowError },
        })
      );
    }

    const totalTokensText = formatAccessKeyTokens(item.total_tokens);
    const reqCountText = formatInt(item.request_count, "暂无");
    const cacheHitText = formatPercent(item.cache_hit_rate, "暂无");
    const tokensPerReqText = formatTokensPerRequest(item.tokens_per_request);

    const metricCell = (text, value, title) =>
      createEl("td", {
        className: text === "暂无" ? "num text-muted" : "num",
        text,
        attrs: { "data-value": value, title },
      });

    const tr = createEl("tr", rowError ? { className: "row--error" } : null, [
      createEl("th", { attrs: { scope: "row" }, className: "col-sticky" }, [
        createEl("div", { className: "cell-entity" }, identityChildren),
      ]),
      costCell(parseNanoUsd(item.estimated_cost_nano_usd), item.estimated_cost_nano_usd),
      metricCell(totalTokensText, item.total_tokens, formatInt(item.total_tokens, null)),
      metricCell(reqCountText, item.request_count),
      metricCell(cacheHitText, item.cache_hit_rate),
      costCell(item.cost_per_million_tokens_usd, item.cost_per_million_tokens_usd),
      costCell(item.cost_per_thousand_requests_usd, item.cost_per_thousand_requests_usd),
      metricCell(tokensPerReqText, item.tokens_per_request),
    ]);
    bodyEl.appendChild(tr);
  }
  sortAccessKeyRows();

  renderAccessKeyTrendSection(activeRange, akState);
}

function sortAccessKeyRows() {
  const body = byId("access-keys-body");
  const { column, direction } = state.accessKeySort;
  const factor = direction === "ascending" ? 1 : -1;
  const rows = Array.from(body.rows, row => {
    const raw = row.cells[column].dataset.value;
    // GPT-Load sends currency in whole nano-dollars as a string.
    const value = column === 1 && /^-?\d+$/.test(raw) ? BigInt(raw) : toFiniteNum(raw);
    return { row, value };
  });
  rows.sort((a, b) => {
    if (a.value === null) return b.value === null ? 0 : 1;
    if (b.value === null) return -1;
    return factor * (a.value > b.value ? 1 : a.value < b.value ? -1 : 0);
  });
  for (const { row } of rows) {
    if (typeof body.moveBefore === "function") body.moveBefore(row, null);
    else body.appendChild(row);
  }
}

function setAccessKeySort(button) {
  const header = button.closest("th");
  const column = header.cellIndex;
  const last = state.accessKeySort;
  const direction = last.column === column && last.direction === "descending" ? "ascending" : "descending";
  header.parentElement.cells[last.column].removeAttribute("aria-sort");
  header.setAttribute("aria-sort", direction);
  state.accessKeySort = { column, direction };
  sortAccessKeyRows();
  const count = byId("access-keys-body").rows.length;
  byId("access-key-sort-status").textContent =
    `按${button.textContent.trim()}${direction === "ascending" ? "升序" : "降序"}排列，共 ${count} 项。`;
}

function renderUsageSection() {
  const activeRange = state.range;
  const usageState = dashboard.period(activeRange).usage;
  const sectionEl = byId("section-usage");

  if (sectionEl) {
    sectionEl.setAttribute("aria-busy", String(dashboard.isLoading && !usageState.data));
  }

  byId("usage-meta").textContent = sectionMeta(usageState, dashboard.isLoading);
  setAlert(byId("usage-error"), sectionError(`${rangeLabel(activeRange)}用量`, usageState, true));

  const data = usageState.data;
  const summary = data && data.summary && typeof data.summary === "object" ? data.summary : null;

  const reqEl = byId("usage-requests");
  const reqSubEl = byId("usage-requests-sub");
  const rateEl = byId("usage-success-rate");
  const rateSubEl = byId("usage-success-sub");
  const tokEl = byId("usage-total-tokens");
  const tokSubEl = byId("usage-tokens-sub");
  const costEl = byId("usage-cost");
  const winLabelEl = byId("usage-window-label");

  if (summary) {
    const reqCount = toFiniteNum(summary.request_count);
    const okCount = toFiniteNum(summary.success_count);
    const failCount = toFiniteNum(summary.failure_count);

    if (reqEl) reqEl.textContent = formatInt(reqCount);
    if (reqSubEl) reqSubEl.textContent = `成功 ${formatInt(okCount)} / 失败 ${formatInt(failCount)}`;

    if (reqCount !== null && reqCount > 0 && okCount !== null) {
      const rate = Math.max(0, Math.min(1, okCount / reqCount));
      if (rateEl) rateEl.textContent = formatPercent(rate);
      if (rateSubEl) rateSubEl.textContent = failCount > 0 ? `失败请求 ${formatInt(failCount)} 次` : "无失败请求";
    } else {
      if (rateEl) rateEl.textContent = "暂无";
      if (rateSubEl) rateSubEl.textContent = "无请求记录，成功率不可用";
    }

    if (tokEl) tokEl.textContent = formatCompactInt(summary.total_tokens);
    if (tokSubEl) {
      tokSubEl.textContent = `输入 ${formatCompactInt(summary.input_tokens)} / 缓存读取 ${formatCompactInt(summary.cache_read_tokens)}`;
    }

    if (costEl) costEl.textContent = formatUsdFromNano(summary.estimated_cost_nano_usd);
  } else {
    if (reqEl) reqEl.textContent = "—";
    if (reqSubEl) reqSubEl.textContent = "成功 — / 失败 —";
    if (rateEl) rateEl.textContent = "—";
    if (rateSubEl) rateSubEl.textContent = usageState.error ? "用量数据不可用" : "等待用量数据";
    if (tokEl) tokEl.textContent = "—";
    if (tokSubEl) tokSubEl.textContent = "输入 — / 缓存读取 —";
    if (costEl) costEl.textContent = "—";
  }

  const granularity = data && data.granularity ? String(data.granularity) : "";

  if (winLabelEl) {
    if (data && toFiniteNum(data.from_ms) && toFiniteNum(data.to_ms)) {
      const granLabel = formatGranularityLabel(granularity);
      const gran = granLabel ? `（粒度：${granLabel}）` : "";
      winLabelEl.textContent = `${formatLocalShortTime(data.from_ms)} 至 ${formatLocalShortTime(data.to_ms)}${gran}`;
    } else {
      winLabelEl.textContent = rangeLabel(activeRange);
    }
  }

  usageTrend.render(activeRange, rangeLabel(activeRange), usageState, dashboard.isLoading, dashboard.globalError);
  rankings.render(activeRange, usageState);
  renderModelRoutes(usageState);
}

function renderModelRoutes({ data, error }) {
  const routes = data?.model_routes;
  const groups = byId("route-groups");
  const empty = byId("routes-empty");
  const meta = byId("routes-meta");
  clearChildren(groups);
  meta.textContent = "";
  byId("model-routes").hidden = !routes?.length;
  empty.hidden = Boolean(routes?.length);
  if (!routes?.length) {
    if (!data && dashboard.isLoading && !error) empty.textContent = "正在加载模型路由…";
    else empty.textContent = routes ? "所选时段暂无有效路由样本" : "模型路由暂时无法获取";
    return;
  }

  const targets = new Map();
  let total = 0;
  for (const route of routes) {
    const name = route.upstream_model;
    if (!targets.has(name)) targets.set(name, { name, count: 0, sources: [] });
    const target = targets.get(name);
    target.sources.push(route);
    target.count += route.request_count;
    total += route.request_count;
  }
  meta.textContent = (error ? "更新失败，保留上次数据 · " : "") + `最近 ${total} 条有效样本 · 占全部样本比例`;

  for (const target of [...targets.values()].sort((a, b) => b.count - a.count)) {
    const sources = createEl("div", { className: "route-sources" });
    const lines = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    lines.setAttribute("aria-hidden", "true");
    lines.setAttribute("preserveAspectRatio", "none");
    lines.setAttribute("viewBox", `0 0 100 ${target.sources.length * 2}`);
    target.sources.sort((a, b) => b.request_count - a.request_count);
    target.sources.forEach((route, index) => {
      sources.appendChild(createEl("div", { className: "route-node" }, [
        createEl("span", { text: route.client_model }),
        createEl("span", { className: "section-meta", text: `${route.request_count} 次 · ${formatPercent(route.request_count / total)}` }),
      ]));
      // Equal-height rows put each source at an odd y and the target at the midpoint.
      const y = index * 2 + 1;
      const mid = target.sources.length;
      const path = document.createElementNS(lines.namespaceURI, "path");
      path.setAttribute("d", `M0 ${y} C45 ${y} 55 ${mid} 100 ${mid}`);
      lines.appendChild(path);
    });
    groups.appendChild(createEl("div", {
      className: "route-group",
      attrs: { role: "group", "aria-label": `路由至 ${target.name}` },
    }, [
      sources, lines,
      createEl("div", { className: "route-node route-target" }, [
        createEl("span", { text: target.name }),
        createEl("span", { className: "section-meta", text: `合计 ${target.count} 次` }),
      ]),
    ]));
  }
}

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

function getAccessKeyDisplayName(item) {
  const rawName = item && item.name != null ? String(item.name).trim() : "";
  if (rawName) return rawName;
  if (item && item.id != null && item.id !== "") return `AccessKey #${item.id}`;
  return "未命名 AccessKey";
}

function getAccessKeyColorIndex(id) {
  const num = toFiniteNum(id);
  if (num !== null) {
    return Math.abs(Math.trunc(num)) % ACCESS_KEY_PALETTE_SIZE;
  }
  const str = String(id == null ? "" : id);
  let hash = 0;
  for (let i = 0; i < str.length; i++) {
    hash = ((hash * 31) + str.charCodeAt(i)) >>> 0;
  }
  return hash % ACCESS_KEY_PALETTE_SIZE;
}

function assignAccessKeyColors(rows) {
  const assigned = new Set();
  const previous = state.accessKeyTrend.colorByKeyId;
  const pending = [];
  for (const row of rows) {
    const color = previous.get(row.keyId);
    if (color === undefined || assigned.has(color)) {
      pending.push(row);
    } else {
      row.colorIndex = color;
      assigned.add(color);
    }
  }
  for (const row of pending) {
    const preferred = getAccessKeyColorIndex(row.keyId);
    let color = preferred;
    while (assigned.size < ACCESS_KEY_PALETTE_SIZE && assigned.has(color)) {
      color = (color + 1) % ACCESS_KEY_PALETTE_SIZE;
    }
    row.colorIndex = color;
    previous.set(row.keyId, color);
    assigned.add(color);
  }
}

function accessKeyPalette() {
  const styles = getComputedStyle(document.documentElement);
  return ACCESS_KEY_FALLBACK_COLORS.map((color, i) =>
    styles.getPropertyValue(`--ak-series-${i}`).trim() || color);
}

function formatAccessKeyTrendCost(value) {
  if (value > 0 && value < 0.0001) return `$${value.toFixed(9).replace(/0+$/, "")}`;
  return formatAmount(value);
}

function formatAccessKeyTrendPoint(metric, point) {
  const value = point?.value;
  return value == null ? "无数据" : ACCESS_KEY_TREND_METRICS[metric].format(value);
}

function getAccessKeyTrendCeiling(metric, series) {
  if (metric === "cache") return 1;
  let peak = 0;
  for (const { points } of series) {
    for (const point of points) peak = Math.max(peak, point?.value ?? 0);
  }
  const minimumStep = metric === "cost" ? 0.0001 : 1;
  const step = 10 ** Math.floor(Math.log10(Math.max(peak / 4, minimumStep)));
  return 4 * step * Math.max(1, Math.ceil(peak / (4 * step)));
}

function buildAccessKeyTrendChartModel(data, range, metric) {
  const items = data && Array.isArray(data.items) ? data.items : [];
  const eligibleRows = [];
  const bucketMap = new Map();
  const { read } = ACCESS_KEY_TREND_METRICS[metric];

  for (const item of items) {
    if (!item || typeof item !== "object" || item.stale) continue;
    if (!Array.isArray(item.series) || item.series.length === 0) continue;

    const pointsByStart = new Map();
    const rowBuckets = [];
    let hasValidPoint = false;

    for (const pt of item.series) {
      if (!pt || typeof pt !== "object") continue;
      const startMs = toFiniteNum(pt.bucket_start_ms);
      if (startMs === null) continue;
      const endMs = toFiniteNum(pt.bucket_end_ms);
      const value = read(pt);
      const pricingIncomplete = metric === "cost" && pt.pricing_incomplete === true;
      if (value !== null || pricingIncomplete) hasValidPoint = true;
      pointsByStart.set(startMs, { value });
      rowBuckets.push({ startMs, endMs });
    }

    if (!hasValidPoint) continue;

    for (const b of rowBuckets) {
      const existing = bucketMap.get(b.startMs);
      if (!existing || (existing.endMs === null && b.endMs !== null)) {
        bucketMap.set(b.startMs, b);
      }
    }

    const name = getAccessKeyDisplayName(item);
    const hasId = item.id != null && item.id !== "";
    const keyId = hasId ? String(item.id) : name;
    eligibleRows.push({
      keyId,
      name,
      deleted: Boolean(item.deleted),
      pointsByStart,
    });
  }

  const buckets = Array.from(bucketMap.values()).sort((a, b) => a.startMs - b.startMs);
  assignAccessKeyColors(eligibleRows);
  const series = eligibleRows.map((row) => ({
    keyId: row.keyId,
    name: row.name,
    deleted: row.deleted,
    colorIndex: row.colorIndex,
    points: buckets.map((b) => row.pointsByStart.get(b.startMs)),
  }));

  let bucketWidthMs = null;
  for (const b of buckets) {
    if (b.endMs !== null && b.endMs > b.startMs) {
      const span = b.endMs - b.startMs;
      if (bucketWidthMs === null || span > bucketWidthMs) {
        bucketWidthMs = span;
      }
    }
  }
  if (bucketWidthMs === null && buckets.length > 1) {
    const diffs = [];
    for (let i = 1; i < buckets.length; i++) {
      const d = buckets[i].startMs - buckets[i - 1].startMs;
      if (d > 0) diffs.push(d);
    }
    if (diffs.length > 0) {
      diffs.sort((a, b) => a - b);
      bucketWidthMs = diffs[Math.floor(diffs.length / 2)];
    }
  }

  const isDay = bucketWidthMs !== null
    ? bucketWidthMs >= 20 * 3600 * 1000
    : range === "30d";

  return { buckets, series, bucketWidthMs, isDay };
}

function getVisibleAccessKeyTrendSeries() {
  const chart = state.accessKeyTrend;
  return chart.series.filter((s) => !chart.hiddenKeyIds.has(s.keyId));
}

function formatAccessKeyBucketSpan(bucket, range) {
  if (!bucket) return "—";
  return formatBucketSpan(bucket.startMs, bucket.endMs, range, "hour");
}

function setAccessKeyTrendLiveText(text) {
  const liveEl = byId("access-keys-trend-live");
  if (!liveEl) return;
  liveEl.textContent = text || "";
}

function renderAccessKeyTrendSection(activeRange, akState) {
  const chart = state.accessKeyTrend;
  const data = akState && akState.data ? akState.data : null;
  const model = data
    ? buildAccessKeyTrendChartModel(data, activeRange, chart.metric)
    : { buckets: [], series: [], bucketWidthMs: null, isDay: activeRange === "30d" };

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
    setAccessKeyTrendLiveText("");
  }

  const winLabelEl = byId("access-keys-trend-window-label");
  if (winLabelEl) {
    const { fromMs, toMs } = chart;
    if (fromMs !== null && toMs !== null && toMs >= fromMs) {
      const granText = formatBucketWidthLabel(chart.bucketWidthMs);
      const gran = granText ? `（${granText}）` : "";
      winLabelEl.textContent = `${formatLocalShortTime(fromMs)} 至 ${formatLocalShortTime(toMs)}${gran}`;
    } else {
      winLabelEl.textContent = rangeLabel(activeRange);
    }
  }

  renderAccessKeyTrendLegend();
  renderAccessKeyTrendChart(false);
  renderAccessKeyTrendTable();
}

function renderAccessKeyTrendLegend() {
  const legendEl = byId("access-keys-trend-legend");
  if (!legendEl) return;
  const chart = state.accessKeyTrend;

  if (chart.series.length === 0) {
    clearChildren(legendEl);
    legendEl.hidden = true;
    chart.legendSignature = "";
    return;
  }

  legendEl.hidden = false;
  const nextSignature = chart.series
    .map((s) => `${s.keyId}|${s.name}|${s.colorIndex}|${s.deleted ? 1 : 0}`)
    .join("\n");

  if (nextSignature === chart.legendSignature) {
    const buttons = legendEl.querySelectorAll("button[data-trend-key-id]");
    for (const btn of buttons) {
      const isVisible = !chart.hiddenKeyIds.has(btn.dataset.trendKeyId);
      btn.setAttribute("aria-pressed", String(isVisible));
    }
    return;
  }

  const activeEl = document.activeElement;
  const focusedKeyId = activeEl && legendEl.contains(activeEl) && activeEl.dataset
    ? activeEl.dataset.trendKeyId
    : null;

  clearChildren(legendEl);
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

function updateAccessKeyTrendInspect(visibleSeries, announceLive) {
  const inspectEl = byId("access-keys-trend-inspect");
  if (!inspectEl) return;
  const chart = state.accessKeyTrend;
  const { label } = ACCESS_KEY_TREND_METRICS[chart.metric];
  clearChildren(inspectEl);

  if (chart.series.length === 0 || chart.buckets.length === 0) {
    const akState = dashboard.period(state.range).accessKeys;
    const msg = dashboard.isLoading && !(akState && akState.data)
      ? `正在加载${rangeLabel(state.range)}${label}分桶数据…`
      : `该时间范围内暂无${label}分桶数据。`;
    inspectEl.textContent = msg;
    return;
  }

  if (visibleSeries.length === 0) {
    const msg = "已隐藏全部 AccessKey 曲线，点击上方图例可重新显示。";
    inspectEl.textContent = msg;
    if (announceLive) setAccessKeyTrendLiveText(msg);
    return;
  }

  const activeIdx = chart.hoveredIndex >= 0 ? chart.hoveredIndex : chart.focusedIndex;
  if (activeIdx >= 0 && activeIdx < chart.buckets.length) {
    const span = formatAccessKeyBucketSpan(chart.buckets[activeIdx], chart.range);
    const itemNodes = [];
    const liveParts = [];

    for (const s of visibleSeries) {
      const point = s.points[activeIdx];
      const hasVal = point?.value != null;
      const valText = formatAccessKeyTrendPoint(chart.metric, point);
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
      setAccessKeyTrendLiveText(`${label} ${span}：${liveParts.join("，")}`);
    }
    return;
  }

  inspectEl.textContent =
    `共 ${chart.buckets.length} 个时间分桶，显示 ${visibleSeries.length}/${chart.series.length} 条曲线（悬停、轻点或聚焦图表按左右方向键查看明细）。`;
}

function renderAccessKeyTrendChart(announceLive) {
  const canvas = byId("access-keys-trend-canvas");
  const emptyEl = byId("access-keys-trend-empty");
  if (!canvas) return;

  const chart = state.accessKeyTrend;
  const metric = ACCESS_KEY_TREND_METRICS[chart.metric];
  const visibleSeries = getVisibleAccessKeyTrendSeries();
  updateAccessKeyTrendInspect(visibleSeries, Boolean(announceLive));

  if (chart.series.length === 0 || chart.buckets.length === 0) {
    canvas.hidden = true;
    if (emptyEl) {
      const akState = dashboard.period(state.range).accessKeys;
      const hasErr = Boolean((akState && akState.error) || dashboard.globalError);
      emptyEl.textContent = dashboard.isLoading && !(akState && akState.data)
        ? `正在加载${rangeLabel(state.range)}${metric.label}趋势…`
        : (hasErr && !(akState && akState.data) ? `${metric.label}趋势加载失败` : `该时间范围内暂无${metric.label}趋势数据`);
      emptyEl.hidden = false;
    }
    chart.pointsX = [];
    return;
  }

  if (visibleSeries.length === 0) {
    canvas.hidden = true;
    if (emptyEl) {
      emptyEl.textContent = "已隐藏全部 AccessKey 曲线，点击上方图例可重新显示";
      emptyEl.hidden = false;
    }
    chart.pointsX = [];
    return;
  }

  canvas.hidden = false;
  if (emptyEl) emptyEl.hidden = true;

  const ceiling = getAccessKeyTrendCeiling(chart.metric, visibleSeries);
  drawPlot(canvas, { ceiling, format: metric.format, minWidth: 200, padRight: 12, dash: [2, 4] }, plot => {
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
        const val = s.points[i]?.value;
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
        const val = s.points[i]?.value;
        if (val == null) continue;
        const x = pointsX[i];
        const y = yFor(val);
        const isIsolated = s.points[i - 1]?.value == null && s.points[i + 1]?.value == null;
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

    const candidateIndices = [];
    for (let k = 0; k < maxLabels; k++) {
      const idx = maxLabels === 1 ? 0 : Math.round((k * (count - 1)) / (maxLabels - 1));
      if (candidateIndices.length === 0 || candidateIndices[candidateIndices.length - 1] !== idx) {
        candidateIndices.push(idx);
      }
    }

    let prevRight = -Infinity;
    for (const idx of candidateIndices) {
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
  });
}

function renderAccessKeyTrendTable() {
  const detailsEl = byId("access-keys-trend-details");
  const thead = byId("access-keys-trend-table-head");
  const tbody = byId("access-keys-trend-table-body");
  if (!detailsEl || !thead || !tbody) return;

  const chart = state.accessKeyTrend;
  if (chart.series.length === 0 || chart.buckets.length === 0) {
    detailsEl.hidden = true;
    return;
  }

  detailsEl.hidden = false;
  if (!detailsEl.open) return;
  clearChildren(thead);
  clearChildren(tbody);
  const visibleSeries = getVisibleAccessKeyTrendSeries();

  if (visibleSeries.length === 0) {
    thead.appendChild(
      createEl("tr", null, [
        createEl("th", { attrs: { scope: "col" }, text: "状态" }),
      ])
    );
    tbody.appendChild(
      createEl("tr", null, [
        createEl("td", { className: "text-muted", text: "已隐藏全部 AccessKey 曲线，点击上方图例可重新显示。" }),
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
        text: formatAccessKeyBucketSpan(chart.buckets[i], chart.range),
      }),
    ];
    for (const s of visibleSeries) {
      const point = s.points[i];
      rowCells.push(
        createEl("td", {
          className: point?.value != null ? "num" : "num text-muted",
          text: formatAccessKeyTrendPoint(chart.metric, point),
        })
      );
    }
    tbody.appendChild(createEl("tr", null, rowCells));
  }
}

function findAccessKeyChartIndexAtClientX(canvas, clientX) {
  const chart = state.accessKeyTrend;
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

/* ------------------------------------------------------------------------
   API Fetching & State Application (Stale-Proof + Independent Resilience)
   ------------------------------------------------------------------------ */

async function fetchDashboard() {
  const pending = dashboard.refresh(state.range);
  renderTopStatus();
  if (!await pending) return;

  renderAll();
  const { usage } = dashboard.period(state.range);
  if (!dashboard.globalError && usage.data && !usage.error) void rankings.refreshRates();
}

function renderAll() {
  renderTopStatus();
  renderQuota(dashboard);
  strategies.render();
  detection.render();
  renderAccessKeysSection();
  renderHealth(dashboard);
  renderUsageSection();
}

function scheduleAutoRefresh() {
  if (state.refreshTimerId !== null) {
    window.clearInterval(state.refreshTimerId);
  }
  state.refreshTimerId = window.setInterval(function () {
    if (!document.hidden) {
      fetchDashboard();
    }
  }, REFRESH_INTERVAL_MS);
}

/* ------------------------------------------------------------------------
   Event Wiring
   ------------------------------------------------------------------------ */

function selectRange(nextRange, pushHistory) {
  if (!RANGE_LABELS.has(nextRange)) return;
  const changed = state.range !== nextRange;
  state.range = nextRange;
  syncRangeToUrl(nextRange, pushHistory);
  updateRangeControls();
  if (changed) {
    // Immediately switch UI to target range's own caches (never showing other range mislabeled)
    renderAccessKeysSection();
    renderUsageSection();
  }
  scheduleAutoRefresh();
  fetchDashboard();
}

function wireCostToggle(selector, key, apply) {
  const toggles = document.querySelectorAll(selector);
  function sync(enabled) {
    for (const toggle of toggles) toggle.checked = enabled;
    apply(enabled);
  }
  let enabled = false;
  try {
    enabled = localStorage.getItem(key) === "true";
  } catch {
    // Storage may be disabled.
  }
  sync(enabled);
  for (const toggle of toggles) {
    toggle.addEventListener("change", () => {
      sync(toggle.checked);
      try {
        localStorage.setItem(key, String(toggle.checked));
      } catch {
        // Keep the preference for this page.
      }
    });
  }
}

function wireEvents() {
  wireCostToggle("[data-relative-cost]", "showRelativeCost", enabled => {
    document.documentElement.classList.toggle("show-relative-cost", enabled);
  });
  wireCostToggle("[data-use-cny]", "useCny", enabled => {
    state.useCny = enabled;
    if (dashboard.quota.data) {
      renderAccessKeysSection();
      renderUsageSection();
    }
  });

  const rangeButtons = document.querySelectorAll("[data-range]");
  const refreshBtn = byId("refresh-btn");
  const accessKeyTable = byId("access-keys-table");
  accessKeyTable.tHead.addEventListener("focusin", event => {
    const stickyRight = accessKeyTable.tHead.rows[0].cells[0].getBoundingClientRect().right;
    const overlap = stickyRight - event.target.getBoundingClientRect().left;
    if (overlap > 0) byId("access-keys-scroll").scrollLeft -= overlap;
  });
  if ("commandForElement" in HTMLButtonElement.prototype) {
    accessKeyTable.addEventListener("command", event => {
      if (event.command === "--sort") setAccessKeySort(event.source);
    });
  } else {
    for (const button of accessKeyTable.tHead.querySelectorAll('button[command="--sort"]')) {
      button.addEventListener("click", () => setAccessKeySort(button));
    }
  }

  for (const btn of rangeButtons) {
    btn.addEventListener("click", function () {
      selectRange(btn.dataset.range, true);
    });
  }

  byId("topbar-range-select").addEventListener("change", (event) => {
    selectRange(event.currentTarget.value, true);
  });
  if (refreshBtn) {
    refreshBtn.addEventListener("click", function () {
      scheduleAutoRefresh();
      fetchDashboard();
    });
  }

  const metricGroup = byId("access-keys-trend-metrics");
  if (metricGroup) {
    const buttons = metricGroup.querySelectorAll("button[data-metric]");
    for (const button of buttons) {
      button.addEventListener("click", function () {
        const { metric } = button.dataset;
        const chart = state.accessKeyTrend;
        if (chart.metric === metric) return;

        chart.metric = metric;
        for (const control of buttons) {
          control.setAttribute("aria-pressed", String(control === button));
        }
        const { label } = ACCESS_KEY_TREND_METRICS[metric];
        byId("access-keys-trend-selected-metric").textContent = label;
        byId("access-keys-trend-details-summary").textContent = `查看${label}分桶明细`;
        byId("access-keys-trend-table-caption").textContent = `AccessKey ${label}分桶明细`;
        setAccessKeyTrendLiveText("");
        renderAccessKeyTrendSection(state.range, dashboard.period(state.range).accessKeys);
      });
    }
  }

  // AccessKey trend legend toggles and chart inspection.
  const akLegend = byId("access-keys-trend-legend");
  if (akLegend) {
    akLegend.addEventListener("click", function (ev) {
      const btn = ev.target && typeof ev.target.closest === "function"
        ? ev.target.closest("button[data-trend-key-id]")
        : null;
      if (!btn) return;
      const keyId = btn.dataset.trendKeyId;
      if (!keyId) return;
      const chart = state.accessKeyTrend;
      if (chart.hiddenKeyIds.has(keyId)) {
        chart.hiddenKeyIds.delete(keyId);
        btn.setAttribute("aria-pressed", "true");
      } else {
        chart.hiddenKeyIds.add(keyId);
        btn.setAttribute("aria-pressed", "false");
      }
      const visibleAfter = getVisibleAccessKeyTrendSeries();
      if (visibleAfter.length === 0) {
        chart.hoveredIndex = -1;
        chart.focusedIndex = -1;
        chart.interactionSource = null;
        renderAccessKeyTrendChart(true);
      } else {
        renderAccessKeyTrendChart(false);
      }
      renderAccessKeyTrendTable();
    });
  }

  const akDetails = byId("access-keys-trend-details");
  if (akDetails) akDetails.addEventListener("toggle", renderAccessKeyTrendTable);

  const akCanvas = byId("access-keys-trend-canvas");
  if (akCanvas) {
    akCanvas.addEventListener("pointermove", function (ev) {
      if (ev.pointerType === "touch") return;
      const idx = findAccessKeyChartIndexAtClientX(akCanvas, ev.clientX);
      if (idx !== state.accessKeyTrend.hoveredIndex) {
        state.accessKeyTrend.hoveredIndex = idx;
        renderAccessKeyTrendChart(false);
      }
    });

    akCanvas.addEventListener("pointerleave", function (ev) {
      if (ev.pointerType === "touch") return;
      if (state.accessKeyTrend.hoveredIndex !== -1) {
        state.accessKeyTrend.hoveredIndex = -1;
        renderAccessKeyTrendChart(false);
      }
    });

    akCanvas.addEventListener("pointerdown", function (ev) {
      if (ev.pointerType === "mouse" && ev.button !== 0) return;
      const idx = findAccessKeyChartIndexAtClientX(akCanvas, ev.clientX);
      if (idx < 0) return;
      const chart = state.accessKeyTrend;
      chart.focusedIndex = idx;
      chart.interactionSource = "tap";
      if (ev.pointerType !== "mouse") {
        chart.hoveredIndex = -1;
      }
      renderAccessKeyTrendChart(true);
    });

    akCanvas.addEventListener("keydown", function (ev) {
      const chart = state.accessKeyTrend;
      const len = chart.buckets.length;
      if (len === 0 || getVisibleAccessKeyTrendSeries().length === 0) return;
      if (moveChartFocus(ev, chart, len)) {
        chart.interactionSource = "keyboard";
        renderAccessKeyTrendChart(true);
      } else if (ev.key === "Escape") {
        if (chart.focusedIndex !== -1) {
          chart.focusedIndex = -1;
          chart.interactionSource = null;
          renderAccessKeyTrendChart(false);
        }
      }
    });

    akCanvas.addEventListener("blur", function () {
      const chart = state.accessKeyTrend;
      if (chart.interactionSource === "keyboard" && chart.focusedIndex !== -1) {
        chart.focusedIndex = -1;
        chart.interactionSource = null;
        renderAccessKeyTrendChart(false);
      }
    });

    observeSize(akCanvas, () => renderAccessKeyTrendChart(false));
  }

  // Browser history back/forward
  window.addEventListener("popstate", function () {
    const urlRange = readRangeFromUrl();
    if (urlRange !== state.range) {
      state.range = urlRange;
      updateRangeControls();
      renderAccessKeysSection();
      renderUsageSection();
      fetchDashboard();
    }
  });

  // Refresh promptly if tab returns to visible after interval elapsed
  document.addEventListener("visibilitychange", function () {
    if (document.hidden) {
      rankings.cancel();
    } else {
      if (dashboard.lastSyncMs && (Date.now() - dashboard.lastSyncMs) >= REFRESH_INTERVAL_MS) {
        fetchDashboard();
      } else {
        void rankings.refreshRates();
      }
    }
  });
}

/* ------------------------------------------------------------------------
   Bootstrap
   ------------------------------------------------------------------------ */

function init() {
  const topbar = document.querySelector(".topbar");
  const updateTopbarHeight = () => {
    document.documentElement.style.setProperty("--topbar-height", `${topbar.offsetHeight}px`);
  };
  updateTopbarHeight();
  observeSize(topbar, updateTopbarHeight);

  state.range = readRangeFromUrl();
  syncRangeToUrl(state.range, false);
  updateRangeControls();
  wireEvents();
  renderAll();

  state.countdownTimerId = window.setInterval(tickCountdowns, 1000);
  scheduleAutoRefresh();
  fetchDashboard();
}

init();
