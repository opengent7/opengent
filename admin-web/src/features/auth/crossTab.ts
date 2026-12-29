export const AUTH_CHANNEL_NAME = "opengent-auth";
export const PLATFORM_REFRESH_LOCK_NAME = "opengent:platform-refresh";
export const LOGGED_OUT_STORAGE_KEY = "opengent:logged-out";
export const LOGGED_OUT_GEN_KEY_PREFIX = "opengent:logged-out:gen:";
export const LOGIN_GEN_STORAGE_KEY = "opengent:login-gen";
export const AUTH_EVENT_STORAGE_KEY = "opengent:auth-event";
export const SSO_INITIATOR_NONCE_KEY = "opengent:sso:initiator_nonce";
export const SSO_V1_RETURN_NONCE_PARAM = "_og_sso_nonce";
export const UNCONFIRMED_PRE_LOGOUT_KEY = "opengent:sso:unconfirmed-prev-logout";

export type AuthBroadcastMessage = {
  type: "logged_out" | "session_committed";
  senderId: string;
  loginGen?: number;
  sub?: string;
  sid?: string;
  ts: number;
};

function randomId(): string {
  const c = globalThis.crypto;
  if (typeof c?.randomUUID === "function") return c.randomUUID();
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
}

const TAB_ID = randomId();

export function getTabId(): string {
  return TAB_ID;
}

function safeLocalStorage(): Storage | undefined {
  try {
    return typeof window !== "undefined" ? window.localStorage : undefined;
  } catch {
    return undefined;
  }
}

function safeSessionStorage(): Storage | undefined {
  try {
    return typeof window !== "undefined" ? window.sessionStorage : undefined;
  } catch {
    return undefined;
  }
}

function parseLoggedOutMarker(raw: string | null): number | "all" | null {
  if (!raw) return null;
  if (raw === "1") return "all";
  if (raw.startsWith("gen:")) {
    const n = Number.parseInt(raw.slice(4), 10);
    return Number.isFinite(n) && n >= 0 ? n : "all";
  }
  return null;
}

function loggedOutGenKey(gen: number): string {
  return `${LOGGED_OUT_GEN_KEY_PREFIX}${gen}`;
}

export function isLocallyLoggedOut(): boolean {
  try {
    const storage = safeLocalStorage();
    if (!storage) return false;
    const currentGen = readLoginGen();
    if (storage.getItem(loggedOutGenKey(currentGen)) === "1") return true;
    const parsed = parseLoggedOutMarker(storage.getItem(LOGGED_OUT_STORAGE_KEY) ?? null);
    if (parsed === null) return false;
    if (parsed === "all") return true;
    return currentGen <= parsed;
  } catch {
    return false;
  }
}

export function markLocallyLoggedOut(forLoginGen?: number): void {
  try {
    const storage = safeLocalStorage();
    if (!storage) return;
    const targetGen = forLoginGen ?? readLoginGen();
    storage.setItem(loggedOutGenKey(targetGen), "1");
  } catch {}
}

export function clearLocallyLoggedOut(upToLoginGen?: number): void {
  try {
    const storage = safeLocalStorage();
    if (!storage) return;
    const legacy = parseLoggedOutMarker(storage.getItem(LOGGED_OUT_STORAGE_KEY) ?? null);
    if (
      upToLoginGen === undefined ||
      legacy === "all" ||
      (typeof legacy === "number" && legacy <= upToLoginGen)
    ) {
      storage.removeItem(LOGGED_OUT_STORAGE_KEY);
    }
    if (typeof storage.length === "number" && typeof storage.key === "function") {
      const keysToRemove: string[] = [];
      for (let i = 0; i < storage.length; i += 1) {
        const k = storage.key(i);
        if (!k || !k.startsWith(LOGGED_OUT_GEN_KEY_PREFIX)) continue;
        const g = Number.parseInt(k.slice(LOGGED_OUT_GEN_KEY_PREFIX.length), 10);
        if (upToLoginGen === undefined || !Number.isFinite(g) || g <= upToLoginGen) {
          keysToRemove.push(k);
        }
      }
      for (const k of keysToRemove) {
        storage.removeItem(k);
      }
    } else if (upToLoginGen !== undefined) {
      for (let g = 0; g <= upToLoginGen; g += 1) {
        storage.removeItem(loggedOutGenKey(g));
      }
    } else {
      const cur = readLoginGen();
      for (let g = 0; g <= cur + 4; g += 1) {
        storage.removeItem(loggedOutGenKey(g));
      }
    }
  } catch {}
}

export function clearLocallyLoggedOutIfGen(forLoginGen: number): void {
  try {
    const storage = safeLocalStorage();
    if (!storage) return;
    storage.removeItem(loggedOutGenKey(forLoginGen));
    const parsed = parseLoggedOutMarker(storage.getItem(LOGGED_OUT_STORAGE_KEY) ?? null);
    if (parsed === forLoginGen || (parsed === "all" && readLoginGen() <= forLoginGen)) {
      storage.removeItem(LOGGED_OUT_STORAGE_KEY);
    }
  } catch {}
}

export function readLoginGen(): number {
  try {
    const raw = safeLocalStorage()?.getItem(LOGIN_GEN_STORAGE_KEY);
    const n = raw ? Number.parseInt(raw, 10) : 0;
    return Number.isFinite(n) && n >= 0 ? n : 0;
  } catch {
    return 0;
  }
}

export function bumpLoginGen(): number {
  const next = readLoginGen() + 1;
  try {
    safeLocalStorage()?.setItem(LOGIN_GEN_STORAGE_KEY, String(next));
  } catch {}
  return next;
}

export function createSSOInitiatorNonce(): string {
  const nonce = randomId();
  try {
    safeSessionStorage()?.setItem(SSO_INITIATOR_NONCE_KEY, nonce);
  } catch {}
  return nonce;
}

export function readSSOInitiatorNonce(): string | undefined {
  try {
    return safeSessionStorage()?.getItem(SSO_INITIATOR_NONCE_KEY) || undefined;
  } catch {
    return undefined;
  }
}

export function clearSSOInitiatorNonce(): void {
  try {
    safeSessionStorage()?.removeItem(SSO_INITIATOR_NONCE_KEY);
  } catch {}
}

export function setUnconfirmedPreviousLogoutNotice(pending: boolean): void {
  try {
    const s = safeSessionStorage();
    if (!s) return;
    if (pending) s.setItem(UNCONFIRMED_PRE_LOGOUT_KEY, "1");
    else s.removeItem(UNCONFIRMED_PRE_LOGOUT_KEY);
  } catch {}
}

export function consumeUnconfirmedPreviousLogoutNotice(): boolean {
  try {
    const s = safeSessionStorage();
    if (!s) return false;
    const val = s.getItem(UNCONFIRMED_PRE_LOGOUT_KEY);
    if (!val) return false;
    s.removeItem(UNCONFIRMED_PRE_LOGOUT_KEY);
    return true;
  } catch {
    return false;
  }
}

export function appendSSOReturnNonce(returnTo: string, nonce: string): string {
  try {
    const origin =
      typeof window !== "undefined" && window.location?.origin
        ? window.location.origin
        : "https://opengent.local";
    const u = new URL(returnTo || "/", origin);
    u.searchParams.set(SSO_V1_RETURN_NONCE_PARAM, nonce);
    return `${u.pathname}${u.search}${u.hash}`;
  } catch {
    return returnTo || "/";
  }
}

export function stripSSOReturnNonce(returnTo: string): string {
  try {
    const origin =
      typeof window !== "undefined" && window.location?.origin
        ? window.location.origin
        : "https://opengent.local";
    const u = new URL(returnTo || "/", origin);
    if (!u.searchParams.has(SSO_V1_RETURN_NONCE_PARAM)) return returnTo;
    u.searchParams.delete(SSO_V1_RETURN_NONCE_PARAM);
    return `${u.pathname}${u.search}${u.hash}`;
  } catch {
    return returnTo;
  }
}

export function consumeSSOV1ReturnNonceFromLocation(): boolean {
  if (typeof window === "undefined") return false;
  try {
    const url = new URL(window.location.href);
    const incoming = url.searchParams.get(SSO_V1_RETURN_NONCE_PARAM);
    if (!incoming) return false;
    url.searchParams.delete(SSO_V1_RETURN_NONCE_PARAM);
    window.history.replaceState(
      window.history.state,
      "",
      `${url.pathname}${url.search}${url.hash}`,
    );
    const expected = readSSOInitiatorNonce();
    if (!expected || expected !== incoming) return false;
    clearSSOInitiatorNonce();
    return true;
  } catch {
    return false;
  }
}

let fallbackLockTail: Promise<void> = Promise.resolve();
let fallbackLockDepth = 0;

export const LOCK_TIMEOUT_MS = 75_000;
export const LOCK_WAIT_TIMEOUT_MS = 90_000;

async function runBounded<T>(fn: (signal: AbortSignal) => Promise<T>): Promise<T> {
  const controller = new AbortController();
  const timer = setTimeout(
    () => controller.abort(new DOMException("Authentication lock timed out", "TimeoutError")),
    LOCK_TIMEOUT_MS,
  );
  try {
    const result = await fn(controller.signal);
    controller.signal.throwIfAborted();
    return result;
  } finally {
    clearTimeout(timer);
  }
}

export async function withPlatformRefreshLock<T>(
  fn: (signal: AbortSignal) => Promise<T>,
): Promise<T> {
  const locks = typeof navigator !== "undefined" ? navigator.locks : undefined;
  if (locks && typeof locks.request === "function") {
    const controller = new AbortController();
    const timer = setTimeout(
      () =>
        controller.abort(new DOMException("Authentication lock wait timed out", "TimeoutError")),
      LOCK_WAIT_TIMEOUT_MS,
    );
    try {
      return await locks.request(PLATFORM_REFRESH_LOCK_NAME, { signal: controller.signal }, () => {
        clearTimeout(timer);
        return runBounded(fn);
      });
    } finally {
      clearTimeout(timer);
    }
  }
  const prev = fallbackLockTail;
  const needsWait = fallbackLockDepth > 0;
  fallbackLockDepth += 1;
  let release!: () => void;
  fallbackLockTail = new Promise<void>((resolve) => {
    release = resolve;
  });
  const finishLink = () => {
    fallbackLockDepth -= 1;
    release();
  };
  if (needsWait) {
    let waitTimer: ReturnType<typeof setTimeout> | undefined;
    try {
      await new Promise<void>((resolve, reject) => {
        waitTimer = setTimeout(
          () => reject(new DOMException("Authentication lock wait timed out", "TimeoutError")),
          LOCK_WAIT_TIMEOUT_MS,
        );
        void prev.then(() => {
          clearTimeout(waitTimer);
          resolve();
        });
      });
    } catch (err) {
      clearTimeout(waitTimer);
      void prev.finally(finishLink);
      throw err;
    }
  }
  try {
    return await runBounded(fn);
  } finally {
    finishLink();
  }
}

export function broadcastAuthEvent(event: Omit<AuthBroadcastMessage, "senderId" | "ts">): void {
  const msg: AuthBroadcastMessage = { ...event, senderId: TAB_ID, ts: Date.now() };
  try {
    if (typeof BroadcastChannel !== "undefined") {
      const ch = new BroadcastChannel(AUTH_CHANNEL_NAME);
      // oxlint-disable-next-line unicorn/require-post-message-target-origin -- BroadcastChannel.postMessage takes only a single payload argument.
      ch.postMessage(msg);
      ch.close();
    }
  } catch {}
  try {
    safeLocalStorage()?.setItem(AUTH_EVENT_STORAGE_KEY, JSON.stringify(msg));
  } catch {}
}

export function subscribeAuthEvents(listener: (msg: AuthBroadcastMessage) => void): () => void {
  const seenKeys = new Set<string>();
  const dispatch = (raw: unknown) => {
    if (!raw || typeof raw !== "object") return;
    const msg = raw as Partial<AuthBroadcastMessage>;
    if (
      (msg.type !== "logged_out" && msg.type !== "session_committed") ||
      typeof msg.senderId !== "string" ||
      msg.senderId === TAB_ID ||
      typeof msg.ts !== "number"
    ) {
      return;
    }
    const dedupeKey = `${msg.senderId}:${msg.type}:${msg.ts}:${msg.loginGen ?? ""}`;
    if (seenKeys.has(dedupeKey)) return;
    seenKeys.add(dedupeKey);
    if (seenKeys.size > 64) {
      const first = seenKeys.values().next().value;
      if (first) seenKeys.delete(first);
    }
    listener(msg as AuthBroadcastMessage);
  };

  let channel: BroadcastChannel | undefined;
  try {
    if (typeof BroadcastChannel !== "undefined") {
      channel = new BroadcastChannel(AUTH_CHANNEL_NAME);
      channel.onmessage = (ev: MessageEvent) => dispatch(ev.data);
    }
  } catch {
    channel = undefined;
  }

  const onStorage = (ev: StorageEvent) => {
    if (ev.key !== AUTH_EVENT_STORAGE_KEY || !ev.newValue) return;
    try {
      dispatch(JSON.parse(ev.newValue));
    } catch {}
  };
  if (typeof window !== "undefined") {
    window.addEventListener("storage", onStorage);
  }

  return () => {
    channel?.close();
    if (typeof window !== "undefined") {
      window.removeEventListener("storage", onStorage);
    }
  };
}
