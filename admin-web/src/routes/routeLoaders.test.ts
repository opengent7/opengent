import type { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { createQueryClient } from "~/api/queryClient";
import type { TenantAccess } from "~/features/access/permissions";
import { meQuery } from "~/features/auth/api";
import { clearLocallyLoggedOut } from "~/features/auth/crossTab";
import { primeBootSession } from "~/features/auth/session";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { i18n, LOCALE_STORAGE_KEY } from "~/i18n";
import { Route as AppRoute } from "~/routes/_app";
import { Route as PlatformAgentsRoute } from "~/routes/_app/platform/agents";
import { Route as PlatformIndexRoute } from "~/routes/_app/platform/index";
import { Route as TenantLayoutRoute } from "~/routes/_app/t/$tenantSlug";
import { Route as AuditRoute } from "~/routes/_app/t/$tenantSlug/audit";
import { Route as InstanceClassesRoute } from "~/routes/_app/t/$tenantSlug/config/instance-classes";
import { Route as LifecycleRoute } from "~/routes/_app/t/$tenantSlug/config/lifecycle";
import { Route as ModelGatewayIndexRoute } from "~/routes/_app/t/$tenantSlug/config/model-gateway/index";
import { Route as SecretsRoute } from "~/routes/_app/t/$tenantSlug/config/secrets";
import { Route as EvalRunRoute } from "~/routes/_app/t/$tenantSlug/eval/runs/$runId";
import { Route as TenantIndexRoute } from "~/routes/_app/t/$tenantSlug/index";
import { Route as InstanceDetailRoute } from "~/routes/_app/t/$tenantSlug/instances/$instanceId";
import { Route as OperationsIndexRoute } from "~/routes/_app/t/$tenantSlug/operations/index";
import { Route as UsageRoute } from "~/routes/_app/t/$tenantSlug/usage";
import { Route as UsersRoute } from "~/routes/_app/t/$tenantSlug/users";

type LoaderRunner = (args: Record<string, unknown>) => unknown;

function runLoader(route: { options: { loader?: unknown } }, args: Record<string, unknown>) {
  return (route.options.loader as LoaderRunner)(args);
}

function makeAccess(overrides?: Partial<TenantAccess>): TenantAccess {
  return {
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
    ...overrides,
  };
}

function makeMe(overrides?: Record<string, unknown>) {
  return {
    user: {
      id: "usr_1",
      email: "admin@acme.test",
      name: "Admin",
      is_super_admin: false,
      must_change_password: false,
      timezone: "UTC",
      locale: undefined as string | undefined,
      ...overrides,
    },
    tenants: [
      { id: "tnt_acme", slug: "acme", name: "Acme", role: "tenant_admin", status: "active" },
    ],
  };
}

function makeTenant(overrides?: Record<string, unknown>) {
  return {
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    default_timezone: "UTC",
    default_locale: "zh-CN",
    branding: {},
    ...overrides,
  };
}

function recordPrefetches(qc: QueryClient) {
  const keys: Array<readonly unknown[]> = [];
  vi.spyOn(qc, "prefetchQuery").mockImplementation(async (opts) => {
    keys.push(opts.queryKey as readonly unknown[]);
  });
  vi.spyOn(qc, "prefetchInfiniteQuery").mockImplementation(async (opts) => {
    keys.push(opts.queryKey as readonly unknown[]);
  });
  return keys;
}

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
  clearLocallyLoggedOut();
  (api.session as { accessToken?: string }).accessToken = undefined;
});

describe("usage route loader gating", () => {
  it("makes 0 project collect and 0 overview prefetches on llm_view=requests without project_id", async () => {
    const qc = createQueryClient();
    const keys = recordPrefetches(qc);
    await runLoader(UsageRoute, {
      context: { queryClient: qc, access: makeAccess(), me: makeMe(), tenant: makeTenant() },
      params: { tenantSlug: "acme" },
      deps: {
        search: {
          view: "llm",
          llm_view: "requests",
          llm_group_by: "model",
          llm_granularity: "day",
          group_by: "project",
        },
      },
      preload: false,
    });
    expect(keys).toEqual([]);
    qc.clear();
  });

  it("prefetches overview and report only on llm_view=report, and projects only when project_id is set and not backend_costs", async () => {
    const qc = createQueryClient();
    const keys = recordPrefetches(qc);
    await runLoader(UsageRoute, {
      context: { queryClient: qc, access: makeAccess(), me: makeMe(), tenant: makeTenant() },
      params: { tenantSlug: "acme" },
      deps: {
        search: {
          view: "llm",
          llm_view: "report",
          llm_group_by: "model",
          llm_granularity: "day",
          group_by: "project",
          project_id: "prj_1",
        },
      },
      preload: false,
    });
    expect(
      keys.some((k) => JSON.stringify(k) === JSON.stringify(tenantKeys.projects("acme"))),
    ).toBe(true);
    expect(keys.some((k) => k.includes("overview"))).toBe(true);
    expect(keys.some((k) => k.includes("report"))).toBe(true);

    keys.length = 0;
    await runLoader(UsageRoute, {
      context: { queryClient: qc, access: makeAccess(), me: makeMe(), tenant: makeTenant() },
      params: { tenantSlug: "acme" },
      deps: {
        search: {
          view: "llm",
          llm_view: "backend_costs",
          llm_group_by: "model",
          llm_granularity: "day",
          group_by: "project",
          project_id: "prj_1",
        },
      },
      preload: false,
    });
    expect(keys).toEqual([]);
    qc.clear();
  });
});

describe("eager collect elimination across route loaders", () => {
  it("guards operations/index against hover preload and never prefetches tenantProjectsQuery", async () => {
    const qc = createQueryClient();
    const keys = recordPrefetches(qc);

    expect(OperationsIndexRoute.options.preloadStaleTime).toBe(0);
    await runLoader(OperationsIndexRoute, {
      context: { queryClient: qc },
      params: { tenantSlug: "acme" },
      deps: {},
      preload: true,
    });
    expect(keys).toEqual([]);

    await runLoader(OperationsIndexRoute, {
      context: { queryClient: qc },
      params: { tenantSlug: "acme" },
      deps: {},
      preload: false,
    });
    expect(keys).toHaveLength(1);
    expect(
      keys.some((k) => JSON.stringify(k) === JSON.stringify(tenantKeys.projects("acme"))),
    ).toBe(false);
    qc.clear();
  });

  it("never prefetches tenantProjectsQuery, serviceAccountsQuery, or allRouteGroupsQuery in trimmed route loaders", async () => {
    const qc = createQueryClient();
    const keys = recordPrefetches(qc);
    const access = makeAccess();
    const tenant = makeTenant();

    await runLoader(SecretsRoute, {
      context: { queryClient: qc },
      params: { tenantSlug: "acme" },
      preload: false,
    });
    await runLoader(InstanceClassesRoute, {
      context: { queryClient: qc },
      params: { tenantSlug: "acme" },
      preload: false,
    });
    await runLoader(LifecycleRoute, {
      context: { queryClient: qc },
      params: { tenantSlug: "acme" },
      preload: false,
    });
    await runLoader(UsersRoute, {
      context: { queryClient: qc },
      params: { tenantSlug: "acme" },
      deps: { tab: "invitations" },
      preload: false,
    });
    await runLoader(AuditRoute, {
      context: { queryClient: qc, access },
      params: { tenantSlug: "acme" },
      deps: { search: { range: "7d" } },
      preload: false,
    });
    await runLoader(InstanceDetailRoute, {
      context: { queryClient: qc, tenant, access },
      params: { tenantSlug: "acme", instanceId: "ins_1" },
      preload: false,
    });
    await runLoader(EvalRunRoute, {
      context: { queryClient: qc },
      params: { tenantSlug: "acme", runId: "run_1" },
      preload: true,
    });
    await runLoader(EvalRunRoute, {
      context: { queryClient: qc },
      params: { tenantSlug: "acme", runId: "run_1" },
      preload: false,
    });

    const serialized = keys.map((k) => JSON.stringify(k));
    expect(serialized).not.toContain(JSON.stringify(tenantKeys.projects("acme")));
    expect(serialized.some((k) => k.includes("service-accounts"))).toBe(false);
    expect(serialized.some((k) => k.includes("route-groups"))).toBe(false);
    qc.clear();
  });
});

describe("new lightweight non-blocking route loaders", () => {
  it("skips all prefetches on preload=true and fires lightweight prefetches on navigation", async () => {
    const qc = createQueryClient();
    const keys = recordPrefetches(qc);
    const access = makeAccess();
    const me = makeMe();
    const tenant = makeTenant();

    for (const [route, args] of [
      [
        TenantIndexRoute,
        {
          context: { queryClient: qc, access, me, tenant },
          params: { tenantSlug: "acme" },
          deps: { days: 7 },
        },
      ],
      [PlatformIndexRoute, { context: { queryClient: qc, me }, deps: { days: 7 } }],
      [PlatformAgentsRoute, { context: { queryClient: qc }, deps: { agent: "claude-code" } }],
      [
        ModelGatewayIndexRoute,
        { context: { queryClient: qc }, params: { tenantSlug: "acme" }, deps: {} },
      ],
    ] as const) {
      expect(route.options.preloadStaleTime).toBe(0);
      await runLoader(route, { ...args, preload: true });
    }
    expect(keys).toEqual([]);

    await runLoader(TenantIndexRoute, {
      context: { queryClient: qc, access, me, tenant },
      params: { tenantSlug: "acme" },
      deps: { days: 7 },
      preload: false,
    });
    expect(keys.length).toBeGreaterThanOrEqual(5);
    expect(
      keys.some((k) => JSON.stringify(k) === JSON.stringify(tenantKeys.projects("acme"))),
    ).toBe(false);

    keys.length = 0;
    await runLoader(PlatformIndexRoute, {
      context: { queryClient: qc, me },
      deps: { days: 7 },
      preload: false,
    });
    expect(keys).toHaveLength(5);

    keys.length = 0;
    await runLoader(PlatformAgentsRoute, {
      context: { queryClient: qc },
      deps: { agent: "claude-code" },
      preload: false,
    });
    expect(keys).toHaveLength(4);

    keys.length = 0;
    await runLoader(ModelGatewayIndexRoute, {
      context: { queryClient: qc },
      params: { tenantSlug: "acme" },
      deps: { cursor: undefined },
      preload: false,
    });
    expect(keys).toHaveLength(1);
    qc.clear();
  });
});

describe("_app boot prefetch reuse and $tenantSlug locale switch", () => {
  it("consumes boot-prefetched /me and /tenants/:slug in _app.beforeLoad with 0 duplicate API requests", async () => {
    const qc = createQueryClient();
    const mePayload = makeMe();
    const tenantPayload = makeTenant();

    vi.spyOn(api.auth, "refreshToken").mockResolvedValueOnce({
      access_token: "boot_reuse_tok",
      must_change_password: false,
    } as never);
    const meSpy = vi.spyOn(api.me, "get").mockResolvedValueOnce(mePayload as never);
    const tenantSpy = vi.spyOn(api.tenants, "get").mockResolvedValueOnce(tenantPayload as never);

    primeBootSession({ pathname: "/admin/t/acme" });
    await new Promise((r) => setTimeout(r, 0));

    const beforeLoad = AppRoute.options.beforeLoad as (args: {
      context: { queryClient: QueryClient };
      location: { pathname: string; href: string };
    }) => Promise<{ me: unknown }>;
    const result = await beforeLoad({
      context: { queryClient: qc },
      location: { pathname: "/t/acme", href: "/t/acme" },
    });

    expect(result.me).toEqual(mePayload);
    expect(qc.getQueryData(meQuery().queryKey)).toEqual(mePayload);
    expect(qc.getQueryData(tenantQuery("acme").queryKey)).toEqual(tenantPayload);
    expect(meSpy).toHaveBeenCalledTimes(1);
    expect(tenantSpy).toHaveBeenCalledTimes(1);
    qc.clear();
  });

  it("switches to tenant default_locale in $tenantSlug.beforeLoad once on navigation and skips on hover preload", async () => {
    const qc = createQueryClient();
    const tenantPayload = makeTenant({ default_locale: "en-US" });
    qc.setQueryData(tenantQuery("acme").queryKey, tenantPayload as never);

    const prevLang = i18n.language;
    await i18n.changeLanguage("zh-CN");
    const changeSpy = vi.spyOn(i18n, "changeLanguage");

    const beforeLoad = TenantLayoutRoute.options.beforeLoad as (args: {
      context: { queryClient: QueryClient; me: ReturnType<typeof makeMe> };
      params: { tenantSlug: string };
      location: { pathname: string };
      preload?: boolean;
    }) => Promise<unknown>;

    try {
      await beforeLoad({
        context: { queryClient: qc, me: makeMe() },
        params: { tenantSlug: "acme" },
        location: { pathname: "/t/acme" },
        preload: true,
      });
      expect(changeSpy).not.toHaveBeenCalled();

      await beforeLoad({
        context: { queryClient: qc, me: makeMe() },
        params: { tenantSlug: "acme" },
        location: { pathname: "/t/acme" },
        preload: false,
      });
      expect(changeSpy).toHaveBeenCalledTimes(1);
      expect(changeSpy).toHaveBeenCalledWith("en-US");

      changeSpy.mockClear();
      await beforeLoad({
        context: { queryClient: qc, me: makeMe() },
        params: { tenantSlug: "acme" },
        location: { pathname: "/t/acme" },
        preload: false,
      });
      expect(changeSpy).not.toHaveBeenCalled();

      localStorage.setItem(LOCALE_STORAGE_KEY, "zh-CN");
      await i18n.changeLanguage("zh-CN");
      changeSpy.mockClear();
      await beforeLoad({
        context: { queryClient: qc, me: makeMe() },
        params: { tenantSlug: "acme" },
        location: { pathname: "/t/acme" },
        preload: false,
      });
      expect(changeSpy).not.toHaveBeenCalled();
    } finally {
      await i18n.changeLanguage(prevLang);
      qc.clear();
    }
  });
});
