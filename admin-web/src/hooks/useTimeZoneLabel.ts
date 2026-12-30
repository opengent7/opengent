import type { TFunction } from "i18next";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { describeTimeZone } from "~/lib/timezones";

type TimeZoneOption = { value: string; label: string };

type IdleDeadlineLike = { timeRemaining: () => number };

type IdleHandle =
  | { kind: "idle"; id: number }
  | { kind: "timeout"; id: ReturnType<typeof setTimeout> };

const EMPTY_TIME_ZONE_OPTIONS: TimeZoneOption[] = [];
const MAX_OPTION_CACHE = 2048;
const DEFAULT_SEARCH_EAGER_LIMIT = 16;
const WARMUP_CHUNK_SIZE = 16;
const WARMUP_VISIBLE_NOTIFY_FLOOR = 60;
const IDLE_TIME_REMAINING_FLOOR_MS = 12;
const IDLE_FALLBACK_DELAY_MS = 16;

const optionItemCache = new Map<string, TimeZoneOption>();
const optionsListCache = new WeakMap<readonly string[], Map<string, TimeZoneOption[]>>();
type LazyListEntry = {
  eagerLimit: number;
  selectedValue: string | undefined;
  options: TimeZoneOption[];
};
const lazyOptionsListCache = new WeakMap<readonly string[], Map<string, LazyListEntry>>();

function optionCacheKey(zone: string, locale: string): string {
  return `${locale}\u0000${zone}`;
}

function peekCachedTimeZoneOption(zone: string, locale: string): TimeZoneOption | undefined {
  return optionItemCache.get(optionCacheKey(zone, locale));
}

function getCachedTimeZoneOption(
  zone: string,
  locale: string,
  t: TFunction<"common">,
): TimeZoneOption {
  const key = optionCacheKey(zone, locale);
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

function cacheFullOptionsList(
  zones: readonly string[],
  locale: string,
  list: TimeZoneOption[],
): TimeZoneOption[] {
  let byLocale = optionsListCache.get(zones);
  if (!byLocale) {
    byLocale = new Map<string, TimeZoneOption[]>();
    optionsListCache.set(zones, byLocale);
  }
  byLocale.set(locale, list);
  return list;
}

function tryPromoteFullOptionsList(
  zones: readonly string[],
  locale: string,
): TimeZoneOption[] | undefined {
  const existing = optionsListCache.get(zones)?.get(locale);
  if (existing) return existing;
  const built: TimeZoneOption[] = new Array(zones.length);
  for (let i = 0; i < zones.length; i++) {
    const cached = peekCachedTimeZoneOption(zones[i]!, locale);
    if (!cached) return undefined;
    built[i] = cached;
  }
  return cacheFullOptionsList(zones, locale, built);
}

function scheduleIdleTask(cb: (deadline?: IdleDeadlineLike) => void): IdleHandle {
  if (typeof window !== "undefined" && typeof window.requestIdleCallback === "function") {
    return {
      kind: "idle",
      id: window.requestIdleCallback((deadline) => cb(deadline)),
    };
  }
  return {
    kind: "timeout",
    id: setTimeout(() => cb(undefined), IDLE_FALLBACK_DELAY_MS),
  };
}

function cancelIdleTask(handle: IdleHandle): void {
  if (handle.kind === "idle") {
    if (typeof window !== "undefined" && typeof window.cancelIdleCallback === "function") {
      window.cancelIdleCallback(handle.id);
    }
    return;
  }
  clearTimeout(handle.id);
}

function filterCachedOptions(options: readonly TimeZoneOption[], needle: string): TimeZoneOption[] {
  const matched: TimeZoneOption[] = [];
  for (let i = 0; i < options.length; i++) {
    const option = options[i]!;
    if (
      option.label.toLowerCase().includes(needle) ||
      option.value.toLowerCase().includes(needle)
    ) {
      matched.push(option);
    }
  }
  return matched;
}

function buildSearchAwareOptions(
  zones: readonly string[],
  locale: string,
  t: TFunction<"common">,
  needle: string,
  cap: number,
  selectedValue: string | undefined,
  _warmTick: number,
): TimeZoneOption[] {
  const fullCached = tryPromoteFullOptionsList(zones, locale);
  if (fullCached) {
    return needle ? filterCachedOptions(fullCached, needle) : fullCached;
  }

  if (!needle) {
    const built: TimeZoneOption[] = new Array(zones.length);
    let allWarm = true;
    for (let i = 0; i < zones.length; i++) {
      const value = zones[i]!;
      const cached = peekCachedTimeZoneOption(value, locale);
      if (cached) {
        built[i] = cached;
      } else if (i < cap || (selectedValue !== undefined && value === selectedValue)) {
        built[i] = getCachedTimeZoneOption(value, locale, t);
      } else {
        built[i] = { value, label: value };
        allWarm = false;
      }
    }
    if (allWarm) return cacheFullOptionsList(zones, locale, built);
    return built;
  }

  const matched: TimeZoneOption[] = [];
  let newlyFormatted = 0;
  for (let i = 0; i < zones.length; i++) {
    const value = zones[i]!;
    const lowerValue = value.toLowerCase();
    const cached = peekCachedTimeZoneOption(value, locale);
    if (cached) {
      if (lowerValue.includes(needle) || cached.label.toLowerCase().includes(needle)) {
        matched.push(cached);
      }
      continue;
    }
    if (!lowerValue.includes(needle)) continue;
    const isPriority =
      lowerValue === needle || (selectedValue !== undefined && value === selectedValue);
    if (isPriority || newlyFormatted < cap) {
      matched.push(getCachedTimeZoneOption(value, locale, t));
      if (!isPriority) newlyFormatted += 1;
    } else {
      matched.push({ value, label: value });
    }
  }
  return matched;
}

export function useTimeZoneLabel(): (zone: string) => string {
  const { t, i18n } = useTranslation("common");
  const locale = i18n.resolvedLanguage ?? i18n.language;
  return (zone) => getCachedTimeZoneOption(zone, locale, t).label;
}

export function useTimeZoneOptions(
  zones: readonly string[],
  options?: { enabled?: boolean; eagerLimit?: number; selectedValue?: string; search?: string },
): TimeZoneOption[] {
  const { t, i18n } = useTranslation("common");
  const locale = i18n.resolvedLanguage ?? i18n.language;
  const enabled = options?.enabled !== false;
  const hasSearch = options?.search !== undefined;
  const needle = hasSearch ? options.search!.trim().toLowerCase() : "";
  const cap = options?.eagerLimit ?? DEFAULT_SEARCH_EAGER_LIMIT;
  const selectedValue = options?.selectedValue;
  const [warmTick, setWarmTick] = useState(0);

  useEffect(() => {
    if (!enabled || !hasSearch || zones.length === 0) return;
    if (tryPromoteFullOptionsList(zones, locale)) return;

    let cancelled = false;
    let cursor = 0;
    let matchedCount = 0;
    let handle: IdleHandle | null = null;
    const visibleNotifyBound = Math.max(cap, WARMUP_VISIBLE_NOTIFY_FLOOR);

    const runChunk = (deadline?: IdleDeadlineLike) => {
      handle = null;
      if (cancelled) return;

      let warmed = 0;
      let shouldNotify = false;

      while (cursor < zones.length && warmed < WARMUP_CHUNK_SIZE) {
        if (warmed > 0 && deadline && deadline.timeRemaining() <= IDLE_TIME_REMAINING_FLOOR_MS) {
          break;
        }
        const index = cursor;
        const zone = zones[index]!;
        cursor += 1;

        const existing = peekCachedTimeZoneOption(zone, locale);
        if (existing) {
          if (
            needle &&
            (zone.toLowerCase().includes(needle) || existing.label.toLowerCase().includes(needle))
          ) {
            matchedCount += 1;
          }
          continue;
        }

        const option = getCachedTimeZoneOption(zone, locale, t);
        warmed += 1;

        if (needle) {
          const lowerZone = zone.toLowerCase();
          const rawMatched = lowerZone.includes(needle);
          const labelMatched = option.label.toLowerCase().includes(needle);
          if (rawMatched || labelMatched) {
            matchedCount += 1;
            if (!rawMatched || matchedCount <= visibleNotifyBound) {
              shouldNotify = true;
            }
          }
        } else if (index < visibleNotifyBound) {
          shouldNotify = true;
        }
      }

      if (cursor >= zones.length) {
        tryPromoteFullOptionsList(zones, locale);
      }

      if (!cancelled && shouldNotify) {
        setWarmTick((n) => n + 1);
      }

      if (!cancelled && cursor < zones.length) {
        handle = scheduleIdleTask(runChunk);
      }
    };

    handle = scheduleIdleTask(runChunk);

    return () => {
      cancelled = true;
      if (handle !== null) cancelIdleTask(handle);
    };
  }, [enabled, hasSearch, zones, locale, needle, cap, t]);

  if (!enabled || zones.length === 0) return EMPTY_TIME_ZONE_OPTIONS;

  if (hasSearch) {
    return buildSearchAwareOptions(zones, locale, t, needle, cap, selectedValue, warmTick);
  }

  let byLocale = optionsListCache.get(zones);
  const fullCached = byLocale?.get(locale);
  if (fullCached) return fullCached;

  const eagerLimit = options?.eagerLimit;
  if (eagerLimit !== undefined && eagerLimit < zones.length) {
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
