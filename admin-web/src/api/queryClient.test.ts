import { createClient, OpenGentApiError } from "@opengent/sdk";
import { type InvalidateQueryFilters, type QueryKey, QueryObserver } from "@tanstack/react-query";
import ts from "typescript";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import {
  instancesQuery,
  instanceKeys,
  instanceSummaryFilters,
  instanceCapabilityFilter,
  instanceRuntimesQuery,
} from "~/features/instances/api";
import { capKeys, modeKeys } from "~/features/capabilities/api";
import { machineKeys, nodeMutationFilters } from "~/features/machines/api";
import { buildRuntimesQuery, allRuntimesQuery } from "~/features/custom-images/api";
import {
  createQueryClient,
  ensureRouteQueryData,
  isPinnedSingletonKey,
  isPinnedTenantKey,
  keepPreviousPage,
  LIST_QUERY_GC_TIME_MS,
  MAX_PINNED_TENANT_QUERIES,
  queryRetryDelay,
  setQueryClientActiveTenant,
  shouldRetry,
  wrapFetchWithRetryAfter,
} from "~/api/queryClient";
import { runtimeCatalogKey } from "~/api/runtimes";
import { evalKeys } from "~/features/agent-eval/api";
import {
  providerRequestKeys,
  tenantAgentKeys,
  tenantProviderKeys,
  tenantT3PolicyKeys,
} from "~/features/agents/api";
import { apiTokenKeys } from "~/features/api-tokens/api";
import {
  auditKeys,
  auditQuery,
  dashboardAuditQuery,
  mcpProxyAuditQuery,
} from "~/features/audit/api";
import { meKeys, publicBrandingQuery, signupOptionsQuery } from "~/features/auth/api";
import { breakGlassKeys } from "~/features/breakGlass/api";
import { configKeys } from "~/features/config/api";
import { customImageKeys } from "~/features/custom-images/api";
import { dashboardKeys } from "~/features/dashboard/api";
import { desktopReleaseKeys } from "~/features/desktop-releases/api";
import { catalogRouteFilters, modelGatewayKeys } from "~/features/model-gateway/api";
import {
  modelKeyKeys,
  myModelKeyModelsQuery,
  myModelKeysQuery,
  myProjectInstancesQuery,
} from "~/features/model-keys/api";
import { notificationsQuery } from "~/features/notifications/api";
import { operationKeys } from "~/features/operations/api";
import {
  agentResolutionPreviewQuery,
  catalogKeys,
  platformKeys,
  runtimesQuery,
  tenantPageQuery,
} from "~/features/platform/api";
import { relayKeys } from "~/features/platform/relay";
import {
  projectKeys,
  projectLlmBudgetQuery,
  projectMemberSearchQuery,
  projectMembersQuery,
  projectQuery,
} from "~/features/projects/api";
import { serviceAccountKeys } from "~/features/service-accounts/api";
import { settingsKeys } from "~/features/settings/api";
import { platformTenantSearchQuery, tenantKeys } from "~/features/tenants/api";
import {
  llmRequestAttemptsQuery,
  llmRequestPayloadQuery,
  llmUsageKeys,
  llmUsageRequestsQuery,
  myLlmUsageOverviewQuery,
  myLlmUsageRequestsQuery,
  usageKeys,
  usageReportQuery,
} from "~/features/usage/api";
import { membersPageQuery, userKeys } from "~/features/users/api";

describe("createQueryClient bounded inactive query cache", () => {
  it("evicts oldest inactive non-pinned queries beyond maxInactiveQueries while keeping pinned and active queries", async () => {
    const qc = createQueryClient({ maxInactiveQueries: 3 });

    await qc.fetchQuery({ queryKey: ["me"], queryFn: async () => ({ id: "usr_1" }) });
    await qc.fetchQuery({
      queryKey: tenantKeys.detail("acme"),
      queryFn: async () => ({ slug: "acme" }),
    });
    await qc.fetchQuery({
      queryKey: tenantKeys.projects("acme"),
      queryFn: async () => [],
    });

    const activeKey = [...tenantKeys.all("acme"), "instances", "list", { q: "active" }];
    await qc.fetchQuery({ queryKey: activeKey, queryFn: async () => ({ items: ["live"] }) });
    const observer = new QueryObserver(qc, {
      queryKey: activeKey,
      queryFn: async () => ({ items: ["live"] }),
    });
    const unsubscribeObserver = observer.subscribe(() => undefined);

    for (let i = 1; i <= 6; i += 1) {
      await qc.fetchQuery({
        queryKey: [...tenantKeys.all("acme"), "audit", { cursor: `p${i}` }],
        queryFn: async () => ({ page: i }),
      });
    }

    const auditQueries = qc
      .getQueryCache()
      .findAll({ queryKey: [...tenantKeys.all("acme"), "audit"] });
    expect(auditQueries.map((q) => (q.state.data as { page: number }).page)).toEqual([4, 5, 6]);

    expect(qc.getQueryData(["me"])).toEqual({ id: "usr_1" });
    expect(qc.getQueryData(tenantKeys.detail("acme"))).toEqual({ slug: "acme" });
    expect(qc.getQueryData(tenantKeys.projects("acme"))).toEqual([]);
    expect(qc.getQueryData(activeKey)).toEqual({ items: ["live"] });

    unsubscribeObserver();
    qc.clear();
  });

  it("configures gcTime: 0 on llmRequestPayloadQuery and bounded gcTime on paginated list queries", () => {
    expect(llmRequestPayloadQuery("tnt_acme", "req_1").gcTime).toBe(0);
    expect(llmRequestAttemptsQuery("tnt_acme", "req_1").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(
      llmUsageRequestsQuery("tnt_acme", { from: "2026-10-01", to: "2026-10-22", tz: "UTC" }).gcTime,
    ).toBe(LIST_QUERY_GC_TIME_MS);
    expect(
      usageReportQuery("tnt_acme", {
        from: "2026-10-01",
        to: "2026-10-22",
        tz: "UTC",
        group_by: "project",
      }).gcTime,
    ).toBe(LIST_QUERY_GC_TIME_MS);
    expect(auditQuery("acme", { range: "7d" }).gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(dashboardAuditQuery("acme", 6).gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(mcpProxyAuditQuery("acme").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(instancesQuery("acme", { q: "web" }).gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(membersPageQuery("acme", "c1", "alice").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(projectMembersQuery("acme", "prj_1", "c1").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(tenantPageQuery("c1", "acme").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
  });
});

it.each([
  [12, 0],
  [undefined, 20],
])(
  "retains dashboard data across list navigation and two hovers with budget %s",
  async (maxInactiveQueries, hits) => {
    const client = createQueryClient({ maxInactiveQueries });
    const load = vi.fn(async () => 1);
    const dashboard = Array.from({ length: 20 }, (_, i) => ({
      queryKey: ["tenant", "acme", "dashboard", i],
      queryFn: load,
    }));
    const unsubscribes = dashboard.map((options) =>
      new QueryObserver(client, options).subscribe(() => {}),
    );
    await Promise.all(dashboard.map((options) => client.fetchQuery(options)));
    const list = instanceKeys.list("acme", {});
    client.setQueryData(list, []);
    unsubscribes.forEach((unsubscribe) => unsubscribe());
    for (const id of ["a", "b"]) client.setQueryData(instanceKeys.detail("acme", id), {});
    load.mockClear();
    for (const options of dashboard) await client.fetchQuery(options);
    expect(20 - load.mock.calls.length).toBe(hits);
    expect(client.getQueryData(list) !== undefined).toBe(hits === 20);
    client.clear();
  },
);

it("keeps a previous page only inside the same tenant and parent", () => {
  const keep = keepPreviousPage(["tenant", "a", "models", "p"]);
  const data = { items: [1] };
  expect(keep(data, { queryKey: ["tenant", "a", "models", "p", "first"] })).toBe(data);
  for (const key of [
    ["tenant", "b", "models", "p"],
    ["tenant", "a", "models", "other"],
    ["me", "a", "models", "p"],
  ]) {
    expect(keep(data, { queryKey: key })).toBeUndefined();
  }
});

async function countRefetches(keys: QueryKey[], filters: InvalidateQueryFilters[]) {
  const client = createQueryClient();
  const fetch = vi.fn(async () => 1);
  const stop = keys.map((queryKey) => {
    client.setQueryData(queryKey, 1);
    return new QueryObserver(client, { queryKey, queryFn: fetch }).subscribe(() => {});
  });
  await Promise.all(filters.map((filter) => client.invalidateQueries(filter)));
  stop.forEach((unsubscribe) => unsubscribe());
  client.clear();
  return fetch.mock.calls.length;
}

it("limits node, instance summary and assignment refetches to affected views", async () => {
  const tenant = "acme";
  const nodes = [
    machineKeys.targetList(tenant),
    machineKeys.sandboxDrivers(tenant),
    machineKeys.k8sRbacManifest(tenant),
    ...Array.from({ length: 15 }, (_, i) => machineKeys.nodes(tenant, String(i))),
  ];
  const detail = instanceKeys.detail(tenant, "1");
  const instances = [
    instanceKeys.list(tenant, {}),
    detail,
    instanceKeys.detail(tenant, "2"),
    ...[
      "events",
      "snapshots",
      "operations",
      "secret-bindings",
      "agent-versions",
      "capabilities",
    ].map((child) => [...detail, child]),
  ];
  const capabilities = [
    capKeys.list(tenant, "skill"),
    capKeys.assignments(tenant),
    capKeys.list(tenant, "mcp"),
    capKeys.list(tenant, "plugin"),
    capKeys.list(tenant, "instruction"),
    capKeys.list(tenant, "subagent"),
    capKeys.versions(tenant, "skill", "a"),
    capKeys.mcpOAuth(tenant, "a"),
    ...instances.slice(0, 2),
  ];
  expect(await countRefetches(nodes, [{ queryKey: machineKeys.targets(tenant) }])).toBe(18);
  expect(await countRefetches(nodes, nodeMutationFilters(tenant, "1"))).toBe(2);
  expect(await countRefetches(instances, [{ queryKey: instanceKeys.all(tenant) }])).toBe(9);
  expect(await countRefetches(instances, instanceSummaryFilters(tenant, "1"))).toBe(2);
  expect(
    await countRefetches(capabilities, [
      { queryKey: capKeys.all(tenant) },
      { queryKey: instanceKeys.all(tenant) },
    ]),
  ).toBe(10);
  expect(
    await countRefetches(capabilities, [
      ...modeKeys(tenant, "skill").map((queryKey) => ({ queryKey })),
      instanceCapabilityFilter(tenant),
    ]),
  ).toBe(2);
});

it("shares a single raw runtime response across all four observers", async () => {
  const client = createQueryClient();
  const list = vi
    .spyOn(api.runtimes, "list")
    .mockResolvedValue({ items: [{ status: "published" }, { status: "draft" }] } as never);
  try {
    await client.fetchQuery(runtimesQuery());
    await client.fetchQuery(instanceRuntimesQuery("a"));
    await client.fetchQuery(allRuntimesQuery("a"));
    await client.fetchQuery(buildRuntimesQuery("a"));
    expect(new QueryObserver(client, buildRuntimesQuery("a")).getCurrentResult().data).toEqual([
      { status: "published" },
    ]);
    expect(new QueryObserver(client, allRuntimesQuery("a")).getCurrentResult().data).toHaveLength(
      2,
    );
    expect(list).toHaveBeenCalledTimes(1);
  } finally {
    list.mockRestore();
    client.clear();
  }
});

it("refreshes automatic and affected manual routes without invalidating immutable revisions", async () => {
  const client = createQueryClient();
  const tenant = "acme";
  const groups = [
    { id: "manual", managed_mode: "manual", members: [{ provider_id: "other" }] },
    { id: "automatic", managed_mode: "auto" },
    { id: "member", members: [{ provider_id: "p" }] },
    { id: "decision", content_routing: { decision_model: { provider_id: "p" } } },
  ];
  for (const group of groups) {
    client.setQueryData(modelGatewayKeys.routeGroup(tenant, group.id), group);
    client.setQueryData([...modelGatewayKeys.revisions(tenant, group.id), "page", ""], {});
    client.setQueryData([...modelGatewayKeys.revisions(tenant, group.id), "detail", "r1"], {});
  }
  for (const filter of catalogRouteFilters(client, tenant, "p"))
    await client.invalidateQueries(filter);
  for (const { id } of groups) {
    expect(client.getQueryState(modelGatewayKeys.routeGroup(tenant, id))?.isInvalidated).toBe(
      id !== "manual",
    );
    expect(
      client.getQueryState([...modelGatewayKeys.revisions(tenant, id), "page", ""])?.isInvalidated,
    ).toBe(id !== "manual");
    expect(
      client.getQueryState([...modelGatewayKeys.revisions(tenant, id), "detail", "r1"])
        ?.isInvalidated,
    ).toBe(false);
  }
  client.clear();
});

describe("eviction bypass & timeout boundary matrix", () => {
  afterEach(() => {
    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("pins exact singleton keys and evicts paginated me, deep catalog, and project child keys", async () => {
    const qc = createQueryClient({ maxInactiveQueries: 2 });
    const pinnedKeys: QueryKey[] = [
      ["me"],
      ["me", "profile"],
      ["me", "notifications"],
      notificationsQuery(false).queryKey,
      notificationsQuery(true).queryKey,
      ["public", "branding"],
      ["public", "signup-options"],
      ["catalog", "runtimes"],
      ["catalog", "agents"],
      ["catalog", "providers"],
    ];
    for (const queryKey of pinnedKeys) {
      await qc.fetchQuery({ queryKey, queryFn: async () => "pinned" });
    }

    const evictableKeys: QueryKey[] = [
      myLlmUsageRequestsQuery(
        "usr_1",
        "acme",
        { from: "2026-10-01", to: "2026-10-22", tz: "UTC" },
        "c1",
      ).queryKey,
      myLlmUsageOverviewQuery("usr_1", "acme", {
        from: "2026-10-01",
        to: "2026-10-22",
        tz: "UTC",
      }).queryKey,
      myModelKeysQuery("usr_1", "acme", "c1").queryKey,
      myModelKeyModelsQuery("acme", "prj_1", "usr_1").queryKey,
      myProjectInstancesQuery("acme", "prj_1", "usr_1").queryKey,
      ["me", "usr_1", "api-tokens"],
      ["me", "sessions"],
      ["me", "profile", "extra"],
      ["me", "notifications", "other"],
      ["public", "other"],
      ["public", "branding", "extra"],
      projectQuery("acme", "prj_1").queryKey,
      projectMembersQuery("acme", "prj_1", "p1").queryKey,
      projectMemberSearchQuery("acme", "prj_1", "alice").queryKey,
      projectLlmBudgetQuery("acme", "prj_1").queryKey,
      ["tenant", "acme", "detail", "extra"],
      ["tenant", "", "detail"],
      agentResolutionPreviewQuery("codex", "^1.0.0").queryKey,
      catalogKeys.versions("codex"),
      platformKeys.verifications("v1"),
      ["catalog", { dynamic: true }],
    ];

    for (const [i, queryKey] of evictableKeys.entries()) {
      await qc.fetchQuery({ queryKey, queryFn: async () => `val_${i}` });
    }

    for (const queryKey of pinnedKeys) {
      expect(qc.getQueryData(queryKey)).toBe("pinned");
    }
    const retainedEvictable = evictableKeys.filter((k) => qc.getQueryData(k) !== undefined);
    expect(retainedEvictable).toHaveLength(2);
    expect(retainedEvictable).toEqual(evictableKeys.slice(-2));
    qc.clear();
  });

  it("caps hovered tenant preload queries in both standalone and router-managed modes", async () => {
    const standalone = createQueryClient({ maxInactiveQueries: 3 });
    for (let i = 0; i < 20; i += 1) {
      await standalone.fetchQuery({
        queryKey: tenantKeys.detail(`t${i}`),
        queryFn: async () => ({ slug: `t${i}` }),
      });
      await standalone.fetchQuery({
        queryKey: tenantKeys.projects(`t${i}`),
        queryFn: async () => [],
      });
    }
    expect(standalone.getQueryCache().getAll().length).toBeLessThanOrEqual(
      3 + MAX_PINNED_TENANT_QUERIES,
    );
    expect(standalone.getQueryData(tenantKeys.detail("t19"))).toEqual({ slug: "t19" });
    expect(standalone.getQueryData(tenantKeys.projects("t19"))).toEqual([]);
    standalone.clear();

    const platformClient = createQueryClient({ maxInactiveQueries: 3 });
    setQueryClientActiveTenant(platformClient, null);
    for (let i = 0; i < 20; i += 1) {
      await platformClient.fetchQuery({
        queryKey: tenantKeys.detail(`p${i}`),
        queryFn: async () => ({ slug: `p${i}` }),
      });
      await platformClient.fetchQuery({
        queryKey: tenantKeys.projects(`p${i}`),
        queryFn: async () => [],
      });
    }
    expect(platformClient.getQueryCache().getAll()).toHaveLength(3);
    platformClient.clear();

    const activeTenantClient = createQueryClient({ maxInactiveQueries: 3 });
    setQueryClientActiveTenant(activeTenantClient, { id: "tnt_acme", slug: "acme" });
    await activeTenantClient.fetchQuery({
      queryKey: tenantKeys.detail("acme"),
      queryFn: async () => ({ slug: "acme" }),
    });
    await activeTenantClient.fetchQuery({
      queryKey: tenantKeys.projects("acme"),
      queryFn: async () => ["p_acme"],
    });
    for (let i = 0; i < 15; i += 1) {
      await activeTenantClient.fetchQuery({
        queryKey: tenantKeys.detail(`other-${i}`),
        queryFn: async () => ({ slug: `other-${i}` }),
      });
      await activeTenantClient.fetchQuery({
        queryKey: tenantKeys.projects(`other-${i}`),
        queryFn: async () => [],
      });
    }
    expect(activeTenantClient.getQueryData(tenantKeys.detail("acme"))).toEqual({ slug: "acme" });
    expect(activeTenantClient.getQueryData(tenantKeys.projects("acme"))).toEqual(["p_acme"]);
    const otherTenantQueries = activeTenantClient
      .getQueryCache()
      .findAll({ predicate: (q) => q.queryKey[0] === "tenant" && q.queryKey[1] !== "acme" });
    expect(otherTenantQueries).toHaveLength(3);

    setQueryClientActiveTenant(activeTenantClient, { id: "tnt_globex", slug: "globex" });
    expect(activeTenantClient.getQueryCache().getAll()).toHaveLength(3);
    activeTenantClient.clear();
  });

  it("evicts errored, cancelled, invalidated, and post-fetching queries without orphaning fetching entries", async () => {
    const qc = createQueryClient({ maxInactiveQueries: 3 });

    for (let i = 0; i < 8; i += 1) {
      await qc
        .fetchQuery({
          queryKey: ["platform", "err", i],
          queryFn: async () => {
            throw new OpenGentApiError(404, "NOT_FOUND", `e${i}`);
          },
          retry: false,
        })
        .catch(() => undefined);
    }
    expect(qc.getQueryCache().findAll({ queryKey: ["platform", "err"] })).toHaveLength(3);

    for (let i = 0; i < 8; i += 1) {
      const key = ["platform", "cancel", i];
      const p = qc.prefetchQuery({
        queryKey: key,
        queryFn: ({ signal }) =>
          new Promise((_resolve, reject) => {
            signal.addEventListener("abort", () =>
              reject(new DOMException("Aborted", "AbortError")),
            );
          }),
        retry: false,
      });
      await qc.cancelQueries({ queryKey: key });
      await p.catch(() => undefined);
    }
    expect(qc.getQueryCache().getAll()).toHaveLength(3);

    qc.clear();
    await qc.fetchQuery({ queryKey: ["platform", "f", 1], queryFn: async () => 1 });
    await qc.fetchQuery({ queryKey: ["platform", "f", 2], queryFn: async () => 2 });
    await qc.fetchQuery({ queryKey: ["platform", "f", 3], queryFn: async () => 3 });

    await qc.invalidateQueries({ queryKey: ["platform", "f", 1] });
    expect(qc.getQueryCache().getAll()).toHaveLength(3);

    let finishFetch1!: (v: number) => void;
    const inflight1 = qc.prefetchQuery({
      queryKey: ["platform", "f", 1],
      queryFn: () =>
        new Promise<number>((resolve) => {
          finishFetch1 = resolve;
        }),
    });
    expect(qc.getQueryState(["platform", "f", 1])?.fetchStatus).toBe("fetching");

    await qc.fetchQuery({ queryKey: ["platform", "f", 4], queryFn: async () => 4 });
    expect(qc.getQueryCache().find({ queryKey: ["platform", "f", 1] })).toBeDefined();
    expect(qc.getQueryCache().find({ queryKey: ["platform", "f", 2] })).toBeUndefined();
    expect(qc.getQueryCache().getAll()).toHaveLength(3);

    finishFetch1(10);
    await inflight1;

    await qc.fetchQuery({ queryKey: ["platform", "f", 5], queryFn: async () => 5 });
    await qc.fetchQuery({ queryKey: ["platform", "f", 6], queryFn: async () => 6 });
    await qc.fetchQuery({ queryKey: ["platform", "f", 7], queryFn: async () => 7 });
    expect(qc.getQueryCache().find({ queryKey: ["platform", "f", 1] })).toBeUndefined();
    expect(qc.getQueryCache().getAll()).toHaveLength(3);
    qc.clear();
  });

  it("stops retrying TimeoutError immediately in shouldRetry and ensureRouteQueryData", async () => {
    const cases: Array<[string, number, unknown, boolean]> = [
      ["AbortError", 0, new DOMException("Aborted", "AbortError"), false],
      ["TimeoutError", 0, new DOMException("Timed out", "TimeoutError"), false],
      [
        "Error with TimeoutError name",
        0,
        Object.assign(new Error("Timed out"), { name: "TimeoutError" }),
        false,
      ],
      ["400", 0, new OpenGentApiError(400, "INVALID_ARGUMENT", "bad"), false],
      ["401", 0, new OpenGentApiError(401, "UNAUTHENTICATED", "unauth"), false],
      ["403", 0, new OpenGentApiError(403, "PERMISSION_DENIED", "denied"), false],
      ["404", 0, new OpenGentApiError(404, "NOT_FOUND", "missing"), false],
      ["408 attempt 0", 0, new OpenGentApiError(408, "TIMEOUT", "timeout"), true],
      ["408 attempt 2", 2, new OpenGentApiError(408, "TIMEOUT", "timeout"), false],
      ["429 no hint attempt 0", 0, new OpenGentApiError(429, "RATE_LIMITED", "limit"), true],
      ["429 no hint attempt 2", 2, new OpenGentApiError(429, "RATE_LIMITED", "limit"), false],
      [
        "429 short Retry-After <= 5s",
        0,
        new OpenGentApiError(429, "RATE_LIMITED", "limit", { retry_after_seconds: 3 }),
        true,
      ],
      [
        "429 long Retry-After > 5s",
        0,
        new OpenGentApiError(429, "RATE_LIMITED", "limit", { retry_after_seconds: 30 }),
        false,
      ],
      ["500 attempt 0", 0, new OpenGentApiError(500, "INTERNAL", "err"), true],
      ["500 attempt 2", 2, new OpenGentApiError(500, "INTERNAL", "err"), false],
      ["503 attempt 1", 1, new OpenGentApiError(503, "UNAVAILABLE", "down"), true],
      ["network TypeError attempt 0", 0, new TypeError("Failed to fetch"), true],
    ];
    for (const [, failureCount, error, expected] of cases) {
      expect(shouldRetry(failureCount, error)).toBe(expected);
    }

    expect(
      queryRetryDelay(
        0,
        new OpenGentApiError(429, "RATE_LIMITED", "limit", { retry_after_seconds: 4 }),
      ),
    ).toBe(4_000);
    expect(queryRetryDelay(0, new OpenGentApiError(503, "UNAVAILABLE", "down"))).toBe(1_000);
    expect(queryRetryDelay(1, new OpenGentApiError(503, "UNAVAILABLE", "down"))).toBe(2_000);

    vi.useFakeTimers();
    const qc = createQueryClient();
    const queryFn = vi.fn(
      () =>
        new Promise((_resolve, reject) => {
          setTimeout(() => reject(new DOMException("Timed out", "TimeoutError")), 30_000);
        }),
    );
    const start = Date.now();
    let elapsed = 0;
    const req = ensureRouteQueryData(qc, {
      queryKey: tenantKeys.detail("acme"),
      queryFn,
    }).catch((err: unknown) => {
      elapsed = Date.now() - start;
      return err;
    });
    await vi.advanceTimersByTimeAsync(95_000);
    const err = await req;
    expect(err).toMatchObject({ name: "TimeoutError" });
    expect(queryFn).toHaveBeenCalledTimes(1);
    expect(elapsed).toBe(30_000);
    qc.clear();
  });

  it("caps 429 polling attempts using HTTP Retry-After over a 60s jsdom window", async () => {
    vi.useFakeTimers();
    const qc = createQueryClient();
    let attempts = 0;
    const sdk = createClient({
      baseUrl: "https://og.test",
      retry: { attempts: 1 },
      fetch: wrapFetchWithRetryAfter(async () => {
        attempts += 1;
        return new Response(
          JSON.stringify({ error: { code: "RATE_LIMITED", message: "slow down" } }),
          {
            status: 429,
            headers: { "Content-Type": "application/json", "Retry-After": "30" },
          },
        );
      }),
    });
    const observer = new QueryObserver(qc, {
      queryKey: ["tenant", "acme", "poll-rate-limit"],
      queryFn: () => sdk.tenants.list(),
      refetchInterval: (q) => backoffPollInterval(3_000, q, { random: () => 0.5 }),
    });
    const unsub = observer.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(59_000);
    expect(attempts).toBe(2);
    unsub();
    qc.clear();
  });

  it("mechanically verifies every queryKey factory across admin-web against the closed pinning policy", () => {
    const singletonMatrix: Array<[string, QueryKey]> = [
      ["meKeys.all", meKeys.all],
      ["meKeys.me()", meKeys.me()],
      ["meKeys.notifications()", meKeys.notifications()],
      ["notificationsQuery(false)", notificationsQuery(false).queryKey],
      ["notificationsQuery(true)", notificationsQuery(true).queryKey],
      ["publicBrandingQuery()", publicBrandingQuery().queryKey],
      ["signupOptionsQuery()", signupOptionsQuery().queryKey],
      ["runtimeCatalogKey", runtimeCatalogKey],
      ["platformKeys.runtimes()", platformKeys.runtimes()],
      ["catalogKeys.agents()", catalogKeys.agents()],
      ["catalogKeys.providers()", catalogKeys.providers()],
    ];
    for (const [label, key] of singletonMatrix) {
      expect(isPinnedSingletonKey(key), `${label} should be pinned singleton`).toBe(true);
      expect(isPinnedTenantKey(key), `${label} must not be tenant-pinned`).toBe(false);
    }

    const activeTenantMatrix: Array<[string, QueryKey]> = [
      ["tenantKeys.detail", tenantKeys.detail("acme")],
      ["tenantKeys.projects", tenantKeys.projects("acme")],
      ["projectKeys.list", projectKeys.list("acme")],
    ];
    for (const [label, key] of activeTenantMatrix) {
      expect(isPinnedTenantKey(key), `${label} should be active-tenant pinned`).toBe(true);
      expect(isPinnedSingletonKey(key), `${label} must not be global singleton`).toBe(false);
    }

    const evictableMatrix: Array<[string, QueryKey]> = [
      ["meKeys.sessions()", meKeys.sessions()],
      ["apiTokenKeys.list", apiTokenKeys.list("usr_1")],
      ["modelKeyKeys.mineAll", modelKeyKeys.mineAll("usr_1", "acme")],
      ["modelKeyKeys.mine", modelKeyKeys.mine("usr_1", "acme", "c1")],
      ["modelKeyKeys.mineModels", modelKeyKeys.mineModels("usr_1", "acme", "prj_1")],
      ["modelKeyKeys.mineInstances", modelKeyKeys.mineInstances("usr_1", "acme", "prj_1")],
      ["modelKeyKeys.tenant", modelKeyKeys.tenant("acme", "prj_1", "c1", "usr_1")],
      [
        "llmUsageKeys.myOverview",
        llmUsageKeys.myOverview("usr_1", "acme", {
          from: "2026-10-01",
          to: "2026-10-22",
          tz: "UTC",
        }),
      ],
      [
        "llmUsageKeys.myRequests",
        llmUsageKeys.myRequests(
          "usr_1",
          "acme",
          { from: "2026-10-01", to: "2026-10-22", tz: "UTC" },
          "c1",
        ),
      ],
      ["catalogKeys.versions", catalogKeys.versions("codex")],
      ["catalogKeys.resolutionPreviewAll", catalogKeys.resolutionPreviewAll("codex")],
      ["catalogKeys.resolutionPreview", catalogKeys.resolutionPreview("codex", "^1.0.0")],
      ["platformKeys.verifications", platformKeys.verifications("1.0.0")],
      ["catalog unknown 2-part", ["catalog", "unknown-dynamic"]],
      ["public unknown 2-part", ["public", "unknown-dynamic"]],
      ["projectKeys.detail", projectKeys.detail("acme", "prj_1")],
      ["projectKeys.members", projectKeys.members("acme", "prj_1")],
      ["projectMembersQuery", projectMembersQuery("acme", "prj_1", "c1", "alice").queryKey],
      ["projectMemberSearchQuery", projectMemberSearchQuery("acme", "prj_1", "alice").queryKey],
      ["projectKeys.llmBudget", projectKeys.llmBudget("acme", "prj_1")],
      ["tenantKeys.root", tenantKeys.root],
      ["tenantKeys.all", tenantKeys.all("acme")],
      ["evalKeys.suites", evalKeys.suites("acme", "prj_1")],
      ["evalKeys.trialPayloads", evalKeys.trialPayloads("acme", "trl_1")],
      ["tenantAgentKeys.all", tenantAgentKeys.all("acme")],
      ["tenantProviderKeys.all", tenantProviderKeys.all("acme")],
      ["tenantT3PolicyKeys.all", tenantT3PolicyKeys.all("acme")],
      ["providerRequestKeys.list", providerRequestKeys.list("acme", {}, "c1")],
      ["auditKeys.list(tenant)", auditKeys.list("acme", { range: "7d" })],
      ["auditKeys.list(platform)", auditKeys.list(undefined, { range: "7d" })],
      ["breakGlassKeys.detail", breakGlassKeys.detail("acme", "bg_1")],
      ["capKeys.marketplacePage", capKeys.marketplacePage("acme", { q: "git" })],
      ["configKeys.egress", configKeys.egress("acme")],
      ["customImageKeys.detail", customImageKeys.detail("acme", "img_1")],
      ["dashboardKeys.instanceStats", dashboardKeys.instanceStats("acme")],
      ["desktopReleaseKeys.releases", desktopReleaseKeys.releases()],
      ["instanceKeys.detail", instanceKeys.detail("acme", "ins_1")],
      ["machineKeys.nodes", machineKeys.nodes("acme", "tgt_1")],
      ["modelGatewayKeys.routeGroup", modelGatewayKeys.routeGroup("acme", "rg_1")],
      ["operationKeys.detail", operationKeys.detail("acme", "op_1")],
      ["platformKeys.tenantPage", platformKeys.tenantPage("c1", "acme")],
      ["platformKeys.plans", platformKeys.plans()],
      ["platformKeys.settings", platformKeys.settings()],
      ["platformTenantSearchQuery", platformTenantSearchQuery("ac").queryKey],
      ["relayKeys.renewals", relayKeys.renewals(true, "c1")],
      ["serviceAccountKeys.detail", serviceAccountKeys.detail("acme", "sa_1")],
      ["settingsKeys.sso", settingsKeys.sso("acme")],
      [
        "usageKeys.report",
        usageKeys.report("tnt_acme", {
          from: "2026-10-01",
          to: "2026-10-22",
          tz: "UTC",
          group_by: "project",
        }),
      ],
      ["userKeys.memberPage", userKeys.memberPage("acme", "c1", "alice")],
    ];
    for (const [label, key] of evictableMatrix) {
      expect(isPinnedSingletonKey(key), `${label} must not be singleton-pinned`).toBe(false);
      expect(isPinnedTenantKey(key), `${label} must not be tenant-pinned`).toBe(false);
    }

    const sources = import.meta.glob<string>(
      ["../**/*.{ts,tsx}", "!../**/*.test.{ts,tsx}", "!../routeTree.gen.ts"],
      { query: "?raw", import: "default", eager: true },
    );
    expect(auditPinnedQueryKeysInSources(sources)).toEqual([]);
  });

  it("rejects unclassified, dynamic, constant-ref, and spread keys while ignoring comments in AST audit", () => {
    const baseFixtures = {
      "../features/auth/api.ts": `
        export const meKeys = {
          all: ["me"] as const,
          me: () => [...meKeys.all, "profile"] as const,
        };
      `,
      "../features/tenants/api.ts": `
        export const tenantKeys = {
          all: (tenant: string) => ["tenant", tenant] as const,
        };
      `,
    };

    expect(
      auditPinnedQueryKeysInSources({
        ...baseFixtures,
        "../features/demo/comments.ts": `
          // ["catalog", "unused"]
          /* queryKey: ["public", "unused"] */
          export const safe = 1;
        `,
      }),
    ).toEqual([]);

    const counterexamples: Array<[string, string, RegExp]> = [
      [
        "new literal under catalog",
        `export const q = { queryKey: ["catalog", "new"] };`,
        /unclassified catalog key/i,
      ],
      [
        "dynamic identifier under catalog",
        `export const q = (name: string) => ({ queryKey: ["catalog", name] });`,
        /unresolved\/dynamic/i,
      ],
      [
        "constant reference under public",
        `const BRAND = "branding"; export const q = { queryKey: ["public", BRAND] };`,
        /unresolved\/dynamic/i,
      ],
      [
        "spread key under meKeys.all",
        `export const q = { queryKey: [...meKeys.all, "new"] };`,
        /unclassified me key/i,
      ],
      [
        "dynamic 3rd segment under tenantKeys.all",
        `export const badKeys = { dyn: (t: string, k: string) => [...tenantKeys.all(t), k] };`,
        /unresolved\/dynamic/i,
      ],
      [
        "unresolved spread in key factory",
        `export const badKeys = { dyn: () => [...unknownPrefix, "detail"] };`,
        /unresolved spread/i,
      ],
    ];

    for (const [label, code, pattern] of counterexamples) {
      const violations = auditPinnedQueryKeysInSources({
        ...baseFixtures,
        "../features/demo/bad.ts": code,
      });
      expect(violations.length, `${label} must be flagged`).toBeGreaterThan(0);
      expect(violations.join("\n"), `${label} mismatch`).toMatch(pattern);
    }
  });
});

type KeySegment =
  | { kind: "literal"; value: string }
  | { kind: "dynamic"; text: string }
  | { kind: "unresolvedSpread"; text: string };

const ALLOWED_PUBLIC_KEYS = new Set(["branding", "signup-options"]);
const ALLOWED_CATALOG_SINGLETONS = new Set(["agents", "providers", "runtimes"]);
const ALLOWED_CATALOG_DEEP_PATTERNS = new Set([
  "catalog/runtimes/<dyn>/verifications",
  "catalog/agents/<dyn>/versions",
  "catalog/agents/<dyn>/resolution-preview",
  "catalog/agents/<dyn>/resolution-preview/<dyn>",
]);
const ALLOWED_ME_PATTERNS = new Set([
  "me",
  "me/profile",
  "me/notifications",
  "me/notifications/all",
  "me/notifications/unread",
  "me/sessions",
  "me/<dyn>/api-tokens",
  "me/<dyn>/model-keys/<dyn>",
  "me/<dyn>/model-keys/<dyn>/<dyn>",
  "me/<dyn>/model-key-models/<dyn>/<dyn>",
  "me/<dyn>/model-key-instances/<dyn>/<dyn>",
  "me/<dyn>/llm-usage/<dyn>",
  "me/<dyn>/llm-usage/<dyn>/overview/<dyn>",
  "me/<dyn>/llm-usage/<dyn>/requests/<dyn>/<dyn>",
]);

function unwrapTsExpr(expr: ts.Expression): ts.Expression {
  let cur = expr;
  while (
    ts.isAsExpression(cur) ||
    ts.isSatisfiesExpression(cur) ||
    ts.isParenthesizedExpression(cur)
  ) {
    cur = cur.expression;
  }
  return cur;
}

function returnExprOfFunction(fn: ts.ArrowFunction | ts.FunctionExpression): ts.Expression | null {
  if (!ts.isBlock(fn.body)) return fn.body;
  for (const stmt of fn.body.statements) {
    if (ts.isReturnStatement(stmt) && stmt.expression) return stmt.expression;
  }
  return null;
}

function formatKeyPattern(segments: readonly KeySegment[]): string {
  return segments
    .map((s) =>
      s.kind === "literal" ? s.value : s.kind === "dynamic" ? "<dyn>" : `<spread:${s.text}>`,
    )
    .join("/");
}

function auditPinnedQueryKeysInSources(sources: Record<string, string>): string[] {
  const parsedFiles = new Map<string, ts.SourceFile>();
  const keySymbols = new Map<string, ts.Expression>();
  const fileLocalArrays = new Map<string, ts.Expression>();

  for (const [file, code] of Object.entries(sources)) {
    const sf = ts.createSourceFile(
      file,
      code,
      ts.ScriptTarget.Latest,
      true,
      file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
    );
    parsedFiles.set(file, sf);

    const collectSymbols = (node: ts.Node) => {
      if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
        const init = unwrapTsExpr(node.initializer);
        if (/Keys$/.test(node.name.text) && ts.isObjectLiteralExpression(init)) {
          for (const prop of init.properties) {
            if (ts.isPropertyAssignment(prop) && ts.isIdentifier(prop.name)) {
              const val = unwrapTsExpr(prop.initializer);
              const targetExpr =
                ts.isArrowFunction(val) || ts.isFunctionExpression(val)
                  ? returnExprOfFunction(val)
                  : val;
              if (targetExpr) {
                keySymbols.set(`${node.name.text}.${prop.name.text}`, targetExpr);
              }
            }
          }
        } else if (/Key$/.test(node.name.text)) {
          const targetExpr =
            ts.isArrowFunction(init) || ts.isFunctionExpression(init)
              ? returnExprOfFunction(init)
              : init;
          if (targetExpr) {
            keySymbols.set(node.name.text, targetExpr);
          }
        } else if (ts.isArrayLiteralExpression(init)) {
          fileLocalArrays.set(`${file}::${node.name.text}`, init);
        }
      }
      ts.forEachChild(node, collectSymbols);
    };
    collectSymbols(sf);
  }

  const resolveSymbolRef = (
    expr: ts.Expression,
    currentFile: string,
  ): ts.Expression | undefined => {
    const unwrapped = unwrapTsExpr(expr);
    if (ts.isIdentifier(unwrapped)) {
      return (
        keySymbols.get(unwrapped.text) ?? fileLocalArrays.get(`${currentFile}::${unwrapped.text}`)
      );
    }
    if (
      ts.isPropertyAccessExpression(unwrapped) &&
      ts.isIdentifier(unwrapped.expression) &&
      ts.isIdentifier(unwrapped.name)
    ) {
      return keySymbols.get(`${unwrapped.expression.text}.${unwrapped.name.text}`);
    }
    if (ts.isCallExpression(unwrapped)) {
      return resolveSymbolRef(unwrapped.expression, currentFile);
    }
    return undefined;
  };

  const expandArrayExpr = (
    rawExpr: ts.Expression,
    currentFile: string,
    depth = 0,
  ): KeySegment[][] | null => {
    if (depth > 20) return null;
    const expr = unwrapTsExpr(rawExpr);
    if (ts.isConditionalExpression(expr)) {
      const t = expandArrayExpr(expr.whenTrue, currentFile, depth + 1);
      const f = expandArrayExpr(expr.whenFalse, currentFile, depth + 1);
      if (!t && !f) return null;
      return [...(t ?? []), ...(f ?? [])];
    }
    const resolved = resolveSymbolRef(expr, currentFile);
    if (resolved) {
      return expandArrayExpr(resolved, currentFile, depth + 1);
    }
    if (!ts.isArrayLiteralExpression(expr)) return null;

    let variants: KeySegment[][] = [[]];
    for (const el of expr.elements) {
      if (ts.isSpreadElement(el)) {
        const spreadExpanded = expandArrayExpr(el.expression, currentFile, depth + 1);
        if (spreadExpanded) {
          const next: KeySegment[][] = [];
          for (const base of variants) {
            for (const branch of spreadExpanded) {
              next.push([...base, ...branch]);
            }
          }
          variants = next;
        } else {
          variants = variants.map((base) => [
            ...base,
            { kind: "unresolvedSpread", text: el.expression.getText() },
          ]);
        }
        continue;
      }
      const item = unwrapTsExpr(el);
      if (ts.isStringLiteral(item) || ts.isNoSubstitutionTemplateLiteral(item)) {
        variants = variants.map((base) => [...base, { kind: "literal", value: item.text }]);
      } else if (ts.isConditionalExpression(item)) {
        const left = unwrapTsExpr(item.whenTrue);
        const right = unwrapTsExpr(item.whenFalse);
        const branchSeg = (b: ts.Expression): KeySegment =>
          ts.isStringLiteral(b) || ts.isNoSubstitutionTemplateLiteral(b)
            ? { kind: "literal", value: b.text }
            : { kind: "dynamic", text: b.getText() };
        const next: KeySegment[][] = [];
        for (const base of variants) {
          next.push([...base, branchSeg(left)], [...base, branchSeg(right)]);
        }
        variants = next;
      } else {
        variants = variants.map((base) => [...base, { kind: "dynamic", text: item.getText() }]);
      }
    }
    return variants;
  };

  const violations: string[] = [];

  const checkVariants = (
    location: string,
    variants: KeySegment[][],
    strictFactoryContext: boolean,
  ) => {
    for (const segs of variants) {
      if (segs.length === 0) continue;
      const first = segs[0]!;
      if (first.kind === "unresolvedSpread") {
        if (strictFactoryContext) {
          violations.push(`${location}: unresolved spread ...${first.text}`);
        }
        continue;
      }
      if (first.kind !== "literal") continue;

      const root = first.value;
      const pattern = formatKeyPattern(segs);

      if (root === "public") {
        const second = segs[1];
        if (segs.length !== 2 || !second) {
          violations.push(`${location}: unclassified public key [${pattern}]`);
        } else if (second.kind !== "literal") {
          violations.push(
            `${location}: unresolved/dynamic segment "${second.text}" under pinned prefix "public"`,
          );
        } else if (!ALLOWED_PUBLIC_KEYS.has(second.value)) {
          violations.push(`${location}: unclassified public key [${pattern}]`);
        }
        continue;
      }

      if (root === "catalog") {
        const second = segs[1];
        if (!second) {
          violations.push(`${location}: unclassified catalog key [${pattern}]`);
        } else if (second.kind !== "literal") {
          violations.push(
            `${location}: unresolved/dynamic segment "${second.text}" under pinned prefix "catalog"`,
          );
        } else if (segs.length === 2) {
          if (!ALLOWED_CATALOG_SINGLETONS.has(second.value)) {
            violations.push(`${location}: unclassified catalog key [${pattern}]`);
          }
        } else if (!ALLOWED_CATALOG_DEEP_PATTERNS.has(pattern)) {
          violations.push(`${location}: unclassified catalog key [${pattern}]`);
        }
        continue;
      }

      if (root === "me") {
        if (segs.length === 2 && segs[1]?.kind !== "literal") {
          violations.push(
            `${location}: unresolved/dynamic segment "${segs[1]?.kind === "dynamic" ? segs[1].text : ""}" under pinned prefix "me"`,
          );
        } else if (
          segs.length === 3 &&
          segs[1]?.kind === "literal" &&
          segs[1].value === "notifications" &&
          segs[2]?.kind !== "literal"
        ) {
          violations.push(
            `${location}: unresolved/dynamic segment "${segs[2]?.kind === "dynamic" ? segs[2].text : ""}" under pinned prefix "me/notifications"`,
          );
        } else if (!ALLOWED_ME_PATTERNS.has(pattern)) {
          violations.push(`${location}: unclassified me key [${pattern}]`);
        }
        continue;
      }

      if (root === "tenant" && segs.length === 3) {
        const third = segs[2]!;
        if (third.kind !== "literal") {
          violations.push(
            `${location}: unresolved/dynamic 3rd segment "${third.kind === "dynamic" ? third.text : third.text}" under tenant key could collide with pinned detail/projects`,
          );
        }
      }
    }
  };

  for (const [file, sf] of parsedFiles) {
    const lineOf = (n: ts.Node) => sf.getLineAndCharacterOfPosition(n.getStart(sf)).line + 1;
    const visit = (node: ts.Node) => {
      if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
        const init = unwrapTsExpr(node.initializer);
        if (/Keys$/.test(node.name.text) && ts.isObjectLiteralExpression(init)) {
          for (const prop of init.properties) {
            if (ts.isPropertyAssignment(prop) && ts.isIdentifier(prop.name)) {
              const val = unwrapTsExpr(prop.initializer);
              const targetExpr =
                ts.isArrowFunction(val) || ts.isFunctionExpression(val)
                  ? returnExprOfFunction(val)
                  : val;
              if (targetExpr) {
                const variants = expandArrayExpr(targetExpr, file);
                if (variants) {
                  checkVariants(
                    `${file}:${lineOf(prop)} (${node.name.text}.${prop.name.text})`,
                    variants,
                    true,
                  );
                }
              }
            }
          }
        } else if (/Key$/.test(node.name.text)) {
          const targetExpr =
            ts.isArrowFunction(init) || ts.isFunctionExpression(init)
              ? returnExprOfFunction(init)
              : init;
          if (targetExpr) {
            const variants = expandArrayExpr(targetExpr, file);
            if (variants) {
              checkVariants(`${file}:${lineOf(node)} (${node.name.text})`, variants, true);
            }
          }
        }
      }
      if (
        ts.isPropertyAssignment(node) &&
        ts.isIdentifier(node.name) &&
        node.name.text === "queryKey"
      ) {
        const variants = expandArrayExpr(node.initializer, file);
        if (variants) {
          checkVariants(`${file}:${lineOf(node)} (queryKey)`, variants, true);
        }
      }
      if (ts.isArrayLiteralExpression(node) && node.elements.length > 0) {
        const firstEl = unwrapTsExpr(node.elements[0]!);
        if (
          (ts.isStringLiteral(firstEl) || ts.isNoSubstitutionTemplateLiteral(firstEl)) &&
          (firstEl.text === "public" || firstEl.text === "catalog")
        ) {
          const variants = expandArrayExpr(node, file);
          if (variants) {
            checkVariants(`${file}:${lineOf(node)} (array)`, variants, false);
          }
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }

  return violations;
}
