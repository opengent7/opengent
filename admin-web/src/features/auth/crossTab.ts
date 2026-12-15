/**
 * 同源多标签页认证协调（Admin Web 与 t3code 成员 Web 共用同一套键名与通道名）：
 * - BroadcastChannel("opengent-auth") + localStorage storage 事件双通道广播身份变化
 * - navigator.locks("opengent:platform-refresh") 跨标签页串行化刷新/登录/注销
 * - localStorage("opengent:logged-out") 持久化离线登出标记，直到显式登录成功才清除
 * - localStorage("opengent:login-gen") 单调登录代号
 * - sessionStorage("opengent:sso:initiator_nonce") SSO v2 标签页发起上下文
 */

export const AUTH_CHANNEL_NAME = "opengent-auth";
export const PLATFORM_REFRESH_LOCK_NAME = "opengent:platform-refresh";
export const LOGGED_OUT_STORAGE_KEY = "opengent:logged-out";
export const LOGIN_GEN_STORAGE_KEY = "opengent:login-gen";
export const AUTH_EVENT_STORAGE_KEY = "opengent:auth-event";
export const SSO_INITIATOR_NONCE_KEY = "opengent:sso:initiator_nonce";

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

export function isLocallyLoggedOut(): boolean {
  try {
    return safeLocalStorage()?.getItem(LOGGED_OUT_STORAGE_KEY) === "1";
  } catch {
    return false;
  }
}

export function markLocallyLoggedOut(): void {
  try {
    safeLocalStorage()?.setItem(LOGGED_OUT_STORAGE_KEY, "1");
  } catch {
    // ignore storage quota/privacy errors
  }
}

export function clearLocallyLoggedOut(): void {
  try {
    safeLocalStorage()?.removeItem(LOGGED_OUT_STORAGE_KEY);
  } catch {
    // ignore
  }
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
  } catch {
    // ignore
  }
  return next;
}

export function createSSOInitiatorNonce(): string {
  const nonce = randomId();
  try {
    safeSessionStorage()?.setItem(SSO_INITIATOR_NONCE_KEY, nonce);
  } catch {
    // ignore
  }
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
  } catch {
    // ignore
  }
}

let fallbackLockTail: Promise<void> = Promise.resolve();

/**
 * 跨标签页互斥锁：优先使用 Web Locks API，缺失时退化为同页 FIFO 队列。
 */
export async function withPlatformRefreshLock<T>(fn: () => Promise<T>): Promise<T> {
  const locks = typeof navigator !== "undefined" ? navigator.locks : undefined;
  if (locks && typeof locks.request === "function") {
    return locks.request(PLATFORM_REFRESH_LOCK_NAME, () => fn());
  }
  const prev = fallbackLockTail;
  let release!: () => void;
  fallbackLockTail = new Promise<void>((resolve) => {
    release = resolve;
  });
  await prev;
  try {
    return await fn();
  } finally {
    release();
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
  } catch {
    // ignore unsupported BroadcastChannel errors
  }
  try {
    safeLocalStorage()?.setItem(AUTH_EVENT_STORAGE_KEY, JSON.stringify(msg));
  } catch {
    // ignore
  }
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
    } catch {
      // ignore malformed payload
    }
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
