import { DashboardData } from "./dashboard-data.js";
import { byId, clearChildren, createEl, setAlert } from "./dom.js";
import {
  formatAmount, formatCompactInt, formatInt, formatPercent, formatUsdFromNano, toFiniteNum,
} from "./format.js";
import { formatGranularityLabel, formatLocalDateTime, formatLocalShortTime } from "./time.js";
import { sectionError, sectionMeta } from "./section.js";
import { createStrategies } from "./strategies.js";
import { createDetection } from "./model-detect.js";
import { createRankings } from "./rankings.js";
import { renderHealth } from "./health.js";
import { renderQuota, tickCountdowns } from "./quota.js";
import { observeSize } from "./chart.js";
import { createUsageTrend } from "./usage-trend.js";
import { createAccessKeys } from "./access-keys.js";

const rangeOptions = [...document.querySelectorAll("#topbar-range-select option")];
const RANGE_LABELS = new Map(rangeOptions.map(option => [option.value, option.textContent]));
const DEFAULT_RANGE = rangeOptions.find(option => option.defaultSelected).value;
const REFRESH_INTERVAL_MS = 60000;
const CNY_PER_USD = 6.7;
const dashboard = new DashboardData();
const accessKeys = createAccessKeys(costCell);
const usageTrend = createUsageTrend();
const rankings = createRankings(costCell, () => dashboard.isLoading);
const detection = createDetection(dashboard);
const strategies = createStrategies(dashboard, renderTopStatus);
const state = {
  range: DEFAULT_RANGE,
  useCny: false,
  refreshTimerId: null,
  countdownTimerId: null,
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
  accessKeys.render({
    range: state.range, label: rangeLabel(state.range), section: dashboard.period(state.range).accessKeys,
    loading: dashboard.isLoading, globalError: dashboard.globalError,
  });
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
