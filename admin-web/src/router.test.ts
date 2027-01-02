import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";

import { QueryObserver } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRouteWithContext,
  createRoute,
  createRouter,
  lazyRouteComponent,
} from "@tanstack/react-router";
import { render, screen } from "@testing-library/react";
import { createElement } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { createQueryClient } from "~/api/queryClient";
import { modelGatewayKeys } from "~/features/model-gateway/api";
import { tenantKeys } from "~/features/tenants/api";
import { llmUsageKeys, usageKeys } from "~/features/usage/api";
import {
  createAppRouter,
  evictPreviousTenantCache,
  type RouterContext,
  wrapOfflineSafeLazyComponent,
} from "~/router";
import { extractTenantSlugFromPath } from "~/routes/_app";
import { Route as ProviderDetailRoute } from "~/routes/_app/t/$tenantSlug/config/model-gateway/$providerId";
import { Route as ProjectDetailRoute } from "~/routes/_app/t/$tenantSlug/projects/$projectId";
import { Route as UsersRoute } from "~/routes/_app/t/$tenantSlug/users";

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

  it("evicts inactive hover-preloaded foreign tenant caches on switch and leave without cancelling active observers", () => {
    const qc = createQueryClient();

    qc.setQueryData(tenantKeys.detail("acme"), { id: "tnt_acme", slug: "acme" });
    qc.setQueryData(tenantKeys.detail("globex"), { id: "tnt_globex", slug: "globex" });
    qc.setQueryData(tenantKeys.projects("globex"), [{ id: "prj_g" }]);
    qc.setQueryData(["platform", "plans"], { items: ["pro"] });
    qc.setQueryData(["me"], { user: { id: "usr_1" } });

    for (let i = 0; i < 6; i += 1) {
      qc.setQueryData(tenantKeys.detail(`hover-${i}`), { id: `tnt_h${i}`, slug: `hover-${i}` });
      qc.setQueryData(tenantKeys.projects(`hover-${i}`), [{ id: `prj_${i}` }]);
    }

    const activeForeignKey = tenantKeys.detail("hover-0");
    const activeObs = new QueryObserver(qc, {
      queryKey: activeForeignKey,
      queryFn: async () => ({ id: "tnt_h0", slug: "hover-0" }),
    });
    const unsub = activeObs.subscribe(() => undefined);

    const evicted = evictPreviousTenantCache(
      qc,
      { id: "tnt_acme", slug: "acme" },
      { id: "tnt_globex", slug: "globex" },
    );
    expect(evicted).toBe(true);

    expect(qc.getQueriesData({ queryKey: tenantKeys.all("acme") })).toEqual([]);
    expect(qc.getQueryData(activeForeignKey)).toEqual({ id: "tnt_h0", slug: "hover-0" });
    expect(qc.getQueryData(tenantKeys.projects("hover-0"))).toBeUndefined();
    for (let i = 1; i < 6; i += 1) {
      expect(qc.getQueriesData({ queryKey: tenantKeys.all(`hover-${i}`) })).toEqual([]);
    }
    expect(qc.getQueryData(tenantKeys.detail("globex"))).toEqual({
      id: "tnt_globex",
      slug: "globex",
    });
    expect(qc.getQueryData(tenantKeys.projects("globex"))).toEqual([{ id: "prj_g" }]);
    expect(qc.getQueryData(["platform", "plans"])).toEqual({ items: ["pro"] });
    expect(qc.getQueryData(["me"])).toEqual({ user: { id: "usr_1" } });

    unsub();
    qc.setQueryData(tenantKeys.detail("hover-leave"), { id: "tnt_hl", slug: "hover-leave" });
    expect(evictPreviousTenantCache(qc, { id: "tnt_globex", slug: "globex" }, null)).toBe(true);
    expect(qc.getQueriesData({ queryKey: ["tenant"] })).toEqual([]);
    expect(qc.getQueryData(["platform", "plans"])).toEqual({ items: ["pro"] });
    expect(qc.getQueryData(["me"])).toEqual({ user: { id: "usr_1" } });
    qc.clear();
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

  it("evicts inactive hovered foreign tenant queries when entering a tenant from /platform", () => {
    const qc = createQueryClient();
    const router = createAppRouter(qc);
    const mutableState = router.state as unknown as { matches: Array<Record<string, unknown>> };

    mutableState.matches = [
      { routeId: "/_app", context: { me: { user: { timezone: "UTC" } } } },
      { routeId: "/_app/platform/tenants", context: {} },
    ];
    router.emit({ type: "onResolved" } as never);

    for (let i = 0; i < 8; i += 1) {
      qc.setQueryData(tenantKeys.detail(`hover-${i}`), { id: `tnt_h${i}`, slug: `hover-${i}` });
      qc.setQueryData(tenantKeys.projects(`hover-${i}`), [{ id: `prj_${i}` }]);
    }
    qc.setQueryData(tenantKeys.detail("globex"), { id: "tnt_globex", slug: "globex" });
    qc.setQueryData(["platform", "tenants"], { items: [] });

    mutableState.matches = [
      { routeId: "/_app", context: { me: { user: { timezone: "UTC" } } } },
      {
        routeId: "/_app/t/$tenantSlug",
        context: { tenant: { id: "tnt_globex", slug: "globex", default_timezone: "UTC" } },
      },
    ];
    router.emit({ type: "onResolved" } as never);

    const remainingTenantQueries = qc
      .getQueryCache()
      .findAll({ predicate: (q) => q.queryKey[0] === "tenant" });
    expect(remainingTenantQueries.map((q) => q.queryKey)).toEqual([tenantKeys.detail("globex")]);
    expect(qc.getQueryData(["platform", "tenants"])).toEqual({ items: [] });
    qc.clear();
  });

  it("never cancels or removes an actively subscribed tenant query with an in-flight fetch across onResolved and onRendered", async () => {
    const qc = createQueryClient();
    const router = createAppRouter(qc);
    const mutableState = router.state as unknown as { matches: Array<Record<string, unknown>> };

    mutableState.matches = [
      { routeId: "/_app", context: { me: { user: { timezone: "UTC" } } } },
      {
        routeId: "/_app/t/$tenantSlug",
        context: { tenant: { id: "tnt_acme", slug: "acme", default_timezone: "UTC" } },
      },
    ];
    router.emit({ type: "onResolved" } as never);

    qc.setQueryData(tenantKeys.projects("acme"), [{ id: "prj_inactive" }]);
    qc.setQueryData(tenantKeys.detail("hover-old"), { id: "tnt_h", slug: "hover-old" });

    let capturedSignal: AbortSignal | undefined;
    let resolveFetch!: (val: { id: string; slug: string }) => void;
    const activeObserver = new QueryObserver(qc, {
      queryKey: tenantKeys.detail("acme"),
      queryFn: ({ signal }) => {
        capturedSignal = signal;
        return new Promise<{ id: string; slug: string }>((resolve) => {
          resolveFetch = resolve;
        });
      },
    });
    const unsubscribe = activeObserver.subscribe(() => undefined);

    await Promise.resolve();
    expect(capturedSignal).toBeDefined();
    expect(capturedSignal?.aborted).toBe(false);

    mutableState.matches = [
      { routeId: "/_app", context: { me: { user: { timezone: "UTC" } } } },
      {
        routeId: "/_app/t/$tenantSlug",
        context: { tenant: { id: "tnt_globex", slug: "globex", default_timezone: "UTC" } },
      },
    ];
    router.emit({ type: "onResolved" } as never);
    router.emit({ type: "onRendered" } as never);

    expect(capturedSignal?.aborted).toBe(false);
    expect(qc.getQueryCache().find({ queryKey: tenantKeys.detail("acme") })).toBeDefined();
    expect(qc.getQueryData(tenantKeys.projects("acme"))).toBeUndefined();
    expect(qc.getQueryData(tenantKeys.detail("hover-old"))).toBeUndefined();

    resolveFetch({ id: "tnt_acme", slug: "acme" });
    await Promise.resolve();
    await Promise.resolve();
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

function collectRouteFiles(dir: string): string[] {
  const out: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...collectRouteFiles(full));
    } else if (entry.isFile() && entry.name.endsWith(".tsx")) {
      out.push(full);
    }
  }
  return out;
}

type RouteOptionsAdapter = {
  validateSearch?: (raw: Record<string, unknown>) => Record<string, unknown>;
  preloadStaleTime?: number;
  loaderDeps?: (opts: { search: Record<string, unknown> }) => Record<string, unknown>;
  loader?: (opts: unknown) => unknown;
};

function adaptRouteOptions(route: { options: unknown }): RouteOptionsAdapter {
  const opts = route.options as RouteOptionsAdapter;
  return {
    validateSearch: opts.validateSearch,
    preloadStaleTime: opts.preloadStaleTime,
    loaderDeps: opts.loaderDeps,
    loader: opts.loader,
  };
}

function createPreloadTestRouter(queryClient: ReturnType<typeof createQueryClient>) {
  const rootRoute = createRootRouteWithContext<RouterContext>()({
    component: () => createElement("div", null, "root"),
  });
  const indexRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/",
    component: () => createElement("div", null, "home"),
  });
  const usersOpts = adaptRouteOptions(UsersRoute);
  const usersRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/users",
    validateSearch: usersOpts.validateSearch,
    preloadStaleTime: usersOpts.preloadStaleTime,
    loaderDeps: usersOpts.loaderDeps,
    loader: (args) => usersOpts.loader?.(args),
    component: () => createElement("div", null, "users"),
  });
  const providerOpts = adaptRouteOptions(ProviderDetailRoute);
  const providerRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/config/model-gateway/$providerId",
    validateSearch: providerOpts.validateSearch,
    preloadStaleTime: providerOpts.preloadStaleTime,
    loaderDeps: providerOpts.loaderDeps,
    loader: (args) => providerOpts.loader?.(args),
    component: () => createElement("div", null, "provider"),
  });
  const projectOpts = adaptRouteOptions(ProjectDetailRoute);
  const projectRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/projects/$projectId",
    validateSearch: projectOpts.validateSearch,
    preloadStaleTime: projectOpts.preloadStaleTime,
    loaderDeps: projectOpts.loaderDeps,
    loader: (args) => projectOpts.loader?.(args),
    component: () => createElement("div", null, "project"),
  });

  return createRouter({
    routeTree: rootRoute.addChildren([indexRoute, usersRoute, providerRoute, projectRoute]),
    history: createMemoryHistory({ initialEntries: ["/"] }),
    context: { queryClient },
    defaultPreload: "intent",
    defaultPreloadDelay: 150,
  });
}

describe("route hover preload and navigation-time prefetch", () => {
  it("sets preloadStaleTime: 0 on every route file with an if (preload) return guard", () => {
    const routesDir = join(process.cwd(), "src", "routes");
    const routeFiles = collectRouteFiles(routesDir);
    const missingPreloadStaleTime: string[] = [];

    for (const file of routeFiles) {
      const source = readFileSync(file, "utf8");
      if (/if\s*\(\s*preload\s*\)\s*return\s*;/.test(source)) {
        if (!/preloadStaleTime\s*:\s*0\b/.test(source)) {
          missingPreloadStaleTime.push(relative(routesDir, file));
        }
      }
    }

    expect(missingPreloadStaleTime).toEqual([]);
  });

  it("emits 0 data prefetches on hover preload and runs navigation-time prefetch on click", async () => {
    const qc = createQueryClient();
    const prefetchedKeys: Array<readonly unknown[]> = [];
    vi.spyOn(qc, "prefetchQuery").mockImplementation(async (options) => {
      prefetchedKeys.push(options.queryKey as readonly unknown[]);
    });

    const router = createPreloadTestRouter(qc);
    await router.load();

    await router.preloadRoute({
      to: "/t/$tenantSlug/users",
      params: { tenantSlug: "acme" },
    });
    expect(prefetchedKeys).toHaveLength(0);

    await router.navigate({
      to: "/t/$tenantSlug/users",
      params: { tenantSlug: "acme" },
    });
    expect(prefetchedKeys).toHaveLength(1);
    expect(prefetchedKeys[0]).toEqual(expect.arrayContaining(["tenant", "acme", "members"]));
  });

  it("prefetches tenant projects on $providerId navigation only when allowed_project_ids is non-empty", async () => {
    const qc = createQueryClient();
    const prefetchedKeys: Array<readonly unknown[]> = [];
    vi.spyOn(qc, "prefetchQuery").mockImplementation(async (options) => {
      const key = options.queryKey as readonly unknown[];
      prefetchedKeys.push(key);
      if (JSON.stringify(key) === JSON.stringify(modelGatewayKeys.provider("acme", "prov_open"))) {
        qc.setQueryData(key, {
          id: "prov_open",
          provider_kind: "openai_compatible",
          allowed_project_ids: [],
        });
      } else if (
        JSON.stringify(key) === JSON.stringify(modelGatewayKeys.provider("acme", "prov_scoped"))
      ) {
        qc.setQueryData(key, {
          id: "prov_scoped",
          provider_kind: "openai_compatible",
          allowed_project_ids: ["prj_1"],
        });
      }
    });

    const router = createPreloadTestRouter(qc);
    await router.load();

    await router.preloadRoute({
      to: "/t/$tenantSlug/config/model-gateway/$providerId",
      params: { tenantSlug: "acme", providerId: "prov_open" },
    });
    expect(prefetchedKeys).toHaveLength(0);

    await router.navigate({
      to: "/t/$tenantSlug/config/model-gateway/$providerId",
      params: { tenantSlug: "acme", providerId: "prov_open" },
    });
    await Promise.resolve();
    await Promise.resolve();

    expect(
      prefetchedKeys.some(
        (k) => JSON.stringify(k) === JSON.stringify(modelGatewayKeys.provider("acme", "prov_open")),
      ),
    ).toBe(true);
    expect(
      prefetchedKeys.some((k) => JSON.stringify(k) === JSON.stringify(tenantKeys.projects("acme"))),
    ).toBe(false);

    prefetchedKeys.length = 0;

    await router.preloadRoute({
      to: "/t/$tenantSlug/config/model-gateway/$providerId",
      params: { tenantSlug: "acme", providerId: "prov_scoped" },
    });
    expect(prefetchedKeys).toHaveLength(0);

    await router.navigate({
      to: "/t/$tenantSlug/config/model-gateway/$providerId",
      params: { tenantSlug: "acme", providerId: "prov_scoped" },
    });
    await Promise.resolve();
    await Promise.resolve();

    expect(
      prefetchedKeys.some(
        (k) =>
          JSON.stringify(k) === JSON.stringify(modelGatewayKeys.provider("acme", "prov_scoped")),
      ),
    ).toBe(true);
    expect(
      prefetchedKeys.some((k) => JSON.stringify(k) === JSON.stringify(tenantKeys.projects("acme"))),
    ).toBe(true);
  });

  it("never prefetches dead allRouteGroupsQuery on $projectId hover or navigation", async () => {
    const qc = createQueryClient();
    const prefetchedKeys: Array<readonly unknown[]> = [];
    vi.spyOn(qc, "prefetchQuery").mockImplementation(async (options) => {
      prefetchedKeys.push(options.queryKey as readonly unknown[]);
    });

    const router = createPreloadTestRouter(qc);
    await router.load();

    await router.preloadRoute({
      to: "/t/$tenantSlug/projects/$projectId",
      params: { tenantSlug: "acme", projectId: "prj_1" },
    });
    expect(prefetchedKeys).toHaveLength(0);

    await router.navigate({
      to: "/t/$tenantSlug/projects/$projectId",
      params: { tenantSlug: "acme", projectId: "prj_1" },
    });
    expect(prefetchedKeys).toHaveLength(1);
    expect(prefetchedKeys.some((k) => JSON.stringify(k).includes("route-groups"))).toBe(false);
  });
});
