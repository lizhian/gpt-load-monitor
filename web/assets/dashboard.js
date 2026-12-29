import { DashboardData } from "./dashboard-data.js";
import { byId, setAlert } from "./dom.js";
import { formatLocalDateTime } from "./time.js";
import { observeSize } from "./chart.js";
import { createStrategies } from "./strategies.js";
import { createDetection } from "./model-detect.js";
import { createRankings } from "./rankings.js";
import { renderHealth } from "./health.js";
import { renderQuota, tickCountdowns } from "./quota.js";
import { renderUsage } from "./usage.js";
import { createUsageTrend } from "./usage-trend.js";
import { createAccessKeys } from "./access-keys.js";
import { bindCostDisplay } from "./cost.js";

/** @import { Preset } from "./time.js" */

const REFRESH_SECONDS = 60;
const rangeSelect = byId("topbar-range-select", "select");
const rangeButtons = document.querySelectorAll("[data-range]");
/** @type {Map<string, Preset>} */
const ranges = new Map([...rangeSelect.options].map(option => {
  const { hours, daysAgo } = option.dataset;
  const bounds = daysAgo === undefined ? { hours: Number(hours) } : { daysAgo: Number(daysAgo) };
  return [option.value, { key: option.value, label: option.textContent, ...bounds }];
}));
const defaultRange = ranges.get([...rangeSelect.options].find(option => option.defaultSelected)?.value ?? "");
const refreshButton = byId("refresh-btn", "button");

const dashboard = new DashboardData();
const costCell = bindCostDisplay(() => dashboard.quota.data?.relative_cost_ratio);
const accessKeys = createAccessKeys(costCell);
const usageTrend = createUsageTrend();
const rankings = createRankings(costCell, () => dashboard.isLoading);
const detection = createDetection(dashboard);
const strategies = createStrategies(dashboard, renderTopStatus);
let range = rangeFromURL();
/** @type {number | null} */
let renderedStart;
/** @type {number | undefined} */
let refreshTimer;

function rangeFromURL() {
  const value = new URLSearchParams(window.location.search).get("range");
  const preset = ranges.get(value ?? "") ?? defaultRange;
  if (!preset) throw new Error("Missing default range");
  return preset;
}

/** @param {boolean} push */
function displayRange(push) {
  rangeSelect.value = range.key;
  for (const button of rangeButtons) {
    button.setAttribute("aria-pressed", String(button.getAttribute("data-range") === range.key));
  }
  const { label } = range;
  byId("usage-range-badge").textContent = label;
  byId("routes-range-badge").textContent = label;
  byId("access-keys-range-badge").textContent = label;

  try {
    const url = new URL(window.location.href);
    url.searchParams.set("range", range.key);
    if (push) window.history.pushState({ range: range.key }, "", url);
    else window.history.replaceState({ range: range.key }, "", url);
  } catch {
    // The controls remain usable when the History API is unavailable.
  }
}

function renderTopStatus() {
  const { globalError, isLoading, lastSyncMs } = dashboard;
  refreshButton.disabled = isLoading;
  refreshButton.setAttribute("aria-busy", String(isLoading));
  setAlert(byId("global-error-banner"), globalError);

  const status = byId("global-sync-status");
  if (isLoading) {
    status.textContent = lastSyncMs
      ? `正在刷新（上次同步 ${formatLocalDateTime(lastSyncMs)}）`
      : "正在加载监控数据…";
    return;
  }

  const period = dashboard.period(range);
  const failed = globalError || dashboard.health.error || dashboard.concurrency.error ||
    dashboard.quota.error || dashboard.weightAdjust?.error || strategies.hasError ||
    period.usage.error || period.accessKeys.error;
  if (lastSyncMs) {
    const detail = failed ? "部分模块拉取失败" : `每 ${REFRESH_SECONDS} 秒自动刷新`;
    status.textContent = `最近同步 ${formatLocalDateTime(lastSyncMs)}，${detail}`;
  } else {
    status.textContent = failed ? "数据加载失败" : "等待数据";
  }
}

function renderRange() {
  const period = dashboard.period(range);
  renderedStart = period.start;
  const view = { range, loading: dashboard.isLoading, globalError: dashboard.globalError };
  accessKeys.render({ ...view, section: period.accessKeys });
  const usage = { ...view, section: period.usage };
  renderUsage(usage);
  usageTrend.render(usage);
  rankings.render(range, period.usage);
}

function renderAll() {
  renderTopStatus();
  renderQuota(dashboard);
  strategies.render();
  detection.render();
  renderHealth(dashboard);
  renderRange();
}

async function refresh() {
  const pending = dashboard.refresh(range);
  renderTopStatus();
  if (!await pending) return;
  renderAll();
  const { usage } = dashboard.period(range);
  if (!dashboard.globalError && usage.data && !usage.error) void rankings.refreshRates();
}

function restartRefreshTimer() {
  window.clearInterval(refreshTimer);
  refreshTimer = window.setInterval(() => {
    if (!document.hidden) void refresh();
  }, REFRESH_SECONDS * 1000);
}

/** @param {Preset | undefined} next @param {boolean} push */
function selectRange(next, push) {
  if (!next) throw new Error("Unknown range control");
  const changed = range !== next;
  range = next;
  displayRange(push);
  // Never show cached data with a different range label.
  if (changed) renderRange();
  restartRefreshTimer();
  void refresh();
}

function init() {
  const topbar = byId("topbar", "header");
  function updateTopbarHeight() {
    document.documentElement.style.setProperty("--topbar-height", `${topbar.offsetHeight}px`);
  }
  updateTopbarHeight();
  observeSize(topbar, updateTopbarHeight);
  for (const button of rangeButtons) {
    button.addEventListener("click", () => selectRange(ranges.get(button.getAttribute("data-range") ?? ""), true));
  }
  rangeSelect.addEventListener("change", () => selectRange(ranges.get(rangeSelect.value), true));
  refreshButton.addEventListener("click", () => {
    restartRefreshTimer();
    void refresh();
  });
  window.addEventListener("popstate", () => {
    const next = rangeFromURL();
    if (next !== range) selectRange(next, false);
  });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      rankings.cancel();
      return;
    }
    if (dashboard.isLoading) return;
    const expired = !dashboard.lastSyncMs || Date.now() - dashboard.lastSyncMs >= REFRESH_SECONDS * 1000;
    const newDay = renderedStart !== dashboard.period(range).start;
    if (newDay) renderRange();
    if (expired || newDay) void refresh();
    else void rankings.refreshRates();
  });

  displayRange(false);
  renderAll();
  window.setInterval(tickCountdowns, 1000);
  restartRefreshTimer();
  void refresh();
}

init();
