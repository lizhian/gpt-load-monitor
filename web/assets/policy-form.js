/** @import * as Wire from "../contract" */

// The controls themselves hold the draft. Refreshes hydrate only clean forms,
// and a failed submission leaves both the draft and its error available.
/** @param {HTMLFormElement} form @param {() => Promise<void>} save @param {() => void} render */
export function bindPolicyForm(form, save, render) {
  /** @type {HTMLButtonElement | null} */
  const apply = form.querySelector('button[type="submit"]');
  /** @type {HTMLElement | null} */
  const hint = form.querySelector("[data-form-hint]");
  if (!apply || !hint) throw new Error(`Missing controls for #${form.id}`);
  const controls = [...form.querySelectorAll("input"), ...form.querySelectorAll("button")];
  let dirty = false;
  let saving = false;
  /** @type {string | null} */
  let error = null;

  function edit() {
    dirty = true;
    error = null;
    render();
  }

  form.addEventListener("input", edit);
  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (apply.disabled || saving) return;
    error = null;
    try {
      // Capture the draft before rendering disabled controls.
      const pending = save();
      saving = true;
      render();
      await pending;
      dirty = false;
    } catch (err) {
      error = err instanceof Error ? err.message : "保存配置失败，请稍后重试。";
    } finally {
      saving = false;
      render();
    }
  });

  /** @param {boolean | undefined} writable */
  const update = (writable, busy = false) => {
    const disabled = !writable || saving || busy;
    for (const control of controls) control.disabled = disabled;
    apply.textContent = saving ? "应用中…" : "应用";
    hint.hidden = writable == null || (writable && !dirty);
    if (writable === false) {
      hint.textContent = "只读模式（AUTO_WEIGHT_ENABLED=false）";
      hint.dataset.state = "readonly";
    } else if (dirty) {
      hint.textContent = "未应用";
      hint.dataset.state = "dirty";
    } else {
      hint.textContent = "";
      delete hint.dataset.state;
    }
    return disabled;
  };

  return {
    edit, update,
    get pristine() { return !dirty && !saving; },
    get error() { return error; },
  };
}

/** @param {HTMLInputElement} input @param {string} label */
function wholeNumber(input, label, unit = "") {
  const text = input.value.trim();
  const n = Number(text);
  const { min, max } = input;
  if (!/^\d+$/.test(text) || !Number.isSafeInteger(n) || n < Number(min) || (max && n > Number(max))) {
    if (!max) throw new Error(`${label}须为正整数。`);
    throw new Error(`${label}须为 ${min} 到 ${max} ${unit}的整数。`);
  }
  return n;
}

// The draft, the submitted patch and the saved summary use the same fields.
/** @param {string} mode */
export function fastModeFields(mode) {
  return { quota: mode === "auto", credits: mode === "reset_credits" };
}

/** @param {string} mode */
export function resetConditions(mode) {
  return { quota: mode === "quota" || mode === "either", expiry: mode === "expiry" || mode === "either" };
}

/** @param {string} mode @param {HTMLInputElement} threshold @param {HTMLInputElement} credits @returns {Wire.FastModeInput} */
export function fastModeInput(mode, threshold, credits) {
  const active = fastModeFields(mode);
  if (active.quota) {
    const raw = threshold.value.trim();
    const usd = Number(raw);
    if (!/^\d+(?:\.\d{1,2})?$/.test(raw) || usd < Number(threshold.min) || usd > Number(threshold.max)) {
      throw new Error(`安全额度临界值须为 ${threshold.min} 到 ${threshold.max} 之间、最多两位小数的美元数值。`);
    }
    return { mode, threshold_usd: usd };
  }
  if (active.credits) {
    return { mode, reset_credit_threshold: wholeNumber(credits, "重置卡数量临界值") };
  }
  return { mode };
}

/**
 * @param {{quota:boolean, expiry:boolean, window:string, percent:HTMLInputElement, guard:HTMLInputElement, minutes:HTMLInputElement}} fields
 */
export function resetPolicyInput({ quota, expiry, window, percent, guard, minutes }) {
  const mode = quota && expiry ? "either" : quota ? "quota" : expiry ? "expiry" : "manual";
  /** @type {Wire.ResetCreditPolicyInput} */
  const patch = { mode };
  if (quota) {
    patch.percent = wholeNumber(percent, "剩余百分比阈值");
    patch.weekly_reset_guard_minutes = wholeNumber(guard, "周额度重置前停用时间", "分钟");
    patch.window = window;
  }
  if (expiry) patch.minutes = wholeNumber(minutes, "到期倒计时阈值", "分钟");
  return patch;
}

/**
 * @param {boolean} enabled
 * @param {HTMLInputElement} modelID
 * @param {HTMLInputElement} interval
 * @param {string} protocol
 * @returns {Wire.ModelDetectConfigInput}
 */
export function detectionInput(enabled, modelID, interval, protocol) {
  // Scan each end once. An unanchored trailing-whitespace pattern
  // backtracks over long runs of spaces inside a pasted name.
  const { value } = modelID;
  const space = /\p{White_Space}/u;
  let start = 0, end = value.length;
  while (start < end && space.test(value[start])) start++;
  while (end > start && space.test(value[end - 1])) end--;
  const model = value.slice(start, end);
  // Each code point takes at most two UTF-16 units. Only expand short
  // drafts, and count the same code points as Go's RuneCountInString.
  const limit = Number(modelID.dataset.maxCodePoints);
  if (model.length > 2 * limit || [...model].length > limit) {
    throw new Error(`模型 ID 长度不能超过 ${limit} 个字符。`);
  }
  if (enabled && !model) throw new Error("启用模型检测前请先输入需要检测的模型 ID。");
  return {
    enabled, model_id: model, protocol,
    interval_minutes: wholeNumber(interval, "检测间隔", "分钟"),
  };
}
