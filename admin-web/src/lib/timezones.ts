const MAX_VALID_TIME_ZONE_CACHE = 512;
const MAX_DESCRIPTION_CACHE = 2048;
const MAX_SHORT_OFFSET_CACHE = 1024;
const MAX_EXTRA_ZONES_CACHE = 64;

const GMT_SHORT_OFFSET_LOCALES: ReadonlySet<string> = new Set(["en-US", "zh-CN"]);

let cachedTimeZones: string[] | undefined;
let cachedTimeZoneSet: ReadonlySet<string> | undefined;
const extraZonesCache = new Map<string, readonly string[]>();

export function getTimeZones(): string[] {
  if (cachedTimeZones) return cachedTimeZones;
  try {
    const zones = Intl.supportedValuesOf("timeZone");
    cachedTimeZones = zones.includes("UTC") ? zones : ["UTC", ...zones];
  } catch {
    cachedTimeZones = ["UTC", "Asia/Shanghai"];
  }
  return cachedTimeZones;
}

export function isKnownTimeZone(zone: string): boolean {
  if (!cachedTimeZoneSet) cachedTimeZoneSet = new Set(getTimeZones());
  return cachedTimeZoneSet.has(zone);
}

export function getTimeZonesWithExtra(extra?: string): readonly string[] {
  const base = getTimeZones();
  if (!extra || isKnownTimeZone(extra)) return base;
  const cached = extraZonesCache.get(extra);
  if (cached) return cached;
  const list = [extra, ...base];
  if (extraZonesCache.size >= MAX_EXTRA_ZONES_CACHE) {
    const oldest = extraZonesCache.keys().next().value;
    if (oldest !== undefined) extraZonesCache.delete(oldest);
  }
  extraZonesCache.set(extra, list);
  return list;
}

const validTimeZoneCache = new Map<string, boolean>();

export function isValidTimeZone(value?: string): value is string {
  if (!value) return false;
  if (isKnownTimeZone(value)) return true;
  const cached = validTimeZoneCache.get(value);
  if (cached !== undefined) return cached;
  let valid = false;
  try {
    new Intl.DateTimeFormat("en-US", { timeZone: value }).format(0);
    valid = true;
  } catch {
    valid = false;
  }
  if (validTimeZoneCache.size >= MAX_VALID_TIME_ZONE_CACHE) {
    const oldest = validTimeZoneCache.keys().next().value;
    if (oldest !== undefined) validTimeZoneCache.delete(oldest);
  }
  validTimeZoneCache.set(value, valid);
  return valid;
}

export function getBrowserTimeZone(): string {
  try {
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return isValidTimeZone(zone) ? zone : "UTC";
  } catch {
    return "UTC";
  }
}

export function resolveTimeZone(...candidates: (string | undefined)[]): string {
  return candidates.find(isValidTimeZone) ?? getBrowserTimeZone();
}

export type TimeZoneDescription = { name: string; offset: string };

const descriptions = new Map<string, TimeZoneDescription>();
const shortOffsetCache = new Map<string, string>();

function formatTimeZonePart(
  zone: string,
  locale: string,
  timeZoneName: "longGeneric" | "shortOffset",
  now: number,
): string {
  try {
    return (
      new Intl.DateTimeFormat(locale, { timeZone: zone, timeZoneName })
        .formatToParts(now)
        .find((p) => p.type === "timeZoneName")?.value ?? ""
    );
  } catch {
    return "";
  }
}

function shortOffsetCacheKey(zone: string, locale: string): string {
  const bucket = GMT_SHORT_OFFSET_LOCALES.has(locale) ? "en-US" : locale;
  return `${bucket}\u0000${zone}`;
}

export function describeTimeZone(zone: string, locale: string): TimeZoneDescription {
  const key = `${locale}\u0000${zone}`;
  const cached = descriptions.get(key);
  if (cached) return cached;
  const now = Date.now();
  const name = formatTimeZonePart(zone, locale, "longGeneric", now);
  const offsetKey = shortOffsetCacheKey(zone, locale);
  let offset = shortOffsetCache.get(offsetKey);
  if (offset === undefined) {
    offset = formatTimeZonePart(zone, locale, "shortOffset", now);
    if (shortOffsetCache.size >= MAX_SHORT_OFFSET_CACHE) {
      const oldest = shortOffsetCache.keys().next().value;
      if (oldest !== undefined) shortOffsetCache.delete(oldest);
    }
    shortOffsetCache.set(offsetKey, offset);
  }
  const description = { name, offset };
  if (descriptions.size >= MAX_DESCRIPTION_CACHE) {
    const oldest = descriptions.keys().next().value;
    if (oldest !== undefined) descriptions.delete(oldest);
  }
  descriptions.set(key, description);
  return description;
}

let currentTimeZone: string | undefined;
const listeners = new Set<() => void>();

export function setCurrentTimeZone(user?: string, tenant?: string): void {
  const next = resolveTimeZone(user, tenant);
  if (next === currentTimeZone) return;
  currentTimeZone = next;
  for (const listener of listeners) listener();
}

export function getCurrentTimeZone(): string {
  if (currentTimeZone === undefined) {
    currentTimeZone = getBrowserTimeZone();
  }
  return currentTimeZone;
}

export function subscribeCurrentTimeZone(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}
