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
      },
    });
    useShellStore.getState().clearNavigationHistory();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("persists paths in sessionStorage and clears them on clearNavigationHistory", () => {
    useShellStore.getState().setLastConsolePath("/t/acme/users?q=alice");
    useShellStore.getState().setLastPlatformPath("/platform/tenants?status=suspended");
    expect(useShellStore.getState().lastConsolePath).toBe("/t/acme/users?q=alice");
    expect(useShellStore.getState().lastPlatformPath).toBe("/platform/tenants?status=suspended");
    expect(storage.get("opengent.lastConsolePath")).toBe("/t/acme/users?q=alice");
    expect(storage.get("opengent.lastPlatformPath")).toBe("/platform/tenants?status=suspended");

    useShellStore.getState().clearNavigationHistory();
    expect(useShellStore.getState().lastConsolePath).toBeNull();
    expect(useShellStore.getState().lastPlatformPath).toBeNull();
    expect(storage.has("opengent.lastConsolePath")).toBe(false);
    expect(storage.has("opengent.lastPlatformPath")).toBe(false);
  });
});
