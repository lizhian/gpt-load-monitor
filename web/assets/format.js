/** @param {string | number} id */
export function hasExactID(id) {
  return typeof id === "string" || Number.isSafeInteger(id);
}

/** @param {string} locale @param {Intl.NumberFormatOptions} [options] */
function numberFormatter(locale, options) {
  if (typeof Intl === "undefined" || !Intl.NumberFormat) {
    return (/** @type {number} */ value) => value.toLocaleString(locale, options);
  }
  return new Intl.NumberFormat(locale, options).format;
}

const formatCount = numberFormatter("zh-CN");
const formatAverage = numberFormatter("zh-CN", { maximumFractionDigits: 1 });
const formatQuantity = numberFormatter("zh-CN", { maximumFractionDigits: 2 });
const formatMoney = numberFormatter("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 });

/** @param {unknown} v */
export function toFiniteNum(v) {
  if (typeof v === "number" && Number.isFinite(v)) return v;
  if (typeof v === "string" && v.trim() !== "") {
    const n = Number(v);
    if (Number.isFinite(n)) return n;
  }
  return null;
}

/** @param {unknown} v @param {string} [fallback] */
export function formatInt(v, fallback) {
  const n = toFiniteNum(v);
  if (n === null) return fallback !== undefined ? fallback : "—";
  const rounded = Math.round(n);
  return formatCount(rounded || 0);
}

/** @param {unknown} v @param {string} [fallback] */
export function formatCompactInt(v, fallback) {
  const n = toFiniteNum(v);
  if (n === null) return fallback !== undefined ? fallback : "—";
  const abs = Math.abs(n);
  if (abs === 0) return "0";
  if (abs >= 1e9) return (n / 1e9).toFixed(2) + "B";
  if (abs >= 1e6) return (n / 1e6).toFixed(2) + "M";
  if (abs >= 1e4) return (n / 1e3).toFixed(1) + "K";
  return formatCount(Math.round(n));
}

/** @param {unknown} value */
export function formatAccessKeyTokens(value) {
  const tokens = toFiniteNum(value);
  if (tokens === null) return "暂无";
  if (tokens >= 1000) {
    const thousands = Math.round(tokens / 10) / 100;
    return thousands >= 1000 ? (tokens / 1e6).toFixed(2) + "M" : thousands + "K";
  }
  return formatInt(tokens);
}

/** @param {unknown} v */
export function formatTokensPerRequest(v) {
  const n = toFiniteNum(v);
  if (n === null) return "暂无";
  const abs = Math.abs(n);
  if (abs === 0) return "0";
  if (abs >= 1e6) return (n / 1e6).toFixed(2) + "M";
  if (abs >= 1e4) return (n / 1e3).toFixed(1) + "K";
  return formatAverage(n);
}

/** @param {unknown} ratio @param {string} [fallback] */
export function formatPercent(ratio, fallback) {
  const n = toFiniteNum(ratio);
  if (n === null) return fallback !== undefined ? fallback : "—";
  const pct = n * 100;
  if (pct === 0 || Object.is(pct, -0)) return "0%";
  if (pct === 100) return "100%";
  return pct.toFixed(1) + "%";
}

/** @param {unknown} percentValue */
export function formatSafeLevelPercent(percentValue) {
  const n = toFiniteNum(percentValue);
  if (n === null) return "暂无";
  const normalized = Object.is(n, -0) ? 0 : n;
  return normalized.toFixed(1) + "%";
}

/** @param {unknown} raw */
export function parseNanoUsd(raw) {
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

/** @param {unknown} amount */
export function formatAmount(amount, fallback = "—", symbol = "$") {
  const n = toFiniteNum(amount);
  if (n === null) return fallback;
  const abs = Math.abs(n);
  if (abs === 0) return symbol + "0.00";
  const sign = n < 0 ? "-" : "";
  if (abs < 0.01) return sign + symbol + abs.toFixed(4);
  if (abs < 100) return sign + symbol + abs.toFixed(2);
  return sign + symbol + formatMoney(abs);
}

/** @param {unknown} usd */
export function formatUsdFixed2(usd) {
  const n = toFiniteNum(usd);
  if (n === null) return "暂无";
  const rounded = Math.round(n * 100) / 100;
  const abs = Math.abs(rounded);
  if (abs === 0) return "$0.00";
  const sign = rounded < 0 ? "-" : "";
  return sign + "$" + formatMoney(abs);
}

/** @param {unknown} raw @param {string} [fallback] */
export function formatUsdFromNano(raw, fallback) {
  return formatAmount(parseNanoUsd(raw), fallback);
}

/** @param {unknown} value @param {string} unit */
export function formatRawUnitValue(value, unit) {
  const n = toFiniteNum(value);
  if (n === null) return null;
  if (unit === "percent") {
    return (Number.isInteger(n) ? String(n) : n.toFixed(1)) + "%";
  }
  const formatted = formatQuantity(n);
  return unit ? `${formatted} ${unit}` : formatted;
}
