import i18n from "i18next";
import ICU from "i18next-icu";
import { initReactI18next } from "react-i18next";
import { z } from "zod";

import type { LocaleMessages } from "./bundles/namespaces";

export const LOCALES = ["zh-CN", "en-US"] as const;
export type Locale = (typeof LOCALES)[number];
export const DEFAULT_LOCALE: Locale = "zh-CN";

/** 本地语言偏好的存储键；public/boot.js（首屏脚本）读取同一个键。 */
export const LOCALE_STORAGE_KEY = "opengent:locale";

const LOCALE_BUNDLES: Record<Locale, () => Promise<{ default: LocaleMessages }>> = {
  "zh-CN": () => import("./bundles/zh-CN"),
  "en-US": () => import("./bundles/en-US"),
};

const fetching = new Map<Locale, Promise<LocaleMessages>>();

function fetchMessages(locale: Locale): Promise<LocaleMessages> {
  let pending = fetching.get(locale);
  if (!pending) {
    pending = LOCALE_BUNDLES[locale]().then(
      (bundle) => bundle.default,
      (err: unknown) => {
        fetching.delete(locale);
        throw err;
      },
    );
    fetching.set(locale, pending);
  }
  return pending;
}

export async function loadLocale(locale: Locale): Promise<void> {
  const messages = await fetchMessages(locale);
  for (const [ns, content] of Object.entries(messages)) {
    if (!i18n.hasResourceBundle(locale, ns)) i18n.addResourceBundle(locale, ns, content);
  }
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
  await loadLocale(locale);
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
  const messages = await fetchMessages(locale);
  applyZodLocale(locale);
  i18n.on("languageChanged", applyZodLocale);
  await i18n
    .use(ICU)
    .use(initReactI18next)
    .init({
      resources: { [locale]: messages },
      lng: locale,
      fallbackLng: DEFAULT_LOCALE,
      supportedLngs: LOCALES,
      defaultNS: "common",
      ns: Object.keys(messages),
      interpolation: { escapeValue: false },
      returnNull: false,
    });
  return i18n;
}

export { i18n };
