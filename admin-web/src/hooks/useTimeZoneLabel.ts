import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";

import { describeTimeZone } from "~/lib/timezones";

type TimeZoneOption = { value: string; label: string };

const EMPTY_TIME_ZONE_OPTIONS: TimeZoneOption[] = [];
const MAX_OPTION_CACHE = 2048;
const optionItemCache = new Map<string, TimeZoneOption>();
const optionsListCache = new WeakMap<readonly string[], Map<string, TimeZoneOption[]>>();
type LazyListEntry = {
  eagerLimit: number;
  selectedValue: string | undefined;
  options: TimeZoneOption[];
};
const lazyOptionsListCache = new WeakMap<readonly string[], Map<string, LazyListEntry>>();

function getCachedTimeZoneOption(
  zone: string,
  locale: string,
  t: TFunction<"common">,
): TimeZoneOption {
  const key = `${locale}\u0000${zone}`;
  const cached = optionItemCache.get(key);
  if (cached) return cached;
  const { name, offset } = describeTimeZone(zone, locale);
  let label: string;
  if (!name && !offset) label = zone;
  else if (!name || !offset) label = t("timeZone.labelShort", { zone, detail: name || offset });
  else label = t("timeZone.label", { zone, name, offset });
  const option: TimeZoneOption = { value: zone, label };
  if (optionItemCache.size >= MAX_OPTION_CACHE) {
    const oldest = optionItemCache.keys().next().value;
    if (oldest !== undefined) optionItemCache.delete(oldest);
  }
  optionItemCache.set(key, option);
  return option;
}

export function useTimeZoneLabel(): (zone: string) => string {
  const { t, i18n } = useTranslation("common");
  const locale = i18n.resolvedLanguage ?? i18n.language;
  return (zone) => getCachedTimeZoneOption(zone, locale, t).label;
}

export function useTimeZoneOptions(
  zones: readonly string[],
  options?: { enabled?: boolean; eagerLimit?: number; selectedValue?: string },
): TimeZoneOption[] {
  const { t, i18n } = useTranslation("common");
  const locale = i18n.resolvedLanguage ?? i18n.language;
  if (options?.enabled === false) return EMPTY_TIME_ZONE_OPTIONS;

  let byLocale = optionsListCache.get(zones);
  const fullCached = byLocale?.get(locale);
  if (fullCached) return fullCached;

  const eagerLimit = options?.eagerLimit;
  if (eagerLimit !== undefined && eagerLimit < zones.length) {
    const selectedValue = options?.selectedValue;
    let lazyByLocale = lazyOptionsListCache.get(zones);
    if (!lazyByLocale) {
      lazyByLocale = new Map<string, LazyListEntry>();
      lazyOptionsListCache.set(zones, lazyByLocale);
    }
    const cachedLazy = lazyByLocale.get(locale);
    if (
      cachedLazy &&
      cachedLazy.eagerLimit === eagerLimit &&
      cachedLazy.selectedValue === selectedValue
    ) {
      return cachedLazy.options;
    }
    const built: TimeZoneOption[] = new Array(zones.length);
    for (let i = 0; i < zones.length; i++) {
      const value = zones[i]!;
      built[i] =
        i < eagerLimit || (selectedValue !== undefined && value === selectedValue)
          ? getCachedTimeZoneOption(value, locale, t)
          : { value, label: value };
    }
    lazyByLocale.set(locale, { eagerLimit, selectedValue, options: built });
    return built;
  }

  if (!byLocale) {
    byLocale = new Map<string, TimeZoneOption[]>();
    optionsListCache.set(zones, byLocale);
  }
  const built = zones.map((value) => getCachedTimeZoneOption(value, locale, t));
  byLocale.set(locale, built);
  return built;
}
