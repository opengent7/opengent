import { jwtIdentity, OpenGentApiError } from "@opengent/sdk";

import { api } from "~/api/client";
import { retryAfterMs } from "~/api/queryClient";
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
import { abortActiveOperationPollers } from "~/features/instances/operationPollers";
import { useShellStore } from "~/features/shell/store";

type TokenResponse = { access_token: string; must_change_password: boolean };

type BootRestoreSnapshot = {
  authTransitionSeq: number;
  sessionEpoch: number;
  sdkEpoch: number | undefined;
  loginGen: number;
};

type BootRestoreOutcome =
  | { kind: "ok"; value: true; token: string; snapshot: BootRestoreSnapshot }
  | { kind: "ok"; value: false; snapshot: BootRestoreSnapshot }
  | { kind: "error"; error: unknown; snapshot: BootRestoreSnapshot };

type BootPrefetchSlot<T> = {
  promise: Promise<T>;
  settled?:
    | { ok: true; value: T; fetchedAt: number }
    | { ok: false; error: unknown; failedAt: number };
};

type MeData = Awaited<ReturnType<typeof api.me.get>>;
type TenantData = Awaited<ReturnType<typeof api.tenants.get>>;

type PendingBootPrefetch = {
  snapshot: BootRestoreSnapshot;
  token: string;
  meAbort: AbortController;
  tenantAbort?: AbortController;
  me: BootPrefetchSlot<MeData>;
  tenantSlug?: string;
  tenant?: BootPrefetchSlot<TenantData>;
};

export type BootPrefetchConsumer<T> = {
  data?: T;
  fetchedAt?: number;
  abort: () => void;
  takeInflight: (signal?: AbortSignal) => Promise<T> | undefined;
};

export type BootPrefetchResult = {
  me?: BootPrefetchConsumer<MeData>;
  tenant?: BootPrefetchConsumer<TenantData> & { slug: string };
};

export type PrimeBootSessionOptions = {
  pathname?: string;
};

let restoring: Promise<boolean> | undefined;
let restoringSeq = 0;
let restoringSdkEpoch: number | undefined;
let pendingBootRestore: Promise<BootRestoreOutcome | undefined> | undefined;
let pendingBootPrefetch: PendingBootPrefetch | undefined;
let bootRestoreInFlight = false;
let lastRestoreCommittedSSOV1 = false;
let sessionEpoch = 0;
let authTransitionSeq = 0;
let signingOutDepth = 0;
let signingInDepth = 0;
let sessionCacheClearer: (() => void) | undefined;
let activeAuthAbort: AbortController | undefined;
let activeTabLoginGen: number | null = null;

function clearBootPrefetch(): void {
  const current = pendingBootPrefetch;
  pendingBootPrefetch = undefined;
  if (!current) return;
  current.meAbort.abort();
  current.tenantAbort?.abort();
}

function normalizeBootPathname(pathname: string): string | undefined {
  let decoded: string;
  try {
    decoded = decodeURIComponent(pathname || "/");
  } catch {
    return undefined;
  }
  let p = decoded.trim().replace(/\/+/g, "/");
  p = p.replace(/\/+$/, "") || "/";
  if (p === "/admin") p = "/";
  else if (p.startsWith("/admin/")) p = p.slice("/admin".length) || "/";
  return p;
}

function shouldPrefetchBootDataForPath(pathname: string | undefined): boolean {
  if (!pathname) return false;
  const p = normalizeBootPathname(pathname)?.toLowerCase();
  if (!p) return false;
  if (
    p === "/sso" ||
    p.startsWith("/sso/") ||
    p === "/signup" ||
    p.startsWith("/signup/") ||
    p === "/invite" ||
    p === "/native-login" ||
    p === "/change-password" ||
    p === "/no-access" ||
    p === "/break-glass" ||
    p.startsWith("/break-glass/")
  ) {
    return false;
  }
  return true;
}

function extractBootTenantSlug(pathname: string | undefined): string | undefined {
  if (!pathname) return undefined;
  let normalized = pathname.trim().replace(/\/+/g, "/");
  if (normalized === "/admin") normalized = "/";
  else if (normalized.startsWith("/admin/")) normalized = normalized.slice("/admin".length) || "/";
  const match = /^\/t\/([^/]+)(?:\/|$)/.exec(normalized);
  if (!match?.[1]) return undefined;
  try {
    return decodeURIComponent(match[1]);
  } catch {
    return match[1];
  }
}

const BOOT_UNSPECIFIED_429_WINDOW_MS = 5_000;

function isReplayableBootError(
  error: unknown,
  failedAt: number,
  replayTerminal4xx: boolean,
): boolean {
  if (!(error instanceof OpenGentApiError)) return false;
  if (replayTerminal4xx && (error.status === 403 || error.status === 404)) {
    return true;
  }
  if (error.status === 429) {
    const cooldownMs = retryAfterMs(error);
    const windowMs = cooldownMs > 0 ? cooldownMs : BOOT_UNSPECIFIED_429_WINDOW_MS;
    return Date.now() - failedAt < windowMs;
  }
  return false;
}

function trackBootSlot<T>(promise: Promise<T>): BootPrefetchSlot<T> {
  const slot: BootPrefetchSlot<T> = { promise };
  void promise.then(
    (value) => {
      slot.settled = { ok: true, value, fetchedAt: Date.now() };
    },
    (error: unknown) => {
      slot.settled = { ok: false, error, failedAt: Date.now() };
    },
  );
  return slot;
}

function startBootDataPrefetch(
  snapshot: BootRestoreSnapshot,
  token: string,
  pathname: string | undefined,
): void {
  clearBootPrefetch();
  if (!shouldPrefetchBootDataForPath(pathname)) return;
  if (typeof navigator !== "undefined" && navigator.onLine === false) return;
  if (typeof api.me?.get !== "function") return;
  if (
    isSigningIn() ||
    isSigningOut() ||
    isLocallyLoggedOut() ||
    api.session.accessToken !== token ||
    !matchesBootRestoreSnapshot(snapshot)
  ) {
    return;
  }

  const meAbort = new AbortController();
  const me = trackBootSlot(api.me.get({ signal: meAbort.signal }));

  const tenantSlug = extractBootTenantSlug(pathname);
  let tenantAbort: AbortController | undefined;
  let tenant: BootPrefetchSlot<TenantData> | undefined;
  if (tenantSlug && typeof api.tenants?.get === "function") {
    tenantAbort = new AbortController();
    tenant = trackBootSlot(
      api.tenants.get({ path: { tenant: tenantSlug }, signal: tenantAbort.signal }),
    );
  }

  pendingBootPrefetch = {
    snapshot,
    token,
    meAbort,
    tenantAbort,
    me,
    tenantSlug,
    tenant,
  };
}

function buildBootConsumer<T>(
  slot: BootPrefetchSlot<T>,
  abortController: AbortController,
  isEntryValid: () => boolean,
  replayTerminal4xx = false,
): BootPrefetchConsumer<T> {
  const abort = () => {
    abortController.abort();
  };
  if (slot.settled?.ok === true) {
    return {
      data: slot.settled.value,
      fetchedAt: slot.settled.fetchedAt,
      abort,
      takeInflight: () => undefined,
    };
  }
  let consumed = false;
  return {
    abort,
    takeInflight: (signal?: AbortSignal) => {
      if (consumed) return undefined;
      consumed = true;
      if (!isEntryValid()) {
        abortController.abort();
        return undefined;
      }
      if (slot.settled?.ok === true) {
        return Promise.resolve(slot.settled.value);
      }
      if (slot.settled?.ok === false) {
        return isReplayableBootError(slot.settled.error, slot.settled.failedAt, replayTerminal4xx)
          ? Promise.reject(slot.settled.error)
          : undefined;
      }
      if (abortController.signal.aborted) {
        return undefined;
      }
      if (signal) {
        if (signal.aborted) {
          abortController.abort(signal.reason);
          return Promise.reject(signal.reason);
        }
        const forwardAbort = () => abortController.abort(signal.reason);
        signal.addEventListener("abort", forwardAbort, { once: true });
        return slot.promise
          .finally(() => signal.removeEventListener("abort", forwardAbort))
          .then((value) => {
            if (!isEntryValid()) {
              throw new DOMException("Boot prefetch superseded", "AbortError");
            }
            return value;
          });
      }
      return slot.promise.then((value) => {
        if (!isEntryValid()) {
          throw new DOMException("Boot prefetch superseded", "AbortError");
        }
        return value;
      });
    },
  };
}

export function consumeBootPrefetch(tenantSlug?: string): BootPrefetchResult {
  const entry = pendingBootPrefetch;
  pendingBootPrefetch = undefined;
  if (!entry) return {};

  const isEntryValid = () =>
    !isSigningIn() &&
    !isSigningOut() &&
    !isLocallyLoggedOut() &&
    api.session.accessToken === entry.token &&
    matchesBootRestoreSnapshot(entry.snapshot);

  if (!isEntryValid() || entry.meAbort.signal.aborted) {
    entry.meAbort.abort();
    entry.tenantAbort?.abort();
    return {};
  }

  const me = buildBootConsumer(entry.me, entry.meAbort, isEntryValid, false);

  if (
    tenantSlug &&
    entry.tenant &&
    entry.tenantAbort &&
    entry.tenantSlug === tenantSlug &&
    !entry.tenantAbort.signal.aborted
  ) {
    return {
      me,
      tenant: {
        slug: tenantSlug,
        ...buildBootConsumer(entry.tenant, entry.tenantAbort, isEntryValid, true),
      },
    };
  }

  entry.tenantAbort?.abort();
  return { me };
}

export class StaleAuthAttemptError extends Error {
  constructor() {
    super("Authentication attempt superseded by a newer session transition");
    this.name = "StaleAuthAttemptError";
  }
}

export function setSessionCacheClearer(fn: (() => void) | undefined): void {
  sessionCacheClearer = fn;
}

export function getSessionEpoch(): number {
  return sessionEpoch;
}

export function advanceSessionEpoch(): number {
  sessionEpoch += 1;
  clearBootPrefetch();
  return sessionEpoch;
}

function captureBootRestoreSnapshot(): BootRestoreSnapshot {
  return {
    authTransitionSeq,
    sessionEpoch,
    sdkEpoch: api.session.currentEpoch,
    loginGen: readLoginGen(),
  };
}

function matchesBootRestoreSnapshot(snap: BootRestoreSnapshot): boolean {
  return (
    snap.authTransitionSeq === authTransitionSeq &&
    snap.sessionEpoch === sessionEpoch &&
    snap.sdkEpoch === api.session.currentEpoch &&
    snap.loginGen === readLoginGen()
  );
}

function beginAuthTransition(isOwnRestore401 = false): number {
  sessionEpoch += 1;
  authTransitionSeq += 1;
  restoring = undefined;
  restoringSdkEpoch = undefined;
  clearBootPrefetch();
  if (!isOwnRestore401) {
    pendingBootRestore = undefined;
    bootRestoreInFlight = false;
  }
  activeAuthAbort?.abort();
  activeAuthAbort = undefined;
  sessionCacheClearer?.();
  activeTabLoginGen = null;
  api.session.accessToken = undefined;
  api.session.invalidateSession?.();
  return authTransitionSeq;
}

export function isSigningOut(): boolean {
  return signingOutDepth > 0;
}

export function isSigningIn(): boolean {
  return signingInDepth > 0;
}

function accept(t: TokenResponse, rotateEpoch = false): void {
  if (rotateEpoch) {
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

function startAuthRequest(lockSignal: AbortSignal) {
  lockSignal.throwIfAborted();
  const ac = new AbortController();
  const abort = () => ac.abort(lockSignal.reason);
  lockSignal.addEventListener("abort", abort, { once: true });
  activeAuthAbort = ac;
  return {
    ac,
    finish() {
      lockSignal.removeEventListener("abort", abort);
      if (activeAuthAbort === ac) activeAuthAbort = undefined;
    },
  };
}

function runSerializedCookieOp<T>(
  fn: (cookieHeaders: Record<string, string> | undefined, lockSignal: AbortSignal) => Promise<T>,
): Promise<T> {
  if (typeof api.session.runCookieAuth === "function") {
    return api.session.runCookieAuth((headers) =>
      withPlatformRefreshLock((signal) => fn(headers, signal)),
    );
  }
  return withPlatformRefreshLock((signal) => fn(undefined, signal));
}

export const PRE_LOGOUT_TIMEOUT_MS = 5_000;

function createTimeoutSignal(
  parent: AbortSignal,
  timeoutMs: number,
  message: string,
): { signal: AbortSignal; cleanup: () => void } {
  const controller = new AbortController();
  if (parent.aborted) {
    controller.abort(parent.reason);
    return { signal: controller.signal, cleanup: () => {} };
  }
  const forwardParent = () => controller.abort(parent.reason);
  parent.addEventListener("abort", forwardParent, { once: true });
  const timer = setTimeout(
    () => controller.abort(new DOMException(message, "TimeoutError")),
    timeoutMs,
  );
  return {
    signal: controller.signal,
    cleanup() {
      clearTimeout(timer);
      parent.removeEventListener("abort", forwardParent);
    },
  };
}

function waitWithSignal<T>(promise: Promise<T> | T, signal: AbortSignal): Promise<T> {
  if (signal.aborted) return Promise.reject(signal.reason);
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(signal.reason);
    signal.addEventListener("abort", onAbort, { once: true });
    Promise.resolve(promise).then(
      (value) => {
        signal.removeEventListener("abort", onAbort);
        resolve(value);
      },
      (err: unknown) => {
        signal.removeEventListener("abort", onAbort);
        reject(err);
      },
    );
  });
}

async function preLogoutBeforeAuth(
  cookieHeaders: Record<string, string> | undefined,
  previousSid: string | undefined,
  hadSession: boolean,
  tabLoginGen: number,
  signal: AbortSignal,
): Promise<{ readonly unconfirmedPreviousLogout: boolean }> {
  const mayHaveCookieSession = hadSession || tabLoginGen > 0 || isLocallyLoggedOut();
  if (!mayHaveCookieSession) return { unconfirmedPreviousLogout: false };
  if (readLoginGen() > tabLoginGen) return { unconfirmedPreviousLogout: false };
  markLocallyLoggedOut(tabLoginGen);
  broadcastAuthEvent({ type: "logged_out", loginGen: tabLoginGen });
  const { signal: logoutSignal, cleanup } = createTimeoutSignal(
    signal,
    PRE_LOGOUT_TIMEOUT_MS,
    "Pre-logout timed out",
  );
  try {
    await waitWithSignal(
      api.auth.logout({
        signal: logoutSignal,
        body: previousSid ? { expected_sid: previousSid } : {},
        ...(cookieHeaders ? { headers: cookieHeaders } : {}),
      }),
      logoutSignal,
    );
    signal.throwIfAborted();
    clearLocallyLoggedOutIfGen(tabLoginGen);
    return { unconfirmedPreviousLogout: false };
  } catch (err: unknown) {
    signal.throwIfAborted();
    if (
      err instanceof OpenGentApiError &&
      ((err.status === 409 && err.code === "SESSION_CHANGED") ||
        (err.status === 401 && err.code === "UNAUTHENTICATED"))
    ) {
      clearLocallyLoggedOutIfGen(tabLoginGen);
      return { unconfirmedPreviousLogout: false };
    }
    return { unconfirmedPreviousLogout: true };
  } finally {
    cleanup();
  }
}

let pendingSSOV1ReturnVerified = false;

function runRestoreSession(): Promise<boolean> {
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
    const p = runSerializedCookieOp(async (cookieHeaders, lockSignal) => {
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
        advanceSessionEpoch();
        sessionCacheClearer?.();
        return true;
      }
      if (startSdkEpoch !== undefined && api.session.currentEpoch !== startSdkEpoch) {
        pendingSSOV1ReturnVerified = false;
        return false;
      }
      const { ac, finish } = startAuthRequest(lockSignal);
      try {
        const t = await api.auth.refreshToken({
          body: {},
          ...(cookieHeaders ? { headers: cookieHeaders } : {}),
          signal: ac.signal,
        });
        lockSignal.throwIfAborted();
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
          lastRestoreCommittedSSOV1 = true;
          commitNewLogin(t);
          return true;
        }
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
          beginAuthTransition(true);
          useShellStore.getState().clearNavigationHistory();
          return false;
        }
        throw err;
      } finally {
        finish();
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

export function shouldPrimeBootSession(pathname: string, search = ""): boolean {
  let decoded: string;
  try {
    decoded = decodeURIComponent(pathname || "/");
  } catch {
    return false;
  }
  let p = decoded.trim().toLowerCase().replace(/\/+/g, "/");
  p = p.replace(/\/+$/, "") || "/";
  if (p === "/admin") p = "/";
  else if (p.startsWith("/admin/")) p = p.slice("/admin".length) || "/";
  if (
    p === "/sso" ||
    p.startsWith("/sso/") ||
    p === "/signup" ||
    p.startsWith("/signup/") ||
    p === "/invite"
  ) {
    return false;
  }
  if (p === "/login" && Boolean(new URLSearchParams(search).get("sso_tenant"))) {
    return false;
  }
  return true;
}

export function primeBootSession(options?: PrimeBootSessionOptions): void {
  clearBootPrefetch();
  const startSnap = captureBootRestoreSnapshot();
  bootRestoreInFlight = true;
  lastRestoreCommittedSSOV1 = false;
  const bootPromise: Promise<BootRestoreOutcome | undefined> = runRestoreSession()
    .then(
      (ok): BootRestoreOutcome | undefined => {
        if (ok) {
          if (
            isSigningIn() ||
            isSigningOut() ||
            authTransitionSeq !== startSnap.authTransitionSeq ||
            !api.session.accessToken
          ) {
            return undefined;
          }
          const effectiveLoginGen = lastRestoreCommittedSSOV1
            ? (activeTabLoginGen ?? readLoginGen())
            : startSnap.loginGen;
          const expectedSessionEpoch =
            startSnap.sessionEpoch + (sessionEpoch > startSnap.sessionEpoch ? 1 : 0);
          const committedSnap: BootRestoreSnapshot = {
            authTransitionSeq,
            sessionEpoch: expectedSessionEpoch,
            sdkEpoch: api.session.currentEpoch,
            loginGen: effectiveLoginGen,
          };
          const token = api.session.accessToken;
          if (options?.pathname) {
            startBootDataPrefetch(committedSnap, token, options.pathname);
          }
          return {
            kind: "ok",
            value: true,
            token,
            snapshot: committedSnap,
          };
        }
        if (isSigningIn() || isSigningOut() || api.session.accessToken) return undefined;
        if (readLoginGen() !== startSnap.loginGen) return undefined;
        const unchanged = matchesBootRestoreSnapshot(startSnap);
        const own401Transition =
          authTransitionSeq === startSnap.authTransitionSeq + 1 &&
          sessionEpoch === startSnap.sessionEpoch + 1;
        if (!unchanged && !own401Transition) return undefined;
        return {
          kind: "ok",
          value: false,
          snapshot: captureBootRestoreSnapshot(),
        };
      },
      (err: unknown): BootRestoreOutcome | undefined => {
        if (
          !matchesBootRestoreSnapshot(startSnap) ||
          isSigningIn() ||
          isSigningOut() ||
          api.session.accessToken
        ) {
          return undefined;
        }
        return {
          kind: "error",
          error: err,
          snapshot: startSnap,
        };
      },
    )
    .finally(() => {
      if (pendingBootRestore === bootPromise) {
        bootRestoreInFlight = false;
      }
    });
  pendingBootRestore = bootPromise;
}

export async function restoreSession(): Promise<boolean> {
  if (consumeSSOV1ReturnNonceFromLocation()) {
    pendingSSOV1ReturnVerified = true;
  }
  const boot = pendingBootRestore;
  if (boot && !bootRestoreInFlight) {
    pendingBootRestore = undefined;
  }
  if (boot) {
    const outcome = await boot;
    if (pendingBootRestore === boot) {
      pendingBootRestore = undefined;
    }
    if (outcome) {
      if (outcome.kind === "ok" && outcome.value === true) {
        if (!isSigningIn() && !isSigningOut() && api.session.accessToken === outcome.token) {
          if (
            !pendingSSOV1ReturnVerified &&
            matchesBootRestoreSnapshot(outcome.snapshot) &&
            !isLocallyLoggedOut()
          ) {
            return true;
          }
          clearBootPrefetch();
          if (outcome.snapshot.authTransitionSeq === authTransitionSeq) {
            api.session.accessToken = undefined;
            api.session.invalidateSession?.();
          }
        }
      } else if (
        matchesBootRestoreSnapshot(outcome.snapshot) &&
        !pendingSSOV1ReturnVerified &&
        !api.session.accessToken &&
        !isSigningIn() &&
        !isSigningOut()
      ) {
        clearBootPrefetch();
        if (outcome.kind === "error") {
          throw outcome.error;
        }
        return false;
      } else {
        clearBootPrefetch();
      }
    }
  }
  return runRestoreSession();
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
  const epoch = api.session.currentEpoch;
  let accepted = false;
  let holdSignal: AbortSignal | undefined;
  try {
    return await runSerializedCookieOp(async (cookieHeaders, lockSignal) => {
      holdSignal = lockSignal;
      if (isSigningOut() || authTransitionSeq !== reqSeq || api.session.currentEpoch !== epoch) {
        throw new StaleAuthAttemptError();
      }
      const { unconfirmedPreviousLogout } = await preLogoutBeforeAuth(
        cookieHeaders,
        previousSid,
        hadSession,
        tabLoginGen,
        lockSignal,
      );
      if (isSigningOut() || authTransitionSeq !== reqSeq || api.session.currentEpoch !== epoch) {
        throw new StaleAuthAttemptError();
      }
      const { ac, finish } = startAuthRequest(lockSignal);
      try {
        const t = await api.auth.login({
          body: { email, password, device: "Admin Web", refresh_token_delivery: "cookie" },
          ...(cookieHeaders ? { headers: cookieHeaders } : {}),
          signal: ac.signal,
        });
        lockSignal.throwIfAborted();
        if (isSigningOut() || authTransitionSeq !== reqSeq || api.session.currentEpoch !== epoch) {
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
        lockSignal.throwIfAborted();
        if (ac.signal.aborted || isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        throw err;
      } finally {
        finish();
      }
    });
  } finally {
    if (
      !accepted &&
      !holdSignal?.aborted &&
      authTransitionSeq === reqSeq &&
      api.session.currentEpoch === epoch
    ) {
      advanceSessionEpoch();
      sessionCacheClearer?.();
      if (authTransitionSeq === reqSeq) api.session.invalidateSession?.();
    }
    signingInDepth -= 1;
  }
}

async function finalizeOIDCAuth(
  run: (opts: {
    headers?: Record<string, string>;
    signal: AbortSignal;
  }) => Promise<TokenResponse & { return_to: string }>,
): Promise<{ mustChangePassword: boolean; returnTo: string }> {
  signingInDepth += 1;
  const reqSeq = beginAuthTransition();
  const epoch = api.session.currentEpoch;
  let accepted = false;
  let holdSignal: AbortSignal | undefined;
  try {
    return await runSerializedCookieOp(async (cookieHeaders, lockSignal) => {
      holdSignal = lockSignal;
      if (isSigningOut() || authTransitionSeq !== reqSeq || api.session.currentEpoch !== epoch) {
        throw new StaleAuthAttemptError();
      }
      const { ac, finish } = startAuthRequest(lockSignal);
      try {
        const t = await run({
          ...(cookieHeaders ? { headers: cookieHeaders } : {}),
          signal: ac.signal,
        });
        lockSignal.throwIfAborted();
        if (isSigningOut() || authTransitionSeq !== reqSeq || api.session.currentEpoch !== epoch) {
          throw new StaleAuthAttemptError();
        }
        if (activeAuthAbort === ac) activeAuthAbort = undefined;
        clearSSOInitiatorNonce();
        commitNewLogin(t);
        accepted = true;
        return { mustChangePassword: t.must_change_password, returnTo: t.return_to };
      } catch (err: unknown) {
        lockSignal.throwIfAborted();
        if (ac.signal.aborted || isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        throw err;
      } finally {
        finish();
      }
    });
  } finally {
    if (
      !accepted &&
      !holdSignal?.aborted &&
      authTransitionSeq === reqSeq &&
      api.session.currentEpoch === epoch
    ) {
      advanceSessionEpoch();
      sessionCacheClearer?.();
      if (authTransitionSeq === reqSeq) api.session.invalidateSession?.();
    }
    signingInDepth -= 1;
  }
}

export function completeOIDCLogin(
  code: string,
): Promise<{ mustChangePassword: boolean; returnTo: string }> {
  return finalizeOIDCAuth((opts) => api.auth.completeOIDCLogin({ body: { code }, ...opts }));
}

export function verifyOIDCEmail(
  token: string,
): Promise<{ mustChangePassword: boolean; returnTo: string }> {
  return finalizeOIDCAuth((opts) => api.auth.verifyOIDCEmail({ body: { token }, ...opts }));
}

export async function getOIDCVerificationInfo(
  token: string,
  signal?: AbortSignal,
): Promise<{ tenantName: string; initiatorNonce?: string }> {
  const info = await api.auth.getOIDCVerificationInfo({
    body: { token },
    ...(signal ? { signal } : {}),
  });
  return {
    tenantName: info.tenant_name,
    ...(info.initiator_nonce ? { initiatorNonce: info.initiator_nonce } : {}),
  };
}

export async function signOut(): Promise<void> {
  const expectedSid = currentSessionId();
  const logoutAccessToken = api.session.accessToken;
  const tabLoginGen = activeTabLoginGen ?? readLoginGen();
  const wroteSentinel = readLoginGen() <= tabLoginGen;
  if (wroteSentinel) {
    markLocallyLoggedOut(tabLoginGen);
  }
  beginAuthTransition();
  try {
    await runSerializedCookieOp(async (cookieHeaders, lockSignal) => {
      api.session.accessToken = undefined;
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
          signal: lockSignal,
          body: expectedSid ? { expected_sid: expectedSid } : {},
          ...(Object.keys(headers).length > 0 ? { headers } : {}),
        });
        lockSignal.throwIfAborted();
        broadcastAuthEvent({ type: "logged_out", loginGen: tabLoginGen });
      } catch (err: unknown) {
        if (
          err instanceof OpenGentApiError &&
          err.status === 409 &&
          err.code === "SESSION_CHANGED"
        ) {
          if (wroteSentinel) clearLocallyLoggedOutIfGen(tabLoginGen);
          return;
        }
        lockSignal.throwIfAborted();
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

export async function startSSOLogin(tenantSlug: string, returnTo: string): Promise<string> {
  const previousSid = currentSessionId();
  const hadSession = Boolean(api.session.accessToken);
  const tabLoginGen = activeTabLoginGen ?? readLoginGen();
  if (hadSession) {
    beginAuthTransition();
  }
  const { unconfirmedPreviousLogout } = await runSerializedCookieOp(
    async (cookieHeaders, lockSignal) => {
      return preLogoutBeforeAuth(cookieHeaders, previousSid, hadSession, tabLoginGen, lockSignal);
    },
  );
  setUnconfirmedPreviousLogoutNotice(unconfirmedPreviousLogout);
  const nonce = createSSOInitiatorNonce();
  return ssoLoginURL(tenantSlug, appendSSOReturnNonce(returnTo, nonce), nonce);
}

export async function verifySignup(token: string) {
  signingInDepth += 1;
  const reqSeq = authTransitionSeq;
  const epoch = api.session.currentEpoch;
  let clearCacheOnUnexpectedFailure = false;
  try {
    return await runSerializedCookieOp(async (cookieHeaders, lockSignal) => {
      if (isSigningOut() || authTransitionSeq !== reqSeq || api.session.currentEpoch !== epoch) {
        throw new StaleAuthAttemptError();
      }
      const { ac, finish } = startAuthRequest(lockSignal);
      try {
        const result = await api.auth.verifySignup({
          body: { token },
          ...(cookieHeaders ? { headers: cookieHeaders } : {}),
          signal: ac.signal,
        });
        lockSignal.throwIfAborted();
        if (result.status === "approved") {
          if (!result.access_token) throw new Error("Incomplete signup session");
          if (
            isSigningOut() ||
            authTransitionSeq !== reqSeq ||
            api.session.currentEpoch !== epoch
          ) {
            throw new StaleAuthAttemptError();
          }
          if (activeAuthAbort === ac) activeAuthAbort = undefined;
          commitNewLogin({ access_token: result.access_token, must_change_password: false });
        }
        return result;
      } catch (err: unknown) {
        lockSignal.throwIfAborted();
        if (ac.signal.aborted || isSigningOut() || authTransitionSeq !== reqSeq) {
          throw new StaleAuthAttemptError();
        }
        if (!(err instanceof OpenGentApiError && err.status >= 400 && err.status < 500)) {
          clearCacheOnUnexpectedFailure = true;
        }
        throw err;
      } finally {
        finish();
      }
    });
  } finally {
    if (
      clearCacheOnUnexpectedFailure &&
      authTransitionSeq === reqSeq &&
      api.session.currentEpoch === epoch
    ) {
      advanceSessionEpoch();
      sessionCacheClearer?.();
      if (authTransitionSeq === reqSeq) api.session.invalidateSession?.();
    }
    signingInDepth -= 1;
  }
}
