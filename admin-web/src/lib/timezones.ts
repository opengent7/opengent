export const TIME_ZONES: string[] = (() => {
  try {
    const zones = Intl.supportedValuesOf("timeZone");
    return zones.includes("UTC") ? zones : ["UTC", ...zones];
  } catch {
    return ["UTC", "Asia/Shanghai"];
  }
})();

export function isValidTimeZone(value?: string): value is string {
  if (!value) return false;
  try {
    new Intl.DateTimeFormat("en-US", { timeZone: value }).format(0);
    return true;
  } catch {
    return false;
  }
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

/** 结果按语言缓存（避免重复构造 ~400 个 Intl 格式器）；偏移量取首次计算值，跨 DST 切换需刷新。 */
export function describeTimeZone(zone: string, locale: string): TimeZoneDescription {
  const key = `${locale}\u0000${zone}`;
  const cached = descriptions.get(key);
  if (cached) return cached;
  const part = (timeZoneName: "longGeneric" | "shortOffset") => {
    try {
      return (
        new Intl.DateTimeFormat(locale, { timeZone: zone, timeZoneName })
          .formatToParts(Date.now())
          .find((p) => p.type === "timeZoneName")?.value ?? ""
      );
    } catch {
      return "";
    }
  };
  const description = { name: part("longGeneric"), offset: part("shortOffset") };
  descriptions.set(key, description);
  return description;
}

let currentTimeZone = getBrowserTimeZone();
const listeners = new Set<() => void>();

export function setCurrentTimeZone(user?: string, tenant?: string): void {
  const next = resolveTimeZone(user, tenant);
  if (next === currentTimeZone) return;
  currentTimeZone = next;
  for (const listener of listeners) listener();
}

export function getCurrentTimeZone(): string {
  return currentTimeZone;
}

export function subscribeCurrentTimeZone(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}
