import { defaultParseSearch } from "@tanstack/react-router";
import { create } from "zustand";

const LAST_CONSOLE_KEY = "opengent.lastConsolePath";
const LAST_PLATFORM_KEY = "opengent.lastPlatformPath";

function readSession(key: string): string | null {
  if (typeof window === "undefined") return null;
  try {
    return window.sessionStorage.getItem(key);
  } catch {
    return null;
  }
}

function writeSession(key: string, value: string | null) {
  if (typeof window === "undefined") return;
  try {
    if (value === null) window.sessionStorage.removeItem(key);
    else window.sessionStorage.setItem(key, value);
  } catch {
    // 隐私模式等不可用场景忽略即可。
  }
}

type ShellState = {
  commandOpen: boolean;
  profileOpen: boolean;
  timeZoneOpen: boolean;
  lastConsolePath: string | null;
  lastPlatformPath: string | null;
  listSearchByPath: Record<string, string>;
  permissionDeniedNotice: number;
  setCommandOpen: (open: boolean) => void;
  setProfileOpen: (open: boolean) => void;
  setTimeZoneOpen: (open: boolean) => void;
  setLastConsolePath: (path: string) => void;
  setLastPlatformPath: (path: string) => void;
  recordListSearch: (pathname: string, searchStr: string) => void;
  clearNavigationHistory: () => void;
  notifyPermissionDenied: () => void;
  clearPermissionDenied: () => void;
};

export const useShellStore = create<ShellState>((set) => ({
  commandOpen: false,
  profileOpen: false,
  timeZoneOpen: false,
  lastConsolePath: readSession(LAST_CONSOLE_KEY),
  lastPlatformPath: readSession(LAST_PLATFORM_KEY),
  listSearchByPath: {},
  permissionDeniedNotice: 0,
  setCommandOpen: (commandOpen) => set({ commandOpen }),
  setProfileOpen: (profileOpen) => set({ profileOpen }),
  setTimeZoneOpen: (timeZoneOpen) => set({ timeZoneOpen }),
  setLastConsolePath: (lastConsolePath) => {
    writeSession(LAST_CONSOLE_KEY, lastConsolePath);
    set({ lastConsolePath });
  },
  setLastPlatformPath: (lastPlatformPath) => {
    writeSession(LAST_PLATFORM_KEY, lastPlatformPath);
    set({ lastPlatformPath });
  },
  recordListSearch: (pathname, searchStr) =>
    set((s) => {
      const key = pathname.length > 1 ? pathname.replace(/\/$/, "") : pathname;
      const next = { ...s.listSearchByPath };
      if (searchStr && searchStr !== "?") next[key] = searchStr;
      else delete next[key];
      return { listSearchByPath: next };
    }),
  clearNavigationHistory: () => {
    writeSession(LAST_CONSOLE_KEY, null);
    writeSession(LAST_PLATFORM_KEY, null);
    set({ lastConsolePath: null, lastPlatformPath: null, listSearchByPath: {} });
  },
  notifyPermissionDenied: () =>
    set((s) => ({ permissionDeniedNotice: s.permissionDeniedNotice + 1 })),
  clearPermissionDenied: () => set({ permissionDeniedNotice: 0 }),
}));

/**
 * 解析存储在 sessionStorage 中的站内路径（可能含 `?query`），
 * 拆分为 TanStack Router 的 `{ to, search }`，避免 `?` 被二次编码成 `%3F` 并拦截开放重定向。
 */
export function parseStoredLocation(
  raw: string | null | undefined,
  fallback: string,
  allowedPrefix?: string,
): { to: string; search?: Record<string, unknown> } {
  const validPrefix =
    !allowedPrefix ||
    raw === allowedPrefix ||
    raw?.startsWith(`${allowedPrefix}/`) ||
    raw?.startsWith(`${allowedPrefix}?`);
  const safe = raw && raw.startsWith("/") && !raw.startsWith("//") && validPrefix ? raw : fallback;
  const qIdx = safe.indexOf("?");
  if (qIdx === -1) return { to: safe };
  const to = safe.slice(0, qIdx) || fallback;
  const parsed = defaultParseSearch(safe.slice(qIdx));
  return Object.keys(parsed).length > 0 ? { to, search: parsed } : { to };
}
