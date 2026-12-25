import i18n, { type BackendModule } from "i18next";
import ICU, { type IcuInstance } from "i18next-icu";
import { initReactI18next } from "react-i18next";

import { type Namespace, NAMESPACES } from "./bundles/namespaces";
import { bootNamespacesForPath, routeNamespacesForPath } from "./routeNamespaces";

export const LOCALES = ["zh-CN", "en-US"] as const;
export type Locale = (typeof LOCALES)[number];
const DEFAULT_LOCALE: Locale = "zh-CN";

export const LOCALE_STORAGE_KEY = "opengent:locale";

const NAMESPACE_SET: ReadonlySet<string> = new Set(NAMESPACES);

type NamespaceModule = { default: Record<string, unknown> };
const LOCALE_NAMESPACE_LOADERS = import.meta.glob<NamespaceModule>("./locales/*/*.json");

const fetchingNamespace = new Map<string, Promise<Record<string, unknown>>>();

function isNamespace(v: string): v is Namespace {
  return NAMESPACE_SET.has(v);
}

function fetchNamespaceMessages(locale: Locale, ns: Namespace): Promise<Record<string, unknown>> {
  const cacheKey = `${locale}:${ns}`;
  let pending = fetchingNamespace.get(cacheKey);
  if (!pending) {
    const loader = LOCALE_NAMESPACE_LOADERS[`./locales/${locale}/${ns}.json`];
    if (!loader) {
      return Promise.resolve({});
    }
    const request = loader()
      .then((mod) => mod.default)
      .finally(() => {
        if (fetchingNamespace.get(cacheKey) === request) {
          fetchingNamespace.delete(cacheKey);
        }
      });
    pending = request;
    fetchingNamespace.set(cacheKey, pending);
  }
  return pending;
}

async function loadNamespaceForLocale(locale: Locale, ns: Namespace): Promise<void> {
  if (i18n.hasResourceBundle(locale, ns)) return;
  const content = await fetchNamespaceMessages(locale, ns);
  if (!i18n.hasResourceBundle(locale, ns)) {
    i18n.addResourceBundle(locale, ns, content);
  }
}

export async function ensureNamespaces(
  namespaces: readonly Namespace[],
  locale?: Locale,
): Promise<void> {
  const target: Locale = locale ?? (isLocale(i18n.language) ? i18n.language : DEFAULT_LOCALE);
  const missing = namespaces.filter((ns) => !i18n.hasResourceBundle(target, ns));
  if (missing.length === 0) return;
  await Promise.all(missing.map((ns) => loadNamespaceForLocale(target, ns)));
}

export async function loadLocale(locale: Locale): Promise<void> {
  await Promise.all(NAMESPACES.map((ns) => loadNamespaceForLocale(locale, ns)));
}

type ZodLocaleLoader = () => Promise<{ default: () => Record<string, unknown> }>;
const ZOD_LOCALE_LOADERS: Record<Locale, ZodLocaleLoader> = {
  "zh-CN": () => import("zod/v4/locales/zh-CN.js"),
  "en-US": () => import("zod/v4/locales/en.js"),
};
const zodLocaleCache = new Map<Locale, Record<string, unknown>>();

async function loadZodLocale(locale: Locale): Promise<Record<string, unknown>> {
  const cached = zodLocaleCache.get(locale);
  if (cached) return cached;
  const mod = await ZOD_LOCALE_LOADERS[locale]();
  const cfg = mod.default();
  zodLocaleCache.set(locale, cfg);
  return cfg;
}

function applyZodConfig(cfg: Record<string, unknown>) {
  const g = globalThis as typeof globalThis & { __zod_globalConfig?: Record<string, unknown> };
  g.__zod_globalConfig ??= {};
  Object.assign(g.__zod_globalConfig, cfg);
}

function applyLocaleSideEffects(lng: string) {
  if (isLocale(lng)) {
    const cached = zodLocaleCache.get(lng);
    if (cached) {
      applyZodConfig(cached);
    } else {
      void loadZodLocale(lng)
        .then((cfg) => {
          if (i18n.language === lng) applyZodConfig(cfg);
        })
        .catch(() => undefined);
    }
  }
  if (typeof document !== "undefined") document.documentElement.lang = lng;
}

type IcuWithParse = IcuInstance & {
  options?: { escapeVariables?: boolean };
  parse: (
    res: string,
    options: Record<string, unknown> | undefined,
    lng: string,
    ns: string,
    key: string,
    info?: unknown,
  ) => string;
};

const ICU_QUOTE_ESCAPE = /'['{}#<>]/;

function isSimpleIdent(str: string, start: number, end: number): boolean {
  if (start >= end) return false;
  const c0 = str.charCodeAt(start);
  if (!((c0 >= 65 && c0 <= 90) || (c0 >= 97 && c0 <= 122) || c0 === 95)) {
    return false;
  }
  for (let i = start + 1; i < end; i++) {
    const c = str.charCodeAt(i);
    if (!((c >= 65 && c <= 90) || (c >= 97 && c <= 122) || (c >= 48 && c <= 57) || c === 95)) {
      return false;
    }
  }
  return true;
}

function tryFastFormat(
  res: string,
  options: Record<string, unknown> | undefined,
  lng: string,
): string | null {
  if (!isLocale(lng)) return null;
  if (res.includes("'") && ICU_QUOTE_ESCAPE.test(res)) return null;
  let open = res.indexOf("{");
  if (open === -1) {
    return res.includes("}") ? null : res;
  }
  if (!options) return null;
  let out = "";
  let cursor = 0;
  while (open !== -1) {
    const close = res.indexOf("}", open + 1);
    if (close === -1) return null;
    const strayClose = res.indexOf("}", cursor);
    if (strayClose !== -1 && strayClose < open) return null;
    if (!isSimpleIdent(res, open + 1, close)) return null;
    const key = res.slice(open + 1, close);
    if (!Object.prototype.hasOwnProperty.call(options, key)) return null;
    const val = options[key];
    if (typeof val !== "string" && typeof val !== "number") return null;
    out += res.slice(cursor, open) + val;
    cursor = close + 1;
    open = res.indexOf("{", cursor);
  }
  if (res.indexOf("}", cursor) !== -1) return null;
  return cursor < res.length ? out + res.slice(cursor) : out;
}

export function createFastICU(): IcuInstance {
  const icu = new ICU({ bindI18n: "languageChanged" }) as IcuWithParse;
  const origParse = icu.parse.bind(icu);
  icu.parse = function fastParse(res, options, lng, ns, key, info) {
    // external: i18next-icu invokes new IntlMessageFormat even for plain strings and simple {var} templates without ICU directives.
    if (typeof res === "string" && !icu.options?.escapeVariables) {
      const formatted = tryFastFormat(res, options, lng);
      if (formatted !== null) return formatted;
    }
    return origParse(res, options, lng, ns, key, info);
  };
  return icu;
}

const namespaceBackend: BackendModule = {
  type: "backend",
  init() {},
  read(language, namespace, callback) {
    if (!isLocale(language) || !isNamespace(namespace)) {
      callback(null, {});
      return;
    }
    fetchNamespaceMessages(language, namespace).then(
      (messages) => callback(null, messages),
      (err: unknown) => callback(err instanceof Error ? err : new Error(String(err)), null),
    );
  },
};

function getLoadedNamespaces(locale: string): Namespace[] {
  const storeData = i18n.store?.data as Record<string, Record<string, unknown>> | undefined;
  const currentMap = storeData?.[locale];
  const set = new Set<Namespace>(["common"]);
  if (currentMap) {
    for (const ns of Object.keys(currentMap)) {
      if (isNamespace(ns)) set.add(ns);
    }
  }
  return Array.from(set);
}

export function isLocale(v: unknown): v is Locale {
  return LOCALES.includes(v as Locale);
}

export function matchLocale(lang: string | undefined): Locale | undefined {
  if (!lang) return undefined;
  if (isLocale(lang)) return lang;
  const base = lang.toLowerCase().split("-")[0];
  return LOCALES.find((l) => l.toLowerCase().startsWith(`${base}-`));
}

export function detectLocale(opts: { user?: string; tenant?: string } = {}): Locale {
  let stored: string | null = null;
  try {
    stored = localStorage.getItem(LOCALE_STORAGE_KEY);
  } catch {
    stored = null;
  }
  return (
    matchLocale(opts.user ?? stored ?? undefined) ??
    matchLocale(opts.tenant) ??
    matchLocale(typeof navigator === "undefined" ? undefined : navigator.language) ??
    DEFAULT_LOCALE
  );
}

let localeReqSeq = 0;

const userLocaleListeners = new Set<(locale: Locale) => void>();

async function applyLocale(
  locale: Locale,
  remember: boolean,
  notifyUserListeners: boolean,
): Promise<boolean> {
  const seq = ++localeReqSeq;
  const activeNamespaces = getLoadedNamespaces(i18n.language || DEFAULT_LOCALE);
  const [, zodCfg] = await Promise.all([
    ensureNamespaces(activeNamespaces, locale),
    loadZodLocale(locale),
  ]);
  if (seq !== localeReqSeq) return false;
  applyZodConfig(zodCfg);
  if (remember) {
    try {
      localStorage.setItem(LOCALE_STORAGE_KEY, locale);
    } catch {}
  }
  if (typeof document !== "undefined") document.documentElement.lang = locale;
  await i18n.changeLanguage(locale);
  if (seq !== localeReqSeq) return false;
  if (notifyUserListeners) {
    for (const l of Array.from(userLocaleListeners)) {
      if (seq !== localeReqSeq) return false;
      l(locale);
    }
  }
  return true;
}

export function setLocale(locale: Locale, remember = true): Promise<boolean> {
  return applyLocale(locale, remember, false);
}

export async function chooseLocale(locale: Locale): Promise<void> {
  await applyLocale(locale, true, true);
}

export function onUserLocaleChange(listener: (locale: Locale) => void): () => void {
  userLocaleListeners.add(listener);
  return () => userLocaleListeners.delete(listener);
}

export async function initI18n(
  locale: Locale = detectLocale(),
  namespaces: readonly Namespace[] = typeof window !== "undefined"
    ? bootNamespacesForPath(window.location.pathname)
    : ["common"],
) {
  const bootNs = Array.from(new Set<Namespace>(["common", ...namespaces]));
  const [entries, zodCfg] = await Promise.all([
    Promise.all(bootNs.map(async (ns) => [ns, await fetchNamespaceMessages(locale, ns)] as const)),
    loadZodLocale(locale).catch(() => undefined),
  ]);
  const initialResources: Record<string, Record<string, unknown>> = Object.fromEntries(entries);
  if (zodCfg) applyZodConfig(zodCfg);
  applyLocaleSideEffects(locale);
  i18n.off("languageChanged", applyLocaleSideEffects);
  i18n.on("languageChanged", applyLocaleSideEffects);
  await i18n
    .use(namespaceBackend)
    .use(createFastICU())
    .use(initReactI18next)
    .init({
      resources: { [locale]: initialResources },
      partialBundledLanguages: true,
      lng: locale,
      fallbackLng: false,
      supportedLngs: LOCALES,
      defaultNS: "common",
      ns: bootNs,
      react: { useSuspense: false },
      interpolation: { escapeValue: false },
      returnNull: false,
    });
  return i18n;
}

export { bootNamespacesForPath, i18n, NAMESPACES, routeNamespacesForPath };
export type { Namespace };
