import { byId, createEl, setAlert } from "./dom.js";
import {
  formatAccessKeyTokens, formatInt, formatPercent, formatTokensPerRequest, parseNanoUsd, toFiniteNum,
} from "./format.js";
import { sectionError, sectionMeta } from "./section.js";
import { getAccessKeyDisplayName } from "./access-key-data.js";
import { createAccessKeyTrend } from "./access-key-trend.js";

/** @import { CostCell } from "./cost.js" */
/** @import { KeyData, KeyRow } from "./access-key-data.js" */
/** @import { RangeView } from "./dashboard-data.js" */

/** @param {CostCell} costCell */
export function createAccessKeys(costCell) {
  const trend = createAccessKeyTrend();
  const accessKeyTable = byId("access-keys-table", "table");
  const columns = byId("access-key-columns", "tr");
  const body = byId("access-keys-body", "tbody");
  const empty = byId("access-keys-empty");

  /** @param {RangeView<KeyData>} view */
  function render(view) {
    const { range: { label }, section, loading } = view;
    byId("section-access-keys").setAttribute("aria-busy", String(loading && !section.data));
    byId("access-keys-meta").textContent = sectionMeta(section, loading);
    setAlert(byId("access-keys-error"), sectionError(`${label} AccessKey 统计`, section, true));
    const items = section.data?.items ?? [];
    byId("access-keys-count-badge").textContent = `${items.length} 项`;
    empty.hidden = Boolean(items.length);
    byId("access-keys-scroll").hidden = !items.length;
    if (!items.length) {
      empty.textContent = section.data ? "该时间范围内暂无 AccessKey 统计记录"
        : section.error ? "暂无可用 AccessKey 统计数据" : `正在加载${label} AccessKey 统计…`;
    }
    body.replaceChildren();
    for (const item of items) body.append(buildRow(item));
    sortRows();
    trend.render(view);
  }

  /** @param {KeyRow} item */
  function buildRow(item) {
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

    /** @param {string} text @param {number | undefined} value @param {string} [title] */
    const metricCell = (text, value, title) =>
      createEl("td", {
        className: text === "暂无" ? "num text-muted" : "num",
        text,
        attrs: { "data-value": value, title },
      });

    return createEl("tr", rowError ? { className: "row--error" } : null, [
      createEl("th", { attrs: { scope: "row" }, className: "col-sticky" }, [
        createEl("div", { className: "cell-entity" }, identityChildren),
      ]),
      costCell(parseNanoUsd(item.estimated_cost_nano_usd), item.estimated_cost_nano_usd),
      metricCell(totalTokensText, item.total_tokens, item.total_tokens == null ? undefined : formatInt(item.total_tokens)),
      metricCell(reqCountText, item.request_count),
      metricCell(cacheHitText, item.cache_hit_rate),
      costCell(item.cost_per_million_tokens_usd, item.cost_per_million_tokens_usd),
      costCell(item.cost_per_thousand_requests_usd, item.cost_per_thousand_requests_usd),
      metricCell(tokensPerReqText, item.tokens_per_request),
    ]);
  }

  function sortedColumn() {
    const active = Array.from(columns.cells).find(cell => cell.hasAttribute("aria-sort"));
    if (!active) throw new Error("AccessKey table requires a sort column");
    return active;
  }

  function sortRows() {
    const header = sortedColumn();
    const column = header.cellIndex;
    const direction = header.getAttribute("aria-sort");
    const factor = direction === "ascending" ? 1 : -1;
    const rows = Array.from(body.rows, row => {
      const raw = row.cells[column].dataset.value ?? "";
      // GPT-Load sends currency in whole nano-dollars as a string.
      const value = header.hasAttribute("data-nano-usd") && /^-?\d+$/.test(raw) ? BigInt(raw) : toFiniteNum(raw);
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

  /** @param {Element | null} button */
  function setAccessKeySort(button) {
    const header = button?.closest("th");
    if (!button || !header || header.parentElement !== columns) return;
    const direction = header.getAttribute("aria-sort") === "descending" ? "ascending" : "descending";
    sortedColumn().removeAttribute("aria-sort");
    header.setAttribute("aria-sort", direction);
    sortRows();
    byId("access-key-sort-status").textContent =
      `按${button.textContent?.trim()}${direction === "ascending" ? "升序" : "降序"}排列，共 ${body.rows.length} 项。`;
  }

  columns.addEventListener("focusin", event => {
    if (!(event.target instanceof Element)) return;
    const stickyRight = columns.cells[0].getBoundingClientRect().right;
    const overlap = stickyRight - event.target.getBoundingClientRect().left;
    if (overlap > 0) byId("access-keys-scroll").scrollLeft -= overlap;
  });
  if ("commandForElement" in HTMLButtonElement.prototype) {
    accessKeyTable.addEventListener("command", event => {
      if (event instanceof CommandEvent && event.command === "--sort") setAccessKeySort(event.source);
    });
  } else {
    for (const button of columns.querySelectorAll('button[command="--sort"]')) {
      button.addEventListener("click", () => setAccessKeySort(button));
    }
  }

  return { render };
}
