import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";

const mocks = vi.hoisted(() => ({
  getOIDCVerificationInfo: vi.fn(),
  verifyOIDCEmail: vi.fn(),
  completeOIDCLogin: vi.fn(),
  verifySignup: vi.fn(),
  refreshToken: vi.fn(),
  login: vi.fn(),
  logout: vi.fn(),
  setTokens: vi.fn(),
}));

vi.mock("~/api/client", () => ({
  api: {
    auth: {
      getOIDCVerificationInfo: mocks.getOIDCVerificationInfo,
      verifyOIDCEmail: mocks.verifyOIDCEmail,
      completeOIDCLogin: mocks.completeOIDCLogin,
      verifySignup: mocks.verifySignup,
      refreshToken: mocks.refreshToken,
      login: mocks.login,
      logout: mocks.logout,
    },
    session: {},
    setTokens: mocks.setTokens,
  },
}));

import { createSessionChangedHandler, createSessionExpiredHandler } from "~/App";
import { meQuery } from "~/features/auth/api";
import {
  clearLocallyLoggedOut,
  consumeUnconfirmedPreviousLogoutNotice,
  isLocallyLoggedOut,
  markLocallyLoggedOut,
  readLoginGen,
  readSSOInitiatorNonce,
} from "~/features/auth/crossTab";
import {
  completeOIDCLogin,
  getOIDCVerificationInfo,
  getSessionEpoch,
  isSigningOut,
  restoreSession,
  setSessionCacheClearer,
  signIn,
  signOut,
  signOutAndRedirect,
  startSSOLogin,
  StaleAuthAttemptError,
  verifyOIDCEmail,
  verifySignup,
} from "~/features/auth/session";
import { useShellStore } from "~/features/shell/store";

describe("OIDC verification session", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("previews the tenant without changing the session", async () => {
    mocks.getOIDCVerificationInfo.mockResolvedValue({ tenant_name: "Acme" });

    await expect(getOIDCVerificationInfo("ogv_preview")).resolves.toEqual({ tenantName: "Acme" });
    expect(mocks.getOIDCVerificationInfo).toHaveBeenCalledWith({ body: { token: "ogv_preview" } });
    expect(mocks.setTokens).not.toHaveBeenCalled();
  });

  it("keeps the server-validated return path after accepting the session", async () => {
    mocks.verifyOIDCEmail.mockResolvedValue({
      access_token: "access",
      must_change_password: false,
      return_to: "/admin/t/acme/projects",
    });

    await expect(verifyOIDCEmail("ogv_verify")).resolves.toEqual({
      mustChangePassword: false,
      returnTo: "/admin/t/acme/projects",
    });
    expect(mocks.setTokens).toHaveBeenCalledWith({ accessToken: "access" });
  });
});

describe("signup session", () => {
  beforeEach(() => vi.clearAllMocks());
  it("keeps only the access token in memory; the refresh token arrives as a cookie", async () => {
    mocks.verifySignup.mockResolvedValue({
      status: "approved",
      tenant_slug: "new",
      access_token: "at",
    });
    await verifySignup("ogs_test");
    expect(mocks.verifySignup).toHaveBeenCalledWith(
      expect.objectContaining({ body: { token: "ogs_test" }, signal: expect.any(AbortSignal) }),
    );
    expect(mocks.setTokens).toHaveBeenCalledWith({ accessToken: "at" });
  });
  it("does not start a session while the request waits for approval", async () => {
    mocks.verifySignup.mockResolvedValue({ status: "pending_approval", tenant_slug: "new" });
    await expect(verifySignup("ogs_test")).resolves.toMatchObject({ status: "pending_approval" });
    expect(mocks.setTokens).not.toHaveBeenCalled();
  });
});

describe("restoreSession", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useShellStore.getState().clearNavigationHistory();
  });

  it("clears persisted navigation history when initial session restore gets 401/403", async () => {
    useShellStore.getState().setActiveUserId("usr_prev");
    useShellStore.getState().setLastConsolePath("/t/acme/instances");
    mocks.refreshToken.mockRejectedValueOnce(new OpenGentApiError(401, "unauthorized", "expired"));

    await expect(restoreSession()).resolves.toBe(false);
    expect(useShellStore.getState().activeUserId).toBeNull();
    expect(useShellStore.getState().lastConsolePath).toBeNull();
  });
});

describe("signOutAndRedirect", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    window.localStorage.clear();
    window.sessionStorage.clear();
    useShellStore.getState().clearNavigationHistory();
  });

  it("clears queryCache before and after navigating with ignoreBlocker and replace", async () => {
    const order: string[] = [];
    mocks.logout.mockImplementationOnce(async () => {
      order.push("logout");
    });
    const navigate = vi.fn(async () => {
      order.push("navigate");
    });
    const queryClient = {
      clear: vi.fn(() => {
        order.push("clear");
      }),
    };
    useShellStore.getState().setActiveUserId("usr_1");
    useShellStore.getState().setLastConsolePath("/t/acme/config/custom-images/new");

    await signOutAndRedirect(queryClient, navigate);

    expect(navigate).toHaveBeenCalledWith({
      to: "/login",
      replace: true,
      ignoreBlocker: true,
    });
    expect(order).toEqual(["logout", "clear", "navigate", "clear"]);
    expect(isSigningOut()).toBe(false);
    expect(useShellStore.getState().activeUserId).toBeNull();
    expect(useShellStore.getState().lastConsolePath).toBeNull();
  });

  it("blocks login auto-restore and evicts prior user cache when logout fails with another tab cookie", async () => {
    const qc = new QueryClient();
    const meKey = meQuery().queryKey;
    qc.setQueryData(meKey, {
      user: {
        id: "usr_super",
        email: "root@acme.test",
        name: "Root",
        is_super_admin: true,
        must_change_password: false,
      },
      tenants: [],
    });
    mocks.logout.mockRejectedValueOnce(new Error("network"));
    mocks.refreshToken.mockResolvedValue({
      access_token: "token_user_b",
      must_change_password: false,
    });

    let restoredDuringLoginLoad: boolean | undefined;
    let cachedMeDuringLoginLoad: unknown = "sentinel";
    const navigate = vi.fn(async () => {
      // Simulate /login beforeLoad checking restoreSession() while navigating after failed logout.
      cachedMeDuringLoginLoad = qc.getQueryData(meKey);
      restoredDuringLoginLoad = await restoreSession();
    });

    await signOutAndRedirect(qc, navigate, { redirect: "/native-login?state=s" });

    expect(navigate).toHaveBeenCalledWith({
      to: "/login",
      search: { redirect: "/native-login?state=s" },
      replace: true,
      ignoreBlocker: true,
    });
    expect(cachedMeDuringLoginLoad).toBeUndefined();
    expect(restoredDuringLoginLoad).toBe(false);
    expect(mocks.refreshToken).not.toHaveBeenCalled();
    expect(isSigningOut()).toBe(false);

    // Offline logout persists opengent:logged-out so reload stays signed out even when network returns.
    expect(isLocallyLoggedOut()).toBe(true);
    await expect(restoreSession()).resolves.toBe(false);
    expect(mocks.refreshToken).not.toHaveBeenCalled();

    // Once another tab explicitly signs in (clearing logged-out flag), restoreSession recovers User B without reading User A's cache.
    clearLocallyLoggedOut();
    await expect(restoreSession()).resolves.toBe(true);
    expect(qc.getQueryData(meKey)).toBeUndefined();
  });

  it("aborts and drops a pre-logout in-flight refreshToken after logout finishes and a new user signs in", async () => {
    let staleSignal: AbortSignal | undefined;
    let resolveStaleRefresh!: (v: { access_token: string; must_change_password: boolean }) => void;
    mocks.refreshToken.mockImplementationOnce(
      (opts: { signal?: AbortSignal }) =>
        new Promise((resolve, reject) => {
          staleSignal = opts.signal;
          resolveStaleRefresh = resolve;
          opts.signal?.addEventListener("abort", () =>
            reject(new DOMException("Aborted", "AbortError")),
          );
        }),
    );
    mocks.logout.mockResolvedValueOnce(undefined);
    mocks.login.mockResolvedValueOnce({
      access_token: "token_user_b",
      must_change_password: false,
    });

    const staleRestore = restoreSession();
    // Allow serialized queue microtask to start refreshToken before signOut.
    await Promise.resolve();
    const qc = new QueryClient();
    await signOutAndRedirect(
      qc,
      vi.fn(async () => undefined),
    );
    expect(staleSignal?.aborted).toBe(true);
    expect(isSigningOut()).toBe(false);

    await signIn("b@acme.test", "secret");
    expect(mocks.setTokens).toHaveBeenCalledTimes(1);
    expect(mocks.setTokens).toHaveBeenLastCalledWith({ accessToken: "token_user_b" });

    // Even if the late resolver fires afterwards, staleRestore stays false and never overwrites B.
    resolveStaleRefresh({ access_token: "token_user_a_stale", must_change_password: false });
    await expect(staleRestore).resolves.toBe(false);
    expect(mocks.setTokens).toHaveBeenCalledTimes(1);
  });

  it("clears QueryClient cache and navigation history when session expires outside /_app (e.g. /native-login)", () => {
    const qc = new QueryClient();
    const meKey = meQuery().queryKey;
    qc.setQueryData(meKey, {
      user: {
        id: "usr_a",
        email: "a@acme.test",
        name: "A",
        is_super_admin: true,
        must_change_password: false,
      },
      tenants: [],
    });
    useShellStore.getState().setActiveUserId("usr_a");
    useShellStore.getState().setLastConsolePath("/platform/tenants");

    const navigate = vi.fn(async () => undefined);
    const handler = createSessionExpiredHandler(
      {
        state: {
          location: { href: "/native-login?state=s", pathname: "/native-login" },
          matches: [{ routeId: "__root__" }, { routeId: "/native-login" }],
        },
        navigate,
      },
      qc,
    );

    handler();

    expect(qc.getQueryData(meKey)).toBeUndefined();
    expect(useShellStore.getState().activeUserId).toBeNull();
    expect(useShellStore.getState().lastConsolePath).toBeNull();
    expect(navigate).not.toHaveBeenCalled();
  });

  it("serializes concurrent cookie-writing logins, blocks restoreSession during login, and rotates epoch on accept", async () => {
    const qc = new QueryClient();
    const meKey = meQuery().queryKey;
    setSessionCacheClearer(() => qc.clear());
    try {
      const wireOrder: string[] = [];
      let resolveLoginA!: (v: { access_token: string; must_change_password: boolean }) => void;
      let loginAStarted!: () => void;
      const loginAReady = new Promise<void>((r) => {
        loginAStarted = r;
      });
      mocks.login
        .mockImplementationOnce(() => {
          wireOrder.push("start:A");
          loginAStarted();
          // Intentionally ignore signal to verify strict FIFO cookie serialization even when A completes on the wire.
          return new Promise((r) => {
            resolveLoginA = (v) => {
              wireOrder.push("end:A");
              r(v);
            };
          });
        })
        .mockImplementationOnce(async () => {
          wireOrder.push("start:B");
          // While login B is pending, restoreSession must immediately return false without sending /auth/refresh.
          await expect(restoreSession()).resolves.toBe(false);
          wireOrder.push("end:B");
          return { access_token: "token_b", must_change_password: false };
        });

      const loginA = signIn("a@acme.test", "pw-a");
      await loginAReady;

      const loginB = signIn("b@acme.test", "pw-b");
      // Login B must NOT hit the wire until Login A finishes (guaranteeing Set-Cookie B is strictly last).
      await Promise.resolve();
      expect(wireOrder).toEqual(["start:A"]);

      // A mutation starting while login B is pending captures this mid-login epoch.
      const midLoginEpoch = getSessionEpoch();

      // Now Login A settles on the wire: it must be rejected as stale without accepting token A,
      // and ONLY THEN does Login B hit the wire, set cookie B last, clear cache, and advance epoch again.
      resolveLoginA({ access_token: "token_a_stale", must_change_password: false });
      await expect(loginA).rejects.toBeInstanceOf(StaleAuthAttemptError);
      await expect(loginB).resolves.toEqual({ mustChangePassword: false });

      expect(wireOrder).toEqual(["start:A", "end:A", "start:B", "end:B"]);
      expect(mocks.refreshToken).not.toHaveBeenCalled();
      expect(mocks.setTokens).toHaveBeenCalledTimes(1);
      expect(mocks.setTokens).toHaveBeenLastCalledWith({ accessToken: "token_b" });
      // Accepting login B rotated sessionEpoch again, invalidating any mutation started mid-login.
      expect(getSessionEpoch()).toBeGreaterThan(midLoginEpoch);
      expect(qc.getQueryData(meKey)).toBeUndefined();
    } finally {
      setSessionCacheClearer(undefined);
    }
  });

  it("advances cache epoch on background session expiry during login without aborting the active login", async () => {
    const qc = new QueryClient();
    let rejectLogin!: (err: unknown) => void;
    let loginStarted!: () => void;
    const loginReady = new Promise<void>((r) => {
      loginStarted = r;
    });
    mocks.login.mockImplementationOnce(
      () =>
        new Promise((_, reject) => {
          rejectLogin = reject;
          loginStarted();
        }),
    );

    const loginPromise = signIn("b@acme.test", "wrong-pw");
    await loginReady;

    // A stale mutation starting mid-login captures midLoginEpoch.
    const midLoginEpoch = getSessionEpoch();

    // Background 401 triggers session expired handler while login is in flight:
    // cache epoch advances immediately, yet active login is NOT aborted.
    const handler = createSessionExpiredHandler(
      {
        state: {
          location: { href: "/login", pathname: "/login" },
          matches: [{ routeId: "__root__" }, { routeId: "/login" }],
        },
        navigate: vi.fn(async () => undefined),
      },
      qc,
    );
    handler();
    expect(getSessionEpoch()).toBeGreaterThan(midLoginEpoch);

    // Login fails with real INVALID_CREDENTIALS (not swallowed as StaleAuthAttemptError).
    const badCreds = new OpenGentApiError(401, "INVALID_CREDENTIALS", "wrong password");
    rejectLogin(badCreds);
    await expect(loginPromise).rejects.toBe(badCreds);
    expect(getSessionEpoch()).toBeGreaterThan(midLoginEpoch);
  });

  it("drops in-flight restoreSession(A) when direct SDK client.login(B) invalidates the SDK session epoch", async () => {
    const { api } = await import("~/api/client");
    const mockSession = api.session as {
      accessToken?: string;
      currentEpoch?: number;
      invalidateSession?: () => number;
      runCookieAuth?: <T>(fn: (headers: Record<string, string>) => Promise<T>) => Promise<T>;
    };
    let epoch = 0;
    let queue: Promise<void> = Promise.resolve();
    const wireOrder: string[] = [];

    const origAccessToken = mockSession.accessToken;
    const origCurrentEpoch = Object.getOwnPropertyDescriptor(mockSession, "currentEpoch");
    const origInvalidate = mockSession.invalidateSession;
    const origRunCookieAuth = mockSession.runCookieAuth;

    mockSession.accessToken = undefined;
    Object.defineProperty(mockSession, "currentEpoch", {
      get: () => epoch,
      configurable: true,
    });
    mockSession.invalidateSession = () => {
      epoch += 1;
      return epoch;
    };
    mockSession.runCookieAuth = <T>(fn: (headers: Record<string, string>) => Promise<T>) => {
      const prev = queue;
      let release!: () => void;
      queue = new Promise<void>((r) => {
        release = r;
      });
      return (async () => {
        await prev;
        try {
          return await fn({ "X-OpenGent-Internal-Cookie-Lock": "lock" });
        } finally {
          release();
        }
      })();
    };

    try {
      let resolveRefresh!: (v: { access_token: string; must_change_password: boolean }) => void;
      let refreshStarted!: () => void;
      const refreshReady = new Promise<void>((r) => {
        refreshStarted = r;
      });
      mocks.refreshToken.mockImplementationOnce(() => {
        wireOrder.push("start:refresh-a");
        refreshStarted();
        return new Promise((r) => {
          resolveRefresh = (v) => {
            wireOrder.push("end:refresh-a");
            r(v);
          };
        });
      });

      const restorePromise = restoreSession();
      await refreshReady;

      // Simulate direct SDK client.login(B): invalidates SDK epoch immediately and queues behind restoreSession.
      mockSession.invalidateSession();
      const directLoginB = mockSession.runCookieAuth(async () => {
        wireOrder.push("start:direct-login-b");
        mockSession.accessToken = "token_b";
        epoch += 1;
        wireOrder.push("end:direct-login-b");
        return { accessToken: "token_b" };
      });

      resolveRefresh({ access_token: "token_a", must_change_password: false });
      await expect(restorePromise).resolves.toBe(false);
      await expect(directLoginB).resolves.toEqual({ accessToken: "token_b" });

      expect(wireOrder).toEqual([
        "start:refresh-a",
        "end:refresh-a",
        "start:direct-login-b",
        "end:direct-login-b",
      ]);
      // restoreSession(A) must NEVER call api.setTokens(A) after SDK epoch changed.
      expect(mocks.setTokens).not.toHaveBeenCalled();
      expect(mockSession.accessToken).toBe("token_b");
    } finally {
      mockSession.accessToken = origAccessToken;
      if (origCurrentEpoch) {
        Object.defineProperty(mockSession, "currentEpoch", origCurrentEpoch);
      } else {
        delete mockSession.currentEpoch;
      }
      mockSession.invalidateSession = origInvalidate;
      mockSession.runCookieAuth = origRunCookieAuth;
    }
  });

  it("clears token on signIn start and invalidates SDK session epoch when the active signIn fails", async () => {
    const { api } = await import("~/api/client");
    const mockSession = api.session as {
      accessToken?: string;
      invalidateSession?: () => number;
    };
    const origAccessToken = mockSession.accessToken;
    const origInvalidate = mockSession.invalidateSession;
    const invalidateSpy = vi.fn(() => 1);
    mockSession.accessToken = "stale_token_a";
    mockSession.invalidateSession = invalidateSpy;

    try {
      const badCreds = new OpenGentApiError(401, "INVALID_CREDENTIALS", "wrong password");
      mocks.login.mockRejectedValueOnce(badCreds);

      await expect(signIn("c@acme.test", "wrong-pw")).rejects.toBe(badCreds);
      expect(mockSession.accessToken).toBeUndefined();
      // Called once at beginAuthTransition() and once on failed-signIn finally for the active attempt.
      expect(invalidateSpy).toHaveBeenCalledTimes(2);
    } finally {
      mockSession.accessToken = origAccessToken;
      mockSession.invalidateSession = origInvalidate;
    }
  });

  it("sends expected_sid on signOut/pre-logout, ignores 409 SESSION_CHANGED, and completes SSO v2 with initiator_nonce", async () => {
    const makeJwt = (sub: string, sid: string) =>
      `eyJhbGciOiJIUzI1NiJ9.${btoa(JSON.stringify({ sub, sid })).replace(/=/g, "")}.sig`;
    const { api } = await import("~/api/client");
    const mockSession = api.session as { accessToken?: string };
    mockSession.accessToken = makeJwt("usr_a", "ses_a");

    mocks.logout.mockRejectedValueOnce(new OpenGentApiError(409, "SESSION_CHANGED", "changed"));
    await expect(signOut()).resolves.toBeUndefined();
    expect(mocks.logout).toHaveBeenCalledWith(
      expect.objectContaining({ body: { expected_sid: "ses_a" } }),
    );
    // D-151 §9.19: 409 SESSION_CHANGED means another tab already switched to a newer valid login;
    // the stale tab must NOT leave a globally-blocking locally-logged-out sentinel.
    expect(isLocallyLoggedOut()).toBe(false);

    // AUTH-04: logout without a revocable session returns 401 UNAUTHENTICATED; signOut treats it as already signed out.
    clearLocallyLoggedOut();
    mocks.logout.mockRejectedValueOnce(
      new OpenGentApiError(401, "UNAUTHENTICATED", "no active session"),
    );
    await expect(signOut()).resolves.toBeUndefined();
    expect(isLocallyLoggedOut()).toBe(true);

    // startSSOLogin writes initiator_nonce and returns URL with initiator_nonce query param & v1 return_to nonce.
    const url = await startSSOLogin("acme", "/admin/t/acme/instances");
    const nonce = readSSOInitiatorNonce();
    expect(nonce).toBeTruthy();
    expect(url).toContain(`initiator_nonce=${encodeURIComponent(nonce!)}`);
    expect(decodeURIComponent(url)).toContain(`_og_sso_nonce=${nonce!}`);

    // SSO v1 controlled return: matching _og_sso_nonce in location bypasses the pre-logout sentinel once
    // and commits the new loginGen so the new session recovers cleanly.
    const beforeV1Gen = readLoginGen();
    window.history.replaceState(null, "", `/admin/t/acme/instances?_og_sso_nonce=${nonce!}`);
    mocks.refreshToken.mockResolvedValueOnce({
      access_token: makeJwt("usr_v1", "ses_v1"),
      must_change_password: false,
    });
    await expect(restoreSession()).resolves.toBe(true);
    expect(window.location.search).toBe("");
    expect(isLocallyLoggedOut()).toBe(false);
    expect(readLoginGen()).toBe(beforeV1Gen + 1);
    mockSession.accessToken = undefined;

    // completeOIDCLogin clears initiator_nonce, clears logged-out flag, bumps loginGen, and sets tokens.
    const prevGen = readLoginGen();
    mocks.completeOIDCLogin.mockResolvedValueOnce({
      access_token: makeJwt("usr_b", "ses_b"),
      must_change_password: false,
      return_to: `/admin/t/acme/instances?_og_sso_nonce=${nonce!}`,
    });
    await expect(completeOIDCLogin("acme.code1")).resolves.toEqual({
      mustChangePassword: false,
      returnTo: `/admin/t/acme/instances?_og_sso_nonce=${nonce!}`,
    });
    expect(readSSOInitiatorNonce()).toBeUndefined();
    expect(isLocallyLoggedOut()).toBe(false);
    expect(readLoginGen()).toBe(prevGen + 1);

    // createSessionChangedHandler clears cache and invokes reload once.
    const qc = new QueryClient();
    qc.setQueryData(meQuery().queryKey, {
      user: {
        id: "usr_b",
        email: "b@acme.test",
        name: "B",
        is_super_admin: false,
        must_change_password: false,
      },
      tenants: [],
    });
    const reload = vi.fn();
    const onChanged = createSessionChangedHandler(qc, reload);
    onChanged();
    onChanged();
    expect(qc.getQueryData(meQuery().queryKey)).toBeUndefined();
    expect(reload).toHaveBeenCalledOnce();
  });

  it("evicts cached account A profile across failed signIn/verifyOIDCEmail/verifySignup and before restoreSession accepts B", async () => {
    const qc = new QueryClient();
    const meKey = meQuery().queryKey;
    const cachedA = {
      user: {
        id: "usr_a",
        email: "a@acme.test",
        name: "Admin A",
        is_super_admin: true,
        must_change_password: false,
      },
      tenants: [],
    };
    setSessionCacheClearer(() => qc.clear());

    try {
      for (const flow of ["signIn", "verifyOIDCEmail", "verifySignup"] as const) {
        qc.setQueryData(meKey, cachedA);
        const bodyErr = new TypeError("truncated response body");
        if (flow === "signIn") {
          mocks.login.mockRejectedValueOnce(bodyErr);
          await expect(signIn("b@acme.test", "pw-b")).rejects.toBe(bodyErr);
        } else if (flow === "verifyOIDCEmail") {
          mocks.verifyOIDCEmail.mockRejectedValueOnce(bodyErr);
          await expect(verifyOIDCEmail("ogv_b")).rejects.toBe(bodyErr);
        } else {
          mocks.verifySignup.mockRejectedValueOnce(bodyErr);
          await expect(verifySignup("ogs_b")).rejects.toBe(bodyErr);
        }
        // Failed auth transition evicted account A's cached profile.
        expect(qc.getQueryData(meKey)).toBeUndefined();

        // Even if a stale cache entry were repopulated before restoreSession(), restoring B evicts it before accepting B.
        qc.setQueryData(meKey, cachedA);
        mocks.refreshToken.mockResolvedValueOnce({
          access_token: "token_b",
          must_change_password: false,
        });
        await expect(restoreSession()).resolves.toBe(true);
        expect(qc.getQueryData(meKey)).toBeUndefined();
        expect(mocks.setTokens).toHaveBeenLastCalledWith({ accessToken: "token_b" });
      }
    } finally {
      setSessionCacheClearer(undefined);
    }
  });

  it("Codex P0-5: stale gen1 tab signOut does not clear gen2 offline logout sentinel", async () => {
    clearLocallyLoggedOut();
    const tokenA = `h.${btoa(JSON.stringify({ sub: "usr_a", sid: "sid_a" })).replaceAll("=", "")}.s`;
    mocks.login.mockResolvedValueOnce({ access_token: tokenA, must_change_password: false });
    await signIn("a@example.com", "pw");
    const genA = readLoginGen();
    // Tab B commits genA + 1 and then logs out offline (leaving sentinel = gen:(genA + 1)).
    localStorage.setItem("opengent:login-gen", String(genA + 1));
    localStorage.setItem("opengent:logged-out", `gen:${genA + 1}`);
    mocks.logout.mockClear();

    await signOut();

    expect(mocks.logout).not.toHaveBeenCalled();
    expect(isLocallyLoggedOut()).toBe(true);
    expect(localStorage.getItem("opengent:logged-out")).toBe(`gen:${genA + 1}`);
    clearLocallyLoggedOut();
  });

  it("Round 2 Codex P0-5 & P2-3: per-gen offline sentinel prevents interleaved check-then-set wipe, and empty-memory signIn/startSSOLogin still pre-logout when sentinel is set", async () => {
    clearLocallyLoggedOut();
    const tokenA = `h.${btoa(JSON.stringify({ sub: "usr_a", sid: "sid_a" })).replaceAll("=", "")}.s`;
    mocks.login.mockResolvedValueOnce({ access_token: tokenA, must_change_password: false });
    await signIn("a@example.com", "pw");
    const gen1 = readLoginGen();

    // Controlled interleaving (Codex P0-5): Tab A reads loginGen (gen1), then pauses BEFORE setItem;
    // Tab B commits gen2 and logs out offline (writing opengent:logged-out:gen:(gen1+1));
    // then Tab A resumes writing its own gen1 sentinel and clears only gen1 inside the lock.
    const gen2 = gen1 + 1;
    let interleaved = false;
    const origGetItem = Storage.prototype.getItem;
    const getSpy = vi.spyOn(Storage.prototype, "getItem").mockImplementation(function (
      this: Storage,
      key: string,
    ) {
      const val = origGetItem.call(this, key);
      if (!interleaved && key === "opengent:login-gen" && val === String(gen1)) {
        interleaved = true;
        localStorage.setItem("opengent:login-gen", String(gen2));
        markLocallyLoggedOut(gen2);
        return val;
      }
      return val;
    });
    mocks.logout.mockClear();
    try {
      await signOut();
    } finally {
      getSpy.mockRestore();
    }
    expect(interleaved).toBe(true);
    expect(mocks.logout).not.toHaveBeenCalled();
    expect(readLoginGen()).toBe(gen2);
    expect(isLocallyLoggedOut()).toBe(true);

    // Codex P2-3: With empty memory + existing offline logout sentinel (even at loginGen = 0!),
    // signIn and startSSOLogin MUST still attempt pre-logout and propagate unconfirmedPreviousLogout on 500!
    const { api } = await import("~/api/client");
    (api.session as { accessToken?: string }).accessToken = undefined;
    clearLocallyLoggedOut();
    localStorage.setItem("opengent:login-gen", "0");
    markLocallyLoggedOut(0);
    expect(isLocallyLoggedOut()).toBe(true);

    mocks.logout.mockRejectedValueOnce(new OpenGentApiError(500, "INTERNAL", "db down"));
    mocks.login.mockResolvedValueOnce({ access_token: tokenA, must_change_password: false });
    const res = await signIn("b@example.com", "pw");
    expect(mocks.logout).toHaveBeenCalledTimes(1);
    expect(res.unconfirmedPreviousLogout).toBe(true);
    expect(isLocallyLoggedOut()).toBe(false);

    // Same check for startSSOLogin -> stores sessionStorage notice for SSOCompletePage!
    (api.session as { accessToken?: string }).accessToken = undefined;
    const ssoGen = readLoginGen();
    markLocallyLoggedOut(ssoGen);
    mocks.logout.mockClear();
    mocks.logout.mockRejectedValueOnce(new OpenGentApiError(500, "INTERNAL", "db down"));
    await startSSOLogin("acme", "/admin/t/acme/instances");
    expect(mocks.logout).toHaveBeenCalledTimes(1);
    expect(consumeUnconfirmedPreviousLogoutNotice()).toBe(true);
    expect(consumeUnconfirmedPreviousLogoutNotice()).toBe(false);
    clearLocallyLoggedOut();
  });
});
