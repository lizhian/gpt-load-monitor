import { byId, createEl, setAlert } from "./dom.js";
import { formatInt, formatPercent, toFiniteNum } from "./format.js";
import { formatDurationSeconds, formatLocalDateTime } from "./time.js";
import { sectionError, sectionMeta } from "./section.js";

/** @import * as Wire from "../contract" */
/** @import { DashboardData } from "./dashboard-data.js" */
/** @import { Section } from "./section.js" */

/** @param {DashboardData} dashboard */
export function renderHealth({ health, concurrency, isLoading }) {
  byId("section-health").setAttribute("aria-busy", String(isLoading && !health.data && !concurrency.data));
  const concurrentUpdate = concurrency.updatedAtMs && concurrency.updatedAtMs !== health.updatedAtMs
    ? `并发更新 ${formatLocalDateTime(concurrency.updatedAtMs)}` : "";
  byId("health-meta").textContent = sectionMeta(health, isLoading, concurrentUpdate, "健康更新");
  setAlert(byId("health-error"), sectionError("服务健康", health));
  setAlert(byId("concurrency-error"), sectionError("并发状态", concurrency));

  const badge = byId("health-reachability");
  if (health.error) {
    badge.textContent = health.data ? "异常（缓存）" : "不可达";
    badge.className = health.data ? "badge badge--warn" : "badge badge--bad";
  } else {
    badge.textContent = health.data ? "服务可达" : isLoading ? "检查中" : "未知";
    badge.className = health.data ? "badge badge--ok" : "badge badge--neutral";
  }
  renderSummary(health.data);
  renderConcurrency(concurrency);
  renderGroups(health);
}

/** @param {Wire.Health | null} data */
function renderSummary(data) {
  const counts = data?.counts;
  const total = toFiniteNum(counts?.credentials);
  const available = toFiniteNum(counts?.available);
  const cooldown = toFiniteNum(counts?.cooldown);
  const blacklisted = toFiniteNum(counts?.blacklisted);
  byId("health-version").textContent = data ? data.version || "未知版本" : "—";
  byId("health-uptime").textContent = `运行时间 ${formatDurationSeconds(data?.uptime_seconds)}`;
  byId("health-available").textContent = total !== null && available !== null
    ? `${formatInt(available)} / ${formatInt(total)}` : formatInt(available);
  byId("health-total-creds").textContent = `总凭证 ${formatInt(total)}`;
  byId("health-degraded").textContent = cooldown === null && blacklisted === null
    ? "—" : formatInt((cooldown ?? 0) + (blacklisted ?? 0));
  byId("health-degraded-detail").textContent = `冷却 ${formatInt(cooldown)} / 拉黑 ${formatInt(blacklisted)}`;
}

/** @param {Section<Wire.Concurrency>} section */
function renderConcurrency({ data, error }) {
  const reading = byId("concurrency-reading");
  const sub = byId("concurrency-sub");
  if (!data) {
    reading.textContent = "—";
    sub.textContent = error ? "并发暂不可用" : "等待并发数据";
    return;
  }
  const current = toFiniteNum(data.current);
  const limit = toFiniteNum(data.limit);
  if (limit !== null && limit <= 0) {
    reading.textContent = `${formatInt(current)} / 无限制`;
    sub.textContent = "并发上限未限制";
  } else {
    reading.textContent = `${formatInt(current)} / ${formatInt(limit)}`;
    sub.textContent = current !== null && limit !== null ? `占用率 ${formatPercent(current / limit)}` : "实时并发计数";
  }
}

/** @param {Section<Wire.Health>} section */
function renderGroups({ data, error }) {
  const groups = data?.groups ?? [];
  const body = byId("health-groups-body", "tbody");
  const empty = byId("health-groups-empty");
  byId("health-groups-count").textContent = `${groups.length} 个分组`;
  byId("health-groups-scroll").hidden = !groups.length;
  empty.hidden = Boolean(groups.length);
  if (!groups.length) {
    empty.textContent = data ? "暂无分组数据" : error ? "暂无可用分组状态" : "正在加载分组状态…";
  }
  body.replaceChildren();

  for (const grp of groups) {
    const gCounts = grp.counts;
    const enabled = Boolean(grp.enabled);
    const nameText = grp.name ? String(grp.name) : (grp.id != null ? `分组 #${grp.id}` : "未命名分组");

    const tr = createEl("tr", null, [
      createEl("th", { attrs: { scope: "row" }, className: "col-sticky" }, [
        createEl("span", { className: "cell-entity" }, [
          createEl("span", { className: "cell-entity-name", text: nameText, attrs: { title: nameText } }),
        ]),
      ]),
      createEl("td", null, [
        createEl("span", {
          className: enabled ? "badge badge--ok" : "badge badge--neutral",
          text: enabled ? "启用" : "停用",
        }),
      ]),
      createEl("td", { className: "num", text: formatInt(gCounts.credentials) }),
      createEl("td", { className: "num text-ok", text: formatInt(gCounts.available) }),
      createEl("td", { className: "num" + (gCounts.cooldown > 0 ? " text-warn" : ""), text: formatInt(gCounts.cooldown) }),
      createEl("td", { className: "num" + (gCounts.model_cooldown > 0 ? " text-warn" : ""), text: formatInt(gCounts.model_cooldown) }),
      createEl("td", { className: "num" + (gCounts.blacklisted > 0 ? " text-bad" : ""), text: formatInt(gCounts.blacklisted) }),
    ]);
    body.appendChild(tr);
  }
}
