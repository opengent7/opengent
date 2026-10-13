import { create } from "zustand";

import {
  type ColorTheme,
  parseThemePreference,
  THEME_STORAGE_KEY,
  type ThemeMode,
  type ThemePreference,
} from "~/theme/theme";

type ThemeState = ThemePreference & {
  /** 租户品牌主色（#rrggbb），由租户上下文设置。 */
  brandColor?: string;
  setMode: (mode: ThemeMode) => void;
  setColor: (color: ColorTheme) => void;
  setPreference: (pref: ThemePreference) => void;
  setBrandColor: (color: string | undefined) => void;
};

function readStored(): ThemePreference {
  try {
    return parseThemePreference(localStorage.getItem(THEME_STORAGE_KEY));
  } catch {
    return parseThemePreference(null);
  }
}

function persist(pref: ThemePreference): void {
  try {
    localStorage.setItem(THEME_STORAGE_KEY, JSON.stringify(pref));
  } catch {
    // 存储不可用时只在本次会话中生效。
  }
}

/** 主题偏好（UI 状态，AGENTS.md §4.6）：本地保存；登录后与账号偏好同步（W2）。 */
export const useThemeStore = create<ThemeState>((set, get) => ({
  ...readStored(),
  setMode: (mode) => {
    persist({ mode, color: get().color });
    set({ mode });
  },
  setColor: (color) => {
    persist({ mode: get().mode, color });
    set({ color });
  },
  setPreference: (pref) => {
    persist(pref);
    set(pref);
  },
  setBrandColor: (brandColor) => set({ brandColor }),
}));
