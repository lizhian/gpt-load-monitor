import * as api from "./api.js";
import { byId, createEl } from "./dom.js";
import {
  formatCompactInt, formatInt, formatPercent, formatTokensPerRequest, parseNanoUsd, toFiniteNum,
} from "./format.js";
import { calendarUsageStart, formatLocalShortTime } from "./time.js";

/** @import * as Wire from "../contract" */
/** @import { CostCell } from "./cost.js" */
/** @import { Section } from "./section.js" */
/** @import { Preset } from "./time.js" */

const RANKING_DEFAULT_LIMIT = 10;
const utf8 = new TextEncoder();

/** @typedef {{limit: number, maxBytes: number, invalid: RegExp}} CachePolicy */

// Take the highest ranked distinct names before sorting for a stable cache key.
/** @param {Preset} range @param {Wire.Dashboard | null} usage @param {CachePolicy} policy */
export function modelCacheQuery(range, usage, { limit, maxBytes, invalid }, nowMs = Date.now()) {
  const models = usage?.rankings?.models;
  const start = calendarUsageStart(range, nowMs);
  if (!usage || !models || (start !== null && usage.from_ms !== start)) return null;
  /** @type {Set<string>} */
  const names = new Set();
  for (const row of models) {
    const name = row.model;
    if (!name || invalid.test(name) || utf8.encode(name).length > maxBytes) continue;
    names.add(name);
    if (names.size > limit) break;
  }
  if (names.size === 0) return null;
  const selected = [...names].slice(0, limit).sort();
  const query = new URLSearchParams({ range: range.key });
  for (const model of selected) query.append("model", model);
  return { range, start, query, selected, truncated: names.size > limit, key: `${start ?? ""}:${query}` };
}

/** @param {CostCell} costCell @param {() => boolean} isLoading */
export function createRankings(costCell, isLoading) {
  const modelPanel = byId("panel-models");
  const { cacheLimit, cacheModelBytes, cacheModelPattern } = modelPanel.dataset;
  if (!cacheModelPattern) throw new Error("Missing model query policy");
  const policy = {
    limit: Number(cacheLimit),
    maxBytes: Number(cacheModelBytes),
    invalid: new RegExp(cacheModelPattern, "u"),
  };
  const tabs = Array.from(byId("ranking-tabs").querySelectorAll("button"), button => {
    const id = button.getAttribute("aria-controls");
    const key = button.dataset.rankTab;
    if (!id || (key !== "models" && key !== "groups")) throw new Error(`Invalid ranking tab #${button.id}`);
    const panel = byId(id);
    const expand = panel.querySelector("[data-rank-expand]");
    if (!expand) throw new Error(`Missing expand control for ${key}`);
    return /** @type {const} */ ({ key, button, panel, expand });
  });
  /** @type {Section<Wire.Dashboard>} */
  let usage;
  /** @type {ReturnType<typeof modelCacheQuery>} */
  let scope = null;
  /** @type {{key:string, controller:AbortController} | null} */
  let request = null;
  /** @type {{key:string, data:Wire.ModelCacheData} | null} */
  let result = null;

  /** @param {Preset} range @param {Section<Wire.Dashboard>} nextUsage */
  function render(range, nextUsage) {
    usage = nextUsage;
    scope = modelCacheQuery(range, usage.data, policy);
    if (request && request.key !== scope?.key) cancel();
    draw();
  }

  function draw() {
    const rankings = usage.data?.rankings;
    const hasUsageData = Boolean(usage.data);
    const hasError = Boolean(usage.error);
    for (const { key, expand } of tabs) {
      const list = rankings?.[key] ?? [];
      const countEl = byId(`count-${key}`);
      const emptyEl = byId(`rank-${key}-empty`);
      const scrollEl = byId(`rank-${key}-scroll`);
      const bodyEl = byId(`rank-${key}-body`);
      const footerEl = byId(`rank-${key}-footer`);
      const speedNote = key === "models" ? byId("model-speed-note") : null;
      const empty = !hasUsageData || list.length === 0;

      countEl.textContent = String(list.length);
      if (speedNote) speedNote.hidden = empty;
      emptyEl.hidden = !empty;
      scrollEl.hidden = empty;
      bodyEl.replaceChildren();
      if (empty) {
        const label = key === "models" ? "模型" : "分组";
        emptyEl.textContent = hasUsageData
          ? `该时间范围内暂无${label}用量记录`
          : hasError ? "暂无排行数据" : "正在加载排行数据…";
        footerEl.hidden = true;
        continue;
      }

      const expanded = expand.getAttribute("aria-expanded") === "true";
      const visibleRows = expanded ? list : list.slice(0, RANKING_DEFAULT_LIMIT);

      for (const row of visibleRows) {
        const name = "model" in row
          ? String(row.model || "未知模型")
          : String(row.group?.name || "未命名分组");
        const entityChildren = [
          createEl("span", {
            className: "cell-entity-name",
            text: name,
            attrs: { title: name },
          }),
        ];

        const cost = parseNanoUsd(row.estimated_cost_nano_usd);
        const cells = [
          createEl("th", { attrs: { scope: "row" }, className: "col-sticky" }, [
            createEl("span", { className: "cell-entity" }, entityChildren),
          ]),
          createEl("td", { className: "num", text: formatInt(row.request_count) }),
          createEl("td", { className: "num", text: formatCompactInt(row.total_tokens) }),
          costCell(cost, undefined, "—"),
        ];
        if ("model" in row) {
          const tokens = row.total_tokens;
          const costPerMillion = tokens > 0 && cost !== null && cost >= 0 ? cost * 1e6 / tokens : null;
          const speed = toFiniteNum(row.output_tokens_per_second);
          const text = speed === null ? "暂无" : `${formatTokensPerRequest(speed)}（${formatInt(row.speed_samples)}）`;
          cells.push(
            costCell(costPerMillion),
            createEl("td", { className: "num", text: "暂无", dataset: { modelCacheRate: row.model ?? "" } }),
            createEl("td", { className: "num", text })
          );
        }
        bodyEl.appendChild(createEl("tr", null, cells));
      }

      footerEl.hidden = list.length <= RANKING_DEFAULT_LIMIT;
      if (!footerEl.hidden) {
        expand.textContent = expanded
          ? `收起至前 ${RANKING_DEFAULT_LIMIT} 项`
          : `展开全部（共 ${list.length} 项）`;
      }
    }
    drawRates();
  }

  function drawRates() {
    const data = scope && result?.key === scope.key ? result.data : null;
    const rates = new Map(data?.items?.map(item => [item.model, item.cache_hit_rate]));
    for (const cell of document.querySelectorAll("#rank-models-body [data-model-cache-rate]")) {
      const model = cell.getAttribute("data-model-cache-rate") ?? "";
      const pending = request && !data && scope?.selected.includes(model);
      cell.textContent = formatPercent(rates.get(model), pending ? "加载中…" : "暂无");
    }
    const note = byId("model-cache-note");
    const parts = [];
    if (data && [...rates.values()].some(rate => rate != null)) {
      parts.push(`缓存命中率统计时段 ${formatLocalShortTime(data.from_ms)} 至 ${formatLocalShortTime(data.to_ms)}`);
    }
    if (scope?.truncated) parts.push(`缓存命中率仅查询排名前 ${policy.limit} 个符合条件的不同模型`);
    const text = parts.join("  |  ");
    if (note.textContent !== text) note.textContent = text;
    note.hidden = !text;
  }

  function cancel() {
    request?.controller.abort();
    request = null;
  }

  async function refreshRates() {
    if (document.hidden || modelPanel.hidden || isLoading() || request || !scope) return;
    if (scope.start !== calendarUsageStart(scope.range)) return;
    const current = { key: scope.key, controller: new AbortController() };
    request = current;
    drawRates();
    try {
      const data = await api.modelCacheRates(scope.query, current.controller.signal);
      if (request !== current) return;
      const valid = Array.isArray(data.items) && (scope.start === null ||
        (data.from_ms === scope.start && scope.start === calendarUsageStart(scope.range)));
      result = valid ? { key: current.key, data } : null;
    } catch {
      if (request === current) result = null;
    } finally {
      if (request === current) {
        request = null;
        drawRates();
      }
    }
  }

  /** @param {number} index */
  function select(index) {
    tabs.forEach(({ button, panel }, i) => {
      button.setAttribute("aria-selected", String(i === index));
      button.tabIndex = i === index ? 0 : -1;
      panel.hidden = i !== index;
    });
    if (modelPanel.hidden) cancel();
    else void refreshRates();
  }

  tabs.forEach(({ button, expand }, i) => {
    expand.addEventListener("click", () => {
      expand.setAttribute("aria-expanded", String(expand.getAttribute("aria-expanded") !== "true"));
      draw();
    });
    button.addEventListener("click", () => select(i));
    button.addEventListener("keydown", event => {
      let index;
      switch (event.key) {
        case "ArrowLeft": index = (i + tabs.length - 1) % tabs.length; break;
        case "ArrowRight": index = (i + 1) % tabs.length; break;
        case "Home": index = 0; break;
        case "End": index = tabs.length - 1; break;
        default: return;
      }
      event.preventDefault();
      select(index);
      tabs[index].button.focus();
    });
  });
  return { render, refreshRates, cancel };
}
