import { bindChoice, byId, setAlert } from "./dom.js";
import { formatUsdFixed2, toFiniteNum } from "./format.js";
import { bindPolicyForm, fastModeInput, resetPolicyInput } from "./policy-form.js";

function renderFastModeBadge(fastMode) {
  const badgeEl = byId("quota-fast-mode-badge");
  if (!badgeEl) return;
  if (!fastMode || typeof fastMode !== "object") {
    badgeEl.hidden = true;
    badgeEl.textContent = "";
    badgeEl.removeAttribute("title");
    return;
  }
  const stateMap = {
    on: { label: "Fast 模式：已开启", tone: "ok" },
    off: { label: "Fast 模式：已关闭", tone: "neutral" },
    partial: { label: "Fast 模式：部分开启", tone: "warn" },
  };
  const meta = stateMap[fastMode.state] || { label: "Fast 模式：状态未知", tone: "warn" };
  const totalSafe = toFiniteNum(fastMode.total_safe_usd);
  const thresholdText = formatUsdFixed2(fastMode.threshold_usd);
  const credits = toFiniteNum(fastMode.total_reset_credits);
  let policyNote = `策略：安全额度自动（阈值 ${thresholdText}）`;
  if (fastMode.mode === "reset_credits") {
    policyNote = `策略：重置卡自动（至少 ${fastMode.reset_credit_threshold} 张）`;
  } else if (fastMode.mode === "always_on") {
    policyNote = "策略：始终开启";
  } else if (fastMode.mode === "always_off") {
    policyNote = "策略：始终关闭";
  }
  badgeEl.className = `badge badge--${meta.tone} measured`;
  const safeText = totalSafe !== null ? formatUsdFixed2(totalSafe) : "";
  const safeNote = safeText ? ` · 总安全额度 ${safeText}` : "";
  const creditNote = credits === null ? "未知" : `${credits} 张`;
  badgeEl.textContent = `${meta.label}${safeNote} · 可用重置卡 ${creditNote}`;
  const quotaNote = safeText ? `（总剩余安全额度 ${safeText}）` : "";
  badgeEl.title = `${badgeEl.dataset.modelFamilies} 系列 · ${policyNote}${quotaNote} · 关闭时删除请求中的 service_tier`;
  badgeEl.hidden = false;
}

function formatResetCreditWindowLabel(windowValue) {
  if (windowValue === "five_hour") return "5 小时额度";
  if (windowValue === "both") return "任一额度";
  return "周额度";
}

function formatFastStrategyBrief(fastMode) {
  if (!fastMode || typeof fastMode !== "object") return "";
  if (fastMode.mode === "reset_credits") {
    return `Fast：重置卡自动（≥ ${fastMode.reset_credit_threshold} 张）`;
  }
  if (fastMode.mode === "always_on") return "Fast：始终开启";
  if (fastMode.mode === "always_off") return "Fast：始终关闭";
  return `Fast：安全额度自动（${formatUsdFixed2(fastMode.threshold_usd)}）`;
}

function formatResetCreditBrief(policy) {
  if (!policy) return "";
  const conditions = [];
  if (policy.mode === "quota" || policy.mode === "either") {
    conditions.push(`${formatResetCreditWindowLabel(policy.window)} ≤ ${policy.percent}%`);
  }
  if (policy.mode === "expiry" || policy.mode === "either") {
    conditions.push(`到期前 ${policy.minutes} 分钟`);
  }
  if (!conditions.length) return "重置卡：手动";
  const paused = policy.writable === false ? "（已暂停，只读）" : "";
  return `重置卡：自动（${conditions.join(" / ")}）${paused}`;
}

function renderStrategyAccordionSummary(fastMode, resetPolicy) {
  const accordionEl = byId("quota-strategy-accordion", "details");
  const summaryEl = byId("quota-strategy-summary");
  accordionEl.hidden = !fastMode && !resetPolicy;
  const parts = [formatFastStrategyBrief(fastMode), formatResetCreditBrief(resetPolicy)];
  summaryEl.textContent = parts.filter(Boolean).join(" · ") || "等待配置";
}

function strategyError(error, background, prefix) {
  const messages = error ? [error] : [];
  if (background && error !== background && error !== prefix + background) {
    messages.push(prefix + background);
  }
  return messages;
}

export function createStrategies(dashboard, updateTopStatus) {
  const fastForm = byId("quota-fast-mode-controls", "form");
  const threshold = byId("fast-mode-threshold-input", "input");
  const credits = byId("fast-mode-credit-input", "input");
  const fast = bindPolicyForm(fastForm, () => {
    return dashboard.saveFastMode(fastModeInput(mode.value, threshold, credits));
  }, changed);
  const mode = bindChoice(byId("fast-mode-policy-group"), "fastMode", fast.edit);
  const presets = fastForm.querySelector(".fast-mode-presets").querySelectorAll("button");
  for (const button of presets) {
    button.addEventListener("click", () => {
      threshold.value = button.dataset.fastThreshold;
      fast.edit();
    });
  }

  const resetForm = byId("quota-reset-credit-controls", "form");
  const quota = byId("reset-credit-quota-toggle", "input");
  const expiry = byId("reset-credit-expiry-toggle", "input");
  const percent = byId("reset-credit-percent-input", "input");
  const guard = byId("reset-credit-guard-input", "input");
  const minutes = byId("reset-credit-minutes-input", "input");
  const reset = bindPolicyForm(resetForm, () => {
    return dashboard.saveResetPolicy(resetPolicyInput({
      quota: quota.checked, expiry: expiry.checked, window: resetWindow.value, percent, guard, minutes,
    }));
  }, changed);
  const resetWindow = bindChoice(byId("reset-credit-window-group"), "resetWindow", reset.edit);

  function changed() {
    render();
    updateTopStatus();
  }

  function renderFast(status) {
    fastForm.hidden = !status;
    const disabled = fast.update(status?.writable);
    if (!status) return;
    if (fast.pristine) {
      mode.select(status.mode);
      threshold.value = String(status.threshold_usd);
      credits.value = String(status.reset_credit_threshold);
    }
    const useQuota = mode.value === "auto";
    const useCredits = mode.value === "reset_credits";
    byId("fast-mode-threshold-group").hidden = !useQuota;
    byId("fast-mode-credit-group").hidden = !useCredits;
    threshold.disabled = disabled || !useQuota;
    credits.disabled = disabled || !useCredits;
    const rounded = Math.round(threshold.valueAsNumber * 100) / 100;
    for (const button of presets) {
      button.setAttribute("aria-pressed", String(rounded === Number(button.dataset.fastThreshold)));
      button.disabled = threshold.disabled;
    }
  }

  function renderReset(policy) {
    resetForm.hidden = !policy;
    const disabled = reset.update(policy?.writable);
    if (!policy) return;
    if (reset.pristine) {
      quota.checked = policy.mode === "quota" || policy.mode === "either";
      expiry.checked = policy.mode === "expiry" || policy.mode === "either";
      resetWindow.select(policy.window);
      percent.value = String(policy.percent);
      guard.value = String(policy.weekly_reset_guard_minutes);
      minutes.value = String(policy.minutes);
    }
    const auto = quota.checked || expiry.checked;
    for (const item of resetForm.querySelectorAll("[data-reset-mode-indicator]")) {
      item.setAttribute("data-active", String((item.getAttribute("data-reset-mode-indicator") === "auto") === auto));
    }
    byId("reset-credit-mode-status").textContent = auto ? "当前模式：自动" : "当前模式：手动";
    byId("reset-credit-quota-fields").hidden = !quota.checked;
    byId("reset-credit-expiry-fields").hidden = !expiry.checked;
    for (const button of byId("reset-credit-window-group").querySelectorAll("button")) {
      button.disabled = disabled || !quota.checked;
    }
    percent.disabled = disabled || !quota.checked;
    guard.disabled = disabled || !quota.checked;
    minutes.disabled = disabled || !expiry.checked;
  }

  function render() {
    const fm = dashboard.quota.data?.fast_mode;
    const policy = dashboard.resetCreditPolicy;
    renderFastModeBadge(fm);
    renderFast(fm);
    renderReset(policy);
    renderStrategyAccordionSummary(fm, policy);
    const fastErrors = strategyError(fast.error || dashboard.fastSyncError,
      dashboard.weightAdjust?.fast_mode_error, "自动切换 Fast 模式异常：");
    if (fm?.error) fastErrors.unshift(fm.error);
    setAlert(byId("quota-fast-mode-error"), fastErrors.join("；"));
    const resetErrors = strategyError(reset.error || dashboard.resetSyncError,
      policy?.error, "自动使用重置卡异常：");
    setAlert(byId("quota-reset-credit-error"), resetErrors.join("；"));
  }

  return {
    render,
    get hasError() {
      return Boolean(fast.error || reset.error || dashboard.quota.data?.fast_mode?.error ||
        dashboard.weightAdjust?.fast_mode_error || dashboard.fastSyncError ||
        dashboard.resetCreditPolicy?.error || dashboard.resetSyncError);
    },
  };
}
