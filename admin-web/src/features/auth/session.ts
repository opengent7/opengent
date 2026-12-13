import { OpenGentApiError } from "@opengent/sdk";

import { api } from "~/api/client";
import { abortActiveOperationPollers } from "~/features/instances/useInstanceAction";
import { useShellStore } from "~/features/shell/store";

type TokenResponse = { access_token: string; must_change_password: boolean };

let restoring: Promise<boolean> | undefined;
let restoringSeq = 0;
let restoringSdkEpoch: number | undefined;
let sessionEpoch = 0;
let authTransitionSeq = 0;
let signingOutDepth = 0;
let signingInDepth = 0;
let sessionCacheClearer: (() => void) | undefined;
let activeAuthAbort: AbortController | undefined;
let fallbackCookieQueue: Promise<void> = Promise.resolve();

export class StaleAuthAttemptError extends Error {
  constructor() {
    super("Authentication attempt superseded by a newer session transition");
    this.name = "StaleAuthAttemptError";
  }
}

/** 注册登录态切换时的缓存清理器（通常由 App 注入 queryClient.clear），防止新登录复用旧账号缓存。 */
export function setSessionCacheClearer(fn: (() => void) | undefined): void {
  sessionCacheClearer = fn;
}

/** 当前前端缓存/写操作会话代数：退出、会话过期、登录开始/结束均递增，仅用于作废旧会话缓存写回，不取消在途登录。 */
export function getSessionEpoch(): number {
  return sessionEpoch;
}

/** 推进缓存失效代数（与登录请求取消序列解耦，允许在登录期间因后台过期作废旧缓存而不误中止当前登录）。 */
export function advanceSessionEpoch(): number {
  sessionEpoch += 1;
  return sessionEpoch;
}

/** 开启新的显式认证状态切换：同时推进缓存代数、清理旧账号查询缓存、清空旧内存令牌、取消旧登录/恢复与 SDK 自动刷新。 */
function beginAuthTransition(): number {
  sessionEpoch += 1;
  authTransitionSeq += 1;
  restoring = undefined;
  restoringSdkEpoch = undefined;
  activeAuthAbort?.abort();
  activeAuthAbort = undefined;
  sessionCacheClearer?.();
  api.session.accessToken = undefined;
  api.session.invalidateSession?.();
  return authTransitionSeq;
}

/** 是否正处于显式退出登录跳转至 /login 的窗口期；期间跳过自动恢复会话与重复会话过期跳转。 */
export function isSigningOut(): boolean {
  return signingOutDepth > 0;
}

export function isSigningIn(): boolean {
  return signingInDepth > 0;
}

function accept(t: TokenResponse, rotateEpoch = false): void {
  if (rotateEpoch) {
    // 接受新登录时再次推进缓存代数并清理缓存，阻止“登录等待期间”启动的旧会话 mutation 迟到回填。
    advanceSessionEpoch();
    sessionCacheClearer?.();
  }
  api.setTokens({ accessToken: t.access_token });
}

/**
 * 复用 SDK Session.runCookieAuth 与 401 自动刷新共用同一条 FIFO 队列，
 * 保证任何写入共享 HttpOnly Refresh Cookie 的请求（登录、验证、退出、显式恢复、SDK 自动刷新）均严格串行。
 */
function runSerializedCookieOp<T>(
  fn: (cookieHeaders?: Record<string, string>) => Promise<T>,
): Promise<T> {
  if (typeof api.session.runCookieAuth === "function") {
    return api.session.runCookieAuth((headers) => fn(headers));
  }
  const prev = fallbackCookieQueue;
  let release!: () => void;
  fallbackCookieQueue = new Promise<void>((resolve) => {
    release = resolve;
  });
  return (async () => {
    await prev;
    try {
      return await fn(undefined);
    } finally {
      release();
    }
  })();
}

/** 内存无 Access Token 时用 Refresh Cookie 换取；并发调用共用一次刷新，登录/退出过渡期间直接跳过。 */
export function restoreSession(): Promise<boolean> {
  if (isSigningOut() || isSigningIn()) return Promise.resolve(false);
  if (api.session.accessToken) return Promise.resolve(true);
  const reqSeq = authTransitionSeq;
  const startSdkEpoch = api.session.currentEpoch;
  if (!restoring || restoringSeq !== reqSeq || restoringSdkEpoch !== startSdkEpoch) {
    const p = runSerializedCookieOp(async (cookieHeaders) => {
      if (isSigningOut() || isSigningIn() || authTransitionSeq !== reqSeq) {
        return false;
      }
      if (api.session.accessToken) {
        // 等待队列期间由外部登录刚写入新令牌：清理可能残留的旧账号查询缓存后再放行路由加载。
        advanceSessionEpoch();
        sessionCacheClearer?.();
        return true;
      }
      if (startSdkEpoch !== undefined && api.session.currentEpoch !== startSdkEpoch) {
        return false;
      }
      const ac = new AbortController();
      activeAuthAbort = ac;
      try {
        const t = await api.auth.refreshToken({
          body: {},
          ...(cookieHeaders ? { headers: cookieHeaders } : {}),
          signal: ac.signal,
        });
        if (
          isSigningOut() ||
          isSigningIn() ||
          authTransitionSeq !== reqSeq ||
          (startSdkEpoch !== undefined && api.session.currentEpoch !== startSdkEpoch)
        ) {
          return false;
        }
        // 从空内存态恢复 Cookie 会话前必须清理旧账号缓存，防止上一账号或失败登录前残留的 /me 缓存被新会话复用。
        accept(t, true);
        return true;
      } catch (err: unknown) {
        if (
          ac.signal.aborted ||
          isSigningOut() ||
          isSigningIn() ||
          authTransitionSeq !== reqSeq ||
          (startSdkEpoch !== undefined && api.session.currentEpoch !== startSdkEpoch)
        ) {
          return false;
        }
        if (err instanceof OpenGentApiError && (err.status === 401 || err.status === 403)) {
          beginAuthTransition();
          useShellStore.getState().clearNavigationHistory();
          return false;
        }
        throw err;
      } finally {
        if (activeAuthAbort === ac) activeAuthAbort = undefined;
      }
    }).finally(() => {
      if (restoring === p) {
        restoring = undefined;
        restoringSdkEpoch = undefined;
      }
    });
    restoring = p;
    restoringSeq = reqSeq;
    restoringSdkEpoch = startSdkEpoch;
  }
  return restoring;
}

export async function signIn(
  email: string,
  password: string,
): Promise<{ mustChangePassword: boolean }> {
  signingInDepth += 1;
  const reqSeq = beginAuthTransition();
  let accepted = false;
  try {
    return await runSerializedCookieOp(async (cookieHeaders) => {
      if (isSigningOut() || authTransitionSeq !== reqSeq) {
        throw new StaleAuthAttemptError();
      }
      const ac = new AbortController();
      activeAuthAbort = ac;
      try {
        const t = await api.auth.login({
          body: { email, password, device: "Admin Web", refresh_token_delivery: "cookie" },
          ...(cookieHeaders ? { headers: cookieHeaders } : {}),
          signal: ac.signal,
        });
        if (isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        if (activeAuthAbort === ac) activeAuthAbort = undefined;
        accept(t, true);
        accepted = true;
        return { mustChangePassword: t.must_change_password };
      } catch (err: unknown) {
        if (ac.signal.aborted || isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        throw err;
      } finally {
        if (activeAuthAbort === ac) activeAuthAbort = undefined;
      }
    });
  } finally {
    if (!accepted) {
      advanceSessionEpoch();
      sessionCacheClearer?.();
      if (authTransitionSeq === reqSeq) api.session.invalidateSession?.();
    }
    signingInDepth -= 1;
  }
}

export async function verifyOIDCEmail(
  token: string,
): Promise<{ mustChangePassword: boolean; returnTo: string }> {
  signingInDepth += 1;
  const reqSeq = beginAuthTransition();
  let accepted = false;
  try {
    return await runSerializedCookieOp(async (cookieHeaders) => {
      if (isSigningOut() || authTransitionSeq !== reqSeq) {
        throw new StaleAuthAttemptError();
      }
      const ac = new AbortController();
      activeAuthAbort = ac;
      try {
        const t = await api.auth.verifyOIDCEmail({
          body: { token },
          ...(cookieHeaders ? { headers: cookieHeaders } : {}),
          signal: ac.signal,
        });
        if (isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        if (activeAuthAbort === ac) activeAuthAbort = undefined;
        accept(t, true);
        accepted = true;
        return { mustChangePassword: t.must_change_password, returnTo: t.return_to };
      } catch (err: unknown) {
        if (ac.signal.aborted || isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        throw err;
      } finally {
        if (activeAuthAbort === ac) activeAuthAbort = undefined;
      }
    });
  } finally {
    if (!accepted) {
      advanceSessionEpoch();
      sessionCacheClearer?.();
      if (authTransitionSeq === reqSeq) api.session.invalidateSession?.();
    }
    signingInDepth -= 1;
  }
}

/** 读取首次 OIDC 绑定的可信租户信息；此操作不会消费邮箱验证令牌。 */
export async function getOIDCVerificationInfo(token: string): Promise<{ tenantName: string }> {
  const info = await api.auth.getOIDCVerificationInfo({ body: { token } });
  return { tenantName: info.tenant_name };
}

export async function signOut(): Promise<void> {
  beginAuthTransition();
  try {
    await runSerializedCookieOp((cookieHeaders) => {
      api.session.accessToken = undefined;
      return api.auth.logout({ body: {}, ...(cookieHeaders ? { headers: cookieHeaders } : {}) });
    });
  } finally {
    beginAuthTransition();
    abortActiveOperationPollers();
    useShellStore.getState().clearNavigationHistory();
  }
}

type LoginNavigateFn = (opts: {
  to: "/login";
  search?: { redirect?: string };
  replace: true;
  ignoreBlocker: true;
}) => Promise<unknown>;

/**
 * 统一退出登录流程：标记退出窗口期以阻止登录页自动恢复其他标签页 Cookie 或触发重复会话过期跳转，
 * 清理服务端/本地会话与查询缓存后带 ignoreBlocker 跳过未保存表单拦截跳转至 /login，并在卸载后兜底再清一次缓存。
 */
export async function signOutAndRedirect(
  queryClient: { clear: () => void },
  navigate: LoginNavigateFn,
  opts?: { redirect?: string },
): Promise<void> {
  signingOutDepth += 1;
  try {
    await signOut().catch(() => undefined);
    queryClient.clear();
    await navigate({
      to: "/login",
      ...(opts?.redirect ? { search: { redirect: opts.redirect } } : {}),
      replace: true,
      ignoreBlocker: true,
    });
  } finally {
    beginAuthTransition();
    api.session.accessToken = undefined;
    queryClient.clear();
    signingOutDepth -= 1;
  }
}

export function ssoLoginURL(tenantSlug: string, returnTo: string): string {
  const q = new URLSearchParams({ return_to: returnTo });
  return `/api/v1/auth/oidc/${encodeURIComponent(tenantSlug)}/authorize?${q.toString()}`;
}

export async function verifySignup(token: string) {
  signingInDepth += 1;
  const reqSeq = beginAuthTransition();
  let accepted = false;
  try {
    return await runSerializedCookieOp(async (cookieHeaders) => {
      if (isSigningOut() || authTransitionSeq !== reqSeq) {
        throw new StaleAuthAttemptError();
      }
      const ac = new AbortController();
      activeAuthAbort = ac;
      try {
        const result = await api.auth.verifySignup({
          body: { token },
          ...(cookieHeaders ? { headers: cookieHeaders } : {}),
          signal: ac.signal,
        });
        if (result.status === "approved") {
          if (!result.access_token) throw new Error("Incomplete signup session");
          if (isSigningOut() || authTransitionSeq !== reqSeq) {
            throw new StaleAuthAttemptError();
          }
          if (activeAuthAbort === ac) activeAuthAbort = undefined;
          accept({ access_token: result.access_token, must_change_password: false }, true);
          accepted = true;
        }
        return result;
      } catch (err: unknown) {
        if (ac.signal.aborted || isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        throw err;
      } finally {
        if (activeAuthAbort === ac) activeAuthAbort = undefined;
      }
    });
  } finally {
    if (!accepted) {
      advanceSessionEpoch();
      sessionCacheClearer?.();
      if (authTransitionSeq === reqSeq) api.session.invalidateSession?.();
    }
    signingInDepth -= 1;
  }
}
