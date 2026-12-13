import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { parseStoredLocation, useShellStore } from "~/features/shell/store";

describe("parseStoredLocation", () => {
  it("splits pathname and TanStack Router search params cleanly", () => {
    expect(
      parseStoredLocation(
        "/platform/tenants?q=%22123%22&status=suspended",
        "/platform",
        "/platform",
      ),
    ).toEqual({
      to: "/platform/tenants",
      search: { q: "123", status: "suspended" },
    });
  });

  it("blocks open redirects and out-of-prefix paths", () => {
    expect(parseStoredLocation("//evil.example/phish", "/")).toEqual({ to: "/" });
    expect(parseStoredLocation("https://evil.example", "/")).toEqual({ to: "/" });
    expect(parseStoredLocation("/t/acme/users", "/platform", "/platform")).toEqual({
      to: "/platform",
    });
    expect(parseStoredLocation("/platform-other", "/platform", "/platform")).toEqual({
      to: "/platform",
    });
  });

  it("allows exact prefix and prefix with query", () => {
    expect(parseStoredLocation("/platform?tab=overview", "/platform", "/platform")).toEqual({
      to: "/platform",
      search: { tab: "overview" },
    });
    expect(parseStoredLocation("/platform", "/platform", "/platform")).toEqual({
      to: "/platform",
    });
  });
});

describe("useShellStore navigation history", () => {
  const storage = new Map<string, string>();

  beforeEach(() => {
    storage.clear();
    vi.stubGlobal("window", {
      sessionStorage: {
        getItem: (k: string) => storage.get(k) ?? null,
        setItem: (k: string, v: string) => storage.set(k, v),
        removeItem: (k: string) => storage.delete(k),
        get length() {
          return storage.size;
        },
        key: (idx: number) => [...storage.keys()][idx] ?? null,
      },
    });
    useShellStore.getState().clearNavigationHistory();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("persists paths scoped by userId, strips sensitive params, isolates user switches, and clears on clearNavigationHistory", () => {
    // Before activeUserId is established, do not write to unscoped sessionStorage keys.
    useShellStore.getState().setLastConsolePath("/t/acme/users?token=prelogin#access_token=abc");
    expect(storage.size).toBe(0);
    expect(useShellStore.getState().lastConsolePath).toBe("/t/acme/users");

    useShellStore.getState().setActiveUserId("usr_a");
    useShellStore
      .getState()
      .setLastConsolePath("/t/acme/users?q=alice&token=secret123&code=abc#id_token=xyz");
    useShellStore.getState().setLastPlatformPath("/platform/tenants?status=suspended&ticket=t1");
    expect(useShellStore.getState().lastConsolePath).toBe("/t/acme/users?q=alice");
    expect(useShellStore.getState().lastPlatformPath).toBe("/platform/tenants?status=suspended");
    expect(storage.get("opengent.lastConsolePath:usr_a")).toBe("/t/acme/users?q=alice");
    expect(storage.get("opengent.lastPlatformPath:usr_a")).toBe(
      "/platform/tenants?status=suspended",
    );

    // Switching to another user must not expose usr_a's paths.
    useShellStore.getState().setActiveUserId("usr_b");
    expect(useShellStore.getState().lastConsolePath).toBeNull();
    expect(useShellStore.getState().lastPlatformPath).toBeNull();

    useShellStore.getState().clearNavigationHistory();
    expect(useShellStore.getState().lastConsolePath).toBeNull();
    expect(useShellStore.getState().lastPlatformPath).toBeNull();
    expect(storage.has("opengent.lastConsolePath:usr_a")).toBe(false);
    expect(storage.has("opengent.lastPlatformPath:usr_a")).toBe(false);
  });

  it("preserves valid instance state filters while stripping OAuth state and og_ticket", () => {
    useShellStore.getState().setActiveUserId("usr_a");

    // Plain and TanStack-serialized valid instance state filters are preserved on instance/project routes.
    useShellStore
      .getState()
      .recordListSearch("/t/acme/instances", "?state=running&og_ticket=tkt_secret&q=bob");
    expect(useShellStore.getState().listSearchByPath["/t/acme/instances"]).toBe(
      "?state=running&q=bob",
    );

    const encodedStates = encodeURIComponent(JSON.stringify(["running", "stopped"]));
    useShellStore
      .getState()
      .setLastConsolePath(`/t/acme/projects/prj_1?state=${encodedStates}&og_ticket=tkt_2`);
    expect(useShellStore.getState().lastConsolePath).toBe(
      `/t/acme/projects/prj_1?state=${encodedStates}`,
    );

    // Arbitrary OAuth state values are stripped even on instance routes, and on all other routes.
    useShellStore.getState().recordListSearch("/t/acme/instances", "?state=csrf_nonce_12345&q=dev");
    expect(useShellStore.getState().listSearchByPath["/t/acme/instances"]).toBe("?q=dev");

    useShellStore
      .getState()
      .setLastConsolePath("/t/acme/settings?state=running&og_ticket=tkt_3&tab=general");
    expect(useShellStore.getState().lastConsolePath).toBe("/t/acme/settings?tab=general");
  });
});
