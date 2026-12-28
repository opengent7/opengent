import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import {
  MAX_LIST_SEARCH_ENTRIES,
  parseStoredLocation,
  useShellStore,
} from "~/features/shell/store";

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

    useShellStore.getState().recordListSearch("/t/acme/instances", "?state=csrf_nonce_12345&q=dev");
    expect(useShellStore.getState().listSearchByPath["/t/acme/instances"]).toBe("?q=dev");

    useShellStore
      .getState()
      .setLastConsolePath("/t/acme/settings?state=running&og_ticket=tkt_3&tab=general");
    expect(useShellStore.getState().lastConsolePath).toBe("/t/acme/settings?tab=general");

    useShellStore.getState().recordListSearch("/t/acme/instances", "?create=true&state=running");
    expect(useShellStore.getState().listSearchByPath["/t/acme/instances"]).toBe("?state=running");

    useShellStore.getState().recordListSearch("/t/acme/instances", "?create=true");
    expect(useShellStore.getState().listSearchByPath["/t/acme/instances"]).toBeUndefined();
  });

  it("prunes stale tenant listSearchByPath entries on tenant switch and caps total entries with LRU eviction", () => {
    const store = useShellStore.getState();
    store.recordListSearch("/platform/tenants", "?status=active");
    store.recordListSearch("/t/acme/instances", "?q=web");
    store.recordListSearch("/t/acme/audit", "?range=7d");

    store.pruneTenantListSearches("globex");
    expect(useShellStore.getState().listSearchByPath).toEqual({
      "/platform/tenants": "?status=active",
    });

    store.recordListSearch("/t/globex/instances", "?q=api");
    store.recordListSearch("/t/beta/users", "?q=alice");
    expect(useShellStore.getState().listSearchByPath).toEqual({
      "/platform/tenants": "?status=active",
      "/t/beta/users": "?q=alice",
    });

    store.clearNavigationHistory();
    for (let i = 0; i < MAX_LIST_SEARCH_ENTRIES + 15; i += 1) {
      store.recordListSearch(`/platform/list-${i}`, `?p=${i}`);
      if (i === 5) {
        store.recordListSearch("/platform/list-0", "?p=0-refreshed");
      }
    }
    const keys = Object.keys(useShellStore.getState().listSearchByPath);
    expect(keys).toHaveLength(MAX_LIST_SEARCH_ENTRIES);
    expect(useShellStore.getState().listSearchByPath["/platform/list-1"]).toBeUndefined();
    expect(
      useShellStore.getState().listSearchByPath[`/platform/list-${MAX_LIST_SEARCH_ENTRIES + 14}`],
    ).toBe(`?p=${MAX_LIST_SEARCH_ENTRIES + 14}`);
  });
});
