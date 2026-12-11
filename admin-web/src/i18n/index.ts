import i18n, { type BackendModule } from "i18next";
import ICU from "i18next-icu";
import { initReactI18next } from "react-i18next";
import { z } from "zod";

import type { LocaleMessages } from "./bundles/namespaces";

export const LOCALES = ["zh-CN", "en-US"] as const;
export type Locale = (typeof LOCALES)[number];
const DEFAULT_LOCALE: Locale = "zh-CN";

/** 首屏挂载前必须同步就绪的轻量核心命名空间（~35 KB，避免首屏阻塞加载 349 KB 全量文案）。 */
const CORE_NAMESPACES = ["common", "auth", "nav", "shell", "status"] as const;

/** 本地语言偏好的存储键；public/boot.js（首屏脚本）读取同一个键。 */
export const LOCALE_STORAGE_KEY = "opengent:locale";

const CORE_BUNDLES: Record<Locale, () => Promise<{ default: LocaleMessages }>> = {
  "zh-CN": () => import("./bundles/zh-CN"),
  "en-US": () => import("./bundles/en-US"),
};

const CORE_NAMESPACE_SET: ReadonlySet<string> = new Set(CORE_NAMESPACES);

/** 各语言与功能命名空间的按需分包映射（排除已在 CORE_BUNDLES 合包的核心命名空间）。 */
const NAMESPACE_LOADERS = import.meta.glob<Record<string, unknown>>(
  ["./locales/*/*.json", "!./locales/*/{auth,common,nav,shell,status}.json"],
  {
    import: "default",
  },
);

const fetchingCore = new Map<Locale, Promise<LocaleMessages>>();
const fetchingNamespace = new Map<string, Promise<Record<string, unknown>>>();

function fetchCoreMessages(locale: Locale): Promise<LocaleMessages> {
  let pending = fetchingCore.get(locale);
  if (!pending) {
    pending = CORE_BUNDLES[locale]().then(
      (bundle) => bundle.default,
      (err: unknown) => {
        fetchingCore.delete(locale);
        throw err;
      },
    );
    fetchingCore.set(locale, pending);
  }
  return pending;
}

function fetchNamespace(locale: Locale, ns: string): Promise<Record<string, unknown>> {
  if (CORE_NAMESPACE_SET.has(ns)) {
    return fetchCoreMessages(locale).then((core) => {
      const content = core[ns];
      if (!content) throw new Error(`Unknown core i18n namespace ${locale}/${ns}`);
      return content;
    });
  }
  const key = `./locales/${locale}/${ns}.json`;
  const loader = NAMESPACE_LOADERS[key];
  if (!loader) {
    return Promise.reject(new Error(`Unknown i18n namespace ${locale}/${ns}`));
  }
  let pending = fetchingNamespace.get(key);
  if (!pending) {
    pending = loader().then(
      (content) => content,
      (err: unknown) => {
        fetchingNamespace.delete(key);
        throw err;
      },
    );
    fetchingNamespace.set(key, pending);
  }
  return pending;
}

const lazyNamespaceBackend: BackendModule = {
  type: "backend",
  init() {},
  read(language, namespace, callback) {
    if (!isLocale(language)) {
      callback(new Error(`Unsupported locale: ${language}`), null);
      return;
    }
    fetchNamespace(language, namespace).then(
      (data) => callback(null, data),
      (err: unknown) => callback(err instanceof Error ? err : new Error(String(err)), null),
    );
  },
};

function addCoreBundles(locale: Locale, messages: LocaleMessages) {
  for (const [ns, content] of Object.entries(messages)) {
    if (!i18n.hasResourceBundle(locale, ns)) i18n.addResourceBundle(locale, ns, content);
  }
}

/** 预加载某语言的全部命名空间（供测试环境或需要同步全量文案的场景使用）。 */
export async function loadLocale(locale: Locale): Promise<void> {
  const core = await fetchCoreMessages(locale);
  addCoreBundles(locale, core);
  const prefix = `./locales/${locale}/`;
  const entries = Object.keys(NAMESPACE_LOADERS)
    .filter((k) => k.startsWith(prefix))
    .map((k) => k.slice(prefix.length, -".json".length));
  await Promise.all(
    entries.map(async (ns) => {
      if (i18n.hasResourceBundle(locale, ns)) return;
      const content = await fetchNamespace(locale, ns);
      i18n.addResourceBundle(locale, ns, content);
    }),
  );
}

async function loadActiveNamespaces(locale: Locale): Promise<void> {
  const core = await fetchCoreMessages(locale);
  addCoreBundles(locale, core);
  const currentLang = isLocale(i18n.language) ? i18n.language : DEFAULT_LOCALE;
  const loadedNS = Object.keys(i18n.getDataByLanguage(currentLang) ?? {});
  const extra = loadedNS.filter((ns) => !i18n.hasResourceBundle(locale, ns));
  if (extra.length === 0) return;
  await Promise.all(
    extra.map(async (ns) => {
      const content = await fetchNamespace(locale, ns);
      i18n.addResourceBundle(locale, ns, content);
    }),
  );
}

const ZOD_LOCALES: Record<Locale, typeof z.locales.en> = {
  "zh-CN": z.locales.zhCN,
  "en-US": z.locales.en,
};

function applyZodLocale(lng: string) {
  if (isLocale(lng)) z.config(ZOD_LOCALES[lng]());
  if (typeof document !== "undefined") document.documentElement.lang = lng;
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

export async function setLocale(locale: Locale, remember = true): Promise<void> {
  await loadActiveNamespaces(locale);
  if (remember) {
    try {
      localStorage.setItem(LOCALE_STORAGE_KEY, locale);
    } catch {
      // 存储不可用时只在本次会话中生效。
    }
  }
  document.documentElement.lang = locale;
  await i18n.changeLanguage(locale);
}

const userLocaleListeners = new Set<(locale: Locale) => void>();

export async function chooseLocale(locale: Locale): Promise<void> {
  await setLocale(locale, true);
  for (const l of userLocaleListeners) l(locale);
}

export function onUserLocaleChange(listener: (locale: Locale) => void): () => void {
  userLocaleListeners.add(listener);
  return () => userLocaleListeners.delete(listener);
}

export async function initI18n(locale: Locale = detectLocale()) {
  const messages = await fetchCoreMessages(locale);
  applyZodLocale(locale);
  i18n.on("languageChanged", applyZodLocale);
  await i18n
    .use(lazyNamespaceBackend)
    .use(ICU)
    .use(initReactI18next)
    .init({
      resources: { [locale]: messages },
      partialBundledLanguages: true,
      lng: locale,
      fallbackLng: DEFAULT_LOCALE,
      supportedLngs: LOCALES,
      defaultNS: "common",
      ns: [...CORE_NAMESPACES],
      react: { useSuspense: false },
      interpolation: { escapeValue: false },
      returnNull: false,
    });
  return i18n;
}

export { i18n };
