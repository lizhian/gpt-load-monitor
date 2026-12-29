import { byId, createEl, setAlert } from "./dom.js";
import { formatCompactInt, formatInt, formatPercent, formatUsdFromNano, toFiniteNum } from "./format.js";
import { formatGranularityLabel, formatLocalShortTime } from "./time.js";
import { sectionError, sectionMeta } from "./section.js";

/** @import * as Wire from "../contract" */
/** @import { RangeView } from "./dashboard-data.js" */
/** @import { Section } from "./section.js" */

/** @param {RangeView<Wire.Dashboard>} view */
export function renderUsage({ section, range: { label }, loading }) {
  const data = section.data;
  byId("section-usage").setAttribute("aria-busy", String(loading && !data));
  byId("usage-meta").textContent = sectionMeta(section, loading);
  setAlert(byId("usage-error"), sectionError(`${label}用量`, section, true));

  const windowLabel = byId("usage-window-label");
  if (data?.from_ms && data.to_ms) {
    const granularity = formatGranularityLabel(data.granularity);
    const suffix = granularity ? `（粒度：${granularity}）` : "";
    windowLabel.textContent = `${formatLocalShortTime(data.from_ms)} 至 ${formatLocalShortTime(data.to_ms)}${suffix}`;
  } else {
    windowLabel.textContent = label;
  }
  renderSummary(data?.summary, section.error);
  renderModelRoutes(section, loading);
}

/** @param {Wire.Dashboard["summary"] | undefined} summary @param {string | null} error */
function renderSummary(summary, error) {
  const requests = toFiniteNum(summary?.request_count);
  const successes = toFiniteNum(summary?.success_count);
  const failures = toFiniteNum(summary?.failure_count);
  byId("usage-requests").textContent = formatInt(requests);
  byId("usage-requests-sub").textContent = `成功 ${formatInt(successes)} / 失败 ${formatInt(failures)}`;
  byId("usage-total-tokens").textContent = formatCompactInt(summary?.total_tokens);
  byId("usage-tokens-sub").textContent =
    `输入 ${formatCompactInt(summary?.input_tokens)} / 缓存读取 ${formatCompactInt(summary?.cache_read_tokens)}`;
  byId("usage-cost").textContent = formatUsdFromNano(summary?.estimated_cost_nano_usd);

  const rate = byId("usage-success-rate");
  const note = byId("usage-success-sub");
  if (!summary) {
    rate.textContent = "—";
    note.textContent = error ? "用量数据不可用" : "等待用量数据";
  } else if (requests !== null && requests > 0 && successes !== null) {
    rate.textContent = formatPercent(Math.max(0, Math.min(1, successes / requests)));
    note.textContent = failures === null ? "失败请求数暂无" : failures > 0 ? `失败请求 ${formatInt(failures)} 次` : "无失败请求";
  } else {
    rate.textContent = "暂无";
    note.textContent = "无请求记录，成功率不可用";
  }
}

/** @param {Wire.ModelRoute[]} routes */
export function groupModelRoutes(routes) {
  /** @type {Map<string, {name: string, count: number, sources: Wire.ModelRoute[]}>} */
  const targets = new Map();
  let total = 0;
  for (const route of routes) {
    const name = route.upstream_model;
    let target = targets.get(name);
    if (!target) {
      target = { name, count: 0, sources: [] };
      targets.set(name, target);
    }
    target.sources.push(route);
    target.count += route.request_count;
    total += route.request_count;
  }
  const ordered = [...targets.values()].sort((a, b) => b.count - a.count);
  for (const target of ordered) target.sources.sort((a, b) => b.request_count - a.request_count);
  return { targets: ordered, total };
}

/** @param {Section<Wire.Dashboard>} section @param {boolean} loading */
function renderModelRoutes({ data, error }, loading) {
  const routes = data?.model_routes;
  const groups = byId("route-groups");
  const empty = byId("routes-empty");
  const meta = byId("routes-meta");
  groups.replaceChildren();
  meta.textContent = "";
  byId("model-routes").hidden = !routes?.length;
  empty.hidden = Boolean(routes?.length);
  if (!routes?.length) {
    if (!data && loading && !error) empty.textContent = "正在加载模型路由…";
    else empty.textContent = routes ? "所选时段暂无有效路由样本" : "模型路由暂时无法获取";
    return;
  }

  const { targets, total } = groupModelRoutes(routes);
  meta.textContent = (error ? "更新失败，保留上次数据 · " : "") + `最近 ${total} 条有效样本 · 占全部样本比例`;

  for (const target of targets) {
    const sources = createEl("div", { className: "route-sources" });
    const lines = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    lines.setAttribute("aria-hidden", "true");
    lines.setAttribute("preserveAspectRatio", "none");
    lines.setAttribute("viewBox", `0 0 100 ${target.sources.length * 2}`);
    target.sources.forEach((route, index) => {
      sources.appendChild(createEl("div", { className: "route-node" }, [
        createEl("span", { text: route.client_model }),
        createEl("span", { className: "section-meta", text: `${route.request_count} 次 · ${formatPercent(route.request_count / total)}` }),
      ]));
      // Equal-height rows put each source at an odd y and the target at the midpoint.
      const y = index * 2 + 1;
      const mid = target.sources.length;
      const path = document.createElementNS(lines.namespaceURI, "path");
      path.setAttribute("d", `M0 ${y} C45 ${y} 55 ${mid} 100 ${mid}`);
      lines.appendChild(path);
    });
    groups.appendChild(createEl("div", {
      className: "route-group",
      attrs: { role: "group", "aria-label": `路由至 ${target.name}` },
    }, [
      sources, lines,
      createEl("div", { className: "route-node route-target" }, [
        createEl("span", { text: target.name }),
        createEl("span", { className: "section-meta", text: `合计 ${target.count} 次` }),
      ]),
    ]));
  }
}
