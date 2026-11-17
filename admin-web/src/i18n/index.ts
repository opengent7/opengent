import i18n from "i18next";
import ICU from "i18next-icu";
import { initReactI18next } from "react-i18next";
import { z } from "zod";

export const LOCALES = ["zh-CN", "en-US"] as const;
export type Locale = (typeof LOCALES)[number];
export const DEFAULT_LOCALE: Locale = "zh-CN";

/** 本地语言偏好的存储键；public/boot.js（首屏脚本）读取同一个键。 */
export const LOCALE_STORAGE_KEY = "opengent:locale";

/**
 * 每个 `locales/<语言>/<命名空间>.json` 自动成为该语言的一个命名空间：新增命名空间或语言只需添加文件（AGENTS.md §5）。
 * 文案键的类型取自 zh-CN，在 `i18next.d.ts` 中登记；`scripts/check-i18n.mjs` 检查各语言的文件与键一致。
 */
const localeFiles = import.meta.glob<Record<string, unknown>>("./locales/*/*.json", {
  eager: true,
  import: "default",
});

export const resources: Record<string, Record<string, Record<string, unknown>>> = {};
for (const [path, messages] of Object.entries(localeFiles)) {
  const [, , locale = "", file = ""] = path.split("/");
  (resources[locale] ??= {})[file.replace(/\.json$/, "")] = messages;
}

/**
 * 表单校验中没有写明文案的规则（例如 .max(100)）显示 Zod 自带的提示：按界面语言切换 Zod 的语言（AGENTS.md §5）。
 * 新增语言时在这里加上对应的 Zod 语言，否则类型检查失败。
 */
const ZOD_LOCALES: Record<Locale, typeof z.locales.en> = {
  "zh-CN": z.locales.zhCN,
  "en-US": z.locales.en,
};

function applyZodLocale(lng: string) {
  if (isLocale(lng)) z.config(ZOD_LOCALES[lng]());
}

export function isLocale(v: unknown): v is Locale {
  return LOCALES.includes(v as Locale);
}

/** 把浏览器语言（如 en、en-GB、zh-TW）映射到支持的语言。 */
export function matchLocale(lang: string | undefined): Locale | undefined {
  if (!lang) return undefined;
  if (isLocale(lang)) return lang;
  const base = lang.toLowerCase().split("-")[0];
  return LOCALES.find((l) => l.toLowerCase().startsWith(`${base}-`));
}

/**
 * 语言决定顺序（AGENTS.md §5）：用户设置 → 租户默认 → 浏览器 → zh-CN。未登录时用户设置来自本地保存的选择；
 * 登录后由会话层调用 setLocale 应用账号与租户的设置。
 */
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

/** 用户主动选择语言（界面上的语言切换）：应用、保存在本机，并通知已登录会话同步到账号。 */
export async function chooseLocale(locale: Locale): Promise<void> {
  await setLocale(locale, true);
  for (const l of userLocaleListeners) l(locale);
}

export function onUserLocaleChange(listener: (locale: Locale) => void): () => void {
  userLocaleListeners.add(listener);
  return () => userLocaleListeners.delete(listener);
}

export function initI18n(locale: Locale = detectLocale()) {
  applyZodLocale(locale);
  i18n.on("languageChanged", applyZodLocale);
  void i18n
    .use(ICU)
    .use(initReactI18next)
    .init({
      resources,
      lng: locale,
      fallbackLng: DEFAULT_LOCALE,
      supportedLngs: LOCALES,
      defaultNS: "common",
      ns: Object.keys(resources[DEFAULT_LOCALE] ?? {}),
      interpolation: { escapeValue: false },
      returnNull: false,
    });
  return i18n;
}

export { i18n };
