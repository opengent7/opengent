/** 可选的 IANA 时区（租户默认时区、平台默认时区）；旧浏览器不支持枚举时只给常用值。 */
export const TIME_ZONES: string[] = (() => {
  try {
    return Intl.supportedValuesOf("timeZone");
  } catch {
    return ["UTC", "Asia/Shanghai"];
  }
})();

/** 检查 Intl 是否接受该 IANA 时区；API 中的脏值不得传播成 RangeError。 */
export function isValidTimeZone(value?: string): value is string {
  if (!value) return false;
  try {
    new Intl.DateTimeFormat("en-US", { timeZone: value }).format(0);
    return true;
  } catch {
    return false;
  }
}

/** 浏览器报告的 IANA 时区；异常或不受支持的结果回退到 UTC。 */
export function getBrowserTimeZone(): string {
  try {
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return isValidTimeZone(zone) ? zone : "UTC";
  } catch {
    return "UTC";
  }
}

/** 按顺序选择首个合法时区，最终回退到浏览器或 UTC。 */
export function resolveTimeZone(...candidates: (string | undefined)[]): string {
  return candidates.find(isValidTimeZone) ?? getBrowserTimeZone();
}

export type TimeZoneDescription = { name: string; offset: string };

const descriptions = new Map<string, TimeZoneDescription>();

/**
 * 按界面语言描述 IANA 时区（如"中国标准时间"、"GMT+8"）。约 400 个时区逐个构造 Intl 格式器较慢，
 * 结果按语言缓存；偏移量取首次计算时的值，夏令时切换后需刷新页面才会更新。
 */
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

/** 当前界面时区：合法账号设置 → 合法租户默认值 → 浏览器 → UTC。 */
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
