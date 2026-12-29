import { bindChoice, byId, createEl, setAlert } from "./dom.js";
import { formatPercent, toFiniteNum } from "./format.js";
import { formatLocalDateTime, formatLocalShortTime } from "./time.js";
import { bindPolicyForm, detectionInput } from "./policy-form.js";

/** @import * as Wire from "../contract" */
/** @import { Parsed } from "./api.js" */
/** @import { DashboardData } from "./dashboard-data.js" */
/** @typedef {(protocol: string) => string} ProtocolLabel */

/** @param {string} decision */
function formatModelDetectDecision(decision) {
  /** @type {Record<string, {label:string, tone:string}>} */
  const map = {
    scored: { label: "已完成", tone: "ok" },
    partial: { label: "部分样本", tone: "warn" },
    unscorable: { label: "无法打分", tone: "warn" },
    not_model: { label: "非模型序列", tone: "bad" },
    error: { label: "失败", tone: "bad" },
  };
  return map[decision] || { label: decision || "未知", tone: "neutral" };
}

/** @param {string} status */
function formatModelDetectKeyStatus(status) {
  /** @type {Record<string, string>} */
  const map = {
    uncreated: "未创建",
    disabled: "已停用",
    active: "临时启用中",
    unknown: "状态未知",
  };
  return map[status] || status || "未知";
}

/** @param {number} ms */
function formatModelDetectDuration(ms) {
  const n = toFiniteNum(ms);
  if (n === null || n < 0) return "—";
  if (n < 1000) return `${Math.round(n)} ms`;
  return `${(n / 1000).toFixed(1)} s`;
}

/** @param {Wire.Record} record */
function sampleText(record) {
  const duration = formatModelDetectDuration(record.duration_ms);
  return record.total_samples > 0 ? `${record.usable_samples ?? 0}/${record.total_samples} · ${duration}` : duration;
}

/** @param {Wire.Record} record */
function confidence(record) {
  const prob = toFiniteNum(record.probability);
  const previous = record.previous_prediction_name || record.previous_prediction;
  if (record.drifted && previous) {
    const text = prob !== null ? `置信度 ${formatPercent(prob)}` : "暂无置信度";
    return `${text} · 上次为 ${previous}`;
  }
  if (prob !== null) {
    return `置信度 ${formatPercent(prob)}${record.family_name ? ` · ${record.family_name}` : ""}`;
  }
  if (record.decision === "partial") return "部分样本，暂不提供置信度";
  return record.error || "—";
}

/** @param {Wire.Candidate[]} [candidates] */
function renderCandidates(candidates = []) {
  const list = byId("model-detect-latest-candidates");
  list.replaceChildren();
  if (!candidates.length) {
    list.append(createEl("span", { className: "metric-sub", text: "暂无候选排名" }));
    return;
  }
  candidates.forEach((candidate, index) => {
    const score = toFiniteNum(candidate.score);
    const value = formatPercent(candidate.probability, score?.toFixed(2) ?? "—");
    list.append(createEl("div", { className: "model-detect-candidate-row" }, [
      createEl("span", { className: "model-detect-candidate-name", text: `${index + 1}. ${candidate.display_name || candidate.model}` }),
      createEl("span", { className: "model-detect-candidate-prob measured", text: value }),
    ]));
  });
}

/** @param {Parsed<Wire.ModelDetectStatus>} md @param {ProtocolLabel} protocolLabel */
function renderLatest(md, protocolLabel) {
  const { latest, config } = md;
  const empty = byId("model-detect-empty");
  empty.hidden = Boolean(latest);
  byId("model-detect-latest").hidden = !latest;
  byId("model-detect-drift-badge").hidden = !latest?.drifted;
  if (!latest) {
    if (!md.writable) {
      empty.textContent = "暂无检测记录。当前为只读模式。";
      return;
    }
    empty.textContent = config.model_id
      ? "暂无检测记录，可点击「立即检测」运行首轮探测。"
      : "请先填写模型 ID 并点击「应用」，之后即可启用定时或手动检测。";
    return;
  }
  const trigger = latest.trigger === "manual" ? "手动" : "定时";
  const time = formatLocalDateTime(latest.finished_at_ms || latest.started_at_ms);
  byId("model-detect-latest-target").textContent = latest.model_id || "—";
  byId("model-detect-latest-meta").textContent = `${protocolLabel(latest.protocol)} · ${trigger} · ${time}`;
  byId("model-detect-latest-prediction").textContent =
    latest.prediction_name || latest.prediction || formatModelDetectDecision(latest.decision).label;
  byId("model-detect-latest-drift-badge").hidden = !latest.drifted;
  byId("model-detect-latest-prob").textContent = confidence(latest);
  renderCandidates(latest.candidates);
  byId("model-detect-latest-samples").textContent = sampleText(latest);
}

/** @param {Parsed<Wire.ModelDetectStatus>} md */
function scheduleStatus(md) {
  if (md.running) return { label: "检测中…", tone: "cool", text: "本轮检测运行中…" };
  if (md.next_run_at_ms) {
    return { label: "监听中", tone: "ok", text: `下次计划 ${formatLocalDateTime(md.next_run_at_ms)}` };
  }
  if (md.config.enabled && !md.writable) {
    return { label: "已暂停", tone: "neutral", text: "只读模式，定时检测已暂停" };
  }
  return { label: "未启用", tone: "neutral", text: "定时检测未开启" };
}

/** @param {Parsed<Wire.ModelDetectStatus>} md @param {ProtocolLabel} protocolLabel */
function renderHistory(md, protocolLabel) {
  const history = md.history ?? [];
  const body = byId("model-detect-history-tbody", "tbody");
  body.replaceChildren();
  byId("model-detect-history-panel").hidden = history.length === 0;
  byId("model-detect-history-count").textContent = `${history.length} 条`;
  byId("model-detect-bank-meta").textContent = md.bank_built_at ? `指纹库 ${md.bank_built_at}` : "";
  for (const rec of history) {
    const decisionMeta = formatModelDetectDecision(rec.decision);
    const statusChildren = [
      createEl("span", { className: `badge badge--${decisionMeta.tone}`, text: decisionMeta.label }),
    ];
    if (rec.drifted) {
      statusChildren.push(createEl("span", { className: "badge badge--bad", text: "漂移" }));
    }
    const row = createEl("tr", rec.decision === "error" || rec.drifted ? { className: "row--error" } : null, [
      createEl("td", { className: "measured", text: formatLocalDateTime(rec.finished_at_ms || rec.started_at_ms) }),
      createEl("td", { text: rec.trigger === "manual" ? "手动" : "定时" }),
      createEl("td", { className: "measured", text: rec.model_id || "—" }),
      createEl("td", { text: protocolLabel(rec.protocol) }),
      createEl("td", {
        text: rec.prediction_name || rec.prediction || (rec.error ? rec.error : "—"),
        attrs: { title: rec.error || undefined },
      }),
      createEl("td", { className: "num", text: formatPercent(rec.probability) }),
      createEl("td", null, [createEl("div", { className: "model-detect-status-cell" }, statusChildren)]),
      createEl("td", { className: "num", text: sampleText(rec) }),
    ]);
    body.appendChild(row);
  }
}

/** @param {Parsed<Wire.ModelDetectStatus> | null} md @param {boolean} loading */
function renderStatus(md, loading) {
  const badge = byId("model-detect-status-badge");
  byId("section-model-detect").setAttribute("aria-busy", String(loading && !md));
  setAlert(byId("model-detect-key-error"), md?.key_error);
  if (!md) {
    badge.className = "badge badge--neutral";
    badge.textContent = "等待数据";
    byId("model-detect-drift-badge").hidden = true;
    byId("model-detect-latest").hidden = true;
    byId("model-detect-history-panel").hidden = true;
    const empty = byId("model-detect-empty");
    empty.hidden = false;
    empty.textContent = loading ? "正在加载模型检测状态…" : "暂无可用检测状态";
    return;
  }

  const schedule = scheduleStatus(md);
  badge.className = `badge badge--${schedule.tone}`;
  badge.textContent = schedule.label;
  byId("model-detect-latest-schedule").textContent = schedule.text;
  const parts = [md.window_text];
  if (md.next_run_at_ms) parts.push(`下次 ${formatLocalShortTime(md.next_run_at_ms)}`);
  if (md.latest?.finished_at_ms) parts.push(`上次 ${formatLocalDateTime(md.latest.finished_at_ms)}`);
  byId("model-detect-meta").textContent = parts.join("  |  ");
  const keyState = formatModelDetectKeyStatus(md.access_key_status);
  byId("model-detect-endpoint-info").textContent =
    `端点 ${md.endpoint_url || "未配置"}  ·  密钥 ${md.access_key_name}（${keyState}）  ·  ${md.window_text}`;
}

/** @param {DashboardData} dashboard */
export function createDetection(dashboard) {
  const enabled = byId("model-detect-enabled-toggle", "input");
  const model = byId("model-detect-model-input", "input");
  const interval = byId("model-detect-interval-input", "input");
  const runButton = byId("model-detect-run-btn", "button");
  const form = bindPolicyForm(byId("model-detect-form", "form"), () => {
    return dashboard.saveDetection(detectionInput(enabled.checked, model, interval, protocol.value));
  }, render);
  const protocol = bindChoice(byId("model-detect-protocol-group"), "detectProtocol", form.edit);
  /** @type {ProtocolLabel} */
  const protocolLabel = value => protocol.label(value) || "—";
  let triggering = false;
  /** @type {string | null} */
  let runError = null;
  /** @type {Parsed<Wire.ModelDetectStatus> | null} */
  let lastRendered = null;
  /** @type {number | null} */
  let timer = null;
  let polling = false;

  runButton.addEventListener("click", async () => {
    if (runButton.disabled) return;
    triggering = true;
    runError = null;
    render();
    try {
      await dashboard.runDetection();
    } catch (err) {
      runError = err instanceof Error ? err.message : "启动模型检测失败，请稍后重试。";
    } finally {
      triggering = false;
      render();
    }
  });

  function render() {
    const md = dashboard.modelDetect;
    const disabled = form.update(md?.writable, triggering);
    if (md !== lastRendered) runError = null;
    const errors = new Set([form.error, runError, md?.error].filter(Boolean));
    setAlert(byId("model-detect-error"), [...errors].join("；"));
    if (md !== lastRendered || !md) {
      renderStatus(md, dashboard.isLoading);
      if (md) {
        renderLatest(md, protocolLabel);
        renderHistory(md, protocolLabel);
      }
      lastRendered = md;
    }
    schedulePoll();
    if (!md) return;

    if (form.pristine) {
      enabled.checked = md.config.enabled;
      model.value = md.config.model_id;
      interval.value = String(md.config.interval_minutes);
      protocol.select(md.config.protocol);
    }
    const savedModel = md.config.model_id;
    runButton.disabled = disabled || md.running || !savedModel;
    runButton.textContent = md.running ? "检测中…" : triggering ? "启动中…" : "立即检测";
    runButton.title = !md.writable ? "只读模式下不可触发" : !savedModel
      ? "请先填写并应用模型 ID" : `不受${md.window_text} 时间窗口限制`;
  }

  function schedulePoll() {
    if (document.hidden || !dashboard.modelDetect?.running) {
      if (timer !== null) window.clearTimeout(timer);
      timer = null;
    } else if (timer === null && !polling) {
      timer = window.setTimeout(poll, 2000);
    }
  }

  async function poll() {
    timer = null;
    if (document.hidden) return;
    polling = true;
    try {
      if (await dashboard.pollDetection()) render();
    } catch {
      // A transient failure is retried by this single poll loop.
    } finally {
      polling = false;
      schedulePoll();
    }
  }

  document.addEventListener("visibilitychange", schedulePoll);
  return { render };
}
