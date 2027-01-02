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
  meGet: vi.fn(),
  tenantGet: vi.fn(),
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
    me: {
      get: mocks.meGet,
    },
    tenants: {
      get: mocks.tenantGet,
    },
    session: {},
    setTokens: mocks.setTokens,
  },
}));

import { createSessionChangedHandler, createSessionExpiredHandler } from "~/App";
import { meQuery } from "~/features/auth/api";
import {
  clearLocallyLoggedOut,
  bumpLoginGen,
  consumeUnconfirmedPreviousLogoutNotice,
  isLocallyLoggedOut,
  markLocallyLoggedOut,
  readLoginGen,
  readSSOInitiatorNonce,
} from "~/features/auth/crossTab";
import {
  advanceSessionEpoch,
  completeOIDCLogin,
  consumeBootPrefetch,
  getOIDCVerificationInfo,
  getSessionEpoch,
  isSigningOut,
  PRE_LOGOUT_TIMEOUT_MS,
  primeBootSession,
  restoreSession,
  setSessionCacheClearer,
  shouldPrimeBootSession,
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

    expect(isLocallyLoggedOut()).toBe(true);
    await expect(restoreSession()).resolves.toBe(false);
    expect(mocks.refreshToken).not.toHaveBeenCalled();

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
          return new Promise((r) => {
            resolveLoginA = (v) => {
              wireOrder.push("end:A");
              r(v);
            };
          });
        })
        .mockImplementationOnce(async () => {
          wireOrder.push("start:B");
          await expect(restoreSession()).resolves.toBe(false);
          wireOrder.push("end:B");
          return { access_token: "token_b", must_change_password: false };
        });

      const loginA = signIn("a@acme.test", "pw-a");
      await loginAReady;

      const loginB = signIn("b@acme.test", "pw-b");
      await Promise.resolve();
      expect(wireOrder).toEqual(["start:A"]);

      const midLoginEpoch = getSessionEpoch();

      resolveLoginA({ access_token: "token_a_stale", must_change_password: false });
      await expect(loginA).rejects.toBeInstanceOf(StaleAuthAttemptError);
      await expect(loginB).resolves.toEqual({ mustChangePassword: false });

      expect(wireOrder).toEqual(["start:A", "end:A", "start:B", "end:B"]);
      expect(mocks.refreshToken).not.toHaveBeenCalled();
      expect(mocks.setTokens).toHaveBeenCalledTimes(1);
      expect(mocks.setTokens).toHaveBeenLastCalledWith({ accessToken: "token_b" });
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

    const midLoginEpoch = getSessionEpoch();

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
    expect(isLocallyLoggedOut()).toBe(false);

    clearLocallyLoggedOut();
    mocks.logout.mockRejectedValueOnce(
      new OpenGentApiError(401, "UNAUTHENTICATED", "no active session"),
    );
    await expect(signOut()).resolves.toBeUndefined();
    expect(isLocallyLoggedOut()).toBe(true);

    const url = await startSSOLogin("acme", "/admin/t/acme/instances");
    const nonce = readSSOInitiatorNonce();
    expect(nonce).toBeTruthy();
    expect(url).toContain(`initiator_nonce=${encodeURIComponent(nonce!)}`);
    expect(decodeURIComponent(url)).toContain(`_og_sso_nonce=${nonce!}`);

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
        expect(qc.getQueryData(meKey)).toBeUndefined();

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

it("discards a delayed login after the lock expires without advancing the epoch", async () => {
  vi.useFakeTimers();
  vi.clearAllMocks();
  try {
    let release!: () => void;
    mocks.login.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          release = () => resolve({ access_token: "late" });
        }),
    );
    const pending = expect(signIn("test@example.com", "pw")).rejects.toMatchObject({
      name: "TimeoutError",
    });
    await vi.advanceTimersByTimeAsync(0);
    const epoch = getSessionEpoch();
    const generation = readLoginGen();
    await vi.advanceTimersByTimeAsync(75000);
    expect(mocks.login.mock.calls[0]?.[0].signal.aborted).toBe(true);
    release();
    await pending;
    expect(mocks.setTokens).not.toHaveBeenCalled();
    expect(getSessionEpoch()).toBe(epoch);
    expect(readLoginGen()).toBe(generation);
  } finally {
    vi.useRealTimers();
  }
});

describe("boot session priming", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    clearLocallyLoggedOut();
    const { api } = await import("~/api/client");
    (api.session as { accessToken?: string }).accessToken = undefined;
  });

  it.each([
    ["/admin/login", "", true],
    ["/admin/login/", "", true],
    ["/admin/LOGIN/", "", true],
    ["/admin/login", "?redirect=%2Ft%2Facme", true],
    ["/admin/login", "?sso_tenant=acme", false],
    ["/admin/LOGIN", "?sso_tenant=a", false],
    ["/admin/LOGIN/", "?sso_tenant=a", false],
    ["/admin/%6Cogin", "?sso_tenant=x", false],
    ["/admin//login", "?sso_tenant=x", false],
    ["/admin/t/acme", "", true],
    ["/admin/t/acme/", "", true],
    ["/admin//t//acme/", "", true],
    ["/admin/", "", true],
    ["/admin///", "", true],
    ["/admin/native-login", "?code_challenge=abc", true],
    ["/admin/break-glass/bg_1", "?tenant=acme", true],
    ["/admin/change-password", "", true],
    ["/admin/no-access", "", true],
    ["/admin/sso/complete", "?code=123", false],
    ["/admin/SSO/complete", "?code=123", false],
    ["/admin/SSO/complete/", "?code=123", false],
    ["/admin/%73so/complete", "?code=123", false],
    ["/admin//sso/complete", "?code=123", false],
    ["/admin///SSO///complete///", "?code=123", false],
    ["/%61dmin/sso/complete", "?code=123", false],
    ["/admin/sso/verify", "?token=abc", false],
    ["/ADMIN/SSO/verify/", "?token=abc", false],
    ["/admin/signup", "", false],
    ["/admin/SIGNUP", "", false],
    ["/admin/SIGNUP/", "", false],
    ["/admin/%73ignup", "", false],
    ["/admin//signup//verify", "?token=abc", false],
    ["/admin/signup/verify", "?token=abc", false],
    ["/admin/SIGNUP/verify///", "?token=abc", false],
    ["/admin/invite", "?token=abc", false],
    ["/admin/INVITE", "?token=abc", false],
    ["/admin/INVITE/", "?token=abc", false],
    ["/admin/%69nvite", "?token=abc", false],
    ["/admin//invite/", "?token=abc", false],
    ["/admin/%ZZ/login", "", false],
    ["/admin/%E0%A4%A", "", false],
  ])("shouldPrimeBootSession(%s, %s) -> %s", (pathname, search, expected) => {
    expect(shouldPrimeBootSession(pathname, search)).toBe(expected);
  });

  it("dedupes an early 401 boot refresh once and allows subsequent restores", async () => {
    mocks.refreshToken.mockRejectedValueOnce(new OpenGentApiError(401, "UNAUTHENTICATED", "no"));
    primeBootSession();
    await new Promise((r) => setTimeout(r, 0));

    expect(mocks.refreshToken).toHaveBeenCalledTimes(1);
    await expect(restoreSession()).resolves.toBe(false);
    expect(mocks.refreshToken).toHaveBeenCalledTimes(1);

    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "fresh_token",
      must_change_password: false,
    });
    await expect(restoreSession()).resolves.toBe(true);
    expect(mocks.refreshToken).toHaveBeenCalledTimes(2);
  });

  it("invalidates a settled 401 boot result when cross-tab loginGen or session/SDK epochs advance", async () => {
    mocks.refreshToken.mockRejectedValueOnce(new OpenGentApiError(401, "UNAUTHENTICATED", "no"));
    primeBootSession();
    await new Promise((r) => setTimeout(r, 0));
    expect(mocks.refreshToken).toHaveBeenCalledTimes(1);

    bumpLoginGen();
    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "cross_tab_token",
      must_change_password: false,
    });
    await expect(restoreSession()).resolves.toBe(true);
    expect(mocks.refreshToken).toHaveBeenCalledTimes(2);

    const { api } = await import("~/api/client");
    (api.session as { accessToken?: string }).accessToken = undefined;
    mocks.refreshToken.mockRejectedValueOnce(new OpenGentApiError(401, "UNAUTHENTICATED", "no"));
    primeBootSession();
    await new Promise((r) => setTimeout(r, 0));
    expect(mocks.refreshToken).toHaveBeenCalledTimes(3);

    advanceSessionEpoch();
    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "post_epoch_token",
      must_change_password: false,
    });
    await expect(restoreSession()).resolves.toBe(true);
    expect(mocks.refreshToken).toHaveBeenCalledTimes(4);

    (api.session as { accessToken?: string; currentEpoch?: number }).accessToken = undefined;
    (api.session as { currentEpoch?: number }).currentEpoch = 10;
    try {
      mocks.refreshToken.mockRejectedValueOnce(new OpenGentApiError(401, "UNAUTHENTICATED", "no"));
      primeBootSession();
      await new Promise((r) => setTimeout(r, 0));
      expect(mocks.refreshToken).toHaveBeenCalledTimes(5);

      (api.session as { currentEpoch?: number }).currentEpoch = 11;
      mocks.refreshToken.mockResolvedValueOnce({
        access_token: "post_sdk_epoch_token",
        must_change_password: false,
      });
      await expect(restoreSession()).resolves.toBe(true);
      expect(mocks.refreshToken).toHaveBeenCalledTimes(6);
    } finally {
      delete (api.session as { currentEpoch?: number }).currentEpoch;
    }
  });

  it("does not stamp an outdated in-flight 401 completion after cross-tab loginGen bumps", async () => {
    let rejectRefresh!: (err: unknown) => void;
    mocks.refreshToken.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectRefresh = reject;
        }),
    );

    primeBootSession();
    await new Promise((r) => setTimeout(r, 0));
    bumpLoginGen();
    rejectRefresh(new OpenGentApiError(401, "UNAUTHENTICATED", "stale"));
    await new Promise((r) => setTimeout(r, 0));

    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "new_gen_token",
      must_change_password: false,
    });
    await expect(restoreSession()).resolves.toBe(true);
    expect(mocks.refreshToken).toHaveBeenCalledTimes(2);
  });

  it("preserves an early 500 boot error once and retries cleanly on the next restoreSession", async () => {
    const serverErr = new OpenGentApiError(500, "INTERNAL", "db down");
    mocks.refreshToken.mockRejectedValueOnce(serverErr);

    primeBootSession();
    await new Promise((r) => setTimeout(r, 0));
    expect(mocks.refreshToken).toHaveBeenCalledTimes(1);

    await expect(restoreSession()).rejects.toBe(serverErr);
    expect(mocks.refreshToken).toHaveBeenCalledTimes(1);

    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "recovered_token",
      must_change_password: false,
    });
    await expect(restoreSession()).resolves.toBe(true);
    expect(mocks.refreshToken).toHaveBeenCalledTimes(2);
  });

  it("discards a settled 500 boot error when cross-tab loginGen advances before consumption", async () => {
    mocks.refreshToken.mockRejectedValueOnce(new OpenGentApiError(500, "INTERNAL", "db down"));
    primeBootSession();
    await new Promise((r) => setTimeout(r, 0));
    expect(mocks.refreshToken).toHaveBeenCalledTimes(1);

    bumpLoginGen();
    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "fresh_after_err",
      must_change_password: false,
    });
    await expect(restoreSession()).resolves.toBe(true);
    expect(mocks.refreshToken).toHaveBeenCalledTimes(2);
  });

  it("shares an in-flight boot refresh with restoreSession without setting stale false state", async () => {
    let rejectRefresh!: (err: unknown) => void;
    mocks.refreshToken.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectRefresh = reject;
        }),
    );

    primeBootSession();
    const p = restoreSession();
    await new Promise((r) => setTimeout(r, 0));
    expect(mocks.refreshToken).toHaveBeenCalledTimes(1);

    rejectRefresh(new OpenGentApiError(401, "UNAUTHENTICATED", "no"));
    await expect(p).resolves.toBe(false);
    await Promise.resolve();

    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "after_inflight",
      must_change_password: false,
    });
    await expect(restoreSession()).resolves.toBe(true);
    expect(mocks.refreshToken).toHaveBeenCalledTimes(2);
  });

  it("invalidates a successful boot token and re-refreshes when cross-tab loginGen bumps before restoreSession", async () => {
    const { api } = await import("~/api/client");
    const invalidateSpy = vi.fn();
    (api.session as { invalidateSession?: () => void }).invalidateSession = invalidateSpy;
    mocks.setTokens.mockImplementation(({ accessToken }: { accessToken?: string }) => {
      (api.session as { accessToken?: string }).accessToken = accessToken;
    });
    try {
      mocks.refreshToken.mockResolvedValueOnce({
        access_token: "account_a_token",
        must_change_password: false,
      });
      primeBootSession();
      await new Promise((r) => setTimeout(r, 0));
      expect(mocks.refreshToken).toHaveBeenCalledTimes(1);
      expect(api.session.accessToken).toBe("account_a_token");

      bumpLoginGen();
      mocks.refreshToken.mockResolvedValueOnce({
        access_token: "account_b_token",
        must_change_password: false,
      });
      await expect(restoreSession()).resolves.toBe(true);
      expect(mocks.refreshToken).toHaveBeenCalledTimes(2);
      expect(invalidateSpy).toHaveBeenCalled();
      expect(api.session.accessToken).toBe("account_b_token");
    } finally {
      delete (api.session as { invalidateSession?: () => void }).invalidateSession;
      mocks.setTokens.mockReset();
    }
  });

  it("invalidates a successful boot token if cross-tab loginGen bumps while boot refresh is in flight", async () => {
    const { api } = await import("~/api/client");
    let resolveRefresh!: (v: { access_token: string; must_change_password: boolean }) => void;
    mocks.setTokens.mockImplementation(({ accessToken }: { accessToken?: string }) => {
      (api.session as { accessToken?: string }).accessToken = accessToken;
    });
    try {
      mocks.refreshToken.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveRefresh = resolve;
          }),
      );
      primeBootSession();
      await new Promise((r) => setTimeout(r, 0));

      bumpLoginGen();
      resolveRefresh({ access_token: "stale_inflight_a", must_change_password: false });
      await new Promise((r) => setTimeout(r, 0));
      expect(api.session.accessToken).toBe("stale_inflight_a");

      mocks.refreshToken.mockResolvedValueOnce({
        access_token: "fresh_account_b",
        must_change_password: false,
      });
      await expect(restoreSession()).resolves.toBe(true);
      expect(mocks.refreshToken).toHaveBeenCalledTimes(2);
      expect(api.session.accessToken).toBe("fresh_account_b");
    } finally {
      mocks.setTokens.mockReset();
    }
  });

  it("reuses a valid successful boot token without extra refresh and never clobbers a newer in-tab signIn", async () => {
    const { api } = await import("~/api/client");
    mocks.setTokens.mockImplementation(({ accessToken }: { accessToken?: string }) => {
      (api.session as { accessToken?: string }).accessToken = accessToken;
    });
    try {
      mocks.refreshToken.mockResolvedValueOnce({
        access_token: "valid_boot_token",
        must_change_password: false,
      });
      primeBootSession();
      await new Promise((r) => setTimeout(r, 0));
      expect(mocks.refreshToken).toHaveBeenCalledTimes(1);

      await expect(restoreSession()).resolves.toBe(true);
      expect(mocks.refreshToken).toHaveBeenCalledTimes(1);
      expect(api.session.accessToken).toBe("valid_boot_token");

      (api.session as { accessToken?: string }).accessToken = undefined;
      mocks.refreshToken.mockResolvedValueOnce({
        access_token: "boot_before_signin",
        must_change_password: false,
      });
      primeBootSession();
      await new Promise((r) => setTimeout(r, 0));
      expect(mocks.refreshToken).toHaveBeenCalledTimes(2);

      mocks.logout.mockResolvedValueOnce(undefined);
      mocks.login.mockResolvedValueOnce({
        access_token: "intab_signin_token",
        must_change_password: false,
      });
      await signIn("new@example.com", "pw");
      expect(api.session.accessToken).toBe("intab_signin_token");

      await expect(restoreSession()).resolves.toBe(true);
      expect(mocks.refreshToken).toHaveBeenCalledTimes(2);
      expect(api.session.accessToken).toBe("intab_signin_token");
    } finally {
      mocks.setTokens.mockReset();
    }
  });

  it("invalidates stale Account A token and re-refreshes when restoreSession is called BEFORE an in-flight boot refresh resolves after cross-tab bumpLoginGen", async () => {
    const { api } = await import("~/api/client");
    const invalidateSpy = vi.fn();
    (api.session as { invalidateSession?: () => void }).invalidateSession = invalidateSpy;
    let resolveInflight!: (v: { access_token: string; must_change_password: boolean }) => void;
    mocks.setTokens.mockImplementation(({ accessToken }: { accessToken?: string }) => {
      (api.session as { accessToken?: string }).accessToken = accessToken;
    });
    try {
      mocks.refreshToken.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveInflight = resolve;
          }),
      );
      primeBootSession();
      await new Promise((r) => setTimeout(r, 0));

      bumpLoginGen();
      mocks.refreshToken.mockResolvedValueOnce({
        access_token: "fresh_account_b",
        must_change_password: false,
      });

      const restorePromise = restoreSession();
      expect(mocks.refreshToken).toHaveBeenCalledTimes(1);

      resolveInflight({ access_token: "stale_inflight_a", must_change_password: false });
      await expect(restorePromise).resolves.toBe(true);
      expect(mocks.refreshToken).toHaveBeenCalledTimes(2);
      expect(invalidateSpy).toHaveBeenCalled();
      expect(api.session.accessToken).toBe("fresh_account_b");
    } finally {
      delete (api.session as { invalidateSession?: () => void }).invalidateSession;
      mocks.setTokens.mockReset();
    }
  });

  it("never clobbers a newer in-tab signIn that completes during an in-flight boot refresh", async () => {
    const { api } = await import("~/api/client");
    let resolveInflight!: (v: { access_token: string; must_change_password: boolean }) => void;
    mocks.setTokens.mockImplementation(({ accessToken }: { accessToken?: string }) => {
      (api.session as { accessToken?: string }).accessToken = accessToken;
    });
    try {
      mocks.refreshToken.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveInflight = resolve;
          }),
      );
      primeBootSession();
      await new Promise((r) => setTimeout(r, 0));

      mocks.logout.mockResolvedValueOnce(undefined);
      mocks.login.mockResolvedValueOnce({
        access_token: "intab_during_inflight",
        must_change_password: false,
      });
      const signInPromise = signIn("intab@example.com", "pw");
      resolveInflight({ access_token: "stale_boot_a", must_change_password: false });
      await signInPromise;
      expect(api.session.accessToken).toBe("intab_during_inflight");

      await expect(restoreSession()).resolves.toBe(true);
      expect(mocks.refreshToken).toHaveBeenCalledTimes(1);
      expect(api.session.accessToken).toBe("intab_during_inflight");
    } finally {
      mocks.setTokens.mockReset();
    }
  });
});

describe("preLogoutBeforeAuth bounded timeout", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    clearLocallyLoggedOut();
    const { api } = await import("~/api/client");
    (api.session as { accessToken?: string }).accessToken = undefined;
  });

  it("caps a blackholed pre-logout in signIn at 5s while preserving unconfirmedPreviousLogout and lock serialization", async () => {
    const tokenA = `h.${btoa(JSON.stringify({ sub: "usr_a", sid: "sid_a" })).replaceAll("=", "")}.s`;
    const tokenB = `h.${btoa(JSON.stringify({ sub: "usr_b", sid: "sid_b" })).replaceAll("=", "")}.s`;
    const { api } = await import("~/api/client");
    mocks.logout.mockResolvedValueOnce(undefined);
    mocks.login.mockResolvedValueOnce({ access_token: tokenA, must_change_password: false });
    await signIn("a@acme.test", "secret-a");
    (api.session as { accessToken?: string }).accessToken = tokenA;
    vi.clearAllMocks();

    vi.useFakeTimers();
    let resolveLogin: (() => void) | undefined;
    try {
      const { withPlatformRefreshLock } = await import("~/features/auth/crossTab");
      let logoutSignal: AbortSignal | undefined;
      mocks.logout.mockImplementationOnce(
        (opts: { signal?: AbortSignal }) =>
          new Promise<void>((_resolve, reject) => {
            logoutSignal = opts.signal;
            opts.signal?.addEventListener("abort", () => reject(opts.signal?.reason));
          }),
      );
      mocks.login.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            const finish = () => resolve({ access_token: tokenB, must_change_password: false });
            resolveLogin = finish;
            setTimeout(finish, 150);
          }),
      );

      const start = Date.now();
      const loginPromise = signIn("b@acme.test", "secret");
      let waiterAcquiredAt = -1;
      const waiterPromise = withPlatformRefreshLock(async () => {
        waiterAcquiredAt = Date.now() - start;
        return "tab2";
      });

      await vi.advanceTimersByTimeAsync(PRE_LOGOUT_TIMEOUT_MS - 1);
      expect(logoutSignal?.aborted).toBe(false);
      expect(mocks.login).not.toHaveBeenCalled();
      expect(waiterAcquiredAt).toBe(-1);

      await vi.advanceTimersByTimeAsync(1);
      expect(logoutSignal?.aborted).toBe(true);
      expect((logoutSignal?.reason as { name?: string } | undefined)?.name).toBe("TimeoutError");
      expect(isLocallyLoggedOut()).toBe(true);
      expect(mocks.login).toHaveBeenCalledTimes(1);

      await vi.advanceTimersByTimeAsync(150);
      await expect(loginPromise).resolves.toEqual({
        mustChangePassword: false,
        unconfirmedPreviousLogout: true,
      });
      await expect(waiterPromise).resolves.toBe("tab2");
      expect(waiterAcquiredAt).toBe(PRE_LOGOUT_TIMEOUT_MS + 150);
      expect(isLocallyLoggedOut()).toBe(false);
      expect(mocks.logout).toHaveBeenCalledWith(
        expect.objectContaining({ body: { expected_sid: "sid_a" } }),
      );
    } finally {
      resolveLogin?.();
      vi.useRealTimers();
    }
  });

  it("caps a blackholed pre-logout in startSSOLogin at 5s and records unconfirmed notice with sentinel preserved", async () => {
    const tokenA = `h.${btoa(JSON.stringify({ sub: "usr_a", sid: "sid_sso" })).replaceAll("=", "")}.s`;
    const { api } = await import("~/api/client");
    mocks.logout.mockResolvedValueOnce(undefined);
    mocks.login.mockResolvedValueOnce({ access_token: tokenA, must_change_password: false });
    await signIn("a@acme.test", "secret-a");
    (api.session as { accessToken?: string }).accessToken = tokenA;
    vi.clearAllMocks();

    vi.useFakeTimers();
    try {
      mocks.logout.mockImplementationOnce(() => new Promise<void>(() => {}));

      const ssoPromise = startSSOLogin("acme", "/admin/t/acme/instances");
      await vi.advanceTimersByTimeAsync(PRE_LOGOUT_TIMEOUT_MS);
      const url = await ssoPromise;
      expect(url).toContain("/api/v1/auth/oidc/acme/authorize?");
      expect(consumeUnconfirmedPreviousLogoutNotice()).toBe(true);
      expect(isLocallyLoggedOut()).toBe(true);
    } finally {
      clearLocallyLoggedOut();
      vi.useRealTimers();
    }
  });
});

describe("primeBootSession chained boot data prefetch", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    clearLocallyLoggedOut();
    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    const { api } = await import("~/api/client");
    (api.session as { accessToken?: string }).accessToken = undefined;
    mocks.setTokens.mockImplementation(({ accessToken }: { accessToken?: string }) => {
      (api.session as { accessToken?: string }).accessToken = accessToken;
    });
  });

  it("chains GET /me and GET /tenants/:slug onto boot refresh and delivers settled data once", async () => {
    const mePayload = { user: { id: "usr_1", must_change_password: false }, tenants: [] };
    const tenantPayload = { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" };
    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "boot_tok_1",
      must_change_password: false,
    });
    mocks.meGet.mockResolvedValueOnce(mePayload);
    mocks.tenantGet.mockResolvedValueOnce(tenantPayload);

    primeBootSession({ pathname: "/admin/t/acme/usage" });
    await new Promise((r) => setTimeout(r, 0));

    expect(mocks.refreshToken).toHaveBeenCalledTimes(1);
    expect(mocks.meGet).toHaveBeenCalledTimes(1);
    expect(mocks.tenantGet).toHaveBeenCalledTimes(1);
    expect(mocks.tenantGet).toHaveBeenCalledWith(
      expect.objectContaining({ path: { tenant: "acme" }, signal: expect.any(AbortSignal) }),
    );

    await expect(restoreSession()).resolves.toBe(true);
    const consumed = consumeBootPrefetch("acme");
    expect(consumed.me?.data).toEqual(mePayload);
    expect(consumed.tenant?.slug).toBe("acme");
    expect(consumed.tenant?.data).toEqual(tenantPayload);
    expect(consumeBootPrefetch("acme")).toEqual({});
  });

  it("shares in-flight GET /me and GET /tenants/:slug promises and aborts unused tenant on slug mismatch", async () => {
    let resolveMe!: (v: unknown) => void;
    let tenantSignal: AbortSignal | undefined;
    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "boot_tok_inflight",
      must_change_password: false,
    });
    mocks.meGet.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveMe = resolve;
        }),
    );
    mocks.tenantGet.mockImplementationOnce((opts: { signal?: AbortSignal }) => {
      tenantSignal = opts.signal;
      return new Promise(() => undefined);
    });

    primeBootSession({ pathname: "/admin/t/acme" });
    await new Promise((r) => setTimeout(r, 0));

    await expect(restoreSession()).resolves.toBe(true);
    const consumed = consumeBootPrefetch("globex");
    expect(tenantSignal?.aborted).toBe(true);
    expect(consumed.tenant).toBeUndefined();

    const inflightMe = consumed.me?.takeInflight();
    expect(inflightMe).toBeDefined();
    expect(consumed.me?.takeInflight()).toBeUndefined();
    const mePayload = { user: { id: "usr_2", must_change_password: false }, tenants: [] };
    resolveMe(mePayload);
    await expect(inflightMe).resolves.toEqual(mePayload);
  });

  it("never prefetches /me or /tenants on 401 refresh or standalone auth paths", async () => {
    mocks.refreshToken.mockRejectedValueOnce(new OpenGentApiError(401, "UNAUTHENTICATED", "no"));
    primeBootSession({ pathname: "/admin/t/acme" });
    await new Promise((r) => setTimeout(r, 0));
    expect(mocks.meGet).not.toHaveBeenCalled();
    expect(mocks.tenantGet).not.toHaveBeenCalled();
    await expect(restoreSession()).resolves.toBe(false);

    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "boot_tok_standalone",
      must_change_password: false,
    });
    primeBootSession({ pathname: "/admin/no-access" });
    await new Promise((r) => setTimeout(r, 0));
    expect(mocks.meGet).not.toHaveBeenCalled();
    expect(mocks.tenantGet).not.toHaveBeenCalled();
  });

  it("aborts and discards boot prefetch when session epoch advances, user signs out, or cross-tab loginGen bumps", async () => {
    let meSignal: AbortSignal | undefined;
    let tenantSignal: AbortSignal | undefined;
    mocks.refreshToken.mockResolvedValueOnce({
      access_token: "boot_tok_a",
      must_change_password: false,
    });
    mocks.meGet.mockImplementationOnce((opts: { signal?: AbortSignal }) => {
      meSignal = opts.signal;
      return new Promise(() => undefined);
    });
    mocks.tenantGet.mockImplementationOnce((opts: { signal?: AbortSignal }) => {
      tenantSignal = opts.signal;
      return new Promise(() => undefined);
    });

    primeBootSession({ pathname: "/admin/t/acme" });
    await new Promise((r) => setTimeout(r, 0));
    expect(meSignal?.aborted).toBe(false);
    expect(tenantSignal?.aborted).toBe(false);

    advanceSessionEpoch();
    expect(meSignal?.aborted).toBe(true);
    expect(tenantSignal?.aborted).toBe(true);
    expect(consumeBootPrefetch("acme")).toEqual({});

    const { api } = await import("~/api/client");
    (api.session as { accessToken?: string }).accessToken = undefined;
    let resolveRefresh!: (v: { access_token: string; must_change_password: boolean }) => void;
    mocks.refreshToken.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveRefresh = resolve;
        }),
    );
    primeBootSession({ pathname: "/admin/t/acme" });
    await new Promise((r) => setTimeout(r, 0));
    bumpLoginGen();
    resolveRefresh({ access_token: "stale_account_a", must_change_password: false });
    await new Promise((r) => setTimeout(r, 0));

    expect(mocks.meGet).toHaveBeenCalledTimes(1);
    expect(mocks.tenantGet).toHaveBeenCalledTimes(1);
  });

  it("replays terminal 403/404 tenant error once without duplicate fetch and skips prefetch when offline", async () => {
    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);
    try {
      mocks.refreshToken.mockResolvedValueOnce({
        access_token: "boot_tok_403",
        must_change_password: false,
      });
      mocks.meGet.mockResolvedValueOnce({ user: { id: "usr_1" }, tenants: [] });
      mocks.tenantGet.mockRejectedValueOnce(new OpenGentApiError(403, "FORBIDDEN", "denied"));

      primeBootSession({ pathname: "/admin/t/secret" });
      await new Promise((r) => setTimeout(r, 0));
      await expect(restoreSession()).resolves.toBe(true);

      const consumed = consumeBootPrefetch("secret");
      await expect(consumed.tenant?.takeInflight()).rejects.toThrow("denied");
      expect(consumed.tenant?.takeInflight()).toBeUndefined();
      expect(unhandled).not.toHaveBeenCalled();

      const { api } = await import("~/api/client");
      (api.session as { accessToken?: string }).accessToken = undefined;
      Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
      mocks.refreshToken.mockResolvedValueOnce({
        access_token: "boot_tok_offline",
        must_change_password: false,
      });
      primeBootSession({ pathname: "/admin/t/acme" });
      await new Promise((r) => setTimeout(r, 0));
      expect(mocks.meGet).toHaveBeenCalledTimes(1);
      expect(mocks.tenantGet).toHaveBeenCalledTimes(1);
    } finally {
      process.off("unhandledRejection", unhandled);
    }
  });

  it("replays active /me and tenant 429 cooldowns and tenant 403/404, while dropping expired 429s and 500s", async () => {
    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);
    vi.useFakeTimers();
    try {
      const { api } = await import("~/api/client");
      const cases = [
        {
          label: "me 429 active cooldown",
          target: "me" as const,
          error: new OpenGentApiError(429, "RATE_LIMITED", "slow me", { retry_after_seconds: 60 }),
          advanceMs: 1_000,
          shouldReplay: true,
        },
        {
          label: "me 429 expired cooldown",
          target: "me" as const,
          error: new OpenGentApiError(429, "RATE_LIMITED", "slow me", { retry_after_seconds: 10 }),
          advanceMs: 11_000,
          shouldReplay: false,
        },
        {
          label: "me 500 transient",
          target: "me" as const,
          error: new OpenGentApiError(500, "INTERNAL", "boom"),
          advanceMs: 0,
          shouldReplay: false,
        },
        {
          label: "tenant 403 terminal",
          target: "tenant" as const,
          error: new OpenGentApiError(403, "FORBIDDEN", "denied"),
          advanceMs: 0,
          shouldReplay: true,
        },
        {
          label: "tenant 404 terminal",
          target: "tenant" as const,
          error: new OpenGentApiError(404, "NOT_FOUND", "missing"),
          advanceMs: 0,
          shouldReplay: true,
        },
        {
          label: "tenant 429 active cooldown",
          target: "tenant" as const,
          error: new OpenGentApiError(429, "RATE_LIMITED", "slow tenant", {
            retry_after_seconds: 60,
          }),
          advanceMs: 5_000,
          shouldReplay: true,
        },
        {
          label: "tenant 429 expired cooldown",
          target: "tenant" as const,
          error: new OpenGentApiError(429, "RATE_LIMITED", "slow tenant", {
            retry_after_seconds: 10,
          }),
          advanceMs: 11_000,
          shouldReplay: false,
        },
        {
          label: "tenant 500 transient",
          target: "tenant" as const,
          error: new OpenGentApiError(500, "INTERNAL", "boom"),
          advanceMs: 0,
          shouldReplay: false,
        },
      ];

      for (const c of cases) {
        (api.session as { accessToken?: string }).accessToken = undefined;
        mocks.refreshToken.mockResolvedValueOnce({
          access_token: `tok_${c.label}`,
          must_change_password: false,
        });
        if (c.target === "me") {
          mocks.meGet.mockRejectedValueOnce(c.error);
          mocks.tenantGet.mockResolvedValueOnce({ id: "tnt_acme", slug: "acme" });
        } else {
          mocks.meGet.mockResolvedValueOnce({ user: { id: "usr_1" }, tenants: [] });
          mocks.tenantGet.mockRejectedValueOnce(c.error);
        }
        primeBootSession({ pathname: "/admin/t/acme" });
        await vi.advanceTimersByTimeAsync(10);
        await expect(restoreSession()).resolves.toBe(true);
        if (c.advanceMs > 0) {
          await vi.advanceTimersByTimeAsync(c.advanceMs);
        }

        const consumed = consumeBootPrefetch("acme");
        const slot = c.target === "me" ? consumed.me : consumed.tenant;
        const replayed = slot?.takeInflight();
        if (c.shouldReplay) {
          expect(replayed, c.label).toBeDefined();
          await expect(replayed).rejects.toBe(c.error);
        } else {
          expect(replayed, c.label).toBeUndefined();
        }
        expect(slot?.takeInflight(), `${c.label} single-use`).toBeUndefined();
      }
      expect(unhandled).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
      process.off("unhandledRejection", unhandled);
    }
  });
});
