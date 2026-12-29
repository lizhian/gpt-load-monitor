// The controls themselves hold the draft. Refreshes hydrate only clean forms,
// and a failed submission leaves both the draft and its error available.
export function bindPolicyForm(form, save, render) {
  const apply = form.querySelector('button[type="submit"]');
  const hint = form.querySelector("[data-form-hint]");
  let dirty = false;
  let saving = false;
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
      error = err.message;
    } finally {
      saving = false;
      render();
    }
  });

  function update(writable, busy = false) {
    const disabled = !writable || saving || busy;
    for (const control of form.querySelectorAll("input, button")) control.disabled = disabled;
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
  }

  return {
    edit, update,
    get pristine() { return !dirty && !saving; },
    get error() { return error; },
  };
}

export function bindChoice(group, key, edit) {
  const buttons = [...group.querySelectorAll("button")];
  const choices = new Map(buttons.map(button => [button.dataset[key], button]));
  function select(value) {
    for (const [name, button] of choices) button.setAttribute("aria-pressed", String(name === value));
  }
  for (const [value, button] of choices) {
    button.addEventListener("click", () => {
      if (button.getAttribute("aria-pressed") === "true") return;
      select(value);
      edit();
    });
  }
  return {
    select,
    label: value => choices.get(value)?.textContent,
    get value() { return buttons.find(button => button.getAttribute("aria-pressed") === "true").dataset[key]; },
  };
}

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

export function fastModeInput(mode, threshold, credits) {
  if (mode === "auto") {
    const raw = threshold.value.trim();
    const usd = Number(raw);
    if (!/^\d+(?:\.\d{1,2})?$/.test(raw) || usd < Number(threshold.min) || usd > Number(threshold.max)) {
      throw new Error(`安全额度临界值须为 ${threshold.min} 到 ${threshold.max} 之间、最多两位小数的美元数值。`);
    }
    return { mode, threshold_usd: usd };
  }
  if (mode === "reset_credits") {
    return { mode, reset_credit_threshold: wholeNumber(credits, "重置卡数量临界值") };
  }
  return { mode };
}

export function resetPolicyInput({ quota, expiry, window, percent, guard, minutes }) {
  const mode = quota && expiry ? "either" : quota ? "quota" : expiry ? "expiry" : "manual";
  const patch = { mode };
  if (quota) {
    patch.percent = wholeNumber(percent, "剩余百分比阈值");
    patch.weekly_reset_guard_minutes = wholeNumber(guard, "周额度重置前停用时间", "分钟");
    patch.window = window;
  }
  if (expiry) patch.minutes = wholeNumber(minutes, "到期倒计时阈值", "分钟");
  return patch;
}

export function detectionInput(enabled, modelID, interval, protocol) {
  const model = modelID.trim();
  if (enabled && !model) throw new Error("启用模型检测前请先输入需要检测的模型 ID。");
  return {
    enabled, model_id: model, protocol,
    interval_minutes: wholeNumber(interval, "检测间隔", "分钟"),
  };
}
