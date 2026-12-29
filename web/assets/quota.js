import { byId, createEl, setAlert } from "./dom.js";
import {
  formatInt, formatPercent, formatRawUnitValue, formatSafeLevelPercent, formatUsdFixed2, hasExactID, toFiniteNum,
} from "./format.js";
import { formatLocalDateTime, formatResetCountdown, formatWindowDuration } from "./time.js";
import { sectionError, sectionMeta } from "./section.js";

/** @import * as Wire from "../contract" */
/** @import { Parsed } from "./api.js" */
/** @import { DashboardData } from "./dashboard-data.js" */

/** @param {string} status */
function mapStatusBadge(status) {
  const raw = status == null ? "" : String(status).trim();
  const key = raw.toLowerCase();
  if (!key) return { text: "未知状态", tone: "neutral" };
  if (key === "available" || key === "active" || key === "enabled" || key === "ok" || key === "healthy") {
    return { text: "可用", tone: "ok" };
  }
  if (key === "cooldown" || key === "model_cooldown" || key === "rate_limited" || key === "limited") {
    return { text: "冷却中", tone: "warn" };
  }
  if (key === "blacklisted" || key === "disabled" || key === "invalid" || key === "error" || key === "exhausted") {
    return { text: key === "blacklisted" ? "已拉黑" : key === "exhausted" ? "已耗尽" : "异常", tone: "bad" };
  }
  return { text: raw, tone: "neutral" };
}

/** @param {Parsed<Wire.DisplayCredential>} cred */
function formatCredentialWeight(cred) {
  const wMin = toFiniteNum(cred.weight_min);
  const wMax = toFiniteNum(cred.weight_max);
  if (wMin !== null && wMax !== null && wMin !== wMax) {
    return `${formatInt(wMin)}–${formatInt(wMax)}`;
  }
  const w = toFiniteNum(cred.weight);
  return w !== null ? formatInt(w) : "—";
}

/** @param {DashboardData} dashboard */
export function renderQuota({ quota, weightAdjust, isLoading }) {
  const { data, error } = quota;
  byId("section-quota").setAttribute("aria-busy", String(isLoading && !data));
  setAlert(byId("quota-error"), sectionError("订阅额度", quota));
  setAlert(byId("quota-weight-error"), weightAdjust?.error ? `自动调权异常：${weightAdjust.error}` : null);
  let weights = "";
  if (weightAdjust?.enabled) {
    weights = weightAdjust.last_run_at_ms ? `调权 ${formatLocalDateTime(weightAdjust.last_run_at_ms)}` : "自动调权已启用";
  }
  byId("quota-meta").textContent = sectionMeta(quota, isLoading, weights);

  const items = data?.items ?? [];
  byId("quota-count-badge").textContent = `${items.length} 项`;
  const empty = byId("quota-empty");
  const list = byId("quota-list");
  list.replaceChildren();
  list.hidden = !items.length;
  empty.hidden = Boolean(items.length);
  if (!data || !items.length) {
    empty.textContent = data ? "暂无订阅额度记录" : error ? "暂无可用订阅额度数据" : "正在加载订阅额度…";
    return;
  }
  const now = Date.now();
  for (const item of items) list.append(buildAccount(item, data.observed_at_ms, now));
}

/** @param {Parsed<Wire.Account>} item @param {number} observedAtMs @param {number} nowMs */
function buildAccount(item, observedAtMs, nowMs) {
  const cred = item.credential;
  const obs = cred.observation;
  const snap = obs?.snapshot;
  const windows = snap?.quota_windows ?? [];
  const accountName = cred.display_name || `#${hasExactID(cred.credential_id) ? cred.credential_id : "—"}`;
  const channelName = item.channel_name || "未命名渠道";
  const planName = snap?.plan_summary?.name || "未识别套餐";
  const statusBadge = mapStatusBadge(cred.effective_status);

  const groupCount = toFiniteNum(item.group_count);
  const availGroupCount = toFiniteNum(item.available_group_count);
  const groupRatioText = groupCount !== null
    ? `${formatInt(availGroupCount)} / ${formatInt(groupCount)}`
    : "—";

  const obsTimeMs = toFiniteNum(obs?.observed_at_ms) || toFiniteNum(observedAtMs);

  const badges = [
    createEl("span", { className: `badge badge--${statusBadge.tone}`, text: statusBadge.text }),
  ];
  if (obs?.state && String(obs.state).toLowerCase() !== "ok") {
    badges.push(createEl("span", { className: "badge badge--neutral", text: `观测：${String(obs.state)}` }));
  }

  const fields = [
    ["套餐", planName],
    ["可用分组", groupRatioText],
    ["当前权重", formatCredentialWeight(cred)],
    ["上游观测", obsTimeMs ? formatLocalDateTime(obsTimeMs) : "—"],
  ];
  const metaList = createEl("dl", { className: "quota-meta-list" }, fields.map(([label, value], i) =>
    createEl("div", { className: "quota-meta-pair" }, [
      createEl("dt", { text: label }),
      createEl("dd", { className: i ? "measured" : "", text: value }),
    ])
  ));

  const windowsContainer = createEl("div", { className: "quota-windows" });
  if (windows.length === 0) {
    const emptyWinText = obs?.state && String(obs.state).toLowerCase() !== "ok"
      ? `暂无额度窗口快照（观测状态：${String(obs.state)}）`
      : "暂无额度窗口快照";
    windowsContainer.appendChild(createEl("p", { className: "quota-empty-windows", text: emptyWinText }));
  } else {
    for (const win of windows) {
      windowsContainer.appendChild(buildQuotaWindowNode(win, nowMs));
    }
  }

  return createEl("article", { className: "quota-item" }, [
    createEl("div", { className: "quota-item-header" }, [
      createEl("div", { className: "quota-identity" }, [
        createEl("h3", { className: "quota-account measured", text: `订阅账号 ${accountName}` }),
        createEl("p", { className: "quota-channel", text: `渠道：${channelName}` }),
      ]),
      createEl("div", { className: "quota-badges" }, badges),
    ]),
    metaList,
    windowsContainer,
  ]);
}

const WEEK_SECONDS = 7 * 86400;
const FIVE_HOUR_SECONDS = 5 * 3600;

// Legacy labels help describe a window. Only server-side observations
// determine eligibility for a reset or a weight change.
/** @param {Wire.Window} win */
function isWeeklyQuotaWindow(win) {
  const secs = toFiniteNum(win.window_seconds);
  if (secs === WEEK_SECONDS) return true;
  const descriptor = `${win.id || ""} ${win.label || ""}`;
  return /(?:^|[^a-z0-9])7d(?:[^a-z0-9]|$)/i.test(descriptor) || /7\s*天/.test(descriptor);
}

/** @param {string} label @param {string} valueText @param {string} extraClass */
function buildQuotaStatCell(label, valueText, extraClass) {
  const isUnavailable = valueText === "暂无";
  return createEl("div", { className: extraClass ? `quota-stat ${extraClass}` : "quota-stat" }, [
    createEl("span", { className: "quota-stat-label", text: label }),
    createEl("span", {
      className: isUnavailable ? "quota-stat-value measured quota-stat-value--unavailable" : "quota-stat-value measured",
      text: valueText,
      attrs: { title: valueText },
    }),
  ]);
}

/** @param {Wire.Window} win */
function windowTitle(win) {
  const duration = formatWindowDuration(win.window_seconds);
  const base = win.label || duration || win.scope || win.id || "额度窗口";
  const abbreviated = (win.window_seconds === FIVE_HOUR_SECONDS && /5h/i.test(base)) ||
    (win.window_seconds === WEEK_SECONDS && /7d/i.test(base));
  const title = duration && !abbreviated && !base.includes(duration) ? `${base}（${duration}）` : base;
  return win.scope && !title.toLowerCase().includes(win.scope.toLowerCase()) ? `${title} [${win.scope}]` : title;
}

/** @param {Wire.Window} win */
function windowDetails(win) {
  const used = formatRawUnitValue(win.used, win.unit);
  const limit = formatRawUnitValue(win.limit, win.unit);
  const remaining = formatRawUnitValue(win.remaining, win.unit);
  const parts = [];
  if (used !== null) parts.push(limit !== null ? `已用 ${used} / ${limit}` : `已用 ${used}`);
  if (remaining !== null) parts.push(`剩余 ${remaining}`);
  if (win.state && win.state.toLowerCase() !== "ok") parts.push(`状态 ${win.state}`);
  return parts.join("，");
}

/** @param {Wire.Window} win */
export function quotaWindowMetrics(win) {
  const used = toFiniteNum(win.used);
  const limit = toFiniteNum(win.limit);
  const ratio = toFiniteNum(win.utilization) ?? (used !== null && limit !== null && limit > 0 ? used / limit : null);
  const safeLevel = toFiniteNum(win.safe_level_percent);
  const safe = toFiniteNum(win.safe_amount_usd);
  const ahead = toFiniteNum(win.ahead_amount_usd);
  const over = (ahead !== null && ahead > 0) || (safe !== null && safe < 0) ||
    (ratio !== null && safeLevel !== null && ratio * 100 > safeLevel);

  let tone = "";
  if (ratio === null) tone = "unknown";
  else if (ratio >= 0.9) tone = "crit";
  else if (ratio >= 0.7) tone = "warn";

  return {
    title: windowTitle(win),
    details: windowDetails(win),
    // Only the progress element is bounded. Text keeps actual overuse.
    progress: Math.max(0, Math.min(1, ratio ?? 0)),
    percent: formatPercent(ratio),
    tone,
    limitLabel: isWeeklyQuotaWindow(win) ? "预估周额度" : "预估额度",
    safeLevel,
    over,
    safeAmount: over ? ahead ?? (safe !== null && safe < 0 ? -safe : null) : safe,
  };
}

/** @param {Wire.Window} win @param {number} nowMs */
function buildQuotaWindowNode(win, nowMs) {
  const view = quotaWindowMetrics(win);
  const progressClass = view.tone ? `quota-progress quota-progress--${view.tone}` : "quota-progress";
  const safeLabel = view.over ? "超出安全额度" : "安全额度";
  const safeCellClass = view.over ? "quota-stat--over" : view.safeAmount !== null ? "quota-stat--safe" : "";

  const resetMs = toFiniteNum(win.reset_at_ms);
  const countdownEl = createEl("span", {
    className: "quota-countdown measured",
    text: formatResetCountdown(resetMs, nowMs),
    dataset: resetMs && resetMs > 0 ? { resetAtMs: String(Math.round(resetMs)) } : undefined,
  });

  const progressAttrs = {
    max: "1",
    value: String(view.progress),
    "aria-label": `${view.title} 已使用 ${view.percent}`,
  };
  const progress = createEl("div", { className: "quota-progress-track" }, [
    createEl("progress", { className: progressClass, attrs: progressAttrs }),
  ]);
  if (view.safeLevel !== null) {
    const marker = createEl("span", {
      className: "quota-safety-marker",
      attrs: { "aria-hidden": "true", title: `安全线 ${formatSafeLevelPercent(view.safeLevel)}` },
    });
    marker.style.setProperty("--safety-position", `${Math.max(0, Math.min(100, view.safeLevel))}%`);
    progress.appendChild(marker);
  }

  const titleGroupChildren = [
    createEl("span", { className: "quota-window-label", text: view.title }),
  ];

  const metricsGrid = createEl("div", { className: "quota-window-metrics" }, [
    buildQuotaStatCell("已用金额", formatUsdFixed2(win.used_amount_usd), "quota-stat--primary"),
    buildQuotaStatCell(view.limitLabel, formatUsdFixed2(win.estimated_limit_usd), "quota-stat--primary"),
    buildQuotaStatCell("安全线", formatSafeLevelPercent(view.safeLevel), ""),
    buildQuotaStatCell(safeLabel, formatUsdFixed2(view.safeAmount), safeCellClass),
  ]);

  return createEl("div", { className: "quota-window" }, [
    createEl("div", { className: "quota-window-top" }, [
      createEl("span", { className: "quota-window-title-group" }, titleGroupChildren),
      createEl("span", { className: "quota-window-pct measured", text: `已用 ${view.percent}` }),
    ]),
    progress,
    metricsGrid,
    createEl("div", { className: "quota-window-bottom" }, [
      createEl("span", { className: "measured", text: view.details }),
      countdownEl,
    ]),
  ]);
}

export function tickCountdowns() {
  const nodes = document.querySelectorAll("[data-reset-at-ms]");
  if (nodes.length === 0) return;
  const nowMs = Date.now();
  for (const node of nodes) {
    const target = toFiniteNum(node.getAttribute("data-reset-at-ms"));
    if (target !== null) {
      node.textContent = formatResetCountdown(target, nowMs);
    }
  }
}
