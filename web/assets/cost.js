import { createEl } from "./dom.js";
import { formatAmount, toFiniteNum } from "./format.js";

const CNY_PER_USD = 6.7;

export function relativeCost(usd, ratio, useCny) {
  if (!(ratio > 0)) return "—";
  const amount = usd * ratio;
  return useCny ? formatAmount(amount * CNY_PER_USD, "—", "¥") : formatAmount(amount);
}

function wireCostToggle(selector, key, apply) {
  const toggles = document.querySelectorAll(selector);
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
export function bindCostDisplay(readRatio) {
  let useCny;
  function update(element) {
    const usd = Number(element.dataset.costUsd);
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
