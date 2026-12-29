import { createEl } from "./dom.js";
import { formatAmount, toFiniteNum } from "./format.js";

/** @typedef {(usd: number | null | undefined, sortValue?: number | string, fallback?: string) => HTMLTableCellElement} CostCell */

const CNY_PER_USD = 6.7;

/** @param {number} usd @param {number | undefined | null} ratio @param {boolean} useCny */
export function relativeCost(usd, ratio, useCny) {
  if (ratio == null || !(ratio > 0)) return "—";
  const amount = usd * ratio;
  return useCny ? formatAmount(amount * CNY_PER_USD, "—", "¥") : formatAmount(amount);
}

/** @param {string} selector @param {string} key @param {(enabled:boolean) => void} apply */
function wireCostToggle(selector, key, apply) {
  /** @type {NodeListOf<HTMLInputElement>} */
  const toggles = document.querySelectorAll(selector);
  /** @param {boolean} enabled */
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

// Both tables share one preference. A currency change must not replace
// their rows or reset the selected chart bucket.
/** @param {() => number | undefined} readRatio @returns {CostCell} */
export function bindCostDisplay(readRatio) {
  let useCny = false;
  /** @param {Element} element */
  function update(element) {
    const usd = Number(element.getAttribute("data-cost-usd"));
    element.textContent = `（${relativeCost(usd, readRatio(), useCny)}）`;
  }
  wireCostToggle("[data-relative-cost]", "showRelativeCost", enabled => {
    document.documentElement.classList.toggle("show-relative-cost", enabled);
  });
  wireCostToggle("[data-use-cny]", "useCny", enabled => {
    useCny = enabled;
    for (const element of document.querySelectorAll("[data-cost-usd]")) update(element);
  });

  return function costCell(usd, sortValue, fallback = "暂无") {
    const amount = toFiniteNum(usd);
    const cell = createEl("td", {
      className: amount === null ? "num text-muted" : "num",
      text: formatAmount(amount, fallback),
      dataset: { value: sortValue },
    });
    if (amount !== null) {
      const relative = createEl("span", { className: "relative-cost text-muted", dataset: { costUsd: amount } });
      update(relative);
      cell.append(relative);
    }
    return cell;
  };
}
