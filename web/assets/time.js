import { toFiniteNum } from "./format.js";

/** @typedef {{key: string, label: string} & ({hours: number, daysAgo?: undefined} | {daysAgo: number, hours?: undefined})} Preset */

const DISPLAY_TIMEZONE = "Asia/Shanghai";
const DAY_MS = 24 * 60 * 60 * 1000;
const BEIJING_OFFSET_MS = 8 * 60 * 60 * 1000;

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

/** @param {unknown} ms */
function getBeijingParts(ms) {
  const n = toFiniteNum(ms);
  if (n === null) return null;
  const d = new Date(n);
  if (Number.isNaN(d.getTime())) return null;
  if (BEIJING_PARTS_FORMATTER) {
    try {
      const parts = BEIJING_PARTS_FORMATTER.formatToParts(d);
      /** @type {Record<string, string>} */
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

/** @param {number} n */
function pad2(n) {
  return n < 10 ? "0" + n : String(n);
}

/** @param {unknown} ms */
export function formatLocalDateTime(ms) {
  const n = toFiniteNum(ms);
  if (n === null || n <= 0) return "—";
  const p = getBeijingParts(n);
  if (!p) return "—";
  return `${p.year}-${p.month}-${p.day} ${p.hour}:${p.minute}:${p.second}`;
}

/** @param {unknown} ms */
export function formatLocalShortTime(ms) {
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

// The usage report supplies a unit name. AccessKey series supply a width in ms.
const units = [
  { name: "天", ms: DAY_MS, pattern: /^(?:day|daily|(\d+)\s*(?:d|day|days))$/i },
  { name: "小时", ms: 3600000, pattern: /^(?:hour|hourly|(\d+)\s*(?:h|hr|hrs|hour|hours))$/i },
  { name: "分钟", ms: 60000, pattern: /^(?:minute|minutely|(\d+)\s*(?:m|min|mins|minute|minutes))$/i },
];

/** @param {string} count @param {string} name */
function intervalLabel(count, name) {
  return count === "1" ? `按${name}` : `每 ${count} ${name}`;
}

/** @param {string | undefined} granularity */
export function formatGranularityLabel(granularity) {
  const raw = String(granularity ?? "").trim();
  for (const unit of units) {
    const match = unit.pattern.exec(raw);
    if (match) return intervalLabel(match[1] ?? "1", unit.name);
  }
  return raw;
}

/** @param {number | null} widthMs */
export function formatBucketWidthLabel(widthMs) {
  const width = Math.round(toFiniteNum(widthMs) ?? 0);
  const unit = units.find(({ ms }) => width >= ms && width % ms === 0);
  return unit ? intervalLabel(String(width / unit.ms), unit.name) : "";
}

/** @param {Preset} range */
export function needsDateOnAxis(range, spanMs = 0) {
  return (range.hours !== undefined && range.hours > 36) || spanMs > 36 * 3600 * 1000;
}

/** @param {Preset} range @param {string | undefined} granularity */
export function isDayGranularity(range, granularity) {
  const raw = String(granularity ?? "").trim();
  const unit = units.find(({ pattern }) => pattern.test(raw));
  return unit ? unit.ms === DAY_MS : needsDateOnAxis(range);
}

/** @param {number} ms @param {Preset} range @param {boolean} isDay */
export function formatBucketAxisLabel(ms, range, isDay, spanMs = 0) {
  const p = getBeijingParts(ms);
  if (!p) return "";
  if (isDay) return `${p.month}-${p.day}`;
  if (needsDateOnAxis(range, spanMs)) {
    return `${p.month}-${p.day} ${p.hour}:${p.minute}`;
  }
  return `${p.hour}:${p.minute}`;
}

/**
 * @param {number} startMs
 * @param {number | null} endMs
 * @param {Preset} range
 * @param {string | undefined} granularity
 */
export function formatBucketSpan(startMs, endMs, range, granularity) {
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

/** @param {unknown} seconds */
export function formatDurationSeconds(seconds) {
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

/** @param {unknown} seconds */
export function formatWindowDuration(seconds) {
  const s = toFiniteNum(seconds);
  if (s === null || s <= 0) return "";
  const total = Math.round(s);
  if (total % 86400 === 0) return `${total / 86400} 天`;
  if (total % 3600 === 0) return `${total / 3600} 小时`;
  if (total % 60 === 0) return `${total / 60} 分钟`;
  return `${total} 秒`;
}

/** @param {unknown} resetAtMs @param {number} nowMs */
export function formatResetCountdown(resetAtMs, nowMs) {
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

/** @param {Preset} range */
export function calendarUsageStart(range, nowMs = Date.now()) {
  if (range.daysAgo === undefined) return null;
  const midnight = Math.floor((nowMs + BEIJING_OFFSET_MS) / DAY_MS) * DAY_MS - BEIJING_OFFSET_MS;
  return midnight - range.daysAgo * DAY_MS;
}
