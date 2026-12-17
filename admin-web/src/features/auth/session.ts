import { jwtIdentity, OpenGentApiError } from "@opengent/sdk";

import { api } from "~/api/client";
import {
  appendSSOReturnNonce,
  broadcastAuthEvent,
  bumpLoginGen,
  clearLocallyLoggedOut,
  clearLocallyLoggedOutIfGen,
  clearSSOInitiatorNonce,
  consumeSSOV1ReturnNonceFromLocation,
  createSSOInitiatorNonce,
  isLocallyLoggedOut,
  markLocallyLoggedOut,
  readLoginGen,
  setUnconfirmedPreviousLogoutNotice,
  withPlatformRefreshLock,
} from "~/features/auth/crossTab";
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
let activeTabLoginGen: number | null = null;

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
  activeTabLoginGen = null;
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

function commitNewLogin(t: TokenResponse): void {
  const loginGen = bumpLoginGen();
  clearLocallyLoggedOut(loginGen);
  activeTabLoginGen = loginGen;
  accept(t, true);
  const id = jwtIdentity(t.access_token);
  broadcastAuthEvent({
    type: "session_committed",
    loginGen,
    ...(id.sub ? { sub: id.sub } : {}),
    ...(id.sid ? { sid: id.sid } : {}),
  });
}

function currentSessionId(): string | undefined {
  const fromProp = (api.session as { sessionId?: string }).sessionId;
  if (fromProp) return fromProp;
  return jwtIdentity(api.session.accessToken).sid;
}

/**
 * 复用 SDK Session.runCookieAuth 与 401 自动刷新共用同一条本页 FIFO 队列，
 * 并在队列内部获取跨标签页 Web Lock ("opengent:platform-refresh")（与 SDK 401 自动刷新保持一致的加锁顺序，杜绝 AB-BA 死锁），
 * 保证任何写入共享 HttpOnly Refresh Cookie 的请求均严格串行。
 */
function runSerializedCookieOp<T>(
  fn: (cookieHeaders?: Record<string, string>) => Promise<T>,
): Promise<T> {
  if (typeof api.session.runCookieAuth === "function") {
    return api.session.runCookieAuth((headers) => withPlatformRefreshLock(() => fn(headers)));
  }
  return withPlatformRefreshLock(() => fn(undefined));
}

/**
 * 在显式登录 / SSO 发起前执行前置注销（不触发发起页整页重载，但广播其他同源标签页立即重载）：
 * 若本页持有旧会话（或同源浏览器曾有未退出会话），先校验 loginGen 未被他页推进，再携带 expected_sid 调用 logout；
 * - 2xx / 401 UNAUTHENTICATED / 409 SESSION_CHANGED：旧会话已吊销或已由他页替换，清除本次临时哨兵并返回 confirmed=true；
 * - 5xx / 网络失败：保留本代离线退出哨兵以阻断旧 Cookie 自动恢复，并返回 confirmed=false 供 UI 展示旧设备提示。
 */
async function preLogoutBeforeAuth(
  cookieHeaders: Record<string, string> | undefined,
  previousSid: string | undefined,
  hadSession: boolean,
  tabLoginGen: number,
): Promise<{ readonly unconfirmedPreviousLogout: boolean }> {
  // 若本页持有旧会话、同源曾有登录，或本地存在离线退出哨兵（说明旧 Cookie 尚未经服务端确认吊销），
  // 显式登录前均须尽力执行前置注销（D-151 Codex P2-3）。
  const mayHaveCookieSession = hadSession || tabLoginGen > 0 || isLocallyLoggedOut();
  if (!mayHaveCookieSession) return { unconfirmedPreviousLogout: false };
  if (readLoginGen() > tabLoginGen) return { unconfirmedPreviousLogout: false };
  markLocallyLoggedOut(tabLoginGen);
  broadcastAuthEvent({ type: "logged_out", loginGen: tabLoginGen });
  try {
    await api.auth.logout({
      body: previousSid ? { expected_sid: previousSid } : {},
      ...(cookieHeaders ? { headers: cookieHeaders } : {}),
    });
    // 服务端已确认吊销旧 Cookie，清除本次临时退出哨兵（避免后续新登录因响应体截断等异常无法恢复新会话）。
    clearLocallyLoggedOutIfGen(tabLoginGen);
    return { unconfirmedPreviousLogout: false };
  } catch (err: unknown) {
    if (
      err instanceof OpenGentApiError &&
      ((err.status === 409 && err.code === "SESSION_CHANGED") ||
        (err.status === 401 && err.code === "UNAUTHENTICATED"))
    ) {
      clearLocallyLoggedOutIfGen(tabLoginGen);
      return { unconfirmedPreviousLogout: false };
    }
    // 非 2xx 或网络异常：保留本代离线退出哨兵，继续显式登录但标记旧会话未确认注销，供 UI 提示用户前往登录设备页管理。
    return { unconfirmedPreviousLogout: true };
  }
}

let pendingSSOV1ReturnVerified = false;

/** 内存无 Access Token 时用 Refresh Cookie 换取；并发调用共用一次刷新，登录/退出过渡或离线登出标记期间直接跳过（SSO v1 匹配同页 nonce 回跳时放行一次受控恢复）。 */
export function restoreSession(): Promise<boolean> {
  if (consumeSSOV1ReturnNonceFromLocation()) {
    pendingSSOV1ReturnVerified = true;
  }
  const ssoV1Return = pendingSSOV1ReturnVerified;
  if (isSigningOut() || isSigningIn() || (!ssoV1Return && isLocallyLoggedOut())) {
    pendingSSOV1ReturnVerified = false;
    return Promise.resolve(false);
  }
  if (api.session.accessToken) {
    pendingSSOV1ReturnVerified = false;
    if (activeTabLoginGen === null) activeTabLoginGen = readLoginGen();
    return Promise.resolve(true);
  }
  const reqSeq = authTransitionSeq;
  const startSdkEpoch = api.session.currentEpoch;
  if (!restoring || restoringSeq !== reqSeq || restoringSdkEpoch !== startSdkEpoch) {
    const p = runSerializedCookieOp(async (cookieHeaders) => {
      const allowV1 = ssoV1Return || pendingSSOV1ReturnVerified;
      if (
        isSigningOut() ||
        isSigningIn() ||
        (!allowV1 && isLocallyLoggedOut()) ||
        authTransitionSeq !== reqSeq
      ) {
        pendingSSOV1ReturnVerified = false;
        return false;
      }
      if (api.session.accessToken) {
        pendingSSOV1ReturnVerified = false;
        if (activeTabLoginGen === null) activeTabLoginGen = readLoginGen();
        // 等待队列期间由外部登录刚写入新令牌：清理可能残留的旧账号查询缓存后再放行路由加载。
        advanceSessionEpoch();
        sessionCacheClearer?.();
        return true;
      }
      if (startSdkEpoch !== undefined && api.session.currentEpoch !== startSdkEpoch) {
        pendingSSOV1ReturnVerified = false;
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
          (!allowV1 && isLocallyLoggedOut()) ||
          authTransitionSeq !== reqSeq ||
          (startSdkEpoch !== undefined && api.session.currentEpoch !== startSdkEpoch)
        ) {
          pendingSSOV1ReturnVerified = false;
          return false;
        }
        if (allowV1) {
          pendingSSOV1ReturnVerified = false;
          commitNewLogin(t);
          return true;
        }
        // 从空内存态恢复 Cookie 会话前必须清理旧账号缓存，防止上一账号或失败登录前残留的 /me 缓存被新会话复用。
        activeTabLoginGen = readLoginGen();
        accept(t, true);
        return true;
      } catch (err: unknown) {
        pendingSSOV1ReturnVerified = false;
        if (
          ac.signal.aborted ||
          isSigningOut() ||
          isSigningIn() ||
          authTransitionSeq !== reqSeq ||
          (startSdkEpoch !== undefined && api.session.currentEpoch !== startSdkEpoch)
        ) {
          return false;
        }
        if (
          err instanceof OpenGentApiError &&
          (err.status === 401 ||
            err.status === 403 ||
            (err.status === 409 && err.code === "SESSION_CHANGED"))
        ) {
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
): Promise<{ mustChangePassword: boolean; unconfirmedPreviousLogout?: boolean }> {
  signingInDepth += 1;
  const previousSid = currentSessionId();
  const hadSession = Boolean(api.session.accessToken);
  const tabLoginGen = activeTabLoginGen ?? readLoginGen();
  const reqSeq = beginAuthTransition();
  let accepted = false;
  try {
    return await runSerializedCookieOp(async (cookieHeaders) => {
      if (isSigningOut() || authTransitionSeq !== reqSeq) {
        throw new StaleAuthAttemptError();
      }
      const { unconfirmedPreviousLogout } = await preLogoutBeforeAuth(
        cookieHeaders,
        previousSid,
        hadSession,
        tabLoginGen,
      );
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
        commitNewLogin(t);
        accepted = true;
        return {
          mustChangePassword: t.must_change_password,
          ...(unconfirmedPreviousLogout ? { unconfirmedPreviousLogout: true } : {}),
        };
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

export async function completeOIDCLogin(
  code: string,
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
        const t = await api.auth.completeOIDCLogin({
          body: { code },
          ...(cookieHeaders ? { headers: cookieHeaders } : {}),
          signal: ac.signal,
        });
        if (isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        if (activeAuthAbort === ac) activeAuthAbort = undefined;
        clearSSOInitiatorNonce();
        commitNewLogin(t);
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
        clearSSOInitiatorNonce();
        commitNewLogin(t);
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
export async function getOIDCVerificationInfo(
  token: string,
): Promise<{ tenantName: string; initiatorNonce?: string }> {
  const info = await api.auth.getOIDCVerificationInfo({ body: { token } });
  return {
    tenantName: info.tenant_name,
    ...(info.initiator_nonce ? { initiatorNonce: info.initiator_nonce } : {}),
  };
}

export async function signOut(): Promise<void> {
  const expectedSid = currentSessionId();
  const logoutAccessToken = api.session.accessToken;
  // 绑定本页会话所属登录代号，绝不重读被他页推进后的最新 loginGen（D-151 Codex P0-5）。
  const tabLoginGen = activeTabLoginGen ?? readLoginGen();
  const wroteSentinel = readLoginGen() <= tabLoginGen;
  if (wroteSentinel) {
    markLocallyLoggedOut(tabLoginGen);
  }
  beginAuthTransition();
  try {
    await runSerializedCookieOp(async (cookieHeaders) => {
      api.session.accessToken = undefined;
      // 若另一标签页已提交更新的登录代号（甚至已离线登出新号），仅清理本页旧哨兵，绝不触碰新代哨兵也不发旧注销。
      if (readLoginGen() > tabLoginGen) {
        if (wroteSentinel) clearLocallyLoggedOutIfGen(tabLoginGen);
        return;
      }
      const headers: Record<string, string> = { ...cookieHeaders };
      if (logoutAccessToken) {
        headers.Authorization = `Bearer ${logoutAccessToken}`;
      }
      try {
        await api.auth.logout({
          body: expectedSid ? { expected_sid: expectedSid } : {},
          ...(Object.keys(headers).length > 0 ? { headers } : {}),
        });
        broadcastAuthEvent({ type: "logged_out", loginGen: tabLoginGen });
      } catch (err: unknown) {
        if (
          err instanceof OpenGentApiError &&
          err.status === 409 &&
          err.code === "SESSION_CHANGED"
        ) {
          // 另一标签页已切换到新会话：仅清除本页刚写入的旧代哨兵，绝不清除他页写入的新代离线登出哨兵。
          if (wroteSentinel) clearLocallyLoggedOutIfGen(tabLoginGen);
          return;
        }
        broadcastAuthEvent({ type: "logged_out", loginGen: tabLoginGen });
        if (
          err instanceof OpenGentApiError &&
          err.status === 401 &&
          err.code === "UNAUTHENTICATED"
        ) {
          return;
        }
        throw err;
      }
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

export function ssoLoginURL(tenantSlug: string, returnTo: string, initiatorNonce?: string): string {
  const q = new URLSearchParams({ return_to: returnTo });
  if (initiatorNonce) q.set("initiator_nonce", initiatorNonce);
  return `/api/v1/auth/oidc/${encodeURIComponent(tenantSlug)}/authorize?${q.toString()}`;
}

/**
 * 发起 SSO 登录：在跨标签页锁内执行前置注销（通知其他标签页立即重载，但发起页不重载）、
 * 写入本标签页 sessionStorage initiator_nonce，返回带 initiator_nonce 的 authorize URL。
 */
export async function startSSOLogin(tenantSlug: string, returnTo: string): Promise<string> {
  const previousSid = currentSessionId();
  const hadSession = Boolean(api.session.accessToken);
  const tabLoginGen = activeTabLoginGen ?? readLoginGen();
  if (hadSession) {
    beginAuthTransition();
  }
  const { unconfirmedPreviousLogout } = await runSerializedCookieOp(async (cookieHeaders) => {
    return preLogoutBeforeAuth(cookieHeaders, previousSid, hadSession, tabLoginGen);
  });
  setUnconfirmedPreviousLogoutNotice(unconfirmedPreviousLogout);
  const nonce = createSSOInitiatorNonce();
  return ssoLoginURL(tenantSlug, appendSSOReturnNonce(returnTo, nonce), nonce);
}

/**
 * 校验自助注册邮箱：不执行前置注销（pending_approval 或 4xx 无效令牌时不改写现有会话 Cookie），
 * 仅在 status === "approved" 时持锁提交新会话并广播身份变化；若响应体读取异常（可能已落盘 Set-Cookie），清理旧缓存防串号。
 */
export async function verifySignup(token: string) {
  signingInDepth += 1;
  const reqSeq = authTransitionSeq;
  let clearCacheOnUnexpectedFailure = false;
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
          commitNewLogin({ access_token: result.access_token, must_change_password: false });
        }
        return result;
      } catch (err: unknown) {
        if (ac.signal.aborted || isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        if (!(err instanceof OpenGentApiError && err.status >= 400 && err.status < 500)) {
          clearCacheOnUnexpectedFailure = true;
        }
        throw err;
      } finally {
        if (activeAuthAbort === ac) activeAuthAbort = undefined;
      }
    });
  } finally {
    if (clearCacheOnUnexpectedFailure) {
      advanceSessionEpoch();
      sessionCacheClearer?.();
      if (authTransitionSeq === reqSeq) api.session.invalidateSession?.();
    }
    signingInDepth -= 1;
  }
}
