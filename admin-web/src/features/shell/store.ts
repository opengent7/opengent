import { defaultParseSearch } from "@tanstack/react-router";
import { create } from "zustand";

const LAST_CONSOLE_KEY = "opengent.lastConsolePath";
const LAST_PLATFORM_KEY = "opengent.lastPlatformPath";
export const MAX_LIST_SEARCH_ENTRIES = 50;
const TENANT_PATH_RE = /^\/t\/([^/]+)(?:\/|$)/;

function tenantSlugFromPath(pathname: string): string | null {
  const match = TENANT_PATH_RE.exec(pathname);
  return match ? (match[1] ?? null) : null;
}

function pruneOtherTenants(
  entries: Record<string, string>,
  keepTenantSlug: string,
): Record<string, string> {
  let changed = false;
  const next: Record<string, string> = {};
  for (const [key, value] of Object.entries(entries)) {
    const slug = tenantSlugFromPath(key);
    if (slug && slug !== keepTenantSlug) {
      changed = true;
      continue;
    }
    next[key] = value;
  }
  return changed ? next : entries;
}

function trimListSearchEntries(entries: Record<string, string>): Record<string, string> {
  const keys = Object.keys(entries);
  if (keys.length <= MAX_LIST_SEARCH_ENTRIES) return entries;
  const excess = keys.length - MAX_LIST_SEARCH_ENTRIES;
  const next: Record<string, string> = {};
  for (let i = excess; i < keys.length; i += 1) {
    const k = keys[i]!;
    next[k] = entries[k]!;
  }
  return next;
}
const SENSITIVE_QUERY_KEYS = new Set([
  "token",
  "code",
  "state",
  "ticket",
  "og_ticket",
  "key",
  "secret",
  "password",
  "credential",
  "oauth_code",
  "access_token",
  "refresh_token",
  "id_token",
  "api_key",
  "apikey",
  "auth",
]);

const EPHEMERAL_ACTION_QUERY_KEYS = new Set(["create"]);

const INSTANCE_STATE_FILTER_PATH_RE = /^\/t\/[^/]+\/(?:instances|projects\/[^/]+)\/?$/;
const VALID_INSTANCE_STATES = new Set([
  "pending",
  "provisioning",
  "starting",
  "running",
  "hibernating",
  "hibernated",
  "waking",
  "restarting",
  "stopping",
  "stopped",
  "reclaiming",
  "archived",
  "purged",
  "failed",
  "unavailable",
  "snapshotting",
  "rebuilding",
  "delete_pending",
  "deleting",
]);

function isAllowedInstanceStateParam(pathname: string | undefined, value: string): boolean {
  if (!pathname || !INSTANCE_STATE_FILTER_PATH_RE.test(pathname)) return false;
  if (VALID_INSTANCE_STATES.has(value)) return true;
  try {
    const parsed: unknown = JSON.parse(value);
    if (typeof parsed === "string") return VALID_INSTANCE_STATES.has(parsed);
    if (Array.isArray(parsed) && parsed.length > 0) {
      return parsed.every((item) => typeof item === "string" && VALID_INSTANCE_STATES.has(item));
    }
  } catch {}
  return false;
}

function scopedKey(base: string, userId: string | null): string {
  return userId ? `${base}:${userId}` : base;
}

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
  } catch {}
}

function clearAllScopedSessionKeys(prefix: string) {
  if (typeof window === "undefined") return;
  try {
    const s = window.sessionStorage;
    s.removeItem(prefix);
    if (typeof s.length === "number" && typeof s.key === "function") {
      const toRemove: string[] = [];
      for (let i = 0; i < s.length; i += 1) {
        const k = s.key(i);
        if (k && k.startsWith(`${prefix}:`)) toRemove.push(k);
      }
      for (const k of toRemove) s.removeItem(k);
    }
  } catch {}
}

export function sanitizeSearchStr(searchStr: string, pathname?: string): string {
  if (!searchStr || searchStr === "?") return "";
  const raw = searchStr.startsWith("?") ? searchStr.slice(1) : searchStr;
  const params = new URLSearchParams(raw);
  const kept = new URLSearchParams();
  for (const [key, value] of params) {
    const lower = key.toLowerCase();
    if (key === "state" && isAllowedInstanceStateParam(pathname, value)) {
      kept.append(key, value);
      continue;
    }
    if (!SENSITIVE_QUERY_KEYS.has(lower) && !EPHEMERAL_ACTION_QUERY_KEYS.has(lower)) {
      kept.append(key, value);
    }
  }
  const next = kept.toString();
  return next ? `?${next}` : "";
}

export function sanitizeConsolePath(raw: string): string {
  const hashIdx = raw.indexOf("#");
  const withoutHash = hashIdx === -1 ? raw : raw.slice(0, hashIdx);
  const qIdx = withoutHash.indexOf("?");
  if (qIdx === -1) return withoutHash;
  const path = withoutHash.slice(0, qIdx);
  const cleanSearch = sanitizeSearchStr(withoutHash.slice(qIdx), path);
  return `${path}${cleanSearch}`;
}

type ShellState = {
  commandOpen: boolean;
  commandLoaded: boolean;
  profileOpen: boolean;
  timeZoneOpen: boolean;
  activeUserId: string | null;
  lastConsolePath: string | null;
  lastPlatformPath: string | null;
  listSearchByPath: Record<string, string>;
  permissionDeniedNotice: number;
  setCommandOpen: (open: boolean) => void;
  setProfileOpen: (open: boolean) => void;
  setTimeZoneOpen: (open: boolean) => void;
  setActiveUserId: (userId: string | null) => void;
  setLastConsolePath: (path: string) => void;
  setLastPlatformPath: (path: string) => void;
  recordListSearch: (pathname: string, searchStr: string) => void;
  pruneTenantListSearches: (keepTenantSlug: string) => void;
  clearNavigationHistory: () => void;
  notifyPermissionDenied: () => void;
  clearPermissionDenied: () => void;
};

export const useShellStore = create<ShellState>((set, get) => ({
  commandOpen: false,
  commandLoaded: false,
  profileOpen: false,
  timeZoneOpen: false,
  activeUserId: null,
  lastConsolePath: null,
  lastPlatformPath: null,
  listSearchByPath: {},
  permissionDeniedNotice: 0,
  setCommandOpen: (commandOpen) =>
    set((s) => ({ commandOpen, commandLoaded: s.commandLoaded || commandOpen })),
  setProfileOpen: (profileOpen) => set({ profileOpen }),
  setTimeZoneOpen: (timeZoneOpen) => set({ timeZoneOpen }),
  setActiveUserId: (userId) => {
    if (get().activeUserId === userId) return;
    writeSession(LAST_CONSOLE_KEY, null);
    writeSession(LAST_PLATFORM_KEY, null);
    if (!userId) {
      set({
        activeUserId: null,
        lastConsolePath: null,
        lastPlatformPath: null,
        listSearchByPath: {},
      });
      return;
    }
    const lastConsole = readSession(scopedKey(LAST_CONSOLE_KEY, userId));
    const lastPlatform = readSession(scopedKey(LAST_PLATFORM_KEY, userId));
    set({
      activeUserId: userId,
      lastConsolePath: lastConsole ? sanitizeConsolePath(lastConsole) : null,
      lastPlatformPath: lastPlatform ? sanitizeConsolePath(lastPlatform) : null,
      listSearchByPath: {},
    });
  },
  setLastConsolePath: (rawPath) => {
    const clean = sanitizeConsolePath(rawPath);
    const userId = get().activeUserId;
    if (userId) writeSession(scopedKey(LAST_CONSOLE_KEY, userId), clean);
    set({ lastConsolePath: clean });
  },
  setLastPlatformPath: (rawPath) => {
    const clean = sanitizeConsolePath(rawPath);
    const userId = get().activeUserId;
    if (userId) writeSession(scopedKey(LAST_PLATFORM_KEY, userId), clean);
    set({ lastPlatformPath: clean });
  },
  recordListSearch: (pathname, searchStr) =>
    set((s) => {
      const key = pathname.length > 1 ? pathname.replace(/\/$/, "") : pathname;
      const slug = tenantSlugFromPath(key);
      const base = slug ? pruneOtherTenants(s.listSearchByPath, slug) : s.listSearchByPath;
      const next = { ...base };
      delete next[key];
      const clean = sanitizeSearchStr(searchStr, key);
      if (clean) next[key] = clean;
      return { listSearchByPath: trimListSearchEntries(next) };
    }),
  pruneTenantListSearches: (keepTenantSlug) =>
    set((s) => {
      const pruned = pruneOtherTenants(s.listSearchByPath, keepTenantSlug);
      return pruned === s.listSearchByPath ? s : { listSearchByPath: pruned };
    }),
  clearNavigationHistory: () => {
    const userId = get().activeUserId;
    writeSession(scopedKey(LAST_CONSOLE_KEY, userId), null);
    writeSession(scopedKey(LAST_PLATFORM_KEY, userId), null);
    clearAllScopedSessionKeys(LAST_CONSOLE_KEY);
    clearAllScopedSessionKeys(LAST_PLATFORM_KEY);
    set({
      activeUserId: null,
      lastConsolePath: null,
      lastPlatformPath: null,
      listSearchByPath: {},
    });
  },
  notifyPermissionDenied: () =>
    set((s) => ({ permissionDeniedNotice: s.permissionDeniedNotice + 1 })),
  clearPermissionDenied: () => set({ permissionDeniedNotice: 0 }),
}));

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
