import { i18n } from "~/i18n";
import { getCurrentTimeZone, resolveTimeZone } from "~/lib/timezones";

export { getCurrentTimeZone, setCurrentTimeZone } from "~/lib/timezones";

type DateTimeParts = {
  year: number;
  month: number;
  day: number;
  hour: number;
  minute: number;
  second: number;
};

const LOCAL_DATE_TIME = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,3}))?)?$/;

function partsInTimeZone(epoch: number, timeZone: string): DateTimeParts {
  const parts = new Intl.DateTimeFormat("en-CA", {
    timeZone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hourCycle: "h23",
  }).formatToParts(epoch);
  const part = (type: Intl.DateTimeFormatPartTypes) =>
    Number(parts.find((item) => item.type === type)?.value);
  return {
    year: part("year"),
    month: part("month"),
    day: part("day"),
    hour: part("hour"),
    minute: part("minute"),
    second: part("second"),
  };
}

function sameDateTime(a: DateTimeParts, b: DateTimeParts): boolean {
  return (
    a.year === b.year &&
    a.month === b.month &&
    a.day === b.day &&
    a.hour === b.hour &&
    a.minute === b.minute &&
    a.second === b.second
  );
}

function offsetAt(epoch: number, timeZone: string): number {
  const seconds = Math.trunc(epoch / 1000) * 1000;
  const zoned = partsInTimeZone(seconds, timeZone);
  return (
    Date.UTC(zoned.year, zoned.month - 1, zoned.day, zoned.hour, zoned.minute, zoned.second) -
    seconds
  );
}

/** DST 跳过的无效时间返回 undefined；DST 回拨的重复时间固定取较早瞬间。 */
export function localDateTimeToRFC3339(
  value?: string,
  timeZone = getCurrentTimeZone(),
): string | undefined {
  const match = value?.match(LOCAL_DATE_TIME);
  if (!match) return undefined;
  const requested: DateTimeParts = {
    year: Number(match[1]),
    month: Number(match[2]),
    day: Number(match[3]),
    hour: Number(match[4]),
    minute: Number(match[5]),
    second: Number(match[6] ?? 0),
  };
  const wallTime = Date.UTC(
    requested.year,
    requested.month - 1,
    requested.day,
    requested.hour,
    requested.minute,
    requested.second,
  );
  const normalized = new Date(wallTime);
  if (
    normalized.getUTCFullYear() !== requested.year ||
    normalized.getUTCMonth() + 1 !== requested.month ||
    normalized.getUTCDate() !== requested.day ||
    normalized.getUTCHours() !== requested.hour ||
    normalized.getUTCMinutes() !== requested.minute ||
    normalized.getUTCSeconds() !== requested.second
  ) {
    return undefined;
  }

  try {
    const resolvedTimeZone = resolveTimeZone(timeZone, getCurrentTimeZone());
    const candidates = new Set<number>();
    // 采样转换日前后两天的时区偏移，覆盖切换前后两种偏移，也兼容半小时 DST。
    for (let delta = -48; delta <= 48; delta += 6) {
      const offset = offsetAt(wallTime + delta * 60 * 60 * 1000, resolvedTimeZone);
      const instant = wallTime - offset;
      if (sameDateTime(partsInTimeZone(instant, resolvedTimeZone), requested)) {
        candidates.add(instant);
      }
    }
    if (candidates.size === 0) return undefined;
    const instant = Math.min(...candidates);
    const milliseconds = Number((match[7] ?? "").padEnd(3, "0"));
    return new Date(instant + milliseconds).toISOString();
  } catch {
    return undefined;
  }
}

export function rfc3339ToLocalDateTime(iso?: string, timeZone = getCurrentTimeZone()): string {
  if (!iso) return "";
  const ts = Date.parse(iso);
  if (Number.isNaN(ts)) return "";
  try {
    const resolvedTimeZone = resolveTimeZone(timeZone, getCurrentTimeZone());
    const p = partsInTimeZone(ts, resolvedTimeZone);
    const pad = (n: number) => String(n).padStart(2, "0");
    return `${p.year}-${pad(p.month)}-${pad(p.day)}T${pad(p.hour)}:${pad(p.minute)}`;
  } catch {
    return "";
  }
}

const UNITS: [Intl.RelativeTimeFormatUnit, number][] = [
  ["year", 365 * 24 * 3600],
  ["month", 30 * 24 * 3600],
  ["week", 7 * 24 * 3600],
  ["day", 24 * 3600],
  ["hour", 3600],
  ["minute", 60],
  ["second", 1],
];

export function formatRelative(
  date: string | Date,
  now: Date = new Date(),
  locale = i18n.language,
): string {
  const diff = (new Date(date).getTime() - now.getTime()) / 1000;
  const rtf = new Intl.RelativeTimeFormat(locale, { numeric: "auto" });
  for (const [unit, seconds] of UNITS) {
    if (Math.abs(diff) >= seconds || unit === "second") {
      return rtf.format(Math.round(diff / seconds), unit);
    }
  }
  return rtf.format(0, "second");
}

export function formatDateTime(
  date: string | Date,
  locale = i18n.language,
  timeZone = getCurrentTimeZone(),
): string {
  return new Intl.DateTimeFormat(locale, {
    dateStyle: "medium",
    timeStyle: "short",
    timeZone: resolveTimeZone(timeZone, getCurrentTimeZone()),
  }).format(new Date(date));
}

export function initials(name: string, email: string): string {
  const source = name.trim() || email;
  const parts = source.split(/\s+/).filter(Boolean);
  const letters =
    parts.length > 1 ? (parts[0]?.[0] ?? "") + (parts[1]?.[0] ?? "") : source.slice(0, 2);
  return letters.toUpperCase();
}

const BYTE_UNITS = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];

export function formatBytes(bytes: number, locale = i18n.language): string {
  let value = bytes;
  let unit = 0;
  while (Math.abs(value) >= 1024 && unit < BYTE_UNITS.length - 1) {
    value /= 1024;
    unit++;
  }
  const digits = unit === 0 || value >= 100 ? 0 : 1;
  return `${new Intl.NumberFormat(locale, { maximumFractionDigits: digits }).format(value)} ${BYTE_UNITS[unit]}`;
}

export function formatNumber(n: number, locale = i18n.language): string {
  return new Intl.NumberFormat(locale).format(n);
}

export function formatDate(
  date: string | Date,
  locale = i18n.language,
  timeZone = getCurrentTimeZone(),
): string {
  return new Intl.DateTimeFormat(locale, {
    dateStyle: "medium",
    timeZone: resolveTimeZone(timeZone, getCurrentTimeZone()),
  }).format(new Date(date));
}
