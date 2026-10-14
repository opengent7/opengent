import type { components } from "@opengent/sdk";

export type ThemeMode = NonNullable<components["schemas"]["UserPreferences"]["theme"]>;
export type ColorTheme = NonNullable<components["schemas"]["UserPreferences"]["color_theme"]>;

export const THEME_MODES = ["light", "dark", "system"] as const satisfies readonly ThemeMode[];
export const COLOR_THEMES = [
  "zinc",
  "slate",
  "blue",
  "violet",
  "green",
  "orange",
] as const satisfies readonly ColorTheme[];
export const DEFAULT_COLOR_THEME: ColorTheme = "zinc";

export type ThemePreference = { mode: ThemeMode; color: ColorTheme };

/** 本地偏好的存储键；public/boot.js（首屏脚本）读取同一个键，修改时两处一起改。 */
export const THEME_STORAGE_KEY = "opengent:theme";

export const DEFAULT_THEME: ThemePreference = { mode: "system", color: DEFAULT_COLOR_THEME };

export function parseThemePreference(raw: string | null): ThemePreference {
  if (!raw) return DEFAULT_THEME;
  try {
    const v = JSON.parse(raw) as Partial<Record<keyof ThemePreference, unknown>>;
    return {
      mode: THEME_MODES.includes(v.mode as ThemeMode) ? (v.mode as ThemeMode) : DEFAULT_THEME.mode,
      color: COLOR_THEMES.includes(v.color as ColorTheme)
        ? (v.color as ColorTheme)
        : DEFAULT_THEME.color,
    };
  } catch {
    return DEFAULT_THEME;
  }
}

export function resolveDark(mode: ThemeMode, prefersDark: boolean): boolean {
  return mode === "dark" || (mode === "system" && prefersDark);
}

/** 把偏好应用到 <html>：class="dark" 与 data-theme。zinc 是默认主题，不设置 data-theme。 */
export function applyTheme(root: HTMLElement, pref: ThemePreference, prefersDark: boolean): void {
  root.classList.toggle("dark", resolveDark(pref.mode, prefersDark));
  if (pref.color === DEFAULT_COLOR_THEME) delete root.dataset.theme;
  else root.dataset.theme = pref.color;
}
