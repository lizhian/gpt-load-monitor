(function () {
  "use strict";

  const rangeOptions = [...document.querySelectorAll("#topbar-range-select option")];
  const RANGE_LABELS = new Map(rangeOptions.map(option => [option.value, option.textContent]));
  const DEFAULT_RANGE = rangeOptions.find(option => option.defaultSelected).value;
  const DISPLAY_TIMEZONE = "Asia/Shanghai";
  const BEIJING_OFFSET_MS = 8 * 60 * 60 * 1000;
  const REFRESH_INTERVAL_MS = 60000;
  const CNY_PER_USD = 6.7;
  const RANKING_DEFAULT_LIMIT = 10;
  const ACCESS_KEY_PALETTE_SIZE = 12;
  const ACCESS_KEY_TREND_METRICS = {
    requests: { label: "请求数", read: (point) => toFiniteNum(point.request_count), format: formatCompactInt },
    tokens: { label: "Token 用量", read: (point) => toFiniteNum(point.total_tokens), format: formatAccessKeyTokens },
    cache: { label: "缓存率", read: (point) => toFiniteNum(point.cache_hit_rate), format: formatPercent },
    cost: { label: "估算费用", read: (point) => parseNanoUsd(point.estimated_cost_nano_usd), format: formatAccessKeyTrendCost },
  };

  function createRangeCache() {
    const cache = {};
    for (const key of RANGE_LABELS.keys()) {
      cache[key] = { data: null, updatedAtMs: null, error: null };
    }
    return cache;
  }

  const state = {
    range: DEFAULT_RANGE,
    accessKeySort: { column: 1, direction: "descending" },
    useCny: false,
    activeRankTab: "models",
    expandedRankTabs: {
      models: false,
      groups: false,
    },
    isLoading: false,
    requestSeq: 0,
    abortController: null,
    refreshTimerId: null,
    countdownTimerId: null,
    lastSyncMs: null,
    globalError: null,
    sections: {
      health: { data: null, updatedAtMs: null, error: null },
      concurrency: { data: null, updatedAtMs: null, error: null },
      quota: { data: null, updatedAtMs: null, error: null },
    },
    weightAdjust: null,
    resetCreditPolicy: null,
    resetCreditPolicyVersion: 0,
    modelDetect: null,
    modelDetectVersion: 0,
    modelDetectPollTimerId: null,
    fastModeForm: {
      mode: "auto",
      threshold: "100",
      creditThreshold: "1",
      dirty: false,
      saving: false,
      syncError: null,
    },
    resetCreditForm: {
      quotaEnabled: false,
      expiryEnabled: false,
      window: "weekly",
      percent: "1",
      guardMinutes: "180",
      minutes: "10",
      dirty: false,
      saving: false,
      syncError: null,
    },
    modelDetectForm: {
      enabled: false,
      modelId: "",
      intervalMinutes: "30",
      protocol: "auto",
      dirty: false,
      saving: false,
      triggering: false,
      syncError: null,
    },
    usageByRange: createRangeCache(),
    accessKeysByRange: createRangeCache(),
    modelCache: { request: null, result: null },
    chart: {
      series: [],
      range: DEFAULT_RANGE,
      granularity: "",
      hoveredIndex: -1,
      focusedIndex: -1,
      bars: [],
    },
    accessKeyTrend: {
      metric: "cost",
      range: DEFAULT_RANGE,
      fromMs: null,
      toMs: null,
      buckets: [],
      series: [],
      bucketWidthMs: null,
      isDay: false,
      hiddenKeyIds: new Set(),
      colorByKeyId: new Map(),
      hoveredIndex: -1,
      focusedIndex: -1,
      interactionSource: null,
      pointsX: [],
      plotLeft: 0,
      plotRight: 0,
      legendSignature: "",
    },
  };

  /* ------------------------------------------------------------------------
     DOM Helpers (zero innerHTML; textContent & createElement only)
     ------------------------------------------------------------------------ */

  function byId(id) {
    return document.getElementById(id);
  }

  function clearChildren(el) {
    if (!el) return;
    while (el.firstChild) {
      el.removeChild(el.firstChild);
    }
  }

  function createEl(tag, options, children) {
    const el = document.createElement(tag);
    if (options) {
      if (options.className) el.className = options.className;
      if (options.text != null) el.textContent = String(options.text);
      if (options.attrs) {
        for (const [k, v] of Object.entries(options.attrs)) {
          if (v != null) el.setAttribute(k, String(v));
        }
      }
      if (options.dataset) {
        for (const [k, v] of Object.entries(options.dataset)) {
          if (v != null) el.dataset[k] = String(v);
        }
      }
    }
    if (children) {
      for (const child of children) {
        if (child == null) continue;
        if (typeof child === "string") {
          el.appendChild(document.createTextNode(child));
        } else {
          el.appendChild(child);
        }
      }
    }
    return el;
  }

  function setAlert(el, message) {
    if (!el) return;
    clearChildren(el);
    if (!message) {
      el.hidden = true;
      return;
    }
    el.appendChild(createEl("p", { className: "alert-text", text: message }));
    el.hidden = false;
  }

  /* ------------------------------------------------------------------------
     Formatters (Chinese locale, Beijing time Asia/Shanghai, defensive against null)
     ------------------------------------------------------------------------ */

  const BEIJING_PARTS_FORMATTER = (function () {
    try {
      if (typeof Intl !== "undefined" && typeof Intl.DateTimeFormat === "function") {
        return new Intl.DateTimeFormat("en-US", {
          timeZone: DISPLAY_TIMEZONE,
          year: "numeric",
          month: "2-digit",
          day: "2-digit",
          hour: "2-digit",
          minute: "2-digit",
          second: "2-digit",
          hourCycle: "h23",
        });
      }
    } catch (_err) {
      // fallback to fixed UTC+8 below
    }
    return null;
  })();

  function getBeijingParts(ms) {
    const n = toFiniteNum(ms);
    if (n === null) return null;
    const d = new Date(n);
    if (Number.isNaN(d.getTime())) return null;
    if (BEIJING_PARTS_FORMATTER) {
      try {
        const parts = BEIJING_PARTS_FORMATTER.formatToParts(d);
        const map = {};
        for (const p of parts) {
          if (p.type !== "literal") map[p.type] = p.value;
        }
        if (map.year && map.month && map.day && map.hour && map.minute && map.second) {
          return {
            year: map.year,
            month: map.month,
            day: map.day,
            hour: map.hour === "24" ? "00" : map.hour,
            minute: map.minute,
            second: map.second,
          };
        }
      } catch (_err) {
        // fallback below
      }
    }
    const shifted = new Date(n + BEIJING_OFFSET_MS);
    return {
      year: String(shifted.getUTCFullYear()),
      month: pad2(shifted.getUTCMonth() + 1),
      day: pad2(shifted.getUTCDate()),
      hour: pad2(shifted.getUTCHours()),
      minute: pad2(shifted.getUTCMinutes()),
      second: pad2(shifted.getUTCSeconds()),
    };
  }

  function numberFormatter(locale, options) {
    if (typeof Intl === "undefined" || !Intl.NumberFormat) {
      return value => value.toLocaleString(locale, options);
    }
    return new Intl.NumberFormat(locale, options).format;
  }

  const formatCount = numberFormatter("zh-CN");
  const formatAverage = numberFormatter("zh-CN", { maximumFractionDigits: 1 });
  const formatQuantity = numberFormatter("zh-CN", { maximumFractionDigits: 2 });
  const formatMoney = numberFormatter("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 });

  function toFiniteNum(v) {
    if (typeof v === "number" && Number.isFinite(v)) return v;
    if (typeof v === "string" && v.trim() !== "") {
      const n = Number(v);
      if (Number.isFinite(n)) return n;
    }
    return null;
  }

  function formatInt(v, fallback) {
    const n = toFiniteNum(v);
    if (n === null) return fallback !== undefined ? fallback : "—";
    const rounded = Math.round(n);
    return formatCount(rounded || 0);
  }

  function formatCompactInt(v, fallback) {
    const n = toFiniteNum(v);
    if (n === null) return fallback !== undefined ? fallback : "—";
    const abs = Math.abs(n);
    if (abs === 0) return "0";
    if (abs >= 1e9) return (n / 1e9).toFixed(2) + "B";
    if (abs >= 1e6) return (n / 1e6).toFixed(2) + "M";
    if (abs >= 1e4) return (n / 1e3).toFixed(1) + "K";
    return formatCount(Math.round(n));
  }

  function formatAccessKeyTokens(value) {
    const tokens = toFiniteNum(value);
    if (tokens === null) return "暂无";
    if (tokens >= 1000) {
      const thousands = Math.round(tokens / 10) / 100;
      return thousands >= 1000 ? (tokens / 1e6).toFixed(2) + "M" : thousands + "K";
    }
    return formatInt(tokens);
  }

  function formatTokensPerRequest(v) {
    const n = toFiniteNum(v);
    if (n === null) return "暂无";
    const abs = Math.abs(n);
    if (abs === 0) return "0";
    if (abs >= 1e6) return (n / 1e6).toFixed(2) + "M";
    if (abs >= 1e4) return (n / 1e3).toFixed(1) + "K";
    return formatAverage(n);
  }

  function formatPercent(ratio, fallback) {
    const n = toFiniteNum(ratio);
    if (n === null) return fallback !== undefined ? fallback : "—";
    const pct = n * 100;
    if (pct === 0 || Object.is(pct, -0)) return "0%";
    if (pct === 100) return "100%";
    return pct.toFixed(1) + "%";
  }

  function formatSafeLevelPercent(percentValue) {
    const n = toFiniteNum(percentValue);
    if (n === null) return "暂无";
    const normalized = Object.is(n, -0) ? 0 : n;
    return normalized.toFixed(1) + "%";
  }

  function parseNanoUsd(raw) {
    if (raw === null || raw === undefined || raw === "") return null;
    if (typeof raw === "number") {
      return Number.isFinite(raw) ? raw / 1e9 : null;
    }
    const str = String(raw).trim();
    if (!/^-?\d+(\.\d+)?$/.test(str)) return null;
    if (/^-?\d+$/.test(str) && typeof BigInt === "function") {
      try {
        const neg = str.startsWith("-");
        const big = BigInt(neg ? str.slice(1) : str);
        const whole = big / 1000000000n;
        const frac = big % 1000000000n;
        const value = Number(whole) + Number(frac) / 1e9;
        return neg ? -value : value;
      } catch (_err) {
        // fallback below
      }
    }
    const n = Number(str);
    return Number.isFinite(n) ? n / 1e9 : null;
  }

  function formatAmount(amount, fallback = "—", symbol = "$") {
    const n = toFiniteNum(amount);
    if (n === null) return fallback;
    const abs = Math.abs(n);
    if (abs === 0) return symbol + "0.00";
    const sign = n < 0 ? "-" : "";
    if (abs < 0.01) return sign + symbol + abs.toFixed(4);
    if (abs < 100) return sign + symbol + abs.toFixed(2);
    return sign + symbol + formatMoney(abs);
  }

  function formatUsdFixed2(usd) {
    const n = toFiniteNum(usd);
    if (n === null) return "暂无";
    const rounded = Math.round(n * 100) / 100;
    const abs = Math.abs(rounded);
    if (abs === 0) return "$0.00";
    const sign = rounded < 0 ? "-" : "";
    return sign + "$" + formatMoney(abs);
  }

  function formatUsdFromNano(raw, fallback) {
    return formatAmount(parseNanoUsd(raw), fallback);
  }

  function costCell(usd, sortValue, fallback = "暂无") {
    const amount = toFiniteNum(usd);
    const cell = createEl("td", {
      className: amount === null ? "num text-muted" : "num",
      text: formatAmount(amount, fallback),
      dataset: { value: sortValue },
    });
    if (amount !== null) {
      const ratio = state.sections.quota.data?.relative_cost_ratio;
      const relativeUsd = ratio > 0 ? amount * ratio : null;
      const relative = state.useCny && relativeUsd !== null
        ? formatAmount(relativeUsd * CNY_PER_USD, "—", "¥")
        : formatAmount(relativeUsd);
      cell.appendChild(createEl("span", { className: "relative-cost text-muted", text: `（${relative}）` }));
    }
    return cell;
  }

  function pad2(n) {
    return n < 10 ? "0" + n : String(n);
  }

  function formatLocalDateTime(ms) {
    const n = toFiniteNum(ms);
    if (n === null || n <= 0) return "—";
    const p = getBeijingParts(n);
    if (!p) return "—";
    return `${p.year}-${p.month}-${p.day} ${p.hour}:${p.minute}:${p.second}`;
  }

  function formatLocalShortTime(ms) {
    const n = toFiniteNum(ms);
    if (n === null || n <= 0) return "—";
    const p = getBeijingParts(n);
    const nowP = getBeijingParts(Date.now());
    if (!p) return "—";
    const sameDay = Boolean(
      nowP &&
      p.year === nowP.year &&
      p.month === nowP.month &&
      p.day === nowP.day
    );
    if (sameDay) {
      return `今日 ${p.hour}:${p.minute}`;
    }
    return `${p.month}-${p.day} ${p.hour}:${p.minute}`;
  }

  function formatGranularityLabel(granularity) {
    if (granularity == null) return "";
    const raw = String(granularity).trim();
    if (!raw) return "";
    const key = raw.toLowerCase();
    if (key === "minute" || key === "minutely" || key === "1m") return "按分钟";
    if (key === "hour" || key === "hourly" || key === "1h") return "按小时";
    if (key === "day" || key === "daily" || key === "1d") return "按天";
    const mMatch = key.match(/^(\d+)\s*(?:m|min|mins|minute|minutes)$/);
    if (mMatch) return mMatch[1] === "1" ? "按分钟" : `每 ${mMatch[1]} 分钟`;
    const hMatch = key.match(/^(\d+)\s*(?:h|hr|hrs|hour|hours)$/);
    if (hMatch) return hMatch[1] === "1" ? "按小时" : `每 ${hMatch[1]} 小时`;
    const dMatch = key.match(/^(\d+)\s*(?:d|day|days)$/);
    if (dMatch) return dMatch[1] === "1" ? "按天" : `每 ${dMatch[1]} 天`;
    return raw;
  }

  function isDayGranularity(range, granularity) {
    const key = granularity == null ? "" : String(granularity).trim().toLowerCase();
    if (key) {
      if (key === "day" || key === "daily" || /^\d+\s*(?:d|day|days)$/.test(key)) {
        return true;
      }
      if (
        key === "hour" ||
        key === "hourly" ||
        key === "minute" ||
        key === "minutely" ||
        /^\d+\s*(?:h|hr|hrs|hour|hours|m|min|mins|minute|minutes)$/.test(key)
      ) {
        return false;
      }
    }
    return range === "30d" || range === "7d";
  }

  function formatBucketAxisLabel(ms, range, granularity) {
    const p = getBeijingParts(ms);
    if (!p) return "";
    if (isDayGranularity(range, granularity)) {
      return `${p.month}-${p.day}`;
    }
    if (range === "7d" || range === "30d") {
      return `${p.month}-${p.day} ${p.hour}:${p.minute}`;
    }
    return `${p.hour}:${p.minute}`;
  }

  function formatBucketSpan(startMs, endMs, range, granularity) {
    const s = toFiniteNum(startMs);
    const e = toFiniteNum(endMs);
    if (s === null) return "—";
    const ps = getBeijingParts(s);
    if (!ps) return "—";
    if (isDayGranularity(range, granularity)) {
      const startStr = `${ps.month}-${ps.day}`;
      if (e !== null && e > s) {
        const pe = getBeijingParts(e - 1);
        if (pe) {
          const endStr = `${pe.month}-${pe.day}`;
          return startStr === endStr ? startStr : `${startStr} 至 ${endStr}`;
        }
      }
      return startStr;
    }
    const startStr = `${ps.month}-${ps.day} ${ps.hour}:${ps.minute}`;
    if (e !== null && e > s) {
      const pe = getBeijingParts(e);
      if (pe) {
        const peInclusive = getBeijingParts(e - 1);
        const sameDay = Boolean(
          peInclusive &&
          peInclusive.year === ps.year &&
          peInclusive.month === ps.month &&
          peInclusive.day === ps.day
        );
        const endStr = sameDay
          ? `${pe.hour}:${pe.minute}`
          : `${pe.month}-${pe.day} ${pe.hour}:${pe.minute}`;
        return `${startStr}–${endStr}`;
      }
    }
    return startStr;
  }

  function formatDurationSeconds(seconds) {
    const s = toFiniteNum(seconds);
    if (s === null || s < 0) return "—";
    const total = Math.floor(s);
    const days = Math.floor(total / 86400);
    const hours = Math.floor((total % 86400) / 3600);
    const mins = Math.floor((total % 3600) / 60);
    const secs = total % 60;
    if (days > 0) {
      return hours > 0 ? `${days} 天 ${hours} 小时` : `${days} 天`;
    }
    if (hours > 0) {
      return mins > 0 ? `${hours} 小时 ${mins} 分钟` : `${hours} 小时`;
    }
    if (mins > 0) {
      return `${mins} 分钟`;
    }
    return `${secs} 秒`;
  }

  function formatWindowDuration(seconds) {
    const s = toFiniteNum(seconds);
    if (s === null || s <= 0) return "";
    const total = Math.round(s);
    if (total % 86400 === 0) return `${total / 86400} 天`;
    if (total % 3600 === 0) return `${total / 3600} 小时`;
    if (total % 60 === 0) return `${total / 60} 分钟`;
    return `${total} 秒`;
  }

  function formatResetCountdown(resetAtMs, nowMs) {
    const target = toFiniteNum(resetAtMs);
    if (target === null || target <= 0) return "重置时间未知";
    const diffMs = target - nowMs;
    if (diffMs <= 0) {
      return `已到重置时间（${formatLocalShortTime(target)}）`;
    }
    const totalSec = Math.floor(diffMs / 1000);
    const days = Math.floor(totalSec / 86400);
    const hours = Math.floor((totalSec % 86400) / 3600);
    const mins = Math.floor((totalSec % 3600) / 60);
    const secs = totalSec % 60;
    let remaining;
    if (days > 0) {
      remaining = `${days} 天 ${hours} 小时`;
    } else if (hours > 0) {
      remaining = `${hours} 小时 ${mins} 分`;
    } else if (mins > 0) {
      remaining = `${mins} 分 ${secs} 秒`;
    } else {
      remaining = `${secs} 秒`;
    }
    return `${remaining}后重置（${formatLocalShortTime(target)}）`;
  }

  function rangeLabel(range) {
    return RANGE_LABELS.get(range) || RANGE_LABELS.get(DEFAULT_RANGE);
  }

  function mapStatusBadge(status) {
    const raw = status == null ? "" : String(status).trim();
    const key = raw.toLowerCase();
    if (!key) return { text: "未知状态", tone: "neutral" };
    if (key === "available" || key === "active" || key === "enabled" || key === "ok" || key === "healthy") {
      return { text: "可用", tone: "ok" };
    }
    if (key === "cooldown" || key === "model_cooldown" || key === "rate_limited" || key === "limited") {
      return { text: "冷却中", tone: "warn" };
    }
    if (key === "blacklisted" || key === "disabled" || key === "invalid" || key === "error" || key === "exhausted") {
      return { text: key === "blacklisted" ? "已拉黑" : key === "exhausted" ? "已耗尽" : "异常", tone: "bad" };
    }
    return { text: raw, tone: "neutral" };
  }

  function formatRawUnitValue(value, unit) {
    const n = toFiniteNum(value);
    if (n === null) return null;
    if (unit === "percent") {
      return (Number.isInteger(n) ? String(n) : n.toFixed(1)) + "%";
    }
    const formatted = formatQuantity(n);
    return unit ? `${formatted} ${unit}` : formatted;
  }

  /* ------------------------------------------------------------------------
     URL Range Management
     ------------------------------------------------------------------------ */

  function readRangeFromUrl() {
    try {
      const params = new URLSearchParams(window.location.search);
      const r = params.get("range");
      return RANGE_LABELS.has(r) ? r : DEFAULT_RANGE;
    } catch (_err) {
      return DEFAULT_RANGE;
    }
  }

  function syncRangeToUrl(range, push) {
    try {
      const url = new URL(window.location.href);
      url.searchParams.set("range", range);
      if (push) {
        window.history.pushState({ range }, "", url.toString());
      } else {
        window.history.replaceState({ range }, "", url.toString());
      }
    } catch (_err) {
      // ignore if History API unavailable
    }
  }

  function updateRangeControls() {
    const rangeButtons = document.querySelectorAll("[data-range]");
    for (const btn of rangeButtons) {
      btn.setAttribute("aria-pressed", String(btn.dataset.range === state.range));
    }
    byId("topbar-range-select").value = state.range;
    const label = rangeLabel(state.range);
    const usageBadge = byId("usage-range-badge");
    const accessKeysBadge = byId("access-keys-range-badge");
    if (usageBadge) usageBadge.textContent = label;
    byId("routes-range-badge").textContent = label;
    if (accessKeysBadge) accessKeysBadge.textContent = label;
  }

  /* ------------------------------------------------------------------------
     Section Renderers
     ------------------------------------------------------------------------ */

  function renderTopStatus() {
    const statusEl = byId("global-sync-status");
    const refreshBtn = byId("refresh-btn");
    const globalErrEl = byId("global-error-banner");

    if (refreshBtn) {
      refreshBtn.disabled = state.isLoading;
      refreshBtn.setAttribute("aria-busy", String(state.isLoading));
    }

    setAlert(globalErrEl, state.globalError);

    if (!statusEl) return;
    if (state.isLoading) {
      statusEl.textContent = state.lastSyncMs
        ? `正在刷新（上次同步 ${formatLocalDateTime(state.lastSyncMs)}）`
        : "正在加载监控数据…";
      return;
    }

    const activeUsage = state.usageByRange[state.range];
    const activeAccessKeys = state.accessKeysByRange[state.range];
    const hasAnyError = Boolean(
      state.globalError ||
      state.sections.health.error ||
      state.sections.concurrency.error ||
      state.sections.quota.error ||
      (state.sections.quota.data && state.sections.quota.data.fast_mode && state.sections.quota.data.fast_mode.error) ||
      (state.weightAdjust && (state.weightAdjust.error || state.weightAdjust.fast_mode_error)) ||
      state.fastModeForm.syncError ||
      (state.resetCreditPolicy && state.resetCreditPolicy.error) ||
      state.resetCreditForm.syncError ||
      activeUsage.error ||
      activeAccessKeys.error
    );

    if (state.lastSyncMs) {
      statusEl.textContent = hasAnyError
        ? `最近同步 ${formatLocalDateTime(state.lastSyncMs)}，部分模块拉取失败`
        : `最近同步 ${formatLocalDateTime(state.lastSyncMs)}，每 60 秒自动刷新`;
    } else if (hasAnyError) {
      statusEl.textContent = "数据加载失败";
    } else {
      statusEl.textContent = "等待数据";
    }
  }

  function renderAccessKeysSection() {
    const activeRange = state.range;
    expireCalendarCache(activeRange);
    const akState = state.accessKeysByRange[activeRange];
    const sectionEl = byId("section-access-keys");
    const countBadgeEl = byId("access-keys-count-badge");
    const metaEl = byId("access-keys-meta");
    const emptyEl = byId("access-keys-empty");
    const scrollEl = byId("access-keys-scroll");
    const bodyEl = byId("access-keys-body");

    if (sectionEl) {
      sectionEl.setAttribute("aria-busy", String(state.isLoading && !akState.data));
    }

    updateRangeControls();

    if (metaEl) {
      const parts = [];
      if (akState.updatedAtMs) {
        parts.push(`更新 ${formatLocalDateTime(akState.updatedAtMs)}`);
      }
      if (akState.data && toFiniteNum(akState.data.observed_at_ms)) {
        parts.push(`上游观测 ${formatLocalDateTime(akState.data.observed_at_ms)}`);
      }
      metaEl.textContent = parts.length > 0 ? parts.join("  |  ") : (state.isLoading ? "加载中…" : "暂无更新时间");
    }

    setAlert(
      byId("access-keys-error"),
      akState.error
        ? akState.data
          ? `${rangeLabel(activeRange)} AccessKey 统计获取失败：${akState.error}（当前保留该范围上次成功数据）`
          : `${rangeLabel(activeRange)} AccessKey 统计获取失败：${akState.error}`
        : null
    );

    const data = akState.data;
    const items = data && Array.isArray(data.items) ? data.items : [];

    if (countBadgeEl) countBadgeEl.textContent = `${items.length} 项`;
    clearChildren(bodyEl);

    if (!data) {
      if (emptyEl) {
        emptyEl.textContent = akState.error ? "暂无可用 AccessKey 统计数据" : `正在加载${rangeLabel(activeRange)} AccessKey 统计…`;
        emptyEl.hidden = false;
      }
      if (scrollEl) scrollEl.hidden = true;
      renderAccessKeyTrendSection(activeRange, akState);
      return;
    }

    if (items.length === 0) {
      if (emptyEl) {
        emptyEl.textContent = "该时间范围内暂无 AccessKey 统计记录";
        emptyEl.hidden = false;
      }
      if (scrollEl) scrollEl.hidden = true;
      renderAccessKeyTrendSection(activeRange, akState);
      return;
    }

    if (emptyEl) emptyEl.hidden = true;
    if (scrollEl) scrollEl.hidden = false;

    for (const item of items) {
      if (!item || typeof item !== "object") continue;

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

      const metricCell = (text, value, title) =>
        createEl("td", {
          className: text === "暂无" ? "num text-muted" : "num",
          text,
          attrs: { "data-value": value, title },
        });

      const tr = createEl("tr", rowError ? { className: "row--error" } : null, [
        createEl("th", { attrs: { scope: "row" }, className: "col-sticky" }, [
          createEl("div", { className: "cell-entity" }, identityChildren),
        ]),
        costCell(parseNanoUsd(item.estimated_cost_nano_usd), item.estimated_cost_nano_usd),
        metricCell(totalTokensText, item.total_tokens, formatInt(item.total_tokens, null)),
        metricCell(reqCountText, item.request_count),
        metricCell(cacheHitText, item.cache_hit_rate),
        costCell(item.cost_per_million_tokens_usd, item.cost_per_million_tokens_usd),
        costCell(item.cost_per_thousand_requests_usd, item.cost_per_thousand_requests_usd),
        metricCell(tokensPerReqText, item.tokens_per_request),
      ]);
      bodyEl.appendChild(tr);
    }
    sortAccessKeyRows();

    renderAccessKeyTrendSection(activeRange, akState);
  }

  function sortAccessKeyRows() {
    const body = byId("access-keys-body");
    const { column, direction } = state.accessKeySort;
    const factor = direction === "ascending" ? 1 : -1;
    const rows = Array.from(body.rows, row => {
      const raw = row.cells[column].dataset.value;
      // GPT-Load sends currency in whole nano-dollars as a string.
      const value = column === 1 && /^-?\d+$/.test(raw) ? BigInt(raw) : toFiniteNum(raw);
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

  function setAccessKeySort(button) {
    const header = button.closest("th");
    const column = header.cellIndex;
    const last = state.accessKeySort;
    const direction = last.column === column && last.direction === "descending" ? "ascending" : "descending";
    header.parentElement.cells[last.column].removeAttribute("aria-sort");
    header.setAttribute("aria-sort", direction);
    state.accessKeySort = { column, direction };
    sortAccessKeyRows();
    const count = byId("access-keys-body").rows.length;
    byId("access-key-sort-status").textContent =
      `按${button.textContent.trim()}${direction === "ascending" ? "升序" : "降序"}排列，共 ${count} 项。`;
  }

  function renderHealthSection() {
    const sectionEl = byId("section-health");
    const healthState = state.sections.health;
    const concState = state.sections.concurrency;

    if (sectionEl) {
      sectionEl.setAttribute("aria-busy", String(state.isLoading && !healthState.data && !concState.data));
    }

    // Reachability badge
    const badgeEl = byId("health-reachability");
    if (badgeEl) {
      if (healthState.error) {
        badgeEl.textContent = healthState.data ? "异常（缓存）" : "不可达";
        badgeEl.className = healthState.data ? "badge badge--warn" : "badge badge--bad";
      } else if (healthState.data) {
        badgeEl.textContent = "服务可达";
        badgeEl.className = "badge badge--ok";
      } else if (state.isLoading) {
        badgeEl.textContent = "检查中";
        badgeEl.className = "badge badge--neutral";
      } else {
        badgeEl.textContent = "未知";
        badgeEl.className = "badge badge--neutral";
      }
    }

    // Section timestamp meta
    const metaEl = byId("health-meta");
    if (metaEl) {
      const parts = [];
      if (healthState.updatedAtMs) {
        parts.push(`健康更新 ${formatLocalDateTime(healthState.updatedAtMs)}`);
      }
      if (healthState.data && toFiniteNum(healthState.data.observed_at_ms)) {
        parts.push(`上游观测 ${formatLocalDateTime(healthState.data.observed_at_ms)}`);
      }
      if (concState.updatedAtMs && concState.updatedAtMs !== healthState.updatedAtMs) {
        parts.push(`并发更新 ${formatLocalDateTime(concState.updatedAtMs)}`);
      }
      metaEl.textContent = parts.length > 0 ? parts.join("  |  ") : (state.isLoading ? "加载中…" : "暂无更新时间");
    }

    // Errors (preserve last successful data visible underneath)
    setAlert(
      byId("health-error"),
      healthState.error
        ? healthState.data
          ? `服务健康获取失败：${healthState.error}（当前保留上次成功数据）`
          : `服务健康获取失败：${healthState.error}`
        : null
    );
    setAlert(
      byId("concurrency-error"),
      concState.error
        ? concState.data
          ? `并发状态获取失败：${concState.error}（当前保留上次成功数据）`
          : `并发状态获取失败：${concState.error}`
        : null
    );

    // Health summary metrics
    const hData = healthState.data;
    const versionEl = byId("health-version");
    const uptimeEl = byId("health-uptime");
    const availEl = byId("health-available");
    const totalCredsEl = byId("health-total-creds");
    const degradedEl = byId("health-degraded");
    const degradedDetailEl = byId("health-degraded-detail");

    if (hData) {
      if (versionEl) versionEl.textContent = hData.version ? String(hData.version) : "未知版本";
      if (uptimeEl) uptimeEl.textContent = `运行时间 ${formatDurationSeconds(hData.uptime_seconds)}`;

      const counts = hData.counts || {};
      const total = toFiniteNum(counts.credentials);
      const available = toFiniteNum(counts.available);
      const cooldown = toFiniteNum(counts.cooldown);
      const blacklisted = toFiniteNum(counts.blacklisted);

      if (availEl) {
        availEl.textContent = total !== null && available !== null
          ? `${formatInt(available)} / ${formatInt(total)}`
          : formatInt(available);
      }
      if (totalCredsEl) {
        totalCredsEl.textContent = total !== null ? `总凭证 ${formatInt(total)}` : "总凭证 —";
      }

      const degradedSum = (cooldown || 0) + (blacklisted || 0);
      if (degradedEl) {
        degradedEl.textContent = cooldown === null && blacklisted === null ? "—" : formatInt(degradedSum);
      }
      if (degradedDetailEl) {
        degradedDetailEl.textContent = `冷却 ${formatInt(cooldown)} / 拉黑 ${formatInt(blacklisted)}`;
      }
    } else {
      if (versionEl) versionEl.textContent = "—";
      if (uptimeEl) uptimeEl.textContent = "运行时间 —";
      if (availEl) availEl.textContent = "—";
      if (totalCredsEl) totalCredsEl.textContent = "总凭证 —";
      if (degradedEl) degradedEl.textContent = "—";
      if (degradedDetailEl) degradedDetailEl.textContent = "冷却 — / 拉黑 —";
    }

    // Concurrency tile
    const cData = concState.data;
    const concReadingEl = byId("concurrency-reading");
    const concSubEl = byId("concurrency-sub");
    if (cData) {
      const current = toFiniteNum(cData.current);
      const limit = toFiniteNum(cData.limit);
      const unlimited = limit !== null && limit <= 0;
      if (concReadingEl) {
        concReadingEl.textContent = unlimited
          ? `${formatInt(current)} / 无限制`
          : `${formatInt(current)} / ${formatInt(limit)}`;
      }
      if (concSubEl) {
        if (unlimited) {
          concSubEl.textContent = "并发上限未限制";
        } else if (current !== null && limit !== null && limit > 0) {
          concSubEl.textContent = `占用率 ${formatPercent(current / limit)}`;
        } else {
          concSubEl.textContent = "实时并发计数";
        }
      }
    } else {
      if (concReadingEl) concReadingEl.textContent = "—";
      if (concSubEl) concSubEl.textContent = concState.error ? "并发暂不可用" : "等待并发数据";
    }

    // Groups table
    const groups = hData && Array.isArray(hData.groups) ? hData.groups : [];
    const groupsCountEl = byId("health-groups-count");
    const groupsEmptyEl = byId("health-groups-empty");
    const groupsScrollEl = byId("health-groups-scroll");
    const groupsBodyEl = byId("health-groups-body");

    if (groupsCountEl) groupsCountEl.textContent = `${groups.length} 个分组`;
    clearChildren(groupsBodyEl);

    if (!hData) {
      if (groupsEmptyEl) {
        groupsEmptyEl.textContent = healthState.error ? "暂无可用分组状态" : "正在加载分组状态…";
        groupsEmptyEl.hidden = false;
      }
      if (groupsScrollEl) groupsScrollEl.hidden = true;
      return;
    }

    if (groups.length === 0) {
      if (groupsEmptyEl) {
        groupsEmptyEl.textContent = "暂无分组数据";
        groupsEmptyEl.hidden = false;
      }
      if (groupsScrollEl) groupsScrollEl.hidden = true;
      return;
    }

    if (groupsEmptyEl) groupsEmptyEl.hidden = true;
    if (groupsScrollEl) groupsScrollEl.hidden = false;

    for (const grp of groups) {
      if (!grp || typeof grp !== "object") continue;
      const gCounts = grp.counts || {};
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
        createEl("td", { className: "num" + (toFiniteNum(gCounts.cooldown) > 0 ? " text-warn" : ""), text: formatInt(gCounts.cooldown) }),
        createEl("td", { className: "num" + (toFiniteNum(gCounts.model_cooldown) > 0 ? " text-warn" : ""), text: formatInt(gCounts.model_cooldown) }),
        createEl("td", { className: "num" + (toFiniteNum(gCounts.blacklisted) > 0 ? " text-bad" : ""), text: formatInt(gCounts.blacklisted) }),
      ]);
      groupsBodyEl.appendChild(tr);
    }
  }

  function renderUsageSection() {
    expireCalendarCache(state.range);
    const activeRange = state.range;
    const usageState = state.usageByRange[activeRange];
    const sectionEl = byId("section-usage");

    if (sectionEl) {
      sectionEl.setAttribute("aria-busy", String(state.isLoading && !usageState.data));
    }

    updateRangeControls();

    const metaEl = byId("usage-meta");
    if (metaEl) {
      const parts = [];
      if (usageState.updatedAtMs) {
        parts.push(`更新 ${formatLocalDateTime(usageState.updatedAtMs)}`);
      }
      if (usageState.data && toFiniteNum(usageState.data.observed_at_ms)) {
        parts.push(`上游观测 ${formatLocalDateTime(usageState.data.observed_at_ms)}`);
      }
      metaEl.textContent = parts.length > 0 ? parts.join("  |  ") : (state.isLoading ? "加载中…" : "暂无更新时间");
    }

    setAlert(
      byId("usage-error"),
      usageState.error
        ? usageState.data
          ? `${rangeLabel(activeRange)}用量获取失败：${usageState.error}（当前保留该范围上次成功数据）`
          : `${rangeLabel(activeRange)}用量获取失败：${usageState.error}`
        : null
    );

    const data = usageState.data;
    const summary = data && data.summary && typeof data.summary === "object" ? data.summary : null;

    const reqEl = byId("usage-requests");
    const reqSubEl = byId("usage-requests-sub");
    const rateEl = byId("usage-success-rate");
    const rateSubEl = byId("usage-success-sub");
    const tokEl = byId("usage-total-tokens");
    const tokSubEl = byId("usage-tokens-sub");
    const costEl = byId("usage-cost");
    const winLabelEl = byId("usage-window-label");

    if (summary) {
      const reqCount = toFiniteNum(summary.request_count);
      const okCount = toFiniteNum(summary.success_count);
      const failCount = toFiniteNum(summary.failure_count);

      if (reqEl) reqEl.textContent = formatInt(reqCount);
      if (reqSubEl) reqSubEl.textContent = `成功 ${formatInt(okCount)} / 失败 ${formatInt(failCount)}`;

      if (reqCount !== null && reqCount > 0 && okCount !== null) {
        const rate = Math.max(0, Math.min(1, okCount / reqCount));
        if (rateEl) rateEl.textContent = formatPercent(rate);
        if (rateSubEl) rateSubEl.textContent = failCount > 0 ? `失败请求 ${formatInt(failCount)} 次` : "无失败请求";
      } else {
        if (rateEl) rateEl.textContent = "暂无";
        if (rateSubEl) rateSubEl.textContent = "无请求记录，成功率不可用";
      }

      if (tokEl) tokEl.textContent = formatCompactInt(summary.total_tokens);
      if (tokSubEl) {
        tokSubEl.textContent = `输入 ${formatCompactInt(summary.input_tokens)} / 缓存读取 ${formatCompactInt(summary.cache_read_tokens)}`;
      }

      if (costEl) costEl.textContent = formatUsdFromNano(summary.estimated_cost_nano_usd);
    } else {
      if (reqEl) reqEl.textContent = "—";
      if (reqSubEl) reqSubEl.textContent = "成功 — / 失败 —";
      if (rateEl) rateEl.textContent = "—";
      if (rateSubEl) rateSubEl.textContent = usageState.error ? "用量数据不可用" : "等待用量数据";
      if (tokEl) tokEl.textContent = "—";
      if (tokSubEl) tokSubEl.textContent = "输入 — / 缓存读取 —";
      if (costEl) costEl.textContent = "—";
    }

    const granularity = data && data.granularity ? String(data.granularity) : "";

    if (winLabelEl) {
      if (data && toFiniteNum(data.from_ms) && toFiniteNum(data.to_ms)) {
        const granLabel = formatGranularityLabel(granularity);
        const gran = granLabel ? `（粒度：${granLabel}）` : "";
        winLabelEl.textContent = `${formatLocalShortTime(data.from_ms)} 至 ${formatLocalShortTime(data.to_ms)}${gran}`;
      } else {
        winLabelEl.textContent = rangeLabel(activeRange);
      }
    }

    // Series chart & bucket alternative table
    const series = data && Array.isArray(data.series) ? data.series : [];
    state.chart.series = series;
    state.chart.range = activeRange;
    state.chart.granularity = granularity;
    state.chart.hoveredIndex = -1;
    state.chart.focusedIndex = -1;
    renderTrendChart();
    renderBucketTable(series, activeRange, granularity);

    // Rankings
    const rankings = data && data.rankings && typeof data.rankings === "object" ? data.rankings : null;
    renderRankings(rankings, Boolean(data), Boolean(usageState.error));
    renderModelRoutes(usageState);
  }

  function renderModelRoutes({ data, error }) {
    const routes = data?.model_routes;
    const groups = byId("route-groups");
    const empty = byId("routes-empty");
    const meta = byId("routes-meta");
    clearChildren(groups);
    meta.textContent = "";
    byId("model-routes").hidden = !routes?.length;
    empty.hidden = Boolean(routes?.length);
    if (!routes?.length) {
      if (!data && state.isLoading && !error) empty.textContent = "正在加载模型路由…";
      else empty.textContent = routes ? "所选时段暂无有效路由样本" : "模型路由暂时无法获取";
      return;
    }

    const targets = new Map();
    let total = 0;
    for (const route of routes) {
      const name = route.upstream_model;
      if (!targets.has(name)) targets.set(name, { name, count: 0, sources: [] });
      const target = targets.get(name);
      target.sources.push(route);
      target.count += route.request_count;
      total += route.request_count;
    }
    meta.textContent = (error ? "更新失败，保留上次数据 · " : "") + `最近 ${total} 条有效样本 · 占全部样本比例`;

    for (const target of [...targets.values()].sort((a, b) => b.count - a.count)) {
      const sources = createEl("div", { className: "route-sources" });
      const lines = document.createElementNS("http://www.w3.org/2000/svg", "svg");
      lines.setAttribute("aria-hidden", "true");
      lines.setAttribute("preserveAspectRatio", "none");
      lines.setAttribute("viewBox", `0 0 100 ${target.sources.length * 2}`);
      target.sources.sort((a, b) => b.request_count - a.request_count);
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

  function renderBucketTable(series, range, granularity) {
    const tbody = byId("usage-buckets-body");
    if (!tbody) return;
    clearChildren(tbody);

    if (!series || series.length === 0) {
      tbody.appendChild(
        createEl("tr", null, [
          createEl("td", { attrs: { colspan: "4" }, text: "暂无分桶数据" }),
        ])
      );
      return;
    }

    for (const b of series) {
      if (!b || typeof b !== "object") continue;
      const total = toFiniteNum(b.request_count) || 0;
      const fail = toFiniteNum(b.failure_count) || 0;
      const rateText = total > 0 ? formatPercent(Math.max(0, total - fail) / total) : "暂无";

      tbody.appendChild(
        createEl("tr", null, [
          createEl("th", {
            attrs: { scope: "row" },
            className: "col-sticky measured",
            text: formatBucketSpan(b.bucket_start_ms, b.bucket_end_ms, range, granularity),
          }),
          createEl("td", { className: "num", text: formatInt(total) }),
          createEl("td", { className: "num" + (fail > 0 ? " text-bad" : ""), text: formatInt(fail) }),
          createEl("td", { className: "num", text: rateText }),
        ])
      );
    }
  }

  function renderRankings(rankings, hasUsageData, hasError) {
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
      clearChildren(bodyEl);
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

      const expanded = Boolean(state.expandedRankTabs[key]);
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
    renderModelCacheRates();
  }

  function formatCredentialWeight(cred) {
    const wMin = toFiniteNum(cred.weight_min);
    const wMax = toFiniteNum(cred.weight_max);
    if (wMin !== null && wMax !== null && wMin !== wMax) {
      return `${formatInt(wMin)}–${formatInt(wMax)}`;
    }
    const w = toFiniteNum(cred.weight);
    return w !== null ? formatInt(w) : "—";
  }

  function formatThresholdInput(value) {
    const n = toFiniteNum(value);
    if (n === null || n < 0) return "100";
    const rounded = Math.round(n * 100) / 100;
    return String(Object.is(rounded, -0) ? 0 : rounded);
  }

  function renderFastModeBadge(fastMode) {
    const badgeEl = byId("quota-fast-mode-badge");
    if (!badgeEl) return;
    if (!fastMode || typeof fastMode !== "object") {
      badgeEl.hidden = true;
      badgeEl.textContent = "";
      badgeEl.removeAttribute("title");
      return;
    }
    const stateMap = {
      on: { label: "Fast 模式：已开启", tone: "ok" },
      off: { label: "Fast 模式：已关闭", tone: "neutral" },
      partial: { label: "Fast 模式：部分开启", tone: "warn" },
    };
    const meta = stateMap[fastMode.state] || { label: "Fast 模式：状态未知", tone: "warn" };
    const totalSafe = toFiniteNum(fastMode.total_safe_usd);
    const threshold = toFiniteNum(fastMode.threshold_usd);
    const thresholdText = threshold !== null ? formatUsdFixed2(threshold) : "$100.00";
    const credits = toFiniteNum(fastMode.total_reset_credits);
    let policyNote = `策略：安全额度自动（阈值 ${thresholdText}）`;
    if (fastMode.mode === "reset_credits") {
      policyNote = `策略：重置卡自动（至少 ${fastMode.reset_credit_threshold} 张）`;
    } else if (fastMode.mode === "always_on") {
      policyNote = "策略：始终开启";
    } else if (fastMode.mode === "always_off") {
      policyNote = "策略：始终关闭";
    }
    badgeEl.className = `badge badge--${meta.tone} measured`;
    const safeText = totalSafe !== null ? formatUsdFixed2(totalSafe) : "";
    const safeNote = safeText ? ` · 总安全额度 ${safeText}` : "";
    const creditNote = credits === null ? "未知" : `${credits} 张`;
    badgeEl.textContent = `${meta.label}${safeNote} · 可用重置卡 ${creditNote}`;
    const quotaNote = safeText ? `（总剩余安全额度 ${safeText}）` : "";
    badgeEl.title = `luna/terra/sol/astra 系列 · ${policyNote}${quotaNote} · 关闭时删除请求中的 service_tier`;
    badgeEl.hidden = false;
  }

  function updateFastModePresetStates(disabled) {
    const controlsEl = byId("quota-fast-mode-controls");
    if (!controlsEl) return;
    const raw = String(state.fastModeForm.threshold || "").trim();
    const inputNum = raw !== "" ? toFiniteNum(raw) : null;
    const normalizedInput = inputNum !== null && inputNum >= 0 ? Math.round(inputNum * 100) / 100 : null;
    for (const btn of controlsEl.querySelectorAll("[data-fast-threshold]")) {
      const presetVal = toFiniteNum(btn.dataset.fastThreshold);
      const pressed = normalizedInput !== null && presetVal !== null && normalizedInput === presetVal;
      btn.setAttribute("aria-pressed", String(pressed));
      btn.disabled = disabled;
    }
  }

  function setControlHint(hintEl, writable, dirty) {
    if (!hintEl) return;
    if (!writable) {
      hintEl.textContent = "只读模式（AUTO_WEIGHT_ENABLED=false）";
      hintEl.dataset.state = "readonly";
      hintEl.hidden = false;
    } else if (dirty) {
      hintEl.textContent = "未应用";
      hintEl.dataset.state = "dirty";
      hintEl.hidden = false;
    } else {
      hintEl.textContent = "";
      delete hintEl.dataset.state;
      hintEl.hidden = true;
    }
  }

  function renderFastModeControls(fastMode) {
    const controlsEl = byId("quota-fast-mode-controls");
    if (!controlsEl) return;
    if (!fastMode || typeof fastMode !== "object") {
      controlsEl.hidden = true;
      return;
    }
    if (!state.fastModeForm.dirty && !state.fastModeForm.saving) {
      if (["auto", "reset_credits", "always_on", "always_off"].includes(fastMode.mode)) {
        state.fastModeForm.mode = fastMode.mode;
        state.fastModeForm.creditThreshold = String(fastMode.reset_credit_threshold ?? 1);
      }
      if (toFiniteNum(fastMode.threshold_usd) !== null) {
        state.fastModeForm.threshold = formatThresholdInput(fastMode.threshold_usd);
      }
    }

    const writable = fastMode.writable !== false;
    const disabled = !writable || state.fastModeForm.saving;
    const selectedMode = state.fastModeForm.mode;

    for (const btn of controlsEl.querySelectorAll("[data-fast-mode]")) {
      btn.setAttribute("aria-pressed", String(btn.dataset.fastMode === selectedMode));
      btn.disabled = disabled;
    }

    const thresholdGroupEl = byId("fast-mode-threshold-group");
    const thresholdInputEl = byId("fast-mode-threshold-input");
    const applyBtnEl = byId("fast-mode-apply-btn");
    const hintEl = byId("fast-mode-control-hint");

    if (thresholdGroupEl) {
      thresholdGroupEl.hidden = selectedMode !== "auto";
    }
    if (thresholdInputEl) {
      if (thresholdInputEl.value !== state.fastModeForm.threshold) {
        thresholdInputEl.value = state.fastModeForm.threshold;
      }
      thresholdInputEl.disabled = disabled || selectedMode !== "auto";
    }
    updateFastModePresetStates(disabled || selectedMode !== "auto");
    const creditInput = byId("fast-mode-credit-input");
    byId("fast-mode-credit-group").hidden = selectedMode !== "reset_credits";
    creditInput.disabled = disabled || selectedMode !== "reset_credits";
    creditInput.value = state.fastModeForm.creditThreshold;

    if (applyBtnEl) {
      applyBtnEl.disabled = disabled;
      applyBtnEl.textContent = state.fastModeForm.saving ? "应用中…" : "应用";
    }
    setControlHint(hintEl, writable, state.fastModeForm.dirty);
    controlsEl.hidden = false;
  }

  function computeResetCreditMode(quotaEnabled, expiryEnabled) {
    if (quotaEnabled && expiryEnabled) return "either";
    if (quotaEnabled) return "quota";
    if (expiryEnabled) return "expiry";
    return "manual";
  }

  function formatResetCreditWindowLabel(windowValue) {
    if (windowValue === "five_hour") return "5 小时额度";
    if (windowValue === "both") return "任一额度";
    return "周额度";
  }

  function formatFastStrategyBrief(fastMode) {
    if (!fastMode || typeof fastMode !== "object") return "";
    if (fastMode.mode === "reset_credits") {
      return `Fast：重置卡自动（≥ ${fastMode.reset_credit_threshold ?? 1} 张）`;
    }
    if (fastMode.mode === "always_on") return "Fast：始终开启";
    if (fastMode.mode === "always_off") return "Fast：始终关闭";
    const threshold = toFiniteNum(fastMode.threshold_usd);
    return `Fast：安全额度自动（${threshold !== null ? formatUsdFixed2(threshold) : "$100.00"}）`;
  }

  function formatResetCreditBrief(policy) {
    if (!policy || typeof policy !== "object") return "";
    const mode = policy.mode;
    const pausedSuffix = policy.writable === false ? "（已暂停，只读）" : "";
    if (mode === "quota") {
      return `重置卡：自动（${formatResetCreditWindowLabel(policy.window)} ≤ ${policy.percent ?? 1}%）${pausedSuffix}`;
    }
    if (mode === "expiry") {
      return `重置卡：自动（到期前 ${policy.minutes ?? 10} 分钟）${pausedSuffix}`;
    }
    if (mode === "either") {
      return `重置卡：自动（${formatResetCreditWindowLabel(policy.window)} ≤ ${policy.percent ?? 1}% / 到期前 ${policy.minutes ?? 10} 分钟）${pausedSuffix}`;
    }
    return "重置卡：手动";
  }

  function renderStrategyAccordionSummary(fastMode, resetPolicy) {
    const accordionEl = byId("quota-strategy-accordion");
    const summaryEl = byId("quota-strategy-summary");
    if (!accordionEl) return;
    const hasFast = Boolean(fastMode && typeof fastMode === "object");
    const hasReset = Boolean(resetPolicy && typeof resetPolicy === "object");
    accordionEl.hidden = !hasFast && !hasReset;
    if (!summaryEl) return;
    const parts = [];
    const fastBrief = formatFastStrategyBrief(fastMode);
    if (fastBrief) parts.push(fastBrief);
    const resetBrief = formatResetCreditBrief(resetPolicy);
    if (resetBrief) parts.push(resetBrief);
    summaryEl.textContent = parts.length > 0 ? parts.join(" · ") : "等待配置";
  }

  function renderResetCreditControls(policy) {
    const controlsEl = byId("quota-reset-credit-controls");
    if (!controlsEl) return;
    if (!policy || typeof policy !== "object") {
      controlsEl.hidden = true;
      return;
    }
    if (!state.resetCreditForm.dirty && !state.resetCreditForm.saving) {
      const mode = policy.mode;
      state.resetCreditForm.quotaEnabled = mode === "quota" || mode === "either";
      state.resetCreditForm.expiryEnabled = mode === "expiry" || mode === "either";
      state.resetCreditForm.window = ["weekly", "five_hour", "both"].includes(policy.window) ? policy.window : "weekly";
      state.resetCreditForm.percent = String(toFiniteNum(policy.percent) ?? 1);
      state.resetCreditForm.guardMinutes = String(toFiniteNum(policy.weekly_reset_guard_minutes) ?? 180);
      state.resetCreditForm.minutes = String(toFiniteNum(policy.minutes) ?? 10);
    }

    const writable = policy.writable !== false;
    const disabled = !writable || state.resetCreditForm.saving;
    const quotaEnabled = state.resetCreditForm.quotaEnabled;
    const expiryEnabled = state.resetCreditForm.expiryEnabled;
    const isAuto = quotaEnabled || expiryEnabled;

    for (const item of controlsEl.querySelectorAll("[data-reset-mode-indicator]")) {
      const active = (item.dataset.resetModeIndicator === "auto") === isAuto;
      item.dataset.active = String(active);
    }
    const modeStatusEl = byId("reset-credit-mode-status");
    if (modeStatusEl) {
      modeStatusEl.textContent = isAuto ? "当前模式：自动" : "当前模式：手动";
    }

    const quotaToggleEl = byId("reset-credit-quota-toggle");
    const expiryToggleEl = byId("reset-credit-expiry-toggle");
    const quotaFieldsEl = byId("reset-credit-quota-fields");
    const expiryFieldsEl = byId("reset-credit-expiry-fields");
    const guardInputEl = byId("reset-credit-guard-input");
    const percentInputEl = byId("reset-credit-percent-input");
    const minutesInputEl = byId("reset-credit-minutes-input");
    const applyBtnEl = byId("reset-credit-apply-btn");
    const hintEl = byId("reset-credit-control-hint");

    if (quotaToggleEl) {
      quotaToggleEl.checked = quotaEnabled;
      quotaToggleEl.disabled = disabled;
    }
    if (expiryToggleEl) {
      expiryToggleEl.checked = expiryEnabled;
      expiryToggleEl.disabled = disabled;
    }
    if (quotaFieldsEl) {
      quotaFieldsEl.hidden = !quotaEnabled;
    }
    if (expiryFieldsEl) {
      expiryFieldsEl.hidden = !expiryEnabled;
    }
    for (const btn of controlsEl.querySelectorAll("[data-reset-window]")) {
      btn.setAttribute("aria-pressed", String(btn.dataset.resetWindow === state.resetCreditForm.window));
      btn.disabled = disabled || !quotaEnabled;
    }
    if (percentInputEl) {
      if (percentInputEl.value !== state.resetCreditForm.percent) {
        percentInputEl.value = state.resetCreditForm.percent;
      }
      percentInputEl.disabled = disabled || !quotaEnabled;
    }
    if (guardInputEl) {
      if (guardInputEl.value !== state.resetCreditForm.guardMinutes) {
        guardInputEl.value = state.resetCreditForm.guardMinutes;
      }
      guardInputEl.disabled = disabled || !quotaEnabled;
    }
    if (minutesInputEl) {
      if (minutesInputEl.value !== state.resetCreditForm.minutes) {
        minutesInputEl.value = state.resetCreditForm.minutes;
      }
      minutesInputEl.disabled = disabled || !expiryEnabled;
    }
    if (applyBtnEl) {
      applyBtnEl.disabled = disabled;
      applyBtnEl.textContent = state.resetCreditForm.saving ? "应用中…" : "应用";
    }
    setControlHint(hintEl, writable, state.resetCreditForm.dirty);
    controlsEl.hidden = false;
  }

  function renderQuotaSection() {
    const quotaState = state.sections.quota;
    const sectionEl = byId("section-quota");
    const countBadgeEl = byId("quota-count-badge");
    const metaEl = byId("quota-meta");
    const emptyEl = byId("quota-empty");
    const listEl = byId("quota-list");

    if (sectionEl) {
      sectionEl.setAttribute("aria-busy", String(state.isLoading && !quotaState.data));
    }

    setAlert(
      byId("quota-error"),
      quotaState.error
        ? quotaState.data
          ? `订阅额度获取失败：${quotaState.error}（当前保留上次成功数据）`
          : `订阅额度获取失败：${quotaState.error}`
        : null
    );
    const wa = state.weightAdjust;
    setAlert(
      byId("quota-weight-error"),
      wa && wa.error ? `自动调权异常：${wa.error}` : null
    );

    const data = quotaState.data;
    const fm = data && data.fast_mode && typeof data.fast_mode === "object" ? data.fast_mode : null;
    const rc = state.resetCreditPolicy && typeof state.resetCreditPolicy === "object" ? state.resetCreditPolicy : null;
    renderFastModeBadge(fm);
    renderFastModeControls(fm);
    renderResetCreditControls(rc);
    renderStrategyAccordionSummary(fm, rc);
    const fmErrors = [];
    if (fm && fm.error) {
      fmErrors.push(String(fm.error));
    }
    const syncErr = state.fastModeForm.syncError;
    if (syncErr) {
      fmErrors.push(syncErr);
    }
    if (wa && wa.fast_mode_error) {
      const waMsg = `自动切换 Fast 模式异常：${wa.fast_mode_error}`;
      if (syncErr !== wa.fast_mode_error && syncErr !== waMsg) {
        fmErrors.push(waMsg);
      }
    }
    setAlert(
      byId("quota-fast-mode-error"),
      fmErrors.length > 0 ? fmErrors.join("；") : null
    );
    const rcErrors = [];
    const rcSyncErr = state.resetCreditForm.syncError;
    if (rcSyncErr) {
      rcErrors.push(rcSyncErr);
    }
    if (rc && rc.error) {
      const rcBgMsg = `自动使用重置卡异常：${rc.error}`;
      if (rcSyncErr !== rc.error && rcSyncErr !== rcBgMsg) {
        rcErrors.push(rcBgMsg);
      }
    }
    setAlert(
      byId("quota-reset-credit-error"),
      rcErrors.length > 0 ? rcErrors.join("；") : null
    );
    const items = data && Array.isArray(data.items) ? data.items : [];

    if (countBadgeEl) countBadgeEl.textContent = `${items.length} 项`;
    if (metaEl) {
      const parts = [];
      if (quotaState.updatedAtMs) {
        parts.push(`更新 ${formatLocalDateTime(quotaState.updatedAtMs)}`);
      }
      if (data && toFiniteNum(data.observed_at_ms)) {
        parts.push(`上游观测 ${formatLocalDateTime(data.observed_at_ms)}`);
      }
      if (wa && wa.enabled) {
        if (toFiniteNum(wa.last_run_at_ms)) {
          parts.push(`调权 ${formatLocalDateTime(wa.last_run_at_ms)}`);
        } else {
          parts.push("自动调权已启用");
        }
      }
      metaEl.textContent = parts.length > 0 ? parts.join("  |  ") : (state.isLoading ? "加载中…" : "暂无更新时间");
    }

    clearChildren(listEl);

    if (!data) {
      if (emptyEl) {
        emptyEl.textContent = quotaState.error ? "暂无可用订阅额度数据" : "正在加载订阅额度…";
        emptyEl.hidden = false;
      }
      if (listEl) listEl.hidden = true;
      return;
    }

    if (items.length === 0) {
      if (emptyEl) {
        emptyEl.textContent = "暂无订阅额度记录";
        emptyEl.hidden = false;
      }
      if (listEl) listEl.hidden = true;
      return;
    }

    if (emptyEl) emptyEl.hidden = true;
    if (listEl) listEl.hidden = false;

    const nowMs = Date.now();

    for (const item of items) {
      if (!item || typeof item !== "object") continue;

      const cred = item.credential && typeof item.credential === "object" ? item.credential : {};
      const obs = cred.observation && typeof cred.observation === "object" ? cred.observation : {};
      const snap = obs.snapshot && typeof obs.snapshot === "object" ? obs.snapshot : null;
      const planSummary = snap && snap.plan_summary && typeof snap.plan_summary === "object" ? snap.plan_summary : null;
      const windows = snap && Array.isArray(snap.quota_windows) ? snap.quota_windows : [];

      const credId = cred.credential_id != null && cred.credential_id !== "" ? String(cred.credential_id) : "—";
      const accountName = cred.display_name || `#${credId}`;
      const channelName = item.channel_name ? String(item.channel_name) : "未命名渠道";
      const planName = planSummary && planSummary.name ? String(planSummary.name) : "未识别套餐";
      const statusBadge = mapStatusBadge(cred.effective_status);

      const groupCount = toFiniteNum(item.group_count);
      const availGroupCount = toFiniteNum(item.available_group_count);
      const groupRatioText = groupCount !== null
        ? `${formatInt(availGroupCount)} / ${formatInt(groupCount)}`
        : "—";

      const obsTimeMs = toFiniteNum(obs.observed_at_ms) || toFiniteNum(data.observed_at_ms);

      const badges = [
        createEl("span", { className: `badge badge--${statusBadge.tone}`, text: statusBadge.text }),
      ];
      if (obs.state && String(obs.state).toLowerCase() !== "ok") {
        badges.push(createEl("span", { className: "badge badge--neutral", text: `观测：${String(obs.state)}` }));
      }

      const metaList = createEl("dl", { className: "quota-meta-list" }, [
        createEl("div", { className: "quota-meta-pair" }, [
          createEl("dt", { text: "套餐" }),
          createEl("dd", { text: planName }),
        ]),
        createEl("div", { className: "quota-meta-pair" }, [
          createEl("dt", { text: "可用分组" }),
          createEl("dd", { className: "measured", text: groupRatioText }),
        ]),
        createEl("div", { className: "quota-meta-pair" }, [
          createEl("dt", { text: "当前权重" }),
          createEl("dd", { className: "measured", text: formatCredentialWeight(cred) }),
        ]),
        createEl("div", { className: "quota-meta-pair" }, [
          createEl("dt", { text: "上游观测" }),
          createEl("dd", { className: "measured", text: obsTimeMs ? formatLocalDateTime(obsTimeMs) : "—" }),
        ]),
      ]);

      const windowsContainer = createEl("div", { className: "quota-windows" });
      if (windows.length === 0) {
        const emptyWinText = obs.state && String(obs.state).toLowerCase() !== "ok"
          ? `暂无额度窗口快照（观测状态：${String(obs.state)}）`
          : "暂无额度窗口快照";
        windowsContainer.appendChild(createEl("p", { className: "quota-empty-windows", text: emptyWinText }));
      } else {
        for (const win of windows) {
          if (!win || typeof win !== "object") continue;
          windowsContainer.appendChild(buildQuotaWindowNode(win, nowMs));
        }
      }

      const card = createEl("article", { className: "quota-item" }, [
        createEl("div", { className: "quota-item-header" }, [
          createEl("div", { className: "quota-identity" }, [
            createEl("h3", { className: "quota-account measured", text: `订阅账号 ${accountName}` }),
            createEl("p", { className: "quota-channel", text: `渠道：${channelName}` }),
          ]),
          createEl("div", { className: "quota-badges" }, badges),
        ]),
        metaList,
        windowsContainer,
      ]);

      listEl.appendChild(card);
    }
  }

  function isWeeklyQuotaWindow(win) {
    if (!win || typeof win !== "object") return false;
    const secs = toFiniteNum(win.window_seconds);
    if (secs === 604800) return true;
    const descriptor = `${win.id || ""} ${win.label || ""}`;
    return /(?:^|[^a-z0-9])7d(?:[^a-z0-9]|$)/i.test(descriptor) || /7\s*天/.test(descriptor);
  }

  function buildQuotaStatCell(label, valueText, extraClass) {
    const isUnavailable = valueText === "暂无";
    return createEl("div", { className: extraClass ? `quota-stat ${extraClass}` : "quota-stat" }, [
      createEl("span", { className: "quota-stat-label", text: label }),
      createEl("span", {
        className: isUnavailable ? "quota-stat-value measured quota-stat-value--unavailable" : "quota-stat-value measured",
        text: valueText,
        attrs: { title: valueText },
      }),
    ]);
  }

  function buildQuotaWindowNode(win, nowMs) {
    const unit = win.unit ? String(win.unit) : "";
    const durText = formatWindowDuration(win.window_seconds);
    const baseLabel = win.label
      ? String(win.label)
      : (durText || (win.scope ? String(win.scope) : (win.id ? String(win.id) : "额度窗口")));

    let titleText = baseLabel;
    if (durText && !baseLabel.includes(durText) && !(win.window_seconds === 18000 && /5h/i.test(baseLabel)) && !(win.window_seconds === 604800 && /7d/i.test(baseLabel))) {
      titleText = `${baseLabel}（${durText}）`;
    }
    if (win.scope && !titleText.toLowerCase().includes(String(win.scope).toLowerCase())) {
      titleText = `${titleText} [${String(win.scope)}]`;
    }

    // Utilization ratio 0..1 (fallback to used/limit only if both are finite upstream numbers)
    let ratio = toFiniteNum(win.utilization);
    const usedNum = toFiniteNum(win.used);
    const limitNum = toFiniteNum(win.limit);
    const remainingNum = toFiniteNum(win.remaining);

    if (ratio === null && usedNum !== null && limitNum !== null && limitNum > 0) {
      ratio = usedNum / limitNum;
    }

    let pctText = "—";
    let progressClass = "quota-progress quota-progress--unknown";
    let progressVal = 0;

    if (ratio !== null) {
      const clamped = Math.max(0, Math.min(1, ratio));
      progressVal = clamped;
      pctText = formatPercent(ratio);
      if (ratio >= 0.9) {
        progressClass = "quota-progress quota-progress--crit";
      } else if (ratio >= 0.7) {
        progressClass = "quota-progress quota-progress--warn";
      } else {
        progressClass = "quota-progress";
      }
    }

    const usedAmountUsd = toFiniteNum(win.used_amount_usd);
    const estimatedLimitUsd = toFiniteNum(win.estimated_limit_usd);
    const safeLevelPercent = toFiniteNum(win.safe_level_percent);
    const safeAmountUsd = toFiniteNum(win.safe_amount_usd);
    const aheadAmountUsd = toFiniteNum(win.ahead_amount_usd);

    const limitLabel = isWeeklyQuotaWindow(win) ? "预估周额度" : "预估额度";
    const isOverSafeLine = Boolean(
      (aheadAmountUsd !== null && aheadAmountUsd > 0) ||
      (ratio !== null && safeLevelPercent !== null && (ratio * 100) > safeLevelPercent) ||
      (safeAmountUsd !== null && safeAmountUsd < 0)
    );

    const safeLabel = isOverSafeLine ? "超出安全额度" : "安全额度";
    const safeValueText = isOverSafeLine
      ? formatUsdFixed2(
          aheadAmountUsd !== null
            ? aheadAmountUsd
            : (safeAmountUsd !== null && safeAmountUsd < 0 ? Math.abs(safeAmountUsd) : null)
        )
      : formatUsdFixed2(safeAmountUsd);
    const safeCellClass = isOverSafeLine
      ? "quota-stat--over"
      : (safeAmountUsd !== null ? "quota-stat--safe" : "");

    const detailParts = [];
    const usedFmt = formatRawUnitValue(usedNum, unit);
    const limitFmt = formatRawUnitValue(limitNum, unit);
    const remFmt = formatRawUnitValue(remainingNum, unit);

    if (usedFmt !== null && limitFmt !== null) {
      detailParts.push(`已用 ${usedFmt} / ${limitFmt}`);
    } else if (usedFmt !== null) {
      detailParts.push(`已用 ${usedFmt}`);
    }
    if (remFmt !== null) {
      detailParts.push(`剩余 ${remFmt}`);
    }
    if (win.state && String(win.state).toLowerCase() !== "ok") {
      detailParts.push(`状态 ${String(win.state)}`);
    }

    const resetMs = toFiniteNum(win.reset_at_ms);
    const countdownEl = createEl("span", {
      className: "quota-countdown measured",
      text: formatResetCountdown(resetMs, nowMs),
      dataset: resetMs && resetMs > 0 ? { resetAtMs: String(Math.round(resetMs)) } : null,
    });

    const progressAttrs = {
      max: "1",
      value: String(progressVal),
      "aria-label": `${titleText} 已使用 ${pctText}`,
    };
    const progress = createEl("div", { className: "quota-progress-track" }, [
      createEl("progress", { className: progressClass, attrs: progressAttrs }),
    ]);
    if (safeLevelPercent !== null) {
      const marker = createEl("span", {
        className: "quota-safety-marker",
        attrs: { "aria-hidden": "true", title: `安全线 ${formatSafeLevelPercent(safeLevelPercent)}` },
      });
      marker.style.setProperty("--safety-position", `${Math.max(0, Math.min(100, safeLevelPercent))}%`);
      progress.appendChild(marker);
    }

    const titleGroupChildren = [
      createEl("span", { className: "quota-window-label", text: titleText }),
    ];

    const metricsGrid = createEl("div", { className: "quota-window-metrics" }, [
      buildQuotaStatCell("已用金额", formatUsdFixed2(usedAmountUsd), "quota-stat--primary"),
      buildQuotaStatCell(limitLabel, formatUsdFixed2(estimatedLimitUsd), "quota-stat--primary"),
      buildQuotaStatCell("安全线", formatSafeLevelPercent(safeLevelPercent), ""),
      buildQuotaStatCell(safeLabel, safeValueText, safeCellClass),
    ]);

    return createEl("div", { className: "quota-window" }, [
      createEl("div", { className: "quota-window-top" }, [
        createEl("span", { className: "quota-window-title-group" }, titleGroupChildren),
        createEl("span", { className: "quota-window-pct measured", text: `已用 ${pctText}` }),
      ]),
      progress,
      metricsGrid,
      createEl("div", { className: "quota-window-bottom" }, [
        createEl("span", { className: "measured", text: detailParts.join("，") }),
        countdownEl,
      ]),
    ]);
  }

  function tickCountdowns() {
    const nodes = document.querySelectorAll("[data-reset-at-ms]");
    if (nodes.length === 0) return;
    const nowMs = Date.now();
    for (const node of nodes) {
      const target = toFiniteNum(node.dataset.resetAtMs);
      if (target !== null) {
        node.textContent = formatResetCountdown(target, nowMs);
      }
    }
  }

  /* ------------------------------------------------------------------------
     Canvas Request Trend Chart (Zero Baseline, DPR-aware, Keyboard & Pointer)
     ------------------------------------------------------------------------ */

  function getChartColors() {
    const styles = getComputedStyle(document.documentElement);
    return {
      grid: styles.getPropertyValue("--chart-grid").trim() || "#3a3e47",
      axisText: styles.getPropertyValue("--chart-axis-text").trim() || "#9ea4b0",
      total: styles.getPropertyValue("--chart-series-total").trim() || "#7fb2f0",
      totalHover: styles.getPropertyValue("--chart-series-total-hover").trim() || "#9cc6f8",
      failure: styles.getPropertyValue("--chart-series-failure").trim() || "#e06c64",
      highlight: styles.getPropertyValue("--chart-highlight-band").trim() || "#2d323b",
      monoFont: styles.getPropertyValue("--font-outlier").trim() || "monospace",
    };
  }

  function computeNiceMax(maxVal) {
    if (!Number.isFinite(maxVal) || maxVal <= 0) return 4;
    const exp = Math.floor(Math.log10(maxVal));
    const base = Math.pow(10, exp);
    const frac = maxVal / base;
    let niceFrac;
    if (frac <= 1) niceFrac = 1;
    else if (frac <= 2) niceFrac = 2;
    else if (frac <= 4) niceFrac = 4;
    else if (frac <= 5) niceFrac = 5;
    else niceFrac = 10;
    const nice = niceFrac * base;
    return nice < 4 ? 4 : nice;
  }

  function formatAxisTick(val) {
    if (val >= 1e6) return (val / 1e6).toFixed(val % 1e6 === 0 ? 0 : 1) + "M";
    if (val >= 1e3) return (val / 1e3).toFixed(val % 1e3 === 0 ? 0 : 1) + "K";
    return String(Math.round(val));
  }

  function updateChartInspectText() {
    const inspectEl = byId("usage-chart-inspect");
    if (!inspectEl) return;
    const series = state.chart.series;
    if (!series || series.length === 0) {
      inspectEl.textContent = "该时间范围内暂无请求趋势分桶数据。";
      return;
    }

    const activeIdx = state.chart.hoveredIndex >= 0 ? state.chart.hoveredIndex : state.chart.focusedIndex;
    if (activeIdx >= 0 && activeIdx < series.length) {
      const b = series[activeIdx];
      const total = toFiniteNum(b.request_count) || 0;
      const fail = toFiniteNum(b.failure_count) || 0;
      const ok = Math.max(0, total - fail);
      const rate = total > 0 ? formatPercent(ok / total) : "暂无";
      const span = formatBucketSpan(b.bucket_start_ms, b.bucket_end_ms, state.chart.range, state.chart.granularity);
      inspectEl.textContent = `${span}  |  总请求 ${formatInt(total)}  |  成功 ${formatInt(ok)}  |  失败 ${formatInt(fail)}  |  成功率 ${rate}`;
      return;
    }

    let maxBucketReq = 0;
    let totalFail = 0;
    for (const b of series) {
      const r = toFiniteNum(b && b.request_count) || 0;
      const f = toFiniteNum(b && b.failure_count) || 0;
      if (r > maxBucketReq) maxBucketReq = r;
      totalFail += f;
    }
    if (maxBucketReq === 0) {
      inspectEl.textContent = `共 ${series.length} 个时间分桶，当前范围内请求数均为 0。`;
    } else {
      inspectEl.textContent = `共 ${series.length} 个时间分桶，峰值单桶 ${formatInt(maxBucketReq)} 次请求，累计失败 ${formatInt(totalFail)} 次（移动指针或按左右键查看明细）。`;
    }
  }

  function renderTrendChart() {
    const canvas = byId("usage-trend-canvas");
    const emptyEl = byId("usage-chart-empty");
    if (!canvas) return;

    const series = state.chart.series;
    updateChartInspectText();

    if (!series || series.length === 0) {
      canvas.hidden = true;
      if (emptyEl) {
        const usageState = state.usageByRange[state.range];
        const hasErr = Boolean(usageState.error || state.globalError);
        emptyEl.textContent = state.isLoading && !usageState.data
          ? `正在加载${rangeLabel(state.range)}请求趋势…`
          : (hasErr && !usageState.data ? "请求趋势加载失败" : "该时间范围内暂无请求趋势数据");
        emptyEl.hidden = false;
      }
      state.chart.bars = [];
      return;
    }

    canvas.hidden = false;
    if (emptyEl) emptyEl.hidden = true;

    const rect = canvas.getBoundingClientRect();
    const cssWidth = Math.max(240, Math.floor(rect.width || 600));
    const cssHeight = Math.max(180, Math.floor(rect.height || 220));
    const dpr = Math.min(window.devicePixelRatio || 1, 2);

    if (canvas.width !== cssWidth * dpr || canvas.height !== cssHeight * dpr) {
      canvas.width = cssWidth * dpr;
      canvas.height = cssHeight * dpr;
    }

    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    ctx.save();
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, cssWidth, cssHeight);

    const colors = getChartColors();
    const padLeft = 46;
    const padRight = 14;
    const padTop = 12;
    const padBottom = 28;
    const plotW = Math.max(10, cssWidth - padLeft - padRight);
    const plotH = Math.max(10, cssHeight - padTop - padBottom);

    let maxReq = 0;
    for (const b of series) {
      const r = toFiniteNum(b && b.request_count) || 0;
      const f = toFiniteNum(b && b.failure_count) || 0;
      if (r > maxReq) maxReq = r;
      if (f > maxReq) maxReq = f;
    }

    const yMax = computeNiceMax(maxReq);
    const tickCount = 4;

    // Horizontal hairline gridlines + Y-axis labels (zero baseline always)
    ctx.font = `11px ${colors.monoFont}`;
    ctx.textAlign = "right";
    ctx.textBaseline = "middle";
    ctx.lineWidth = 1;

    for (let i = 0; i <= tickCount; i++) {
      const ratio = i / tickCount;
      const val = yMax * (1 - ratio);
      const y = Math.round(padTop + plotH * ratio) + 0.5;

      ctx.strokeStyle = colors.grid;
      ctx.beginPath();
      ctx.moveTo(padLeft, y);
      ctx.lineTo(cssWidth - padRight, y);
      ctx.stroke();

      ctx.fillStyle = colors.axisText;
      ctx.fillText(formatAxisTick(val), padLeft - 8, y);
    }

    // Bars geometry
    const count = series.length;
    const slotW = plotW / count;
    const gap = count > 40 ? 1 : (slotW > 14 ? 4 : 2);
    const barW = Math.max(2, Math.min(24, slotW - gap));
    const activeIdx = state.chart.hoveredIndex >= 0 ? state.chart.hoveredIndex : state.chart.focusedIndex;

    const barRects = [];
    const baseY = padTop + plotH;

    for (let i = 0; i < count; i++) {
      const b = series[i] || {};
      const total = Math.max(0, toFiniteNum(b.request_count) || 0);
      const fail = Math.max(0, toFiniteNum(b.failure_count) || 0);

      const slotX = padLeft + i * slotW;
      const x = slotX + (slotW - barW) / 2;

      barRects.push({ index: i, slotX, slotW });

      // Subtle vertical highlight band for hovered/focused bucket
      if (i === activeIdx) {
        ctx.fillStyle = colors.highlight;
        ctx.fillRect(slotX, padTop, slotW, plotH);
      }

      if (total > 0) {
        const h = Math.max(2, (total / yMax) * plotH);
        const y = baseY - h;
        ctx.fillStyle = i === activeIdx ? colors.totalHover : colors.total;
        drawTopRoundedRect(ctx, x, y, barW, h, Math.min(2, barW / 2));
      }

      if (fail > 0) {
        const fh = Math.max(2, (fail / yMax) * plotH);
        const fy = baseY - fh;
        ctx.fillStyle = colors.failure;
        ctx.fillRect(x, fy, barW, fh);
      }
    }

    state.chart.bars = barRects;

    // Space labels evenly between both ends so the last two stay readable on mobile.
    const wideAxisLabel = !isDayGranularity(state.chart.range, state.chart.granularity) &&
      (state.chart.range === "7d" || state.chart.range === "30d");
    const minLabelSpacing = wideAxisLabel ? 88 : 64;
    const edgeInset = wideAxisLabel ? 36 : 18;
    const labelCount = Math.min(count, Math.max(2, 1 + Math.floor((plotW - edgeInset * 2) / minLabelSpacing)));
    ctx.fillStyle = colors.axisText;
    ctx.textAlign = "center";
    ctx.textBaseline = "top";

    for (let labelIndex = 0; labelIndex < labelCount; labelIndex++) {
      const i = labelCount === 1 ? 0 : Math.round(labelIndex * (count - 1) / (labelCount - 1));
      const b = series[i];
      const label = formatBucketAxisLabel(b && b.bucket_start_ms, state.chart.range, state.chart.granularity);
      if (!label) continue;
      const cx = padLeft + i * slotW + slotW / 2;
      const clampedX = Math.max(padLeft + edgeInset, Math.min(cssWidth - padRight - edgeInset, cx));
      ctx.fillText(label, clampedX, baseY + 8);
    }

    ctx.restore();
  }

  function drawTopRoundedRect(ctx, x, y, w, h, r) {
    const radius = Math.min(r, h, w / 2);
    if (radius <= 0.5) {
      ctx.fillRect(x, y, w, h);
      return;
    }
    ctx.beginPath();
    ctx.moveTo(x, y + h);
    ctx.lineTo(x, y + radius);
    ctx.quadraticCurveTo(x, y, x + radius, y);
    ctx.lineTo(x + w - radius, y);
    ctx.quadraticCurveTo(x + w, y, x + w, y + radius);
    ctx.lineTo(x + w, y + h);
    ctx.closePath();
    ctx.fill();
  }

  function findChartIndexAtClientX(canvas, clientX) {
    const rect = canvas.getBoundingClientRect();
    const x = clientX - rect.left;
    for (const bar of state.chart.bars) {
      if (x >= bar.slotX && x <= bar.slotX + bar.slotW) {
        return bar.index;
      }
    }
    return -1;
  }

  /* ------------------------------------------------------------------------
     AccessKey Usage Trend Chart
     ------------------------------------------------------------------------ */

  const ACCESS_KEY_FALLBACK_COLORS = [
    "#7ab3f0",
    "#5ec2ba",
    "#e5b95c",
    "#e47c67",
    "#b78ef0",
    "#6cc98a",
    "#e67ba8",
    "#64c9e0",
    "#b9cc5e",
    "#8e9df0",
    "#e89e64",
    "#d68de0",
  ];

  function getAccessKeyDisplayName(item) {
    const rawName = item && item.name != null ? String(item.name).trim() : "";
    if (rawName) return rawName;
    if (item && item.id != null && item.id !== "") return `AccessKey #${item.id}`;
    return "未命名 AccessKey";
  }

  function getAccessKeyColorIndex(id) {
    const num = toFiniteNum(id);
    if (num !== null) {
      return Math.abs(Math.trunc(num)) % ACCESS_KEY_PALETTE_SIZE;
    }
    const str = String(id == null ? "" : id);
    let hash = 0;
    for (let i = 0; i < str.length; i++) {
      hash = ((hash * 31) + str.charCodeAt(i)) >>> 0;
    }
    return hash % ACCESS_KEY_PALETTE_SIZE;
  }

  function assignAccessKeyColors(rows) {
    const assigned = new Set();
    const previous = state.accessKeyTrend.colorByKeyId;
    const pending = [];
    for (const row of rows) {
      const color = previous.get(row.keyId);
      if (color === undefined || assigned.has(color)) {
        pending.push(row);
      } else {
        row.colorIndex = color;
        assigned.add(color);
      }
    }
    for (const row of pending) {
      const preferred = getAccessKeyColorIndex(row.keyId);
      let color = preferred;
      while (assigned.size < ACCESS_KEY_PALETTE_SIZE && assigned.has(color)) {
        color = (color + 1) % ACCESS_KEY_PALETTE_SIZE;
      }
      row.colorIndex = color;
      previous.set(row.keyId, color);
      assigned.add(color);
    }
  }

  function getAccessKeyChartColors() {
    const styles = getComputedStyle(document.documentElement);
    const palette = [];
    for (let i = 0; i < ACCESS_KEY_PALETTE_SIZE; i++) {
      palette.push(
        styles.getPropertyValue(`--ak-series-${i}`).trim() ||
        ACCESS_KEY_FALLBACK_COLORS[i]
      );
    }
    return {
      grid: styles.getPropertyValue("--chart-grid").trim() || "#3a3e47",
      axisText: styles.getPropertyValue("--chart-axis-text").trim() || "#9ea4b0",
      crosshair: styles.getPropertyValue("--chart-crosshair").trim() || "#6f7785",
      pointRing: styles.getPropertyValue("--chart-point-ring").trim() || "#1b1d22",
      monoFont: styles.getPropertyValue("--font-outlier").trim() || "monospace",
      palette,
    };
  }

  function formatBucketWidthLabel(widthMs) {
    const w = toFiniteNum(widthMs);
    if (w === null || w <= 0) return "";
    const rounded = Math.round(w);
    const dayMs = 86400000;
    const hourMs = 3600000;
    const minMs = 60000;
    if (rounded >= dayMs && rounded % dayMs === 0) {
      const days = rounded / dayMs;
      return days === 1 ? "按天" : `每 ${days} 天`;
    }
    if (rounded >= hourMs && rounded % hourMs === 0) {
      const hours = rounded / hourMs;
      return hours === 1 ? "按小时" : `每 ${hours} 小时`;
    }
    if (rounded >= minMs && rounded % minMs === 0) {
      const mins = rounded / minMs;
      return mins === 1 ? "按分钟" : `每 ${mins} 分钟`;
    }
    return "";
  }

  function formatAccessKeyTrendCost(value) {
    if (value > 0 && value < 0.0001) return `$${value.toFixed(9).replace(/0+$/, "")}`;
    return formatAmount(value);
  }

  function formatAccessKeyTrendPoint(metric, point) {
    const value = point?.value;
    return value == null ? "无数据" : ACCESS_KEY_TREND_METRICS[metric].format(value);
  }

  function getAccessKeyTrendCeiling(metric, series) {
    if (metric === "cache") return 1;
    let peak = 0;
    for (const { points } of series) {
      for (const point of points) peak = Math.max(peak, point?.value ?? 0);
    }
    const minimumStep = metric === "cost" ? 0.0001 : 1;
    const step = 10 ** Math.floor(Math.log10(Math.max(peak / 4, minimumStep)));
    return 4 * step * Math.max(1, Math.ceil(peak / (4 * step)));
  }

  function buildAccessKeyTrendChartModel(data, range, metric) {
    const items = data && Array.isArray(data.items) ? data.items : [];
    const eligibleRows = [];
    const bucketMap = new Map();
    const { read } = ACCESS_KEY_TREND_METRICS[metric];

    for (const item of items) {
      if (!item || typeof item !== "object" || item.stale) continue;
      if (!Array.isArray(item.series) || item.series.length === 0) continue;

      const pointsByStart = new Map();
      const rowBuckets = [];
      let hasValidPoint = false;

      for (const pt of item.series) {
        if (!pt || typeof pt !== "object") continue;
        const startMs = toFiniteNum(pt.bucket_start_ms);
        if (startMs === null) continue;
        const endMs = toFiniteNum(pt.bucket_end_ms);
        const value = read(pt);
        const pricingIncomplete = metric === "cost" && pt.pricing_incomplete === true;
        if (value !== null || pricingIncomplete) hasValidPoint = true;
        pointsByStart.set(startMs, { value });
        rowBuckets.push({ startMs, endMs });
      }

      if (!hasValidPoint) continue;

      for (const b of rowBuckets) {
        const existing = bucketMap.get(b.startMs);
        if (!existing || (existing.endMs === null && b.endMs !== null)) {
          bucketMap.set(b.startMs, b);
        }
      }

      const name = getAccessKeyDisplayName(item);
      const hasId = item.id != null && item.id !== "";
      const keyId = hasId ? String(item.id) : name;
      eligibleRows.push({
        keyId,
        name,
        deleted: Boolean(item.deleted),
        pointsByStart,
      });
    }

    const buckets = Array.from(bucketMap.values()).sort((a, b) => a.startMs - b.startMs);
    assignAccessKeyColors(eligibleRows);
    const series = eligibleRows.map((row) => ({
      keyId: row.keyId,
      name: row.name,
      deleted: row.deleted,
      colorIndex: row.colorIndex,
      points: buckets.map((b) => row.pointsByStart.get(b.startMs)),
    }));

    let bucketWidthMs = null;
    for (const b of buckets) {
      if (b.endMs !== null && b.endMs > b.startMs) {
        const span = b.endMs - b.startMs;
        if (bucketWidthMs === null || span > bucketWidthMs) {
          bucketWidthMs = span;
        }
      }
    }
    if (bucketWidthMs === null && buckets.length > 1) {
      const diffs = [];
      for (let i = 1; i < buckets.length; i++) {
        const d = buckets[i].startMs - buckets[i - 1].startMs;
        if (d > 0) diffs.push(d);
      }
      if (diffs.length > 0) {
        diffs.sort((a, b) => a - b);
        bucketWidthMs = diffs[Math.floor(diffs.length / 2)];
      }
    }

    const isDay = bucketWidthMs !== null
      ? bucketWidthMs >= 20 * 3600 * 1000
      : range === "30d";

    return { buckets, series, bucketWidthMs, isDay };
  }

  function getVisibleAccessKeyTrendSeries() {
    const chart = state.accessKeyTrend;
    return chart.series.filter((s) => !chart.hiddenKeyIds.has(s.keyId));
  }

  function formatAccessKeyBucketSpan(bucket, range) {
    if (!bucket) return "—";
    return formatBucketSpan(bucket.startMs, bucket.endMs, range, "hour");
  }

  function formatAccessKeyAxisLabel(startMs, range, isDay, spanMs) {
    const p = getBeijingParts(startMs);
    if (!p) return "";
    if (isDay) return `${p.month}-${p.day}`;
    if (range === "7d" || range === "30d" || spanMs > 36 * 3600 * 1000) {
      return `${p.month}-${p.day} ${p.hour}:${p.minute}`;
    }
    return `${p.hour}:${p.minute}`;
  }

  function setAccessKeyTrendLiveText(text) {
    const liveEl = byId("access-keys-trend-live");
    if (!liveEl) return;
    liveEl.textContent = text || "";
  }

  function renderAccessKeyTrendSection(activeRange, akState) {
    const chart = state.accessKeyTrend;
    const data = akState && akState.data ? akState.data : null;
    const model = data
      ? buildAccessKeyTrendChartModel(data, activeRange, chart.metric)
      : { buckets: [], series: [], bucketWidthMs: null, isDay: activeRange === "30d" };

    const rangeChanged = chart.range !== activeRange;
    const focusedBucket = rangeChanged ? null : chart.buckets[chart.focusedIndex];
    const first = model.buckets[0];
    const last = model.buckets[model.buckets.length - 1];
    chart.range = activeRange;
    chart.fromMs = toFiniteNum(data?.from_ms) ?? first?.startMs ?? null;
    chart.toMs = toFiniteNum(data?.to_ms) ?? last?.endMs ?? last?.startMs ?? null;
    chart.buckets = model.buckets;
    chart.series = model.series;
    chart.bucketWidthMs = model.bucketWidthMs;
    chart.isDay = model.isDay;
    chart.hoveredIndex = -1;

    chart.focusedIndex = focusedBucket ? chart.buckets.findIndex((bucket) =>
      bucket.startMs === focusedBucket.startMs ||
      (focusedBucket.endMs !== null && bucket.endMs === focusedBucket.endMs)
    ) : -1;
    if (chart.focusedIndex < 0) {
      chart.interactionSource = null;
      setAccessKeyTrendLiveText("");
    }

    const winLabelEl = byId("access-keys-trend-window-label");
    if (winLabelEl) {
      const { fromMs, toMs } = chart;
      if (fromMs !== null && toMs !== null && toMs >= fromMs) {
        const granText = formatBucketWidthLabel(chart.bucketWidthMs);
        const gran = granText ? `（${granText}）` : "";
        winLabelEl.textContent = `${formatLocalShortTime(fromMs)} 至 ${formatLocalShortTime(toMs)}${gran}`;
      } else {
        winLabelEl.textContent = rangeLabel(activeRange);
      }
    }

    renderAccessKeyTrendLegend();
    renderAccessKeyTrendChart(false);
    renderAccessKeyTrendTable();
  }

  function renderAccessKeyTrendLegend() {
    const legendEl = byId("access-keys-trend-legend");
    if (!legendEl) return;
    const chart = state.accessKeyTrend;

    if (chart.series.length === 0) {
      clearChildren(legendEl);
      legendEl.hidden = true;
      chart.legendSignature = "";
      return;
    }

    legendEl.hidden = false;
    const nextSignature = chart.series
      .map((s) => `${s.keyId}|${s.name}|${s.colorIndex}|${s.deleted ? 1 : 0}`)
      .join("\n");

    if (nextSignature === chart.legendSignature) {
      const buttons = legendEl.querySelectorAll("button[data-trend-key-id]");
      for (const btn of buttons) {
        const isVisible = !chart.hiddenKeyIds.has(btn.dataset.trendKeyId);
        btn.setAttribute("aria-pressed", String(isVisible));
      }
      return;
    }

    const activeEl = document.activeElement;
    const focusedKeyId = activeEl && legendEl.contains(activeEl) && activeEl.dataset
      ? activeEl.dataset.trendKeyId
      : null;

    clearChildren(legendEl);
    let buttonToRefocus = null;

    for (const s of chart.series) {
      const isVisible = !chart.hiddenKeyIds.has(s.keyId);
      const children = [
        createEl("span", {
          className: `ak-legend-swatch ak-series-color--${s.colorIndex}`,
          attrs: { "aria-hidden": "true" },
        }),
        createEl("span", {
          className: "ak-legend-name",
          text: s.name,
          attrs: { title: s.name },
        }),
      ];
      if (s.deleted) {
        children.push(createEl("span", { className: "ak-legend-tag", text: "已删除" }));
      }
      const btn = createEl("button", {
        className: "ak-legend-btn",
        attrs: {
          type: "button",
          "aria-pressed": String(isVisible),
        },
        dataset: { trendKeyId: s.keyId },
      }, children);
      legendEl.appendChild(btn);
      if (focusedKeyId && s.keyId === focusedKeyId) {
        buttonToRefocus = btn;
      }
    }

    chart.legendSignature = nextSignature;
    if (buttonToRefocus) {
      buttonToRefocus.focus();
    }
  }

  function updateAccessKeyTrendInspect(visibleSeries, announceLive) {
    const inspectEl = byId("access-keys-trend-inspect");
    if (!inspectEl) return;
    const chart = state.accessKeyTrend;
    const { label } = ACCESS_KEY_TREND_METRICS[chart.metric];
    clearChildren(inspectEl);

    if (chart.series.length === 0 || chart.buckets.length === 0) {
      const akState = state.accessKeysByRange[state.range];
      const msg = state.isLoading && !(akState && akState.data)
        ? `正在加载${rangeLabel(state.range)}${label}分桶数据…`
        : `该时间范围内暂无${label}分桶数据。`;
      inspectEl.textContent = msg;
      return;
    }

    if (visibleSeries.length === 0) {
      const msg = "已隐藏全部 AccessKey 曲线，点击上方图例可重新显示。";
      inspectEl.textContent = msg;
      if (announceLive) setAccessKeyTrendLiveText(msg);
      return;
    }

    const activeIdx = chart.hoveredIndex >= 0 ? chart.hoveredIndex : chart.focusedIndex;
    if (activeIdx >= 0 && activeIdx < chart.buckets.length) {
      const span = formatAccessKeyBucketSpan(chart.buckets[activeIdx], chart.range);
      const itemNodes = [];
      const liveParts = [];

      for (const s of visibleSeries) {
        const point = s.points[activeIdx];
        const hasVal = point?.value != null;
        const valText = formatAccessKeyTrendPoint(chart.metric, point);
        liveParts.push(`${s.name} ${valText}`);
        itemNodes.push(
          createEl("span", { className: "ak-inspect-item" }, [
            createEl("span", {
              className: `ak-legend-swatch ak-series-color--${s.colorIndex}`,
              attrs: { "aria-hidden": "true" },
            }),
            createEl("span", {
              className: "ak-inspect-name",
              text: s.name,
              attrs: { title: s.name },
            }),
            createEl("span", {
              className: hasVal ? "ak-inspect-val measured" : "ak-inspect-val ak-inspect-val--empty",
              text: valText,
            }),
          ])
        );
      }

      inspectEl.appendChild(createEl("span", { className: "ak-inspect-time measured", text: span }));
      inspectEl.appendChild(createEl("span", { className: "ak-inspect-list" }, itemNodes));

      if (announceLive) {
        setAccessKeyTrendLiveText(`${label} ${span}：${liveParts.join("，")}`);
      }
      return;
    }

    inspectEl.textContent =
      `共 ${chart.buckets.length} 个时间分桶，显示 ${visibleSeries.length}/${chart.series.length} 条曲线（悬停、轻点或聚焦图表按左右方向键查看明细）。`;
  }

  function renderAccessKeyTrendChart(announceLive) {
    const canvas = byId("access-keys-trend-canvas");
    const emptyEl = byId("access-keys-trend-empty");
    if (!canvas) return;

    const chart = state.accessKeyTrend;
    const metric = ACCESS_KEY_TREND_METRICS[chart.metric];
    const visibleSeries = getVisibleAccessKeyTrendSeries();
    updateAccessKeyTrendInspect(visibleSeries, Boolean(announceLive));

    if (chart.series.length === 0 || chart.buckets.length === 0) {
      canvas.hidden = true;
      if (emptyEl) {
        const akState = state.accessKeysByRange[state.range];
        const hasErr = Boolean((akState && akState.error) || state.globalError);
        emptyEl.textContent = state.isLoading && !(akState && akState.data)
          ? `正在加载${rangeLabel(state.range)}${metric.label}趋势…`
          : (hasErr && !(akState && akState.data) ? `${metric.label}趋势加载失败` : `该时间范围内暂无${metric.label}趋势数据`);
        emptyEl.hidden = false;
      }
      chart.pointsX = [];
      return;
    }

    if (visibleSeries.length === 0) {
      canvas.hidden = true;
      if (emptyEl) {
        emptyEl.textContent = "已隐藏全部 AccessKey 曲线，点击上方图例可重新显示";
        emptyEl.hidden = false;
      }
      chart.pointsX = [];
      return;
    }

    canvas.hidden = false;
    if (emptyEl) emptyEl.hidden = true;

    const rect = canvas.getBoundingClientRect();
    const cssWidth = Math.max(200, Math.floor(rect.width || 600));
    const cssHeight = Math.max(180, Math.floor(rect.height || 220));
    const dpr = Math.min(window.devicePixelRatio || 1, 2);

    if (canvas.width !== cssWidth * dpr || canvas.height !== cssHeight * dpr) {
      canvas.width = cssWidth * dpr;
      canvas.height = cssHeight * dpr;
    }

    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    ctx.save();
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, cssWidth, cssHeight);

    const colors = getAccessKeyChartColors();
    const ceiling = getAccessKeyTrendCeiling(chart.metric, visibleSeries);
    const yTicks = Array.from({ length: 5 }, (_, index) => metric.format(ceiling * (1 - index / 4)));
    ctx.font = `11px ${colors.monoFont}`;
    const padLeft = Math.max(42, ...yTicks.map((label) => Math.ceil(ctx.measureText(label).width) + 12));
    const padRight = 12;
    const padTop = 12;
    const padBottom = 28;
    const plotW = Math.max(10, cssWidth - padLeft - padRight);
    const plotH = Math.max(10, cssHeight - padTop - padBottom);
    const baseY = padTop + plotH;
    const yFor = (value) => baseY - plotH * Math.max(0, Math.min(1, value / ceiling));

    const count = chart.buckets.length;
    const spanMs = chart.toMs - chart.fromMs;
    const pointsX = chart.buckets.map(({ startMs, endMs }) => {
      const midpoint = (startMs + (endMs ?? startMs)) / 2;
      const fraction = spanMs > 0 ? (midpoint - chart.fromMs) / spanMs : 0.5;
      return padLeft + Math.max(0, Math.min(1, fraction)) * plotW;
    });
    chart.pointsX = pointsX;
    chart.plotLeft = padLeft;
    chart.plotRight = cssWidth - padRight;

    // Horizontal grid and metric-specific axis labels
    ctx.textAlign = "right";
    ctx.textBaseline = "middle";
    ctx.lineWidth = 1;

    for (let i = 0; i < yTicks.length; i++) {
      const ratio = i / (yTicks.length - 1);
      const y = Math.round(padTop + plotH * ratio) + 0.5;

      ctx.strokeStyle = colors.grid;
      ctx.setLineDash([2, 4]);
      ctx.beginPath();
      ctx.moveTo(padLeft, y);
      ctx.lineTo(cssWidth - padRight, y);
      ctx.stroke();

      ctx.fillStyle = colors.axisText;
      ctx.fillText(yTicks[i], padLeft - 8, y);
    }
    ctx.setLineDash([]);

    // Active bucket vertical guide hairline
    const activeIdx = chart.hoveredIndex >= 0 ? chart.hoveredIndex : chart.focusedIndex;
    if (activeIdx >= 0 && activeIdx < count) {
      const gx = Math.round(pointsX[activeIdx]) + 0.5;
      ctx.strokeStyle = colors.crosshair;
      ctx.lineWidth = 1;
      ctx.setLineDash([3, 3]);
      ctx.beginPath();
      ctx.moveTo(gx, padTop);
      ctx.lineTo(gx, baseY);
      ctx.stroke();
      ctx.setLineDash([]);
    }

    // Draw straight chronological line segments (break on null/missing, no interpolation)
    for (const s of visibleSeries) {
      const strokeColor = colors.palette[s.colorIndex % colors.palette.length];
      ctx.strokeStyle = strokeColor;
      ctx.lineWidth = 2;
      ctx.lineJoin = "round";
      ctx.lineCap = "round";
      ctx.beginPath();

      let inSegment = false;
      for (let i = 0; i < count; i++) {
        const val = s.points[i]?.value;
        if (val == null) {
          inSegment = false;
          continue;
        }
        const x = pointsX[i];
        const y = yFor(val);
        if (!inSegment) {
          ctx.moveTo(x, y);
          inSegment = true;
        } else {
          ctx.lineTo(x, y);
        }
      }
      ctx.stroke();
    }

    // Draw point markers, including isolated buckets and zero values.
    const baseRadius = count > 36 ? 2.25 : 2.75;
    for (const s of visibleSeries) {
      const fillColor = colors.palette[s.colorIndex % colors.palette.length];
      for (let i = 0; i < count; i++) {
        const val = s.points[i]?.value;
        if (val == null) continue;
        const x = pointsX[i];
        const y = yFor(val);
        const isIsolated = s.points[i - 1]?.value == null && s.points[i + 1]?.value == null;
        const isActive = i === activeIdx;
        const r = isActive ? 4.5 : (isIsolated ? 3.5 : baseRadius);

        ctx.beginPath();
        ctx.arc(x, y, r, 0, Math.PI * 2);
        ctx.fillStyle = fillColor;
        ctx.fill();
        ctx.lineWidth = isActive ? 1.5 : 1.25;
        ctx.strokeStyle = colors.pointRing;
        ctx.stroke();
      }
    }

    // Non-overlapping Asia/Shanghai X-axis time labels
    const firstBucket = chart.buckets[0];
    ctx.fillStyle = colors.axisText;
    ctx.textAlign = "center";
    ctx.textBaseline = "top";

    const sampleLabel = formatAccessKeyAxisLabel(firstBucket.startMs, chart.range, chart.isDay, spanMs);
    const sampleWidth = Math.max(32, ctx.measureText(sampleLabel).width);
    const minLabelGap = 14;
    const maxLabels = count === 1
      ? 1
      : Math.min(count, Math.max(2, 1 + Math.floor(plotW / (sampleWidth + minLabelGap))));

    const candidateIndices = [];
    for (let k = 0; k < maxLabels; k++) {
      const idx = maxLabels === 1 ? 0 : Math.round((k * (count - 1)) / (maxLabels - 1));
      if (candidateIndices.length === 0 || candidateIndices[candidateIndices.length - 1] !== idx) {
        candidateIndices.push(idx);
      }
    }

    let prevRight = -Infinity;
    for (const idx of candidateIndices) {
      const label = formatAccessKeyAxisLabel(chart.buckets[idx].startMs, chart.range, chart.isDay, spanMs);
      if (!label) continue;
      const w = ctx.measureText(label).width;
      const half = w / 2;
      const minCenter = padLeft + half;
      const maxCenter = cssWidth - padRight - half;
      const cx = maxCenter >= minCenter
        ? Math.max(minCenter, Math.min(maxCenter, pointsX[idx]))
        : padLeft + plotW / 2;
      const left = cx - half;
      const right = cx + half;
      if (left < prevRight + 10) continue;
      ctx.fillText(label, cx, baseY + 8);
      prevRight = right;
    }

    ctx.restore();
  }

  function renderAccessKeyTrendTable() {
    const detailsEl = byId("access-keys-trend-details");
    const thead = byId("access-keys-trend-table-head");
    const tbody = byId("access-keys-trend-table-body");
    if (!detailsEl || !thead || !tbody) return;

    const chart = state.accessKeyTrend;
    if (chart.series.length === 0 || chart.buckets.length === 0) {
      detailsEl.hidden = true;
      return;
    }

    detailsEl.hidden = false;
    if (!detailsEl.open) return;
    clearChildren(thead);
    clearChildren(tbody);
    const visibleSeries = getVisibleAccessKeyTrendSeries();

    if (visibleSeries.length === 0) {
      thead.appendChild(
        createEl("tr", null, [
          createEl("th", { attrs: { scope: "col" }, text: "状态" }),
        ])
      );
      tbody.appendChild(
        createEl("tr", null, [
          createEl("td", { className: "text-muted", text: "已隐藏全部 AccessKey 曲线，点击上方图例可重新显示。" }),
        ])
      );
      return;
    }

    const headerCells = [
      createEl("th", { attrs: { scope: "col" }, className: "col-sticky", text: "时间段" }),
    ];
    for (const s of visibleSeries) {
      headerCells.push(
        createEl("th", {
          attrs: { scope: "col", title: s.name },
          className: "num",
          text: s.name,
        })
      );
    }
    thead.appendChild(createEl("tr", null, headerCells));

    for (let i = 0; i < chart.buckets.length; i++) {
      const rowCells = [
        createEl("th", {
          attrs: { scope: "row" },
          className: "col-sticky measured",
          text: formatAccessKeyBucketSpan(chart.buckets[i], chart.range),
        }),
      ];
      for (const s of visibleSeries) {
        const point = s.points[i];
        rowCells.push(
          createEl("td", {
            className: point?.value != null ? "num" : "num text-muted",
            text: formatAccessKeyTrendPoint(chart.metric, point),
          })
        );
      }
      tbody.appendChild(createEl("tr", null, rowCells));
    }
  }

  function findAccessKeyChartIndexAtClientX(canvas, clientX) {
    const chart = state.accessKeyTrend;
    const pointsX = chart.pointsX;
    if (!pointsX || pointsX.length === 0) return -1;
    const rect = canvas.getBoundingClientRect();
    const x = clientX - rect.left;
    if (x < chart.plotLeft - 12 || x > chart.plotRight + 12) return -1;
    let bestIdx = 0;
    let bestDist = Math.abs(x - pointsX[0]);
    for (let i = 1; i < pointsX.length; i++) {
      const dist = Math.abs(x - pointsX[i]);
      if (dist < bestDist) {
        bestDist = dist;
        bestIdx = i;
      }
    }
    return bestIdx;
  }

  /* ------------------------------------------------------------------------
     API Fetching & State Application (Stale-Proof + Independent Resilience)
     ------------------------------------------------------------------------ */

  function applySectionPayload(targetState, payload, fallbackNowMs) {
    if (!payload || typeof payload !== "object") {
      targetState.error = "返回结构缺失";
      return;
    }
    if (payload.error) {
      targetState.error = String(payload.error);
      return;
    }
    if (payload.data !== undefined && payload.data !== null) {
      targetState.data = payload.data;
      targetState.updatedAtMs = toFiniteNum(payload.updated_at_ms) || fallbackNowMs;
      targetState.error = null;
      return;
    }
    targetState.error = "未返回有效数据";
  }

  function calendarUsageStart(range) {
    if (range !== "today" && range !== "yesterday") return null;
    const dayMs = 24 * 60 * 60 * 1000;
    const midnight = Math.floor((Date.now() + BEIJING_OFFSET_MS) / dayMs) * dayMs - BEIJING_OFFSET_MS;
    return range === "today" ? midnight : midnight - dayMs;
  }

  function expireCalendarCache(range) {
    const start = calendarUsageStart(range);
    if (start === null) return;
    for (const cache of [state.usageByRange, state.accessKeysByRange]) {
      const bucket = cache[range];
      if (bucket.data && bucket.data.from_ms !== start) {
        bucket.data = null;
        bucket.updatedAtMs = null;
      }
    }
  }

  function modelCacheQuery() {
    const range = state.range;
    const usage = state.usageByRange[range].data;
    const models = usage?.rankings?.models;
    const calendarStart = calendarUsageStart(range);
    if (!Array.isArray(models) || (calendarStart !== null && usage.from_ms !== calendarStart)) return null;
    const names = [...new Set(models.map((row) => row?.model).filter((name) => typeof name === "string" && name))].sort();
    if (names.length === 0) return null;
    const query = new URLSearchParams({ range });
    for (const name of names) query.append("model", name);
    return { range, calendarStart, query, key: `${calendarStart ?? ""}:${query}` };
  }

  function renderModelCacheRates() {
    const scope = modelCacheQuery();
    const { request, result } = state.modelCache;
    const data = scope && result?.key === scope.key ? result.data : null;
    const pending = scope && request?.key === scope.key;
    const rates = new Map(data?.items.map((item) => [item.model, item.cache_hit_rate]));
    for (const cell of document.querySelectorAll("#rank-models-body [data-model-cache-rate]")) {
      const model = cell.dataset.modelCacheRate;
      cell.textContent = formatPercent(rates.get(model), model && pending && !data ? "加载中…" : "暂无");
    }
    const note = byId("model-cache-note");
    const text = data && [...rates.values()].some((rate) => rate != null)
      ? `缓存命中率统计时段 ${formatLocalShortTime(data.from_ms)} 至 ${formatLocalShortTime(data.to_ms)}`
      : "";
    if (note.textContent !== text) note.textContent = text;
    note.hidden = !text;
  }

  function cancelModelCacheRequest() {
    const request = state.modelCache.request;
    state.modelCache.request = null;
    request?.controller.abort();
  }

  async function fetchModelCacheRates() {
    if (document.hidden || state.activeRankTab !== "models" || state.isLoading) return;
    const scope = modelCacheQuery();
    if (!scope || state.modelCache.request?.key === scope.key) return;
    cancelModelCacheRequest();
    const request = { ...scope, controller: new AbortController() };
    state.modelCache.request = request;
    renderModelCacheRates();

    try {
      const response = await fetch(`/api/model-cache-rates?${scope.query}`, {
        credentials: "same-origin",
        headers: { Accept: "application/json" },
        priority: "low",
        signal: request.controller.signal,
      });
      const data = response.ok ? await response.json() : null;
      if (state.modelCache.request !== request || modelCacheQuery()?.key !== scope.key) return;
      if (response.status === 401) window.location.assign("/");
      state.modelCache.result = Array.isArray(data?.items) &&
        (scope.calendarStart === null || data.from_ms === scope.calendarStart)
        ? { key: scope.key, data }
        : null;
    } catch {
      if (state.modelCache.request === request) state.modelCache.result = null;
    } finally {
      if (state.modelCache.request === request) {
        state.modelCache.request = null;
        renderModelCacheRates();
      }
    }
  }

  function applyAccessKeyPayload(targetState, payload, nowMs) {
    const rows = payload?.data?.items;
    if (Array.isArray(rows) && rows.some(row => row?.error)) {
      const previous = new Map((targetState.data?.items || []).map(row => [row.id, row]));
      payload = {
        ...payload,
        data: {
          ...payload.data,
          items: rows.map(row => {
            const cached = row?.error && previous.get(row.id);
            return cached?.request_count != null ? { ...cached, error: row.error, stale: true } : row;
          }),
        },
      };
    }
    applySectionPayload(targetState, payload, nowMs);
  }

  async function fetchDashboard(options) {
    const opts = options || {};
    const requestedRange = opts.range || state.range;
    if (state.modelCache.request?.range !== requestedRange) cancelModelCacheRequest();

    if (state.abortController) {
      state.abortController.abort();
    }

    const controller = new AbortController();
    state.abortController = controller;
    const seq = ++state.requestSeq;
    const policyVersionAtStart = state.resetCreditPolicyVersion;
    const modelDetectVersionAtStart = state.modelDetectVersion;
    let refreshModelCache = false;

    state.isLoading = true;
    state.globalError = null;
    renderTopStatus();

    const url = `/api/dashboard?range=${encodeURIComponent(requestedRange)}`;

    try {
      const response = await fetch(url, {
        method: "GET",
        credentials: "same-origin",
        headers: { Accept: "application/json" },
        signal: controller.signal,
      });

      if (seq !== state.requestSeq) return;

      if (response.status === 401) {
        window.location.assign("/");
        return;
      }

      if (!response.ok) {
        throw new Error(`监控接口返回异常状态（HTTP ${response.status}）`);
      }

      const body = await response.json();
      if (seq !== state.requestSeq) return;

      if (!body || typeof body !== "object") {
        throw new Error("监控接口返回格式无效");
      }

      const nowMs = Date.now();
      applySectionPayload(state.sections.health, body.health, nowMs);
      applySectionPayload(state.sections.concurrency, body.concurrency, nowMs);
      applySectionPayload(state.sections.quota, body.quota, nowMs);
      state.weightAdjust = body.weight_adjust && typeof body.weight_adjust === "object" ? body.weight_adjust : null;
      if (policyVersionAtStart === state.resetCreditPolicyVersion) {
        state.resetCreditPolicy = body.reset_credit_policy && typeof body.reset_credit_policy === "object" ? body.reset_credit_policy : null;
        state.resetCreditForm.syncError = null;
      }
      if (modelDetectVersionAtStart === state.modelDetectVersion) {
        state.modelDetect = body.model_detect && typeof body.model_detect === "object" ? body.model_detect : null;
        state.modelDetectForm.syncError = null;
      }
      state.fastModeForm.syncError = null;

      expireCalendarCache(requestedRange);
      const usageBucket = state.usageByRange[requestedRange];
      if (usageBucket) {
        applySectionPayload(usageBucket, body.usage, nowMs);
        refreshModelCache = Boolean(usageBucket.data && !usageBucket.error);
      }
      const accessKeysBucket = state.accessKeysByRange[requestedRange];
      if (accessKeysBucket) {
        applyAccessKeyPayload(accessKeysBucket, body.access_keys, nowMs);
      }

      state.lastSyncMs = nowMs;
      state.globalError = null;
    } catch (err) {
      if (err && err.name === "AbortError") {
        return;
      }
      if (seq !== state.requestSeq) return;
      state.globalError = err && err.message
        ? `拉取监控数据失败：${err.message}`
        : "拉取监控数据失败，请稍后重试。";
    } finally {
      if (seq === state.requestSeq) {
        state.isLoading = false;
        state.abortController = null;
        renderAll();
        if (refreshModelCache) void fetchModelCacheRates();
      }
    }
  }

  function renderAll() {
    renderTopStatus();
    renderQuotaSection();
    renderModelDetectSection();
    renderAccessKeysSection();
    renderHealthSection();
    renderUsageSection();
  }

  function formatModelDetectProtocol(protocol) {
    const map = {
      auto: "自动",
      responses: "Responses",
      chat_completions: "Chat",
      messages: "Messages",
      gemini: "Gemini",
    };
    return map[protocol] || protocol || "—";
  }

  function formatModelDetectDecision(decision) {
    const map = {
      scored: { label: "已完成", tone: "ok" },
      partial: { label: "部分样本", tone: "warn" },
      unscorable: { label: "无法打分", tone: "warn" },
      not_model: { label: "非模型序列", tone: "bad" },
      error: { label: "失败", tone: "bad" },
    };
    return map[decision] || { label: decision || "未知", tone: "neutral" };
  }

  function formatModelDetectKeyStatus(status) {
    const map = {
      uncreated: "未创建",
      disabled: "已停用",
      active: "临时启用中",
      unknown: "状态未知",
    };
    return map[status] || status || "未知";
  }

  function formatModelDetectDuration(ms) {
    const n = toFiniteNum(ms);
    if (n === null || n < 0) return "—";
    if (n < 1000) return `${Math.round(n)} ms`;
    return `${(n / 1000).toFixed(1)} s`;
  }

  function stopModelDetectPoll() {
    if (state.modelDetectPollTimerId !== null) {
      window.clearTimeout(state.modelDetectPollTimerId);
      state.modelDetectPollTimerId = null;
    }
  }

  function scheduleModelDetectPoll() {
    stopModelDetectPoll();
    const md = state.modelDetect;
    if (!md || !md.running || document.hidden) return;
    state.modelDetectPollTimerId = window.setTimeout(function () {
      state.modelDetectPollTimerId = null;
      void pollModelDetectStatus();
    }, 2000);
  }

  async function pollModelDetectStatus() {
    if (document.hidden) return;
    const versionAtStart = state.modelDetectVersion;
    try {
      const response = await fetch("/api/model-detect", {
        method: "GET",
        credentials: "same-origin",
        headers: { Accept: "application/json" },
      });
      if (response.status === 401) {
        window.location.assign("/");
        return;
      }
      if (!response.ok) return;
      const body = await response.json();
      if (versionAtStart === state.modelDetectVersion && body && typeof body === "object") {
        state.modelDetect = body;
        renderModelDetectSection();
      }
    } catch (_err) {
      // Next poll or regular dashboard refresh will retry.
    } finally {
      scheduleModelDetectPoll();
    }
  }

  function renderModelDetectSection() {
    const sectionEl = byId("section-model-detect");
    const statusBadgeEl = byId("model-detect-status-badge");
    const driftBadgeEl = byId("model-detect-drift-badge");
    const metaEl = byId("model-detect-meta");
    const keyErrorEl = byId("model-detect-key-error");
    const errorEl = byId("model-detect-error");
    const formEl = byId("model-detect-form");
    const enabledToggleEl = byId("model-detect-enabled-toggle");
    const modelInputEl = byId("model-detect-model-input");
    const intervalInputEl = byId("model-detect-interval-input");
    const infoEl = byId("model-detect-endpoint-info");
    const hintEl = byId("model-detect-control-hint");
    const saveBtnEl = byId("model-detect-save-btn");
    const runBtnEl = byId("model-detect-run-btn");
    const emptyEl = byId("model-detect-empty");
    const latestEl = byId("model-detect-latest");
    const historyPanelEl = byId("model-detect-history-panel");
    const historyCountEl = byId("model-detect-history-count");
    const historyTbodyEl = byId("model-detect-history-tbody");
    const bankMetaEl = byId("model-detect-bank-meta");

    const md = state.modelDetect;
    if (sectionEl) {
      sectionEl.setAttribute("aria-busy", String(state.isLoading && !md));
    }

    if (!md) {
      setAlert(keyErrorEl, null);
      setAlert(errorEl, state.modelDetectForm.syncError);
      if (statusBadgeEl) {
        statusBadgeEl.className = "badge badge--neutral";
        statusBadgeEl.textContent = "等待数据";
      }
      if (driftBadgeEl) driftBadgeEl.hidden = true;
      if (latestEl) latestEl.hidden = true;
      if (historyPanelEl) historyPanelEl.hidden = true;
      if (emptyEl) {
        emptyEl.textContent = state.isLoading ? "正在加载模型检测状态…" : "暂无可用检测状态";
        emptyEl.hidden = false;
      }
      stopModelDetectPoll();
      return;
    }

    const cfg = md.config && typeof md.config === "object" ? md.config : {};
    if (!state.modelDetectForm.dirty && !state.modelDetectForm.saving) {
      state.modelDetectForm.enabled = Boolean(cfg.enabled);
      state.modelDetectForm.modelId = typeof cfg.model_id === "string" ? cfg.model_id : "";
      state.modelDetectForm.intervalMinutes = String(toFiniteNum(cfg.interval_minutes) ?? 30);
      state.modelDetectForm.protocol = typeof cfg.protocol === "string" && cfg.protocol ? cfg.protocol : "auto";
    }

    const writable = md.writable !== false;
    const running = Boolean(md.running);
    const saving = state.modelDetectForm.saving;
    const triggering = state.modelDetectForm.triggering;
    const inputsDisabled = !writable || saving;
    const latest = md.latest && typeof md.latest === "object" ? md.latest : null;
    const history = Array.isArray(md.history) ? md.history : [];

    if (statusBadgeEl) {
      if (running) {
        statusBadgeEl.className = "badge badge--cool";
        statusBadgeEl.textContent = "检测中…";
      } else if (cfg.enabled && cfg.model_id) {
        statusBadgeEl.className = "badge badge--ok";
        statusBadgeEl.textContent = "监听中";
      } else {
        statusBadgeEl.className = "badge badge--neutral";
        statusBadgeEl.textContent = "未启用";
      }
    }
    if (driftBadgeEl) {
      driftBadgeEl.hidden = !(latest && latest.drifted);
    }
    if (metaEl) {
      const parts = [md.window_text || "北京时间 08:00–21:00"];
      if (toFiniteNum(md.next_run_at_ms)) {
        parts.push(`下次 ${formatLocalShortTime(md.next_run_at_ms)}`);
      }
      if (latest && toFiniteNum(latest.finished_at_ms)) {
        parts.push(`上次 ${formatLocalDateTime(latest.finished_at_ms)}`);
      }
      metaEl.textContent = parts.join("  |  ");
    }

    setAlert(keyErrorEl, md.key_error || null);
    const errs = [];
    if (state.modelDetectForm.syncError) errs.push(state.modelDetectForm.syncError);
    if (md.error && md.error !== state.modelDetectForm.syncError) errs.push(md.error);
    setAlert(errorEl, errs.length > 0 ? errs.join("；") : null);

    if (enabledToggleEl) {
      enabledToggleEl.checked = state.modelDetectForm.enabled;
      enabledToggleEl.disabled = inputsDisabled;
    }
    if (modelInputEl) {
      if (modelInputEl.value !== state.modelDetectForm.modelId) {
        modelInputEl.value = state.modelDetectForm.modelId;
      }
      modelInputEl.disabled = inputsDisabled;
    }
    if (intervalInputEl) {
      if (intervalInputEl.value !== state.modelDetectForm.intervalMinutes) {
        intervalInputEl.value = state.modelDetectForm.intervalMinutes;
      }
      intervalInputEl.disabled = inputsDisabled;
    }
    if (formEl) {
      for (const btn of formEl.querySelectorAll("[data-detect-protocol]")) {
        btn.setAttribute("aria-pressed", String(btn.dataset.detectProtocol === state.modelDetectForm.protocol));
        btn.disabled = inputsDisabled;
      }
    }
    if (infoEl) {
      const keyName = md.access_key_name || "模型检测";
      const keyState = formatModelDetectKeyStatus(md.access_key_status);
      const endpoint = md.endpoint_url || "未配置";
      infoEl.textContent = `端点 ${endpoint}  ·  密钥 ${keyName}（${keyState}）  ·  ${md.window_text || "北京时间 08:00–21:00"}`;
    }
    setControlHint(hintEl, writable, state.modelDetectForm.dirty);
    if (saveBtnEl) {
      saveBtnEl.disabled = inputsDisabled;
      saveBtnEl.textContent = saving ? "应用中…" : "应用";
    }
    if (runBtnEl) {
      const hasSavedModel = Boolean(typeof cfg.model_id === "string" && cfg.model_id.trim());
      runBtnEl.disabled = !writable || running || triggering || !hasSavedModel;
      runBtnEl.textContent = running ? "检测中…" : triggering ? "启动中…" : "立即检测";
      runBtnEl.title = !writable
        ? "只读模式下不可触发"
        : !hasSavedModel
          ? "请先填写并应用模型 ID"
          : "不受 08:00–21:00 时间窗口限制";
    }

    if (!latest) {
      if (emptyEl) {
        emptyEl.textContent = cfg.model_id ? "暂无检测记录，可点击「立即检测」运行首轮探测。" : "请先填写模型 ID 并点击「应用」，之后即可启用定时或手动检测。";
        emptyEl.hidden = false;
      }
      if (latestEl) latestEl.hidden = true;
    } else {
      if (emptyEl) emptyEl.hidden = true;
      if (latestEl) latestEl.hidden = false;

      const targetEl = byId("model-detect-latest-target");
      const latestMetaEl = byId("model-detect-latest-meta");
      const predEl = byId("model-detect-latest-prediction");
      const latestDriftEl = byId("model-detect-latest-drift-badge");
      const probEl = byId("model-detect-latest-prob");
      const candsEl = byId("model-detect-latest-candidates");
      const samplesEl = byId("model-detect-latest-samples");
      const schedEl = byId("model-detect-latest-schedule");

      if (targetEl) targetEl.textContent = latest.model_id || "—";
      if (latestMetaEl) {
        const triggerText = latest.trigger === "manual" ? "手动" : "定时";
        latestMetaEl.textContent = `${formatModelDetectProtocol(latest.protocol)} · ${triggerText} · ${formatLocalDateTime(latest.finished_at_ms || latest.started_at_ms)}`;
      }
      if (predEl) {
        predEl.textContent = latest.prediction_name || latest.prediction || formatModelDetectDecision(latest.decision).label;
      }
      if (latestDriftEl) {
        latestDriftEl.hidden = !latest.drifted;
      }
      if (probEl) {
        const prob = toFiniteNum(latest.probability);
        if (latest.drifted && (latest.previous_prediction_name || latest.previous_prediction)) {
          const prevLabel = latest.previous_prediction_name || latest.previous_prediction;
          const probText = prob !== null ? `置信度 ${formatPercent(prob)}` : "暂无置信度";
          probEl.textContent = `${probText} · 上次为 ${prevLabel}`;
        } else if (prob !== null) {
          probEl.textContent = `置信度 ${formatPercent(prob)}${latest.family_name ? ` · ${latest.family_name}` : ""}`;
        } else if (latest.decision === "partial") {
          probEl.textContent = "部分样本，暂不提供置信度";
        } else {
          probEl.textContent = latest.error || "—";
        }
      }
      if (candsEl) {
        clearChildren(candsEl);
        const candidates = Array.isArray(latest.candidates) ? latest.candidates : [];
        if (candidates.length === 0) {
          candsEl.appendChild(createEl("span", { className: "metric-sub", text: "暂无候选排名" }));
        } else {
          candidates.forEach(function (cand, idx) {
            const p = toFiniteNum(cand.probability);
            const rightText = p !== null ? formatPercent(p) : toFiniteNum(cand.score) !== null ? cand.score.toFixed(2) : "—";
            candsEl.appendChild(
              createEl("div", { className: "model-detect-candidate-row" }, [
                createEl("span", { className: "model-detect-candidate-name", text: `${idx + 1}. ${cand.display_name || cand.model}` }),
                createEl("span", { className: "model-detect-candidate-prob measured", text: rightText }),
              ])
            );
          });
        }
      }
      if (samplesEl) {
        const usable = toFiniteNum(latest.usable_samples) ?? 0;
        const total = toFiniteNum(latest.total_samples) ?? 0;
        samplesEl.textContent = total > 0 ? `${usable}/${total} · ${formatModelDetectDuration(latest.duration_ms)}` : formatModelDetectDuration(latest.duration_ms);
      }
      if (schedEl) {
        if (running) {
          schedEl.textContent = "本轮检测运行中…";
        } else if (toFiniteNum(md.next_run_at_ms)) {
          schedEl.textContent = `下次计划 ${formatLocalDateTime(md.next_run_at_ms)}`;
        } else {
          schedEl.textContent = cfg.enabled ? "等待窗口内排程" : "定时检测未开启";
        }
      }
    }

    if (historyPanelEl && historyTbodyEl) {
      clearChildren(historyTbodyEl);
      if (history.length === 0) {
        historyPanelEl.hidden = true;
      } else {
        historyPanelEl.hidden = false;
        if (historyCountEl) historyCountEl.textContent = `${history.length} 条`;
        if (bankMetaEl) {
          bankMetaEl.textContent = md.bank_built_at ? `指纹库 ${md.bank_built_at}` : "";
        }
        for (const rec of history) {
          const decisionMeta = formatModelDetectDecision(rec.decision);
          const prob = toFiniteNum(rec.probability);
          const statusChildren = [
            createEl("span", { className: `badge badge--${decisionMeta.tone}`, text: decisionMeta.label }),
          ];
          if (rec.drifted) {
            statusChildren.push(createEl("span", { className: "badge badge--bad", text: "漂移" }));
          }
          const usable = toFiniteNum(rec.usable_samples) ?? 0;
          const total = toFiniteNum(rec.total_samples) ?? 0;
          const sampleText = total > 0
            ? `${usable}/${total} · ${formatModelDetectDuration(rec.duration_ms)}`
            : formatModelDetectDuration(rec.duration_ms);
          const row = createEl("tr", rec.decision === "error" || rec.drifted ? { className: "row--error" } : null, [
            createEl("td", { className: "measured", text: formatLocalDateTime(rec.finished_at_ms || rec.started_at_ms) }),
            createEl("td", { text: rec.trigger === "manual" ? "手动" : "定时" }),
            createEl("td", { className: "measured", text: rec.model_id || "—" }),
            createEl("td", { text: formatModelDetectProtocol(rec.protocol) }),
            createEl("td", {
              text: rec.prediction_name || rec.prediction || (rec.error ? rec.error : "—"),
              attrs: rec.error ? { title: rec.error } : null,
            }),
            createEl("td", { className: "num", text: prob !== null ? formatPercent(prob) : "—" }),
            createEl("td", null, [createEl("div", { className: "model-detect-status-cell" }, statusChildren)]),
            createEl("td", { className: "num", text: sampleText }),
          ]);
          historyTbodyEl.appendChild(row);
        }
      }
    }

    scheduleModelDetectPoll();
  }

  async function submitModelDetectConfig() {
    if (state.modelDetectForm.saving) return;
    const enabled = state.modelDetectForm.enabled;
    const modelId = String(state.modelDetectForm.modelId || "").trim();
    const rawInterval = String(state.modelDetectForm.intervalMinutes || "").trim();
    const interval = /^\d+$/.test(rawInterval) ? Number(rawInterval) : NaN;
    if (enabled && !modelId) {
      state.modelDetectForm.syncError = "启用模型检测前请先输入需要检测的模型 ID。";
      renderModelDetectSection();
      return;
    }
    if (!Number.isSafeInteger(interval) || interval < 1 || interval > 10080) {
      state.modelDetectForm.syncError = "检测间隔须为 1 到 10080 分钟的整数。";
      renderModelDetectSection();
      return;
    }

    state.modelDetectForm.saving = true;
    state.modelDetectForm.syncError = null;
    renderModelDetectSection();

    try {
      const response = await fetch("/api/model-detect/config", {
        method: "PUT",
        credentials: "same-origin",
        headers: {
          "Content-Type": "application/json",
          Accept: "application/json",
        },
        body: JSON.stringify({
          enabled,
          model_id: modelId,
          interval_minutes: interval,
          protocol: state.modelDetectForm.protocol,
        }),
      });
      if (response.status === 401) {
        window.location.assign("/");
        return;
      }
      let body = null;
      try {
        body = await response.json();
      } catch (_err) {
        body = null;
      }
      if (!response.ok) {
        throw new Error(body && body.error ? String(body.error) : `保存模型检测配置失败（HTTP ${response.status}）`);
      }
      state.modelDetectForm.dirty = false;
      state.modelDetectVersion += 1;
      if (body && body.model_detect && typeof body.model_detect === "object") {
        state.modelDetect = body.model_detect;
      }
    } catch (err) {
      state.modelDetectForm.syncError = err && err.message ? err.message : "保存模型检测配置失败。";
    } finally {
      state.modelDetectForm.saving = false;
      renderModelDetectSection();
    }
  }

  async function triggerModelDetectRun() {
    if (state.modelDetectForm.triggering) return;
    state.modelDetectForm.triggering = true;
    state.modelDetectForm.syncError = null;
    renderModelDetectSection();

    try {
      const response = await fetch("/api/model-detect/run", {
        method: "POST",
        credentials: "same-origin",
        headers: { Accept: "application/json" },
      });
      if (response.status === 401) {
        window.location.assign("/");
        return;
      }
      let body = null;
      try {
        body = await response.json();
      } catch (_err) {
        body = null;
      }
      if (!response.ok) {
        throw new Error(body && body.error ? String(body.error) : `触发模型检测失败（HTTP ${response.status}）`);
      }
      state.modelDetectVersion += 1;
      if (body && body.model_detect && typeof body.model_detect === "object") {
        state.modelDetect = body.model_detect;
      }
    } catch (err) {
      state.modelDetectForm.syncError = err && err.message ? err.message : "触发模型检测失败。";
    } finally {
      state.modelDetectForm.triggering = false;
      renderModelDetectSection();
    }
  }

  async function submitFastModeConfig() {
    if (state.fastModeForm.saving) return;
    const mode = state.fastModeForm.mode;
    const payload = { mode };
    if (mode === "auto") {
      const raw = String(state.fastModeForm.threshold || "").trim();
      const thresholdNum = /^\d+(?:\.\d{1,2})?$/.test(raw) ? Number(raw) : NaN;
      if (!Number.isFinite(thresholdNum) || thresholdNum < 0 || thresholdNum > 1e9) {
        state.fastModeForm.syncError = "安全额度临界值必须为不小于 0 且最多两位小数的美元数值。";
        renderTopStatus();
        renderQuotaSection();
        return;
      }
      payload.threshold_usd = thresholdNum;
    } else if (mode === "reset_credits") {
      const raw = state.fastModeForm.creditThreshold;
      const count = Number(raw);
      if (!/^\d+$/.test(raw) || !Number.isSafeInteger(count) || count < 1) {
        state.fastModeForm.syncError = "重置卡数量临界值必须为正整数。";
        renderTopStatus();
        renderQuotaSection();
        return;
      }
      payload.reset_credit_threshold = count;
    }

    state.fastModeForm.saving = true;
    state.fastModeForm.syncError = null;
    renderQuotaSection();

    try {
      const response = await fetch("/api/fast-mode", {
        method: "PUT",
        credentials: "same-origin",
        headers: {
          "Content-Type": "application/json",
          Accept: "application/json",
        },
        body: JSON.stringify(payload),
      });
      if (response.status === 401) {
        window.location.assign("/");
        return;
      }
      let body = null;
      try {
        body = await response.json();
      } catch (_err) {
        body = null;
      }
      if (!response.ok) {
        throw new Error(
          body && body.error
            ? String(body.error)
            : `保存 Fast 模式配置失败（HTTP ${response.status}）`
        );
      }

      state.fastModeForm.dirty = false;
      state.fastModeForm.syncError = body && body.sync_error ? String(body.sync_error) : null;
      if (state.weightAdjust && typeof state.weightAdjust === "object") {
        state.weightAdjust.fast_mode_error = state.fastModeForm.syncError || "";
      }
      if (body && body.fast_mode && typeof body.fast_mode === "object" && state.sections.quota.data) {
        const nextFastMode = { ...body.fast_mode };
        if (mode === "always_on" || mode === "always_off") {
          const previous = state.sections.quota.data.fast_mode;
          nextFastMode.total_safe_usd = previous?.total_safe_usd;
          nextFastMode.total_reset_credits = previous?.total_reset_credits;
        }
        state.sections.quota.data = {
          ...state.sections.quota.data,
          fast_mode: nextFastMode,
        };
      }
    } catch (err) {
      state.fastModeForm.syncError = err && err.message ? err.message : "保存 Fast 模式配置失败。";
    } finally {
      state.fastModeForm.saving = false;
      renderTopStatus();
      renderQuotaSection();
    }
  }

  async function submitResetCreditPolicy() {
    if (state.resetCreditForm.saving) return;
    const quotaEnabled = state.resetCreditForm.quotaEnabled;
    const expiryEnabled = state.resetCreditForm.expiryEnabled;
    const mode = computeResetCreditMode(quotaEnabled, expiryEnabled);
    const payload = { mode };

    if (quotaEnabled) {
      const rawPercent = String(state.resetCreditForm.percent || "").trim();
      const percent = /^\d+$/.test(rawPercent) ? Number(rawPercent) : NaN;
      if (!Number.isSafeInteger(percent) || percent < 0 || percent > 99) {
        state.resetCreditForm.syncError = "剩余百分比阈值必须为 0 到 99 之间的整数。";
        renderTopStatus();
        renderQuotaSection();
        return;
      }
      const rawGuard = state.resetCreditForm.guardMinutes.trim();
      const guard = /^\d+$/.test(rawGuard) ? Number(rawGuard) : NaN;
      if (!Number.isSafeInteger(guard) || guard < 0 || guard > 153722867) {
        state.resetCreditForm.syncError = "周额度重置前停用时间须为 0 到 153722867 之间的整数分钟。";
        renderTopStatus();
        renderQuotaSection();
        return;
      }
      payload.weekly_reset_guard_minutes = guard;
      payload.window = state.resetCreditForm.window;
      payload.percent = percent;
    }

    if (expiryEnabled) {
      const rawMinutes = String(state.resetCreditForm.minutes || "").trim();
      const minutes = /^\d+$/.test(rawMinutes) ? Number(rawMinutes) : NaN;
      if (!Number.isSafeInteger(minutes) || minutes < 1 || minutes > 153722867) {
        state.resetCreditForm.syncError = "到期倒计时阈值必须为 1 到 153722867 之间的正整数分钟。";
        renderTopStatus();
        renderQuotaSection();
        return;
      }
      payload.minutes = minutes;
    }

    state.resetCreditForm.saving = true;
    state.resetCreditForm.syncError = null;
    renderQuotaSection();

    try {
      const response = await fetch("/api/reset-credit-policy", {
        method: "PUT",
        credentials: "same-origin",
        headers: {
          "Content-Type": "application/json",
          Accept: "application/json",
        },
        body: JSON.stringify(payload),
      });
      if (response.status === 401) {
        window.location.assign("/");
        return;
      }
      let body = null;
      try {
        body = await response.json();
      } catch (_err) {
        body = null;
      }
      if (!response.ok) {
        throw new Error(
          body && body.error
            ? String(body.error)
            : `保存重置卡使用策略失败（HTTP ${response.status}）`
        );
      }

      state.resetCreditForm.dirty = false;
      state.resetCreditPolicyVersion += 1;
      state.resetCreditForm.syncError = body && body.sync_error ? String(body.sync_error) : null;
      if (body && body.reset_credit_policy && typeof body.reset_credit_policy === "object") {
        state.resetCreditPolicy = { ...body.reset_credit_policy };
      }
    } catch (err) {
      state.resetCreditForm.syncError = err && err.message ? err.message : "保存重置卡使用策略失败。";
    } finally {
      state.resetCreditForm.saving = false;
      renderTopStatus();
      renderQuotaSection();
    }
  }

  function scheduleAutoRefresh() {
    if (state.refreshTimerId !== null) {
      window.clearInterval(state.refreshTimerId);
    }
    state.refreshTimerId = window.setInterval(function () {
      if (!document.hidden) {
        fetchDashboard({ range: state.range });
      }
    }, REFRESH_INTERVAL_MS);
  }

  /* ------------------------------------------------------------------------
     Event Wiring
     ------------------------------------------------------------------------ */

  function selectRange(nextRange, pushHistory) {
    if (!RANGE_LABELS.has(nextRange)) return;
    const changed = state.range !== nextRange;
    state.range = nextRange;
    syncRangeToUrl(nextRange, pushHistory);
    updateRangeControls();
    if (changed) {
      // Immediately switch UI to target range's own caches (never showing other range mislabeled)
      renderAccessKeysSection();
      renderUsageSection();
    }
    scheduleAutoRefresh();
    fetchDashboard({ range: nextRange });
  }

  function selectRankTab(tabKey) {
    state.activeRankTab = tabKey;
    const tabs = document.querySelectorAll("[data-rank-tab]");
    for (const tab of tabs) {
      const isSelected = tab.dataset.rankTab === tabKey;
      tab.setAttribute("aria-selected", String(isSelected));
      const panelId = tab.getAttribute("aria-controls");
      const panel = panelId ? byId(panelId) : null;
      if (panel) panel.hidden = !isSelected;
    }
    if (tabKey === "models") void fetchModelCacheRates();
    else cancelModelCacheRequest();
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

  function moveChartFocus(event, chart, length) {
    switch (event.key) {
      case "ArrowRight":
        chart.focusedIndex = Math.min(length - 1, chart.focusedIndex + 1);
        break;
      case "ArrowLeft":
        chart.focusedIndex = chart.focusedIndex < 0 ? length - 1 : Math.max(0, chart.focusedIndex - 1);
        break;
      case "Home":
        chart.focusedIndex = 0;
        break;
      case "End":
        chart.focusedIndex = length - 1;
        break;
      default:
        return false;
    }
    event.preventDefault();
    return true;
  }

  function observeChartSize(canvas, render) {
    if (typeof ResizeObserver === "function") {
      new ResizeObserver(render).observe(canvas);
    } else {
      window.addEventListener("resize", render);
    }
  }

  function wireEvents() {
    wireCostToggle("[data-relative-cost]", "showRelativeCost", enabled => {
      document.documentElement.classList.toggle("show-relative-cost", enabled);
    });
    wireCostToggle("[data-use-cny]", "useCny", enabled => {
      state.useCny = enabled;
      if (state.sections.quota.data) {
        renderAccessKeysSection();
        renderUsageSection();
      }
    });

    const rangeButtons = document.querySelectorAll("[data-range]");
    const refreshBtn = byId("refresh-btn");
    const accessKeyTable = byId("access-keys-table");
    accessKeyTable.tHead.addEventListener("focusin", event => {
      const stickyRight = accessKeyTable.tHead.rows[0].cells[0].getBoundingClientRect().right;
      const overlap = stickyRight - event.target.getBoundingClientRect().left;
      if (overlap > 0) byId("access-keys-scroll").scrollLeft -= overlap;
    });
    if ("commandForElement" in HTMLButtonElement.prototype) {
      accessKeyTable.addEventListener("command", event => {
        if (event.command === "--sort") setAccessKeySort(event.source);
      });
    } else {
      for (const button of accessKeyTable.tHead.querySelectorAll('button[command="--sort"]')) {
        button.addEventListener("click", () => setAccessKeySort(button));
      }
    }

    for (const btn of rangeButtons) {
      btn.addEventListener("click", function () {
        selectRange(btn.dataset.range, true);
      });
    }

    const fastModeFormEl = byId("quota-fast-mode-controls");
    if (fastModeFormEl) {
      fastModeFormEl.addEventListener("click", function (ev) {
        const modeBtn = ev.target && typeof ev.target.closest === "function"
          ? ev.target.closest("button[data-fast-mode]")
          : null;
        if (modeBtn && !modeBtn.disabled) {
          const nextMode = modeBtn.dataset.fastMode;
          if (nextMode && state.fastModeForm.mode !== nextMode) {
            state.fastModeForm.mode = nextMode;
            state.fastModeForm.dirty = true;
            state.fastModeForm.syncError = null;
            renderQuotaSection();
          }
          return;
        }
        const presetBtn = ev.target && typeof ev.target.closest === "function"
          ? ev.target.closest("button[data-fast-threshold]")
          : null;
        if (presetBtn && !presetBtn.disabled) {
          const nextThreshold = presetBtn.dataset.fastThreshold;
          if (nextThreshold != null) {
            state.fastModeForm.threshold = formatThresholdInput(nextThreshold);
            state.fastModeForm.dirty = true;
            state.fastModeForm.syncError = null;
            renderQuotaSection();
          }
        }
      });

      for (const [id, field] of [["fast-mode-threshold-input", "threshold"], ["fast-mode-credit-input", "creditThreshold"]]) {
        const input = byId(id);
        input.addEventListener("input", function () {
          state.fastModeForm[field] = input.value;
          state.fastModeForm.dirty = true;
          state.fastModeForm.syncError = null;
          const writable = !(state.sections.quota.data && state.sections.quota.data.fast_mode && state.sections.quota.data.fast_mode.writable === false);
          updateFastModePresetStates(!writable || state.fastModeForm.saving || state.fastModeForm.mode !== "auto");
          setControlHint(byId("fast-mode-control-hint"), writable, true);
        });
      }

      fastModeFormEl.addEventListener("submit", function (ev) {
        ev.preventDefault();
        submitFastModeConfig();
      });
    }

    const resetCreditFormEl = byId("quota-reset-credit-controls");
    if (resetCreditFormEl) {
      resetCreditFormEl.addEventListener("click", function (ev) {
        const winBtn = ev.target && typeof ev.target.closest === "function"
          ? ev.target.closest("button[data-reset-window]")
          : null;
        if (winBtn && !winBtn.disabled) {
          const nextWindow = winBtn.dataset.resetWindow;
          if (nextWindow && state.resetCreditForm.window !== nextWindow) {
            state.resetCreditForm.window = nextWindow;
            state.resetCreditForm.dirty = true;
            state.resetCreditForm.syncError = null;
            renderQuotaSection();
          }
        }
      });

      const quotaToggleEl = byId("reset-credit-quota-toggle");
      if (quotaToggleEl) {
        quotaToggleEl.addEventListener("change", function () {
          state.resetCreditForm.quotaEnabled = quotaToggleEl.checked;
          state.resetCreditForm.dirty = true;
          state.resetCreditForm.syncError = null;
          renderQuotaSection();
        });
      }

      const expiryToggleEl = byId("reset-credit-expiry-toggle");
      if (expiryToggleEl) {
        expiryToggleEl.addEventListener("change", function () {
          state.resetCreditForm.expiryEnabled = expiryToggleEl.checked;
          state.resetCreditForm.dirty = true;
          state.resetCreditForm.syncError = null;
          renderQuotaSection();
        });
      }

      for (const [id, field] of [
        ["reset-credit-percent-input", "percent"],
        ["reset-credit-guard-input", "guardMinutes"],
        ["reset-credit-minutes-input", "minutes"],
      ]) {
        const input = byId(id);
        if (!input) continue;
        input.addEventListener("input", function () {
          state.resetCreditForm[field] = input.value;
          state.resetCreditForm.dirty = true;
          state.resetCreditForm.syncError = null;
          const writable = !(state.resetCreditPolicy && state.resetCreditPolicy.writable === false);
          setControlHint(byId("reset-credit-control-hint"), writable, true);
        });
      }

      resetCreditFormEl.addEventListener("submit", function (ev) {
        ev.preventDefault();
        submitResetCreditPolicy();
      });
    }

    const modelDetectFormEl = byId("model-detect-form");
    if (modelDetectFormEl) {
      modelDetectFormEl.addEventListener("click", function (ev) {
        const protoBtn = ev.target && typeof ev.target.closest === "function"
          ? ev.target.closest("button[data-detect-protocol]")
          : null;
        if (protoBtn && !protoBtn.disabled) {
          const nextProto = protoBtn.dataset.detectProtocol;
          if (nextProto && state.modelDetectForm.protocol !== nextProto) {
            state.modelDetectForm.protocol = nextProto;
            state.modelDetectForm.dirty = true;
            state.modelDetectForm.syncError = null;
            renderModelDetectSection();
          }
        }
      });

      const enabledToggleEl = byId("model-detect-enabled-toggle");
      if (enabledToggleEl) {
        enabledToggleEl.addEventListener("change", function () {
          state.modelDetectForm.enabled = enabledToggleEl.checked;
          state.modelDetectForm.dirty = true;
          state.modelDetectForm.syncError = null;
          renderModelDetectSection();
        });
      }

      for (const [id, field] of [
        ["model-detect-model-input", "modelId"],
        ["model-detect-interval-input", "intervalMinutes"],
      ]) {
        const input = byId(id);
        if (!input) continue;
        input.addEventListener("input", function () {
          state.modelDetectForm[field] = input.value;
          state.modelDetectForm.dirty = true;
          state.modelDetectForm.syncError = null;
          const writable = !(state.modelDetect && state.modelDetect.writable === false);
          setControlHint(byId("model-detect-control-hint"), writable, true);
        });
      }

      modelDetectFormEl.addEventListener("submit", function (ev) {
        ev.preventDefault();
        submitModelDetectConfig();
      });
    }
    const modelDetectRunBtn = byId("model-detect-run-btn");
    if (modelDetectRunBtn) {
      modelDetectRunBtn.addEventListener("click", function () {
        void triggerModelDetectRun();
      });
    }
    byId("topbar-range-select").addEventListener("change", (event) => {
      selectRange(event.currentTarget.value, true);
    });
    if (refreshBtn) {
      refreshBtn.addEventListener("click", function () {
        scheduleAutoRefresh();
        fetchDashboard({ range: state.range });
      });
    }

    // Ranking tabs
    const rankTabs = document.querySelectorAll("[data-rank-tab]");
    for (const tab of rankTabs) {
      tab.addEventListener("click", function () {
        selectRankTab(tab.dataset.rankTab);
      });
    }

    // Ranking expand/collapse buttons
    const expandBtns = document.querySelectorAll("[data-rank-expand]");
    for (const btn of expandBtns) {
      btn.addEventListener("click", function () {
        const key = btn.dataset.rankExpand;
        if (!key) return;
        state.expandedRankTabs[key] = !state.expandedRankTabs[key];
        const activeUsage = state.usageByRange[state.range];
        const rankings = activeUsage.data && activeUsage.data.rankings ? activeUsage.data.rankings : null;
        renderRankings(rankings, Boolean(activeUsage.data), Boolean(activeUsage.error));
      });
    }

    // Chart pointer & keyboard inspection
    const canvas = byId("usage-trend-canvas");
    if (canvas) {
      canvas.addEventListener("pointermove", function (ev) {
        const idx = findChartIndexAtClientX(canvas, ev.clientX);
        if (idx !== state.chart.hoveredIndex) {
          state.chart.hoveredIndex = idx;
          renderTrendChart();
        }
      });

      canvas.addEventListener("pointerleave", function () {
        if (state.chart.hoveredIndex !== -1) {
          state.chart.hoveredIndex = -1;
          renderTrendChart();
        }
      });

      canvas.addEventListener("keydown", function (ev) {
        const len = state.chart.series.length;
        if (len === 0) return;
        if (moveChartFocus(ev, state.chart, len)) {
          renderTrendChart();
        } else if (ev.key === "Escape") {
          state.chart.focusedIndex = -1;
          renderTrendChart();
        }
      });

      canvas.addEventListener("blur", function () {
        if (state.chart.focusedIndex !== -1) {
          state.chart.focusedIndex = -1;
          renderTrendChart();
        }
      });

      observeChartSize(canvas, renderTrendChart);
    }

    const metricGroup = byId("access-keys-trend-metrics");
    if (metricGroup) {
      const buttons = metricGroup.querySelectorAll("button[data-metric]");
      for (const button of buttons) {
        button.addEventListener("click", function () {
          const { metric } = button.dataset;
          const chart = state.accessKeyTrend;
          if (chart.metric === metric) return;

          chart.metric = metric;
          for (const control of buttons) {
            control.setAttribute("aria-pressed", String(control === button));
          }
          const { label } = ACCESS_KEY_TREND_METRICS[metric];
          byId("access-keys-trend-selected-metric").textContent = label;
          byId("access-keys-trend-details-summary").textContent = `查看${label}分桶明细`;
          byId("access-keys-trend-table-caption").textContent = `AccessKey ${label}分桶明细`;
          setAccessKeyTrendLiveText("");
          renderAccessKeyTrendSection(state.range, state.accessKeysByRange[state.range]);
        });
      }
    }

    // AccessKey trend legend toggles and chart inspection.
    const akLegend = byId("access-keys-trend-legend");
    if (akLegend) {
      akLegend.addEventListener("click", function (ev) {
        const btn = ev.target && typeof ev.target.closest === "function"
          ? ev.target.closest("button[data-trend-key-id]")
          : null;
        if (!btn) return;
        const keyId = btn.dataset.trendKeyId;
        if (!keyId) return;
        const chart = state.accessKeyTrend;
        if (chart.hiddenKeyIds.has(keyId)) {
          chart.hiddenKeyIds.delete(keyId);
          btn.setAttribute("aria-pressed", "true");
        } else {
          chart.hiddenKeyIds.add(keyId);
          btn.setAttribute("aria-pressed", "false");
        }
        const visibleAfter = getVisibleAccessKeyTrendSeries();
        if (visibleAfter.length === 0) {
          chart.hoveredIndex = -1;
          chart.focusedIndex = -1;
          chart.interactionSource = null;
          renderAccessKeyTrendChart(true);
        } else {
          renderAccessKeyTrendChart(false);
        }
        renderAccessKeyTrendTable();
      });
    }

    const akDetails = byId("access-keys-trend-details");
    if (akDetails) akDetails.addEventListener("toggle", renderAccessKeyTrendTable);

    const akCanvas = byId("access-keys-trend-canvas");
    if (akCanvas) {
      akCanvas.addEventListener("pointermove", function (ev) {
        if (ev.pointerType === "touch") return;
        const idx = findAccessKeyChartIndexAtClientX(akCanvas, ev.clientX);
        if (idx !== state.accessKeyTrend.hoveredIndex) {
          state.accessKeyTrend.hoveredIndex = idx;
          renderAccessKeyTrendChart(false);
        }
      });

      akCanvas.addEventListener("pointerleave", function (ev) {
        if (ev.pointerType === "touch") return;
        if (state.accessKeyTrend.hoveredIndex !== -1) {
          state.accessKeyTrend.hoveredIndex = -1;
          renderAccessKeyTrendChart(false);
        }
      });

      akCanvas.addEventListener("pointerdown", function (ev) {
        if (ev.pointerType === "mouse" && ev.button !== 0) return;
        const idx = findAccessKeyChartIndexAtClientX(akCanvas, ev.clientX);
        if (idx < 0) return;
        const chart = state.accessKeyTrend;
        chart.focusedIndex = idx;
        chart.interactionSource = "tap";
        if (ev.pointerType !== "mouse") {
          chart.hoveredIndex = -1;
        }
        renderAccessKeyTrendChart(true);
      });

      akCanvas.addEventListener("keydown", function (ev) {
        const chart = state.accessKeyTrend;
        const len = chart.buckets.length;
        if (len === 0 || getVisibleAccessKeyTrendSeries().length === 0) return;
        if (moveChartFocus(ev, chart, len)) {
          chart.hoveredIndex = -1;
          chart.interactionSource = "keyboard";
          renderAccessKeyTrendChart(true);
        } else if (ev.key === "Escape") {
          if (chart.focusedIndex !== -1) {
            chart.focusedIndex = -1;
            chart.interactionSource = null;
            renderAccessKeyTrendChart(false);
          }
        }
      });

      akCanvas.addEventListener("blur", function () {
        const chart = state.accessKeyTrend;
        if (chart.interactionSource === "keyboard" && chart.focusedIndex !== -1) {
          chart.focusedIndex = -1;
          chart.interactionSource = null;
          renderAccessKeyTrendChart(false);
        }
      });

      observeChartSize(akCanvas, () => renderAccessKeyTrendChart(false));
    }

    // Browser history back/forward
    window.addEventListener("popstate", function () {
      const urlRange = readRangeFromUrl();
      if (urlRange !== state.range) {
        state.range = urlRange;
        updateRangeControls();
        renderAccessKeysSection();
        renderUsageSection();
        fetchDashboard({ range: urlRange });
      }
    });

    // Refresh promptly if tab returns to visible after interval elapsed
    document.addEventListener("visibilitychange", function () {
      if (document.hidden) {
        cancelModelCacheRequest();
        stopModelDetectPoll();
      } else {
        scheduleModelDetectPoll();
        if (state.lastSyncMs && (Date.now() - state.lastSyncMs) >= REFRESH_INTERVAL_MS) {
          fetchDashboard({ range: state.range });
        } else {
          void fetchModelCacheRates();
        }
      }
    });
  }

  /* ------------------------------------------------------------------------
     Bootstrap
     ------------------------------------------------------------------------ */

  function init() {
    const topbar = document.querySelector(".topbar");
    const updateTopbarHeight = () => {
      document.documentElement.style.setProperty("--topbar-height", `${topbar.offsetHeight}px`);
    };
    updateTopbarHeight();
    if (typeof ResizeObserver === "function") {
      new ResizeObserver(updateTopbarHeight).observe(topbar);
    } else {
      window.addEventListener("resize", updateTopbarHeight);
    }

    state.range = readRangeFromUrl();
    syncRangeToUrl(state.range, false);
    updateRangeControls();
    wireEvents();
    renderAll();

    state.countdownTimerId = window.setInterval(tickCountdowns, 1000);
    scheduleAutoRefresh();
    fetchDashboard({ range: state.range });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
