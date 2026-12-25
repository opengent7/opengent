import { i18n } from "~/i18n";
import { getCurrentTimeZone, resolveTimeZone } from "~/lib/timezones";

export { getCurrentTimeZone, setCurrentTimeZone } from "~/lib/timezones";

const MAX_FORMATTER_CACHE = 64;
const dateTimeFormatCache = new Map<string, Intl.DateTimeFormat>();
const numberFormatCache = new Map<string, Intl.NumberFormat>();
const relativeTimeFormatCache = new Map<string, Intl.RelativeTimeFormat>();

function getCached<T>(cache: Map<string, T>, key: string, create: () => T): T {
  const existing = cache.get(key);
  if (existing !== undefined) return existing;
  const created = create();
  if (cache.size >= MAX_FORMATTER_CACHE) {
    const oldest = cache.keys().next().value;
    if (oldest !== undefined) cache.delete(oldest);
  }
  cache.set(key, created);
  return created;
}

function getDateTimeFormatter(
  locale: string,
  cacheKey: string,
  options: Intl.DateTimeFormatOptions,
): Intl.DateTimeFormat {
  return getCached(
    dateTimeFormatCache,
    `${locale}\u0000${cacheKey}`,
    () => new Intl.DateTimeFormat(locale, options),
  );
}

function getNumberFormatter(
  locale: string,
  cacheKey: string,
  options?: Intl.NumberFormatOptions,
): Intl.NumberFormat {
  return getCached(
    numberFormatCache,
    `${locale}\u0000${cacheKey}`,
    () => new Intl.NumberFormat(locale, options),
  );
}

function getRelativeTimeFormatter(locale: string): Intl.RelativeTimeFormat {
  return getCached(
    relativeTimeFormatCache,
    locale,
    () => new Intl.RelativeTimeFormat(locale, { numeric: "auto" }),
  );
}

type DateTimeParts = {
  year: number;
  month: number;
  day: number;
  hour: number;
  minute: number;
  second: number;
};

const LOCAL_DATE_TIME = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.(\d{1,3}))?)?$/;
const PROBE_DELTAS_MS = [-24 * 60 * 60 * 1000, 0, 24 * 60 * 60 * 1000] as const;

function partsInTimeZone(epoch: number, timeZone: string): DateTimeParts {
  const parts = getDateTimeFormatter("en-CA", `parts\u0000${timeZone}`, {
    timeZone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hourCycle: "h23",
  }).formatToParts(epoch);
  let year = 0;
  let month = 0;
  let day = 0;
  let hour = 0;
  let minute = 0;
  let second = 0;
  for (const item of parts) {
    if (item.type === "year") year = Number(item.value);
    else if (item.type === "month") month = Number(item.value);
    else if (item.type === "day") day = Number(item.value);
    else if (item.type === "hour") hour = Number(item.value);
    else if (item.type === "minute") minute = Number(item.value);
    else if (item.type === "second") second = Number(item.value);
  }
  return { year, month, day, hour, minute, second };
}

export function formatIsoDateParts(
  date: Date,
  timeZone: string,
): { year: number; month: number; day: number; iso: string } {
  const parts = getDateTimeFormatter("en-CA", `ymd\u0000${timeZone}`, {
    timeZone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  }).formatToParts(date);
  let yearStr = "";
  let monthStr = "";
  let dayStr = "";
  for (const item of parts) {
    if (item.type === "year") yearStr = item.value;
    else if (item.type === "month") monthStr = item.value;
    else if (item.type === "day") dayStr = item.value;
  }
  return {
    year: Number(yearStr),
    month: Number(monthStr),
    day: Number(dayStr),
    iso: `${yearStr}-${monthStr}-${dayStr}`,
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
    const checkedInstants = new Set<number>();
    let earliest: number | undefined;
    for (const deltaMs of PROBE_DELTAS_MS) {
      const offset = offsetAt(wallTime + deltaMs, resolvedTimeZone);
      const instant = wallTime - offset;
      if (checkedInstants.has(instant)) continue;
      checkedInstants.add(instant);
      if (sameDateTime(partsInTimeZone(instant, resolvedTimeZone), requested)) {
        if (earliest === undefined || instant < earliest) earliest = instant;
      }
    }
    if (earliest === undefined) return undefined;
    const milliseconds = Number((match[7] ?? "").padEnd(3, "0"));
    return new Date(earliest + milliseconds).toISOString();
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

function toEpochMs(date: string | Date): number {
  if (typeof date === "string") return Date.parse(date);
  if (typeof date === "number") return date;
  return date.getTime();
}

export function formatRelative(date: string | Date, now?: Date, locale = i18n.language): string {
  const nowMs = now ? now.getTime() : Date.now();
  const diff = (toEpochMs(date) - nowMs) / 1000;
  const rtf = getRelativeTimeFormatter(locale);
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
  const resolvedTimeZone = resolveTimeZone(timeZone, getCurrentTimeZone());
  return getDateTimeFormatter(locale, `dt\u0000${resolvedTimeZone}`, {
    dateStyle: "medium",
    timeStyle: "short",
    timeZone: resolvedTimeZone,
  }).format(toEpochMs(date));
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
  return `${getNumberFormatter(locale, `max${digits}`, { maximumFractionDigits: digits }).format(value)} ${BYTE_UNITS[unit]}`;
}

export function formatNumber(n: number, locale = i18n.language): string {
  return getNumberFormatter(locale, "num").format(n);
}

export function formatCompactNumber(n: number, locale = i18n.language): string {
  return getNumberFormatter(locale, "compact", { notation: "compact" }).format(n);
}

export function formatDate(
  date: string | Date,
  locale = i18n.language,
  timeZone = getCurrentTimeZone(),
): string {
  const resolvedTimeZone = resolveTimeZone(timeZone, getCurrentTimeZone());
  return getDateTimeFormatter(locale, `d\u0000${resolvedTimeZone}`, {
    dateStyle: "medium",
    timeZone: resolvedTimeZone,
  }).format(toEpochMs(date));
}

export function formatMonthDay(
  date: string | Date,
  locale = i18n.language,
  timeZone?: string,
): string {
  return getDateTimeFormatter(locale, `md\u0000${timeZone ?? ""}`, {
    month: "numeric",
    day: "numeric",
    ...(timeZone ? { timeZone } : {}),
  }).format(toEpochMs(date));
}

export function maskSecretLast4(last4: string): string {
  return `****${last4}`;
}
