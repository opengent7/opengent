import i18n from "i18next";
import ICU from "i18next-icu";
import { initReactI18next } from "react-i18next";
import { z } from "zod";

import { type LocaleMessages, NAMESPACES } from "./bundles/namespaces";

export const LOCALES = ["zh-CN", "en-US"] as const;
export type Locale = (typeof LOCALES)[number];
const DEFAULT_LOCALE: Locale = "zh-CN";

/** 本地语言偏好的存储键；public/boot.js（首屏脚本）读取同一个键。 */
export const LOCALE_STORAGE_KEY = "opengent:locale";

/** 按语言拆分的独立单包分块：用户只下载当前语言的全部命名空间。 */
const LOCALE_BUNDLES: Record<Locale, () => Promise<{ default: LocaleMessages }>> = {
  "zh-CN": () => import("./bundles/zh-CN"),
  "en-US": () => import("./bundles/en-US"),
};

const fetchingLocale = new Map<Locale, Promise<LocaleMessages>>();

function fetchLocaleMessages(locale: Locale): Promise<LocaleMessages> {
  let pending = fetchingLocale.get(locale);
  if (!pending) {
    pending = LOCALE_BUNDLES[locale]().then(
      (bundle) => bundle.default,
      (err: unknown) => {
        fetchingLocale.delete(locale);
        throw err;
      },
    );
    fetchingLocale.set(locale, pending);
  }
  return pending;
}

function addLocaleBundles(locale: Locale, messages: LocaleMessages) {
  for (const [ns, content] of Object.entries(messages)) {
    if (!i18n.hasResourceBundle(locale, ns)) i18n.addResourceBundle(locale, ns, content);
  }
}

/** 预加载某语言的全部命名空间并注册到 i18next。 */
export async function loadLocale(locale: Locale): Promise<void> {
  const messages = await fetchLocaleMessages(locale);
  addLocaleBundles(locale, messages);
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

let localeReqSeq = 0;

const userLocaleListeners = new Set<(locale: Locale) => void>();

async function applyLocale(
  locale: Locale,
  remember: boolean,
  notifyUserListeners: boolean,
): Promise<boolean> {
  const seq = ++localeReqSeq;
  await loadLocale(locale);
  if (seq !== localeReqSeq) return false;
  if (remember) {
    try {
      localStorage.setItem(LOCALE_STORAGE_KEY, locale);
    } catch {
      // 存储不可用时只在本次会话中生效。
    }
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

export async function initI18n(locale: Locale = detectLocale()) {
  const messages = await fetchLocaleMessages(locale);
  applyZodLocale(locale);
  i18n.off("languageChanged", applyZodLocale);
  i18n.on("languageChanged", applyZodLocale);
  await i18n
    .use(ICU)
    .use(initReactI18next)
    .init({
      resources: { [locale]: { ...messages } },
      lng: locale,
      fallbackLng: DEFAULT_LOCALE,
      supportedLngs: LOCALES,
      defaultNS: "common",
      ns: [...NAMESPACES],
      react: { useSuspense: false },
      interpolation: { escapeValue: false },
      returnNull: false,
    });
  return i18n;
}

export { i18n, NAMESPACES };
