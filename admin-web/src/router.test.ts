import { QueryObserver } from "@tanstack/react-query";
import { lazyRouteComponent } from "@tanstack/react-router";
import { render, screen } from "@testing-library/react";
import { createElement } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { createQueryClient } from "~/api/queryClient";
import { tenantKeys } from "~/features/tenants/api";
import { llmUsageKeys, usageKeys } from "~/features/usage/api";
import { createAppRouter, evictPreviousTenantCache, wrapOfflineSafeLazyComponent } from "~/router";
import { extractTenantSlugFromPath } from "~/routes/_app";

afterEach(() => {
  Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
  vi.restoreAllMocks();
});

describe("evictPreviousTenantCache", () => {
  it("removes both slug and id tenant query namespaces while keeping next tenant and platform caches", () => {
    const qc = createQueryClient();

    qc.setQueryData(tenantKeys.detail("acme"), { id: "tnt_acme", slug: "acme" });
    qc.setQueryData([...tenantKeys.all("acme"), "instances", "list", {}], { items: ["a"] });
    qc.setQueryData(
      usageKeys.report("tnt_acme", {
        from: "2026-10-01",
        to: "2026-10-22",
        tz: "UTC",
        group_by: "project",
      }),
      {
        items: ["u"],
      },
    );
    qc.setQueryData(
      llmUsageKeys.requests("tnt_acme", { from: "2026-10-01", to: "2026-10-22", tz: "UTC" }),
      { items: ["r"] },
    );

    qc.setQueryData(tenantKeys.detail("globex"), { id: "tnt_globex", slug: "globex" });
    qc.setQueryData(
      llmUsageKeys.requests("tnt_globex", { from: "2026-10-01", to: "2026-10-22", tz: "UTC" }),
      { items: ["g"] },
    );
    qc.setQueryData(["platform", "plans"], { items: [] });
    qc.setQueryData(["me"], { user: { id: "usr_1" } });

    const evicted = evictPreviousTenantCache(
      qc,
      { id: "tnt_acme", slug: "acme" },
      { id: "tnt_globex", slug: "globex" },
    );
    expect(evicted).toBe(true);

    expect(qc.getQueriesData({ queryKey: tenantKeys.all("acme") })).toEqual([]);
    expect(qc.getQueriesData({ queryKey: tenantKeys.all("tnt_acme") })).toEqual([]);

    expect(qc.getQueryData(tenantKeys.detail("globex"))).toEqual({
      id: "tnt_globex",
      slug: "globex",
    });
    expect(qc.getQueriesData({ queryKey: tenantKeys.all("tnt_globex") })).toHaveLength(1);
    expect(qc.getQueryData(["platform", "plans"])).toEqual({ items: [] });
    expect(qc.getQueryData(["me"])).toEqual({ user: { id: "usr_1" } });
  });

  it("is a no-op when staying within the same tenant or when there is no previous tenant", () => {
    const qc = createQueryClient();
    qc.setQueryData(tenantKeys.detail("acme"), { id: "tnt_acme", slug: "acme" });

    expect(evictPreviousTenantCache(qc, null, { id: "tnt_acme", slug: "acme" })).toBe(false);
    expect(
      evictPreviousTenantCache(
        qc,
        { id: "tnt_acme", slug: "acme" },
        { id: "tnt_acme", slug: "acme" },
      ),
    ).toBe(false);
    expect(qc.getQueryData(tenantKeys.detail("acme"))).toEqual({ id: "tnt_acme", slug: "acme" });
  });

  it("evicts all previous tenant namespaces when leaving to a non-tenant route (next = null)", () => {
    const qc = createQueryClient();
    qc.setQueryData(tenantKeys.detail("acme"), { id: "tnt_acme", slug: "acme" });
    qc.setQueryData(tenantKeys.projects("acme"), [{ id: "prj_1" }]);
    qc.setQueryData([...tenantKeys.all("acme"), "instances", "list", {}], { items: ["i1"] });
    qc.setQueryData(
      llmUsageKeys.requests("tnt_acme", { from: "2026-10-01", to: "2026-10-22", tz: "UTC" }),
      { items: ["r1"] },
    );
    qc.setQueryData(["platform", "plans"], { items: ["pro"] });
    qc.setQueryData(["me", "profile"], { user: { id: "usr_1" } });

    expect(evictPreviousTenantCache(qc, null, null)).toBe(false);
    expect(evictPreviousTenantCache(qc, { id: "tnt_acme", slug: "acme" }, null)).toBe(true);

    expect(qc.getQueriesData({ queryKey: tenantKeys.all("acme") })).toEqual([]);
    expect(qc.getQueriesData({ queryKey: tenantKeys.all("tnt_acme") })).toEqual([]);
    expect(qc.getQueryData(["platform", "plans"])).toEqual({ items: ["pro"] });
    expect(qc.getQueryData(["me", "profile"])).toEqual({ user: { id: "usr_1" } });
  });
});

describe("createAppRouter", () => {
  it("disables TanStack Router scrollRestoration to avoid document capture scroll DOM leaks", () => {
    const docAddSpy = vi.spyOn(document, "addEventListener");
    const qc = createQueryClient();
    const router = createAppRouter(qc);

    expect(router.options.scrollRestoration).toBe(false);
    expect(docAddSpy).not.toHaveBeenCalledWith("scroll", expect.anything(), expect.anything());
    docAddSpy.mockRestore();
  });

  it("evicts previous tenant cache when transitioning from /t/acme to /platform and unpins hovered tenants", async () => {
    const qc = createQueryClient({ maxInactiveQueries: 3 });
    const router = createAppRouter(qc);
    const mutableState = router.state as unknown as { matches: Array<Record<string, unknown>> };

    const setMatches = (matches: Array<Record<string, unknown>>) => {
      mutableState.matches = matches;
    };

    setMatches([
      { routeId: "/_app", context: { me: { user: { timezone: "UTC" } } } },
      {
        routeId: "/_app/t/$tenantSlug",
        context: { tenant: { id: "tnt_acme", slug: "acme", default_timezone: "UTC" } },
      },
    ]);
    router.emit({ type: "onResolved" } as never);

    qc.setQueryData(tenantKeys.detail("acme"), { id: "tnt_acme", slug: "acme" });
    qc.setQueryData(tenantKeys.projects("acme"), []);
    qc.setQueryData([...tenantKeys.all("acme"), "instances", "list", {}], { items: ["a"] });
    qc.setQueryData(["platform", "tenants"], { items: [] });
    qc.setQueryData(["me", "profile"], { user: { id: "usr_1" } });

    const activeObserver = new QueryObserver(qc, {
      queryKey: tenantKeys.detail("acme"),
      queryFn: async () => ({ id: "tnt_acme", slug: "acme" }),
    });
    const unsubscribe = activeObserver.subscribe(() => undefined);

    setMatches([
      { routeId: "/_app", context: { me: { user: { timezone: "UTC" } } } },
      { routeId: "/_app/platform/tenants", context: {} },
    ]);
    router.emit({ type: "onResolved" } as never);

    expect(qc.getQueryData(tenantKeys.projects("acme"))).toBeUndefined();
    expect(qc.getQueryData([...tenantKeys.all("acme"), "instances", "list", {}])).toBeUndefined();
    expect(qc.getQueryData(tenantKeys.detail("acme"))).toBeDefined();

    unsubscribe();
    router.emit({ type: "onRendered" } as never);

    expect(qc.getQueriesData({ queryKey: tenantKeys.all("acme") })).toEqual([]);
    expect(qc.getQueriesData({ queryKey: tenantKeys.all("tnt_acme") })).toEqual([]);
    expect(qc.getQueryData(["platform", "tenants"])).toEqual({ items: [] });
    expect(qc.getQueryData(["me", "profile"])).toEqual({ user: { id: "usr_1" } });

    for (let i = 0; i < 12; i += 1) {
      await qc.fetchQuery({
        queryKey: tenantKeys.detail(`hover-${i}`),
        queryFn: async () => ({ slug: `hover-${i}` }),
      });
      await qc.fetchQuery({
        queryKey: tenantKeys.projects(`hover-${i}`),
        queryFn: async () => [],
      });
    }
    const hoveredTenantEntries = qc
      .getQueryCache()
      .findAll({ predicate: (q) => q.queryKey[0] === "tenant" });
    expect(hoveredTenantEntries).toHaveLength(3);
    qc.clear();
  });

  it("does not evict tenant cache if user returns to the same tenant before onRendered flushes", () => {
    const qc = createQueryClient();
    const router = createAppRouter(qc);
    const mutableState = router.state as unknown as { matches: Array<Record<string, unknown>> };
    const acmeMatches = [
      { routeId: "/_app", context: { me: { user: { timezone: "UTC" } } } },
      {
        routeId: "/_app/t/$tenantSlug",
        context: { tenant: { id: "tnt_acme", slug: "acme", default_timezone: "UTC" } },
      },
    ];
    const platformMatches = [
      { routeId: "/_app", context: { me: { user: { timezone: "UTC" } } } },
      { routeId: "/_app/platform", context: {} },
    ];

    mutableState.matches = acmeMatches;
    router.emit({ type: "onResolved" } as never);

    const observer = new QueryObserver(qc, {
      queryKey: tenantKeys.detail("acme"),
      queryFn: async () => ({ id: "tnt_acme", slug: "acme" }),
    });
    const unsubscribe = observer.subscribe(() => undefined);
    qc.setQueryData(tenantKeys.detail("acme"), { id: "tnt_acme", slug: "acme" });

    mutableState.matches = platformMatches;
    router.emit({ type: "onResolved" } as never);

    mutableState.matches = acmeMatches;
    router.emit({ type: "onResolved" } as never);
    router.emit({ type: "onRendered" } as never);

    expect(qc.getQueryData(tenantKeys.detail("acme"))).toEqual({ id: "tnt_acme", slug: "acme" });
    unsubscribe();
    qc.clear();
  });
});

describe("wrapOfflineSafeLazyComponent", () => {
  it("prevents offline chunk errors from reloading the document and recovers once online", async () => {
    const importer = vi.fn(async () => ({
      default: function LoadedPage() {
        return createElement("div", null, "Loaded route");
      },
    }));
    const rawLazy = lazyRouteComponent(importer);
    const wrapped = wrapOfflineSafeLazyComponent(
      rawLazy as unknown as Parameters<typeof wrapOfflineSafeLazyComponent>[0],
    );

    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    await expect(wrapped.preload?.()).rejects.toThrow("Network offline");
    expect(importer).not.toHaveBeenCalled();

    expect(() => (wrapped as unknown as (props: Record<string, unknown>) => unknown)({})).toThrow(
      "Network offline",
    );

    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    await wrapped.preload?.();
    expect(importer).toHaveBeenCalledTimes(1);
    expect(wrapped.preload).toBeUndefined();

    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    render(createElement(wrapped, {}));
    expect(screen.getByText("Loaded route")).toBeVisible();
  });

  it("rejects cleanly instead of reloading when network drops mid-flight during preload", async () => {
    const importer = vi.fn<() => Promise<{ default: () => ReturnType<typeof createElement> }>>(
      async () => {
        Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
        throw new TypeError("Failed to fetch dynamically imported module: /admin/assets/page.js");
      },
    );
    const rawLazy = lazyRouteComponent(importer);
    const wrapped = wrapOfflineSafeLazyComponent(
      rawLazy as unknown as Parameters<typeof wrapOfflineSafeLazyComponent>[0],
    );

    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    await expect(wrapped.preload?.()).rejects.toThrow("Network offline");
    expect(wrapped.preload).toBeTypeOf("function");

    importer.mockResolvedValueOnce({
      default: function RecoveredPage() {
        return createElement("div", null, "Recovered route");
      },
    });
    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    await wrapped.preload?.();
    expect(wrapped.preload).toBeUndefined();

    render(createElement(wrapped, {}));
    expect(screen.getByText("Recovered route")).toBeVisible();
  });
});

describe("extractTenantSlugFromPath", () => {
  it.each([
    ["/t/acme", "acme"],
    ["/t/acme/", "acme"],
    ["/t/acme/instances", "acme"],
    ["/t/my%20org/settings", "my org"],
    ["/t/%E0%A4%A/settings", "%E0%A4%A"],
    ["/platform", undefined],
    ["/account/sessions", undefined],
    ["/", undefined],
  ])("extractTenantSlugFromPath(%s) -> %s", (pathname, expected) => {
    expect(extractTenantSlugFromPath(pathname)).toBe(expected);
  });
});
