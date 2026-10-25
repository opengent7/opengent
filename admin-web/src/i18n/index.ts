import i18n from "i18next";
import enUsage from "./locales/en-US/usage.json";
import enLlmUsage from "./locales/en-US/llmUsage.json";
import zhUsage from "./locales/zh-CN/usage.json";
import zhLlmUsage from "./locales/zh-CN/llmUsage.json";
import ICU from "i18next-icu";
import { initReactI18next } from "react-i18next";

import enBreakGlass from "./locales/en-US/breakGlass.json";
import zhBreakGlass from "./locales/zh-CN/breakGlass.json";

import enAuth from "./locales/en-US/auth.json";
import enApiTokens from "./locales/en-US/apiTokens.json";
import enModelKeys from "./locales/en-US/modelKeys.json";
import enServiceAccounts from "./locales/en-US/serviceAccounts.json";
import enCommon from "./locales/en-US/common.json";
import enNav from "./locales/en-US/nav.json";
import enShell from "./locales/en-US/shell.json";
import enStatus from "./locales/en-US/status.json";
import enCapabilities from "./locales/en-US/capabilities.json";
import enAgents from "./locales/en-US/agents.json";
import enDashboard from "./locales/en-US/dashboard.json";
import enSettings from "./locales/en-US/settings.json";
import enAudit from "./locales/en-US/audit.json";
import enConfig from "./locales/en-US/config.json";
import enModelGateway from "./locales/en-US/modelGateway.json";
import enMachines from "./locales/en-US/machines.json";
import enCustomImages from "./locales/en-US/customImages.json";
import enInstances from "./locales/en-US/instances.json";
import enProjects from "./locales/en-US/projects.json";
import enUsers from "./locales/en-US/users.json";
import enPlatform from "./locales/en-US/platform.json";
import zhAuth from "./locales/zh-CN/auth.json";
import zhApiTokens from "./locales/zh-CN/apiTokens.json";
import zhModelKeys from "./locales/zh-CN/modelKeys.json";
import zhServiceAccounts from "./locales/zh-CN/serviceAccounts.json";
import zhCommon from "./locales/zh-CN/common.json";
import zhNav from "./locales/zh-CN/nav.json";
import zhShell from "./locales/zh-CN/shell.json";
import zhStatus from "./locales/zh-CN/status.json";
import zhCapabilities from "./locales/zh-CN/capabilities.json";
import zhAgents from "./locales/zh-CN/agents.json";
import zhDashboard from "./locales/zh-CN/dashboard.json";
import zhSettings from "./locales/zh-CN/settings.json";
import zhAudit from "./locales/zh-CN/audit.json";
import zhConfig from "./locales/zh-CN/config.json";
import zhModelGateway from "./locales/zh-CN/modelGateway.json";
import zhMachines from "./locales/zh-CN/machines.json";
import zhCustomImages from "./locales/zh-CN/customImages.json";
import zhInstances from "./locales/zh-CN/instances.json";
import zhProjects from "./locales/zh-CN/projects.json";
import zhUsers from "./locales/zh-CN/users.json";
import zhPlatform from "./locales/zh-CN/platform.json";
import enSandboxSwitches from "./locales/en-US/sandboxSwitches.json";
import zhSandboxSwitches from "./locales/zh-CN/sandboxSwitches.json";
import enGatewaySwitches from "./locales/en-US/gatewaySwitches.json";
import zhGatewaySwitches from "./locales/zh-CN/gatewaySwitches.json";
import enVisibilitySwitches from "./locales/en-US/visibilitySwitches.json";
import zhVisibilitySwitches from "./locales/zh-CN/visibilitySwitches.json";

export const LOCALES = ["zh-CN", "en-US"] as const;
export type Locale = (typeof LOCALES)[number];
export const DEFAULT_LOCALE: Locale = "zh-CN";

/** 本地语言偏好的存储键；public/boot.js（首屏脚本）读取同一个键。 */
export const LOCALE_STORAGE_KEY = "opengent:locale";

export const resources = {
  "zh-CN": {
    usage: zhUsage,
    llmUsage: zhLlmUsage,
    common: zhCommon,
    breakGlass: zhBreakGlass,
    auth: zhAuth,
    apiTokens: zhApiTokens,
    modelKeys: zhModelKeys,
    serviceAccounts: zhServiceAccounts,
    nav: zhNav,
    shell: zhShell,
    status: zhStatus,
    capabilities: zhCapabilities,
    agents: zhAgents,
    dashboard: zhDashboard,
    settings: zhSettings,
    audit: zhAudit,
    config: zhConfig,
    modelGateway: zhModelGateway,
    machines: zhMachines,
    customImages: zhCustomImages,
    instances: zhInstances,
    projects: zhProjects,
    users: zhUsers,
    platform: zhPlatform,
    sandboxSwitches: zhSandboxSwitches,
    gatewaySwitches: zhGatewaySwitches,
    visibilitySwitches: zhVisibilitySwitches,
  },
  "en-US": {
    usage: enUsage,
    llmUsage: enLlmUsage,
    common: enCommon,
    breakGlass: enBreakGlass,
    auth: enAuth,
    apiTokens: enApiTokens,
    modelKeys: enModelKeys,
    serviceAccounts: enServiceAccounts,
    nav: enNav,
    shell: enShell,
    status: enStatus,
    capabilities: enCapabilities,
    agents: enAgents,
    dashboard: enDashboard,
    settings: enSettings,
    audit: enAudit,
    config: enConfig,
    modelGateway: enModelGateway,
    machines: enMachines,
    customImages: enCustomImages,
    instances: enInstances,
    projects: enProjects,
    users: enUsers,
    platform: enPlatform,
    sandboxSwitches: enSandboxSwitches,
    gatewaySwitches: enGatewaySwitches,
    visibilitySwitches: enVisibilitySwitches,
  },
} as const;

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
  void i18n
    .use(ICU)
    .use(initReactI18next)
    .init({
      resources,
      lng: locale,
      fallbackLng: DEFAULT_LOCALE,
      supportedLngs: LOCALES,
      defaultNS: "common",
      ns: [
        "usage",
        "llmUsage",
        "common",
        "breakGlass",
        "auth",
        "apiTokens",
        "modelKeys",
        "serviceAccounts",
        "nav",
        "shell",
        "status",
        "machines",
        "instances",
        "projects",
        "users",
      ],
      interpolation: { escapeValue: false },
      returnNull: false,
    });
  return i18n;
}

export { i18n };
