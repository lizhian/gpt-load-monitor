import * as api from "./api.js";
import { byId, createEl } from "./dom.js";
import {
  formatCompactInt, formatInt, formatPercent, formatTokensPerRequest, parseNanoUsd, toFiniteNum,
} from "./format.js";
import { calendarUsageStart, formatLocalShortTime } from "./time.js";

const RANKING_DEFAULT_LIMIT = 10;

// Take the highest ranked distinct names before sorting for a stable cache key.
export function modelCacheQuery(range, usage, limit, nowMs = Date.now()) {
  const models = usage?.rankings?.models;
  const start = calendarUsageStart(range, nowMs);
  if (!Array.isArray(models) || (start !== null && usage.from_ms !== start)) return null;
  const names = new Set();
  for (const row of models) {
    if (typeof row?.model === "string" && row.model) names.add(row.model);
    if (names.size > limit) break;
  }
  if (names.size === 0) return null;
  const selected = [...names].slice(0, limit).sort();
  const query = new URLSearchParams({ range: range.key });
  for (const model of selected) query.append("model", model);
  return { start, query, selected, truncated: names.size > limit, key: `${start ?? ""}:${query}` };
}

export function createRankings(costCell, isLoading) {
  const limit = Number(byId("panel-models").dataset.cacheLimit);
  const expandedTabs = new Set();
  const tabs = [...document.querySelector('[role="tablist"]').querySelectorAll("button")];
  let active = "models";
  let usage;
  let range;
  let scope = null;
  let request = null;
  let result = null;

  function render(nextRange, nextUsage) {
    range = nextRange;
    usage = nextUsage;
    scope = modelCacheQuery(range, usage.data, limit);
    if (request && request.key !== scope?.key) cancel();
    draw();
  }

  function draw() {
    const rankings = usage.data?.rankings;
    const hasUsageData = Boolean(usage.data);
    const hasError = Boolean(usage.error);
    for (const key of ["models", "groups"]) {
      const list = Array.isArray(rankings?.[key]) ? rankings[key] : [];
      const countEl = byId(`count-${key}`);
      const emptyEl = byId(`rank-${key}-empty`);
      const scrollEl = byId(`rank-${key}-scroll`);
      const bodyEl = byId(`rank-${key}-body`);
      const footerEl = byId(`rank-${key}-footer`);
      const speedNote = key === "models" ? byId("model-speed-note") : null;
      const empty = !hasUsageData || list.length === 0;

      if (countEl) countEl.textContent = String(list.length);
      if (speedNote) speedNote.hidden = empty;
      if (emptyEl) emptyEl.hidden = !empty;
      if (scrollEl) scrollEl.hidden = empty;
      bodyEl.replaceChildren();
      if (empty) {
        if (emptyEl) {
          const label = key === "models" ? "模型" : "分组";
          emptyEl.textContent = hasUsageData
            ? `该时间范围内暂无${label}用量记录`
            : hasError ? "暂无排行数据" : "正在加载排行数据…";
        }
        if (footerEl) footerEl.hidden = true;
        continue;
      }

      const expanded = expandedTabs.has(key);
      const visibleRows = expanded ? list : list.slice(0, RANKING_DEFAULT_LIMIT);

      for (const row of visibleRows) {
        if (!row || typeof row !== "object") continue;
        const name = key === "models"
          ? String(row.model || "未知模型")
          : String(row.group?.name || "未命名分组");
        const entityChildren = [
          createEl("span", {
            className: "cell-entity-name",
            text: name,
            attrs: { title: name },
          }),
        ];
        if (key === "groups" && row.group?.deleted) {
          entityChildren.push(createEl("span", { className: "badge badge--neutral", text: "已删除" }));
        }

        const cost = parseNanoUsd(row.estimated_cost_nano_usd);
        const cells = [
          createEl("th", { attrs: { scope: "row" }, className: "col-sticky" }, [
            createEl("span", { className: "cell-entity" }, entityChildren),
          ]),
          createEl("td", { className: "num", text: formatInt(row.request_count) }),
          createEl("td", { className: "num", text: formatCompactInt(row.total_tokens) }),
          costCell(cost, undefined, "—"),
        ];
        if (key === "models") {
          const tokens = toFiniteNum(row.total_tokens);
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

      if (footerEl) {
        if (list.length > RANKING_DEFAULT_LIMIT) {
          const btn = footerEl.querySelector("button");
          if (btn) {
            btn.setAttribute("aria-expanded", String(expanded));
            btn.textContent = expanded
              ? `收起至前 ${RANKING_DEFAULT_LIMIT} 项`
              : `展开全部（共 ${list.length} 项）`;
          }
          footerEl.hidden = false;
        } else {
          footerEl.hidden = true;
        }
      }
    }
    drawRates();
  }

  function drawRates() {
    const data = scope && result?.key === scope.key ? result.data : null;
    const rates = new Map(data?.items.map(item => [item.model, item.cache_hit_rate]));
    for (const cell of document.querySelectorAll("#rank-models-body [data-model-cache-rate]")) {
      const model = cell.getAttribute("data-model-cache-rate");
      const pending = request && !data && scope?.selected.includes(model);
      cell.textContent = formatPercent(rates.get(model), pending ? "加载中…" : "暂无");
    }
    const note = byId("model-cache-note");
    const parts = [];
    if (data && [...rates.values()].some(rate => rate != null)) {
      parts.push(`缓存命中率统计时段 ${formatLocalShortTime(data.from_ms)} 至 ${formatLocalShortTime(data.to_ms)}`);
    }
    if (scope?.truncated) parts.push(`缓存命中率仅查询排名前 ${limit} 个不同模型`);
    const text = parts.join("  |  ");
    if (note.textContent !== text) note.textContent = text;
    note.hidden = !text;
  }

  function cancel() {
    request?.controller.abort();
    request = null;
  }

  async function refreshRates() {
    if (document.hidden || active !== "models" || isLoading() || request || !scope) return;
    if (scope.start !== calendarUsageStart(range)) return;
    const current = { key: scope.key, controller: new AbortController() };
    request = current;
    drawRates();
    try {
      const data = await api.modelCacheRates(scope.query, current.controller.signal);
      if (request !== current) return;
      const valid = Array.isArray(data.items) && (scope.start === null ||
        (data.from_ms === scope.start && scope.start === calendarUsageStart(range)));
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

  function select(tab) {
    active = tab.dataset.rankTab;
    for (const item of tabs) {
      item.setAttribute("aria-selected", String(item === tab));
      item.tabIndex = item === tab ? 0 : -1;
      byId(item.getAttribute("aria-controls")).hidden = item !== tab;
    }
    if (active === "models") void refreshRates();
    else cancel();
  }

  tabs.forEach((tab, i) => {
    tab.addEventListener("click", () => select(tab));
    tab.addEventListener("keydown", event => {
      let index;
      switch (event.key) {
        case "ArrowLeft": index = (i + tabs.length - 1) % tabs.length; break;
        case "ArrowRight": index = (i + 1) % tabs.length; break;
        case "Home": index = 0; break;
        case "End": index = tabs.length - 1; break;
        default: return;
      }
      event.preventDefault();
      select(tabs[index]);
      tabs[index].focus();
    });
  });
  for (const button of document.querySelectorAll("[data-rank-expand]")) {
    button.addEventListener("click", () => {
      const key = button.getAttribute("data-rank-expand");
      if (expandedTabs.has(key)) expandedTabs.delete(key);
      else expandedTabs.add(key);
      draw();
    });
  }
  return { render, refreshRates, cancel };
}
