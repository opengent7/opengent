import { createClient, OpenGentApiError } from "@opengent/sdk";
import {
  type InvalidateQueryFilters,
  onlineManager,
  type QueryKey,
  QueryObserver,
} from "@tanstack/react-query";
import ts from "typescript";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { readRawSources } from "~/test/rawSources";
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
  boundedStructuralSharing,
  createQueryClient,
  ensureRouteQueryData,
  isConnectivityError,
  isPinnedSingletonKey,
  isPinnedTenantKey,
  keepPreviousPage,
  LIST_QUERY_GC_TIME_MS,
  MAX_PINNED_TENANT_QUERIES,
  queryRetryDelay,
  setQueryClientActiveTenant,
  shouldRetry,
  STRUCTURAL_SHARING_MAX_ITEMS,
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
  runtimeVerificationsPageQuery,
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
import { platformTenantSearchQuery, tenantKeys, tenantProjectsQuery } from "~/features/tenants/api";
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
    expect(runtimeVerificationsPageQuery("1.0.0", "c1").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(tenantProjectsQuery("acme").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(myProjectInstancesQuery("acme", "prj_1", "usr_1").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
  });

  it("bounds structuralSharing for large arrays and { items } payloads while preserving small payload stability", () => {
    const smallObjA = { user: { id: "u1", name: "Alice" }, unread: 2 };
    const smallObjB = { user: { id: "u1", name: "Alice" }, unread: 2 };
    expect(boundedStructuralSharing(smallObjA, smallObjB)).toBe(smallObjA);

    const exactLimitArrA = Array.from({ length: STRUCTURAL_SHARING_MAX_ITEMS }, (_, i) => ({
      id: i,
    }));
    const exactLimitArrB = Array.from({ length: STRUCTURAL_SHARING_MAX_ITEMS }, (_, i) => ({
      id: i,
    }));
    expect(boundedStructuralSharing(exactLimitArrA, exactLimitArrB)).toBe(exactLimitArrA);

    const exactLimitItemsA = {
      items: Array.from({ length: STRUCTURAL_SHARING_MAX_ITEMS }, (_, i) => ({ id: i })),
      next_page_token: "",
    };
    const exactLimitItemsB = {
      items: Array.from({ length: STRUCTURAL_SHARING_MAX_ITEMS }, (_, i) => ({ id: i })),
      next_page_token: "",
    };
    expect(boundedStructuralSharing(exactLimitItemsA, exactLimitItemsB)).toBe(exactLimitItemsA);

    const overLimitArrA = Array.from({ length: STRUCTURAL_SHARING_MAX_ITEMS + 1 }, (_, i) => ({
      id: i,
    }));
    const overLimitArrB = Array.from({ length: STRUCTURAL_SHARING_MAX_ITEMS + 1 }, (_, i) => ({
      id: i,
    }));
    expect(boundedStructuralSharing(overLimitArrA, overLimitArrB)).toBe(overLimitArrB);

    const overLimitItemsA = {
      items: Array.from({ length: STRUCTURAL_SHARING_MAX_ITEMS + 1 }, (_, i) => ({ id: i })),
    };
    const overLimitItemsB = {
      items: Array.from({ length: STRUCTURAL_SHARING_MAX_ITEMS + 1 }, (_, i) => ({ id: i })),
    };
    expect(boundedStructuralSharing(overLimitItemsA, overLimitItemsB)).toBe(overLimitItemsB);

    const hugeItemsA = { items: Array.from({ length: 10_000 }, (_, i) => ({ id: i })) };
    const hugeItemsB = { items: Array.from({ length: 10_000 }, (_, i) => ({ id: i })) };
    expect(boundedStructuralSharing(hugeItemsA, hugeItemsB)).toBe(hugeItemsB);

    const shrunk = { items: [{ id: 0 }, { id: 1 }] };
    expect(boundedStructuralSharing(hugeItemsA, shrunk)).toBe(shrunk);
    expect(boundedStructuralSharing(shrunk, hugeItemsA)).toBe(hugeItemsA);
    expect(boundedStructuralSharing(hugeItemsA, hugeItemsA)).toBe(hugeItemsA);
    expect(boundedStructuralSharing(null, overLimitArrB)).toBe(overLimitArrB);
    expect(boundedStructuralSharing(overLimitArrA, null)).toBeNull();
    expect(boundedStructuralSharing(undefined, "ok")).toBe("ok");

    const qc = createQueryClient();
    const smallKey = ["me"] as const;
    qc.setQueryData(smallKey, smallObjA);
    qc.setQueryData(smallKey, { user: { id: "u1", name: "Alice" }, unread: 2 });
    expect(qc.getQueryData(smallKey)).toBe(smallObjA);

    const largeKey = ["tenant", "acme", "instances", "list"] as const;
    qc.setQueryData(largeKey, overLimitItemsA);
    qc.setQueryData(largeKey, overLimitItemsB);
    expect(qc.getQueryData(largeKey)).toBe(overLimitItemsB);
    qc.clear();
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
    onlineManager.setOnline(true);
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("keeps browser-mode QueryObserver polling alive across offline rerenders and long offline pauses", async () => {
    vi.useFakeTimers();
    const qc = createQueryClient();
    qc.mount();
    let calls = 0;
    const options = {
      queryKey: ["tenant", "acme", "live-poller"] as const,
      queryFn: async () => {
        calls += 1;
        return { tick: calls };
      },
      staleTime: 15_000,
      refetchInterval: (q: {
        state: {
          status: "pending" | "error" | "success";
          fetchStatus?: "fetching" | "paused" | "idle";
        };
      }) => backoffPollInterval(3_000, q),
    };
    const observer = new QueryObserver(qc, options);
    const unsub = observer.subscribe(() => undefined);

    await vi.advanceTimersByTimeAsync(50);
    expect(calls).toBe(1);

    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    window.dispatchEvent(new Event("offline"));
    await vi.advanceTimersByTimeAsync(1_000);
    observer.setOptions({ ...options });
    await vi.advanceTimersByTimeAsync(1_000);
    observer.setOptions({ ...options });
    expect(calls).toBe(1);

    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    window.dispatchEvent(new Event("online"));
    const callsBeforeShortReconnect = calls;
    await vi.advanceTimersByTimeAsync(7_000);
    expect(calls - callsBeforeShortReconnect).toBeGreaterThanOrEqual(2);

    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    window.dispatchEvent(new Event("offline"));
    const callsAtLongOfflineStart = calls;
    await vi.advanceTimersByTimeAsync(600_000);
    expect(calls).toBe(callsAtLongOfflineStart);
    expect(observer.getCurrentResult().fetchStatus).toBe("paused");

    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    window.dispatchEvent(new Event("online"));
    await vi.advanceTimersByTimeAsync(7_000);
    expect(calls - callsAtLongOfflineStart).toBeGreaterThanOrEqual(2);

    unsub();
    qc.unmount();
    qc.clear();
  });

  it("prevents blanket reconnect thundering herd on stale static queries while resuming paused pollers", async () => {
    vi.useFakeTimers();
    const qc = createQueryClient();
    qc.mount();
    let staticCalls = 0;
    let pollerCalls = 0;

    const unsubs: Array<() => void> = [];
    for (let i = 0; i < 20; i += 1) {
      const obs = new QueryObserver(qc, {
        queryKey: ["tenant", "acme", "static-dashboard", i],
        queryFn: async () => {
          staticCalls += 1;
          return i;
        },
        staleTime: 15_000,
      });
      unsubs.push(obs.subscribe(() => undefined));
    }

    const pollObs = new QueryObserver(qc, {
      queryKey: ["tenant", "acme", "dashboard-poller"],
      queryFn: async () => {
        pollerCalls += 1;
        return pollerCalls;
      },
      staleTime: 15_000,
      refetchInterval: (q) => backoffPollInterval(10_000, q),
    });
    unsubs.push(pollObs.subscribe(() => undefined));

    await vi.advanceTimersByTimeAsync(50);
    expect(staticCalls).toBe(20);
    expect(pollerCalls).toBe(1);

    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    window.dispatchEvent(new Event("offline"));
    await vi.advanceTimersByTimeAsync(17_000);
    expect(staticCalls).toBe(20);
    expect(pollerCalls).toBe(1);
    expect(pollObs.getCurrentResult().fetchStatus).toBe("paused");

    staticCalls = 0;
    pollerCalls = 0;
    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    window.dispatchEvent(new Event("online"));
    await vi.advanceTimersByTimeAsync(200);

    expect(staticCalls).toBe(0);
    expect(pollerCalls).toBe(1);

    unsubs.forEach((u) => u());
    qc.unmount();
    qc.clear();
  });

  it("classifies connectivity errors accurately and recovers only connectivity-dropped static queries on reconnect", async () => {
    const errorMatrix: Array<[string, unknown, boolean]> = [
      ["Chrome TypeError", new TypeError("Failed to fetch"), true],
      ["Safari TypeError", new TypeError("Load failed"), true],
      ["TimeoutError", new DOMException("Request timed out", "TimeoutError"), true],
      ["AbortError", new DOMException("Aborted", "AbortError"), true],
      ["network message Error", new Error("network offline"), true],
      ["403 OpenGentApiError", new OpenGentApiError(403, "PERMISSION_DENIED", "denied"), false],
      ["404 OpenGentApiError", new OpenGentApiError(404, "NOT_FOUND", "missing"), false],
      ["500 OpenGentApiError", new OpenGentApiError(500, "INTERNAL", "boom"), false],
      ["503 OpenGentApiError", new OpenGentApiError(503, "UNAVAILABLE", "down"), false],
      ["generic app Error", new Error("Unexpected payload schema"), false],
      ["null", null, false],
      ["undefined", undefined, false],
    ];
    for (const [label, err, expected] of errorMatrix) {
      expect(isConnectivityError(err), label).toBe(expected);
    }

    vi.useFakeTimers();
    const qc = createQueryClient();
    qc.mount();

    let healthyCalls = 0;
    const healthyObs = new QueryObserver(qc, {
      queryKey: ["tenant", "acme", "healthy-static"],
      queryFn: async () => {
        healthyCalls += 1;
        return "ok";
      },
      staleTime: 15_000,
    });

    let droppedCalls = 0;
    let rejectDropped!: (err: unknown) => void;
    const droppedObs = new QueryObserver(qc, {
      queryKey: ["tenant", "acme", "dropped-static"],
      queryFn: () => {
        droppedCalls += 1;
        if (droppedCalls === 1) {
          return new Promise<string>((_resolve, reject) => {
            rejectDropped = reject;
          });
        }
        return Promise.resolve("recovered");
      },
      staleTime: 60_000,
    });

    let forbiddenCalls = 0;
    const forbiddenObs = new QueryObserver(qc, {
      queryKey: ["tenant", "acme", "forbidden-static"],
      queryFn: async () => {
        forbiddenCalls += 1;
        throw new OpenGentApiError(403, "PERMISSION_DENIED", "denied");
      },
    });

    let notFoundCalls = 0;
    const notFoundObs = new QueryObserver(qc, {
      queryKey: ["tenant", "acme", "not-found-static"],
      queryFn: async () => {
        notFoundCalls += 1;
        throw new OpenGentApiError(404, "NOT_FOUND", "missing");
      },
    });

    let pollerCalls = 0;
    const pollerObs = new QueryObserver(qc, {
      queryKey: ["tenant", "acme", "reconnect-poller"],
      queryFn: async () => {
        pollerCalls += 1;
        return pollerCalls;
      },
      staleTime: 15_000,
      refetchInterval: (q) => backoffPollInterval(10_000, q),
    });

    const unsubs = [
      healthyObs.subscribe(() => undefined),
      droppedObs.subscribe(() => undefined),
      forbiddenObs.subscribe(() => undefined),
      notFoundObs.subscribe(() => undefined),
      pollerObs.subscribe(() => undefined),
    ];

    await vi.advanceTimersByTimeAsync(50);
    expect(healthyCalls).toBe(1);
    expect(droppedCalls).toBe(1);
    expect(forbiddenCalls).toBe(1);
    expect(notFoundCalls).toBe(1);
    expect(pollerCalls).toBe(1);

    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    window.dispatchEvent(new Event("offline"));
    rejectDropped(new TypeError("Failed to fetch"));
    await vi.advanceTimersByTimeAsync(17_000);

    expect(droppedObs.getCurrentResult().status).toBe("error");
    expect(droppedObs.getCurrentResult().fetchStatus).toBe("idle");
    expect(pollerObs.getCurrentResult().fetchStatus).toBe("paused");

    healthyCalls = 0;
    forbiddenCalls = 0;
    notFoundCalls = 0;
    pollerCalls = 0;

    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    window.dispatchEvent(new Event("online"));
    await vi.advanceTimersByTimeAsync(200);

    expect(healthyCalls).toBe(0);
    expect(forbiddenCalls).toBe(0);
    expect(notFoundCalls).toBe(0);
    expect(pollerCalls).toBe(1);
    expect(droppedCalls).toBe(2);
    expect(droppedObs.getCurrentResult().status).toBe("success");
    expect(droppedObs.getCurrentResult().data).toBe("recovered");

    unsubs.forEach((u) => u());
    qc.unmount();
    qc.clear();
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
    qc.unmount();
    qc.clear();
  });

  it("blocks remount retries, repeat prefetches, and ensureRouteQueryData during 429 Retry-After cooldown and recovers after expiry", async () => {
    vi.useFakeTimers();
    const qc = createQueryClient();
    const rateLimited = new OpenGentApiError(429, "RATE_LIMITED", "slow down", {
      retry_after_seconds: 60,
    });

    let calls = 0;
    const key = ["tenant", "acme", "cooldown-remount"] as const;
    const queryFn = vi.fn(async () => {
      calls += 1;
      if (calls === 1) throw rateLimited;
      return "recovered";
    });

    await qc.prefetchQuery({ queryKey: key, queryFn });
    expect(calls).toBe(1);
    expect(qc.getQueryState(key)?.status).toBe("error");

    await vi.advanceTimersByTimeAsync(2);
    const obs1 = new QueryObserver(qc, { queryKey: key, queryFn });
    const unsub1 = obs1.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(50);
    expect(calls).toBe(1);
    expect(obs1.getCurrentResult().status).toBe("error");
    unsub1();

    await qc.prefetchQuery({ queryKey: key, queryFn });
    expect(calls).toBe(1);

    await expect(ensureRouteQueryData(qc, { queryKey: key, queryFn })).rejects.toBe(rateLimited);
    expect(calls).toBe(1);

    const infKey = ["tenant", "acme", "cooldown-infinite"] as const;
    let infCalls = 0;
    const infQueryFn = vi.fn(async () => {
      infCalls += 1;
      throw rateLimited;
    });
    await qc.prefetchInfiniteQuery({
      queryKey: infKey,
      queryFn: infQueryFn,
      initialPageParam: undefined as string | undefined,
    });
    expect(infCalls).toBe(1);
    await qc.prefetchInfiniteQuery({
      queryKey: infKey,
      queryFn: infQueryFn,
      initialPageParam: undefined as string | undefined,
    });
    expect(infCalls).toBe(1);

    await vi.advanceTimersByTimeAsync(60_000);
    const obs2 = new QueryObserver(qc, { queryKey: key, queryFn });
    const unsub2 = obs2.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(50);
    expect(calls).toBe(2);
    expect(obs2.getCurrentResult().status).toBe("success");
    expect(obs2.getCurrentResult().data).toBe("recovered");
    unsub2();

    let serverErrCalls = 0;
    const errKey = ["tenant", "acme", "non-429-remount"] as const;
    const errQueryFn = vi.fn(async () => {
      serverErrCalls += 1;
      if (serverErrCalls === 1) throw new OpenGentApiError(500, "INTERNAL", "boom");
      return "ok-after-500";
    });
    await qc.prefetchQuery({ queryKey: errKey, queryFn: errQueryFn, retry: false });
    expect(serverErrCalls).toBe(1);
    const obsErr = new QueryObserver(qc, { queryKey: errKey, queryFn: errQueryFn });
    const unsubErr = obsErr.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(50);
    expect(serverErrCalls).toBe(2);
    expect(obsErr.getCurrentResult().data).toBe("ok-after-500");
    unsubErr();

    let staleCalls = 0;
    const staleKey = ["tenant", "acme", "stale-429-remount"] as const;
    const staleQueryFn = vi.fn(async () => {
      staleCalls += 1;
      if (staleCalls === 1) return "v1";
      if (staleCalls === 2) throw rateLimited;
      return "v2";
    });
    await qc.fetchQuery({ queryKey: staleKey, queryFn: staleQueryFn, staleTime: 1_000 });
    await vi.advanceTimersByTimeAsync(2_000);
    await qc.prefetchQuery({ queryKey: staleKey, queryFn: staleQueryFn, staleTime: 1_000 });
    expect(staleCalls).toBe(2);
    const staleObs1 = new QueryObserver(qc, {
      queryKey: staleKey,
      queryFn: staleQueryFn,
      staleTime: 1_000,
    });
    const unsubStale1 = staleObs1.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(50);
    expect(staleCalls).toBe(2);
    unsubStale1();

    await vi.advanceTimersByTimeAsync(60_000);
    const staleObs2 = new QueryObserver(qc, {
      queryKey: staleKey,
      queryFn: staleQueryFn,
      staleTime: 1_000,
    });
    const unsubStale2 = staleObs2.subscribe(() => undefined);
    await vi.advanceTimersByTimeAsync(50);
    expect(staleCalls).toBe(3);
    expect(staleObs2.getCurrentResult().data).toBe("v2");
    unsubStale2();

    qc.unmount();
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
      ["runtimeVerificationsPageQuery", runtimeVerificationsPageQuery("1.0.0", "c1").queryKey],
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

    const sources = readRawSources(import.meta.url, {
      dir: "..",
      extensions: [".ts", ".tsx"],
      exclude: (rel) => /\.test\.tsx?$/.test(rel) || rel === "../routeTree.gen.ts",
    });
    expect(auditPinnedQueryKeysInSources(sources)).toEqual([]);
  });

  it("validates the complete AST boundary matrix across const roots, helper functions, conditional spreads, slash segments, and comments", () => {
    const baseFixtures = {
      "../features/auth/api.ts": `
        export const meKeys = {
          all: ["me"] as const,
          me: () => [...meKeys.all, "profile"] as const,
          notifications: () => [...meKeys.all, "notifications"] as const,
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
        "../features/demo/valid.ts": `
          // ["catalog", "unused"]
          /* queryKey: ["public", "unused"] */
          const PUBLIC_ROOT = "public";
          export function makeProfileKey() {
            return [...meKeys.all, "profile"] as const;
          }
          export const makeBrandingKey = function () {
            return [PUBLIC_ROOT, "branding"] as const satisfies readonly string[];
          };
          export const validKeys = {
            notif(unread: boolean) {
              return [...meKeys.notifications(), ...(unread ? ["unread"] : ["all"])] as const;
            },
            agents: () => [\`catalog\`, \`agents\`] as const,
          };
        `,
      }),
    ).toEqual([]);

    const counterexamples: Array<[string, string, RegExp]> = [
      [
        "file-local const root resolving to catalog even with inner shadowing const",
        `const ROOT = "catalog"; function other() { const ROOT = "ignored"; return ROOT; } export const q = { queryKey: [ROOT, "new"] };`,
        /unclassified catalog key/i,
      ],
      [
        "function-local const root resolving to catalog",
        `export function make() { const ROOT = "catalog"; return { queryKey: [ROOT, "new"] }; }`,
        /unclassified catalog key/i,
      ],
      [
        "mutable let root is treated as dynamic rather than literal",
        `let ROOT = "catalog"; export const q = { queryKey: [ROOT, "agents"] };`,
        /unresolved\/dynamic root/i,
      ],
      [
        "parameter shadowing top-level const root is treated as dynamic",
        `const ROOT = "catalog"; export const q = (ROOT: string) => ({ queryKey: [ROOT, "agents"] });`,
        /unresolved\/dynamic root/i,
      ],
      [
        "dynamic root identifier in queryKey",
        `export const q = (root: string) => ({ queryKey: [root, "agents"] });`,
        /unresolved\/dynamic root/i,
      ],
      [
        "template literal with substitution as root",
        "export const q = (v: string) => ({ queryKey: [`catalog-${v}`, 'agents'] });",
        /unresolved\/dynamic root/i,
      ],
      [
        "template literal with substitution under catalog",
        "export const q = (v: string) => ({ queryKey: ['catalog', `agents-${v}`] });",
        /unresolved\/dynamic/i,
      ],
      [
        "no-substitution template literals under catalog",
        "export const q = { queryKey: [`catalog`, `new`] };",
        /unclassified catalog key/i,
      ],
      [
        "new literal under catalog with as const and satisfies",
        `export const q = { queryKey: ["catalog", "new"] as const satisfies readonly string[] };`,
        /unclassified catalog key/i,
      ],
      [
        "dynamic identifier under catalog",
        `export const q = (name: string) => ({ queryKey: ["catalog", name] });`,
        /unresolved\/dynamic/i,
      ],
      [
        "unresolved external constant reference under public",
        `declare const BRAND: string; export const q = { queryKey: ["public", BRAND] };`,
        /unresolved\/dynamic/i,
      ],
      [
        "file-local const resolving to disallowed public key",
        `const OTHER = "other"; export const q = { queryKey: ["public", OTHER] };`,
        /unclassified public key/i,
      ],
      [
        "spread key under meKeys.all",
        `export const q = { queryKey: [...meKeys.all, "new"] };`,
        /unclassified me key/i,
      ],
      [
        "FunctionDeclaration helper returning unclassified me key",
        `function makeKey() { return [...meKeys.all, "new"] as const; }`,
        /unclassified me key/i,
      ],
      [
        "arbitrary non-*Key FunctionDeclaration spreading meKeys.all",
        `function buildNotifications() { return [...meKeys.all, "new"] as const; }`,
        /unclassified me key/i,
      ],
      [
        "FunctionExpression helper returning unclassified catalog key",
        `const makeExprKey = function () { return ["catalog", "new"] as const; };`,
        /unclassified catalog key/i,
      ],
      [
        "MethodDeclaration inside *Keys returning unclassified public key",
        `export const badKeys = { make() { return ["public", "extra"] as const; } };`,
        /unclassified public key/i,
      ],
      [
        "multi-return FunctionDeclaration with one invalid branch",
        `function branchKey(flag: boolean) { if (flag) return ["catalog", "agents"] as const; return ["catalog", "bad"] as const; }`,
        /unclassified catalog key/i,
      ],
      [
        "multi-return FunctionDeclaration with one unresolvable branch",
        `function branchKey(flag: boolean, dynamicTail: string[]) { if (flag) return ["catalog", "agents"] as const; return dynamicTail; }`,
        /unresolved spread/i,
      ],
      [
        "conditional spread with one unresolvable branch under catalog",
        `export const q = (tail: string[]) => ({ queryKey: ["catalog", ...(tail.length ? tail : ["agents"])] });`,
        /unresolved/i,
      ],
      [
        "slash inside literal segment does not collide with me/notifications/all",
        `export const q = { queryKey: ["me", "notifications/all"] };`,
        /unclassified me key/i,
      ],
      [
        "dynamic 3rd segment under tenantKeys.all",
        `export const badKeys = { dyn: (t: string, k: string) => [...tenantKeys.all(t), k] };`,
        /unresolved\/dynamic/i,
      ],
      [
        "non-literal spread under tenantKeys.all",
        `export const badKeys = { dyn: (t: string, extra: string[]) => [...tenantKeys.all(t), ...extra] };`,
        /unresolved/i,
      ],
      [
        "unresolved spread at root in key factory",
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

type SegmentPattern = string | "*";

const ALLOWED_PUBLIC_KEYS = new Set(["branding", "signup-options"]);
const ALLOWED_CATALOG_SINGLETONS = new Set(["agents", "providers", "runtimes"]);
const ALLOWED_CATALOG_DEEP_PATTERNS: ReadonlyArray<readonly SegmentPattern[]> = [
  ["catalog", "runtimes", "*", "verifications"],
  ["catalog", "runtimes", "*", "verifications", "page", "*"],
  ["catalog", "agents", "*", "versions"],
  ["catalog", "agents", "*", "resolution-preview"],
  ["catalog", "agents", "*", "resolution-preview", "*"],
];
const ALLOWED_ME_PATTERNS: ReadonlyArray<readonly SegmentPattern[]> = [
  ["me"],
  ["me", "profile"],
  ["me", "notifications"],
  ["me", "notifications", "all"],
  ["me", "notifications", "unread"],
  ["me", "sessions"],
  ["me", "*", "api-tokens"],
  ["me", "*", "model-keys", "*"],
  ["me", "*", "model-keys", "*", "*"],
  ["me", "*", "model-key-models", "*", "*"],
  ["me", "*", "model-key-instances", "*", "*"],
  ["me", "*", "llm-usage", "*"],
  ["me", "*", "llm-usage", "*", "overview", "*"],
  ["me", "*", "llm-usage", "*", "requests", "*", "*"],
];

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

function returnExprsOfFunction(
  fn: ts.ArrowFunction | ts.FunctionExpression | ts.FunctionDeclaration | ts.MethodDeclaration,
): ts.Expression[] {
  if (!fn.body) return [];
  if (!ts.isBlock(fn.body)) return [fn.body];
  const returns: ts.Expression[] = [];
  const collect = (node: ts.Node) => {
    if (node !== fn && ts.isFunctionLike(node)) return;
    if (ts.isReturnStatement(node) && node.expression) {
      returns.push(node.expression);
    }
    ts.forEachChild(node, collect);
  };
  collect(fn.body);
  return returns;
}

function bindingContainsIdent(name: ts.BindingName, ident: string): boolean {
  if (ts.isIdentifier(name)) return name.text === ident;
  for (const el of name.elements) {
    if (ts.isBindingElement(el) && bindingContainsIdent(el.name, ident)) return true;
  }
  return false;
}

function lookupLexicalBinding(
  identNode: ts.Identifier,
): ts.Expression | ts.FunctionDeclaration | null | undefined {
  const ident = identNode.text;
  let cur: ts.Node | undefined = identNode.parent;
  while (cur) {
    if (ts.isFunctionLike(cur)) {
      for (const param of cur.parameters) {
        if (bindingContainsIdent(param.name, ident)) return null;
      }
      if (
        (ts.isFunctionExpression(cur) || ts.isFunctionDeclaration(cur)) &&
        cur.name?.text === ident
      ) {
        return ts.isFunctionDeclaration(cur) ? cur : null;
      }
    }
    if (ts.isCatchClause(cur) && cur.variableDeclaration) {
      if (bindingContainsIdent(cur.variableDeclaration.name, ident)) return null;
    }
    if (
      (ts.isForStatement(cur) || ts.isForOfStatement(cur) || ts.isForInStatement(cur)) &&
      cur.initializer &&
      ts.isVariableDeclarationList(cur.initializer)
    ) {
      for (const decl of cur.initializer.declarations) {
        if (bindingContainsIdent(decl.name, ident)) return null;
      }
    }
    if (
      ts.isBlock(cur) ||
      ts.isSourceFile(cur) ||
      ts.isModuleBlock(cur) ||
      ts.isCaseClause(cur) ||
      ts.isDefaultClause(cur)
    ) {
      for (const stmt of cur.statements) {
        if (ts.isFunctionDeclaration(stmt) && stmt.name?.text === ident) {
          return stmt;
        }
        if (ts.isVariableStatement(stmt)) {
          const isConst = (stmt.declarationList.flags & ts.NodeFlags.Const) !== 0;
          for (const decl of stmt.declarationList.declarations) {
            if (!bindingContainsIdent(decl.name, ident)) continue;
            if (
              isConst &&
              ts.isIdentifier(decl.name) &&
              decl.initializer &&
              !(identNode.pos >= decl.initializer.pos && identNode.end <= decl.initializer.end)
            ) {
              return decl.initializer;
            }
            return null;
          }
        }
      }
    }
    cur = cur.parent;
  }
  return undefined;
}

function matchesSegmentPattern(
  segs: readonly KeySegment[],
  pattern: readonly SegmentPattern[],
): boolean {
  if (segs.length !== pattern.length) return false;
  for (let i = 0; i < pattern.length; i += 1) {
    const expected = pattern[i]!;
    const actual = segs[i]!;
    if (actual.kind === "unresolvedSpread") return false;
    if (expected === "*") {
      if (actual.kind !== "dynamic" && actual.kind !== "literal") return false;
    } else if (actual.kind !== "literal" || actual.value !== expected) {
      return false;
    }
  }
  return true;
}

function matchesAnyPattern(
  segs: readonly KeySegment[],
  patterns: ReadonlyArray<readonly SegmentPattern[]>,
): boolean {
  return patterns.some((pattern) => matchesSegmentPattern(segs, pattern));
}

function formatKeySegments(segments: readonly KeySegment[]): string {
  return JSON.stringify(
    segments.map((s) =>
      s.kind === "literal" ? s.value : s.kind === "dynamic" ? `<dyn:${s.text}>` : `<...${s.text}>`,
    ),
  );
}

function auditPinnedQueryKeysInSources(sources: Record<string, string>): string[] {
  const parsedFiles = new Map<string, ts.SourceFile>();
  const keySymbols = new Map<string, ts.Expression[]>();

  const exprsFromCallableOrValue = (expr: ts.Expression): ts.Expression[] => {
    const val = unwrapTsExpr(expr);
    if (ts.isArrowFunction(val) || ts.isFunctionExpression(val)) {
      return returnExprsOfFunction(val);
    }
    return [val];
  };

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
      if (ts.isFunctionDeclaration(node) && node.name && /Key$/.test(node.name.text)) {
        const returns = returnExprsOfFunction(node);
        if (returns.length > 0) {
          keySymbols.set(node.name.text, returns);
        }
      }
      if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
        const init = unwrapTsExpr(node.initializer);
        if (/Keys$/.test(node.name.text) && ts.isObjectLiteralExpression(init)) {
          for (const prop of init.properties) {
            if (ts.isPropertyAssignment(prop) && ts.isIdentifier(prop.name)) {
              const exprs = exprsFromCallableOrValue(prop.initializer);
              if (exprs.length > 0) {
                keySymbols.set(`${node.name.text}.${prop.name.text}`, exprs);
              }
            } else if (ts.isMethodDeclaration(prop) && ts.isIdentifier(prop.name)) {
              const exprs = returnExprsOfFunction(prop);
              if (exprs.length > 0) {
                keySymbols.set(`${node.name.text}.${prop.name.text}`, exprs);
              }
            }
          }
        } else if (/Key$/.test(node.name.text)) {
          const exprs = exprsFromCallableOrValue(init);
          if (exprs.length > 0) {
            keySymbols.set(node.name.text, exprs);
          }
        }
      }
      ts.forEachChild(node, collectSymbols);
    };
    collectSymbols(sf);
  }

  const resolveConstString = (rawExpr: ts.Expression, depth = 0): string | undefined => {
    if (depth > 8) return undefined;
    const expr = unwrapTsExpr(rawExpr);
    if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) {
      return expr.text;
    }
    if (ts.isBinaryExpression(expr) && expr.operatorToken.kind === ts.SyntaxKind.PlusToken) {
      const left = resolveConstString(expr.left, depth + 1);
      const right = resolveConstString(expr.right, depth + 1);
      if (left !== undefined && right !== undefined) return left + right;
      return undefined;
    }
    if (ts.isIdentifier(expr)) {
      const bound = lookupLexicalBinding(expr);
      if (bound && !ts.isFunctionDeclaration(bound)) {
        return resolveConstString(bound, depth + 1);
      }
    }
    return undefined;
  };

  const resolveSymbolRef = (expr: ts.Expression): ts.Expression[] | undefined => {
    const unwrapped = unwrapTsExpr(expr);
    if (ts.isIdentifier(unwrapped)) {
      const bound = lookupLexicalBinding(unwrapped);
      if (bound === null) return undefined;
      if (bound !== undefined) {
        return ts.isFunctionDeclaration(bound)
          ? returnExprsOfFunction(bound)
          : exprsFromCallableOrValue(bound);
      }
      return keySymbols.get(unwrapped.text);
    }
    if (
      ts.isPropertyAccessExpression(unwrapped) &&
      ts.isIdentifier(unwrapped.expression) &&
      ts.isIdentifier(unwrapped.name)
    ) {
      return keySymbols.get(`${unwrapped.expression.text}.${unwrapped.name.text}`);
    }
    if (ts.isCallExpression(unwrapped)) {
      return resolveSymbolRef(unwrapped.expression);
    }
    return undefined;
  };

  const expandElement = (rawExpr: ts.Expression, depth = 0): KeySegment[] => {
    if (depth > 8) return [{ kind: "dynamic", text: rawExpr.getText() }];
    const item = unwrapTsExpr(rawExpr);
    const resolvedStr = resolveConstString(item);
    if (resolvedStr !== undefined) {
      return [{ kind: "literal", value: resolvedStr }];
    }
    if (ts.isConditionalExpression(item)) {
      return [
        ...expandElement(item.whenTrue, depth + 1),
        ...expandElement(item.whenFalse, depth + 1),
      ];
    }
    return [{ kind: "dynamic", text: item.getText() }];
  };

  const expandExprList = (
    targets: readonly ts.Expression[],
    depth: number,
  ): KeySegment[][] | null => {
    const expanded = targets.map((target) => ({
      target,
      variants: expandArrayExpr(target, depth),
    }));
    const anyResolved = expanded.some((item) => item.variants !== null);
    if (!anyResolved) return null;
    const out: KeySegment[][] = [];
    for (const item of expanded) {
      if (item.variants) {
        out.push(...item.variants);
      } else {
        out.push([{ kind: "unresolvedSpread", text: item.target.getText() }]);
      }
    }
    return out;
  };

  const expandArrayExpr = (rawExpr: ts.Expression, depth = 0): KeySegment[][] | null => {
    if (depth > 20) return null;
    const expr = unwrapTsExpr(rawExpr);
    if (ts.isConditionalExpression(expr)) {
      const t = expandArrayExpr(expr.whenTrue, depth + 1);
      const f = expandArrayExpr(expr.whenFalse, depth + 1);
      if (!t && !f) return null;
      return [
        ...(t ?? [[{ kind: "unresolvedSpread", text: expr.whenTrue.getText() }]]),
        ...(f ?? [[{ kind: "unresolvedSpread", text: expr.whenFalse.getText() }]]),
      ];
    }
    const resolvedList = resolveSymbolRef(expr);
    if (resolvedList) {
      return expandExprList(resolvedList, depth + 1);
    }
    if (!ts.isArrayLiteralExpression(expr)) return null;

    let variants: KeySegment[][] = [[]];
    for (const el of expr.elements) {
      if (ts.isSpreadElement(el)) {
        const spreadExpanded = expandArrayExpr(el.expression, depth + 1);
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
      const elementOptions = expandElement(el);
      const next: KeySegment[][] = [];
      for (const base of variants) {
        for (const opt of elementOptions) {
          next.push([...base, opt]);
        }
      }
      variants = next;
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
      if (first.kind !== "literal") {
        if (strictFactoryContext) {
          violations.push(
            `${location}: unresolved/dynamic root "${first.text}" in ${formatKeySegments(segs)}`,
          );
        }
        continue;
      }

      const root = first.value;
      const formatted = formatKeySegments(segs);
      const unresolvedSpread = segs.find((s) => s.kind === "unresolvedSpread");

      if (root === "public") {
        if (unresolvedSpread) {
          violations.push(
            `${location}: unresolved spread ...${unresolvedSpread.text} under pinned prefix "public"`,
          );
          continue;
        }
        const second = segs[1];
        if (segs.length !== 2 || !second) {
          violations.push(`${location}: unclassified public key ${formatted}`);
        } else if (second.kind !== "literal") {
          violations.push(
            `${location}: unresolved/dynamic segment "${second.text}" under pinned prefix "public"`,
          );
        } else if (!ALLOWED_PUBLIC_KEYS.has(second.value)) {
          violations.push(`${location}: unclassified public key ${formatted}`);
        }
        continue;
      }

      if (root === "catalog") {
        if (unresolvedSpread) {
          violations.push(
            `${location}: unresolved spread ...${unresolvedSpread.text} under pinned prefix "catalog"`,
          );
          continue;
        }
        const second = segs[1];
        if (!second) {
          violations.push(`${location}: unclassified catalog key ${formatted}`);
        } else if (second.kind !== "literal") {
          violations.push(
            `${location}: unresolved/dynamic segment "${second.text}" under pinned prefix "catalog"`,
          );
        } else if (segs.length === 2) {
          if (!ALLOWED_CATALOG_SINGLETONS.has(second.value)) {
            violations.push(`${location}: unclassified catalog key ${formatted}`);
          }
        } else if (!matchesAnyPattern(segs, ALLOWED_CATALOG_DEEP_PATTERNS)) {
          violations.push(`${location}: unclassified catalog key ${formatted}`);
        }
        continue;
      }

      if (root === "me") {
        if (unresolvedSpread) {
          violations.push(
            `${location}: unresolved spread ...${unresolvedSpread.text} under pinned prefix "me"`,
          );
          continue;
        }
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
        } else if (!matchesAnyPattern(segs, ALLOWED_ME_PATTERNS)) {
          violations.push(`${location}: unclassified me key ${formatted}`);
        }
        continue;
      }

      if (root === "tenant") {
        if (unresolvedSpread && segs.indexOf(unresolvedSpread) <= 2) {
          violations.push(
            `${location}: unresolved spread ...${unresolvedSpread.text} under tenant key could collide with pinned detail/projects`,
          );
          continue;
        }
        if (segs.length === 3) {
          const third = segs[2]!;
          if (third.kind !== "literal") {
            violations.push(
              `${location}: unresolved/dynamic 3rd segment "${third.text}" under tenant key could collide with pinned detail/projects`,
            );
          }
        }
      }
    }
  };

  for (const [file, sf] of parsedFiles) {
    const lineOf = (n: ts.Node) => sf.getLineAndCharacterOfPosition(n.getStart(sf)).line + 1;
    const visit = (node: ts.Node) => {
      if (ts.isFunctionDeclaration(node) && node.name && /Key$/.test(node.name.text)) {
        const variants = expandExprList(returnExprsOfFunction(node), 0);
        if (variants) {
          checkVariants(`${file}:${lineOf(node)} (${node.name.text})`, variants, true);
        }
      }
      if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
        const init = unwrapTsExpr(node.initializer);
        if (/Keys$/.test(node.name.text) && ts.isObjectLiteralExpression(init)) {
          for (const prop of init.properties) {
            if (ts.isPropertyAssignment(prop) && ts.isIdentifier(prop.name)) {
              const variants = expandExprList(exprsFromCallableOrValue(prop.initializer), 0);
              if (variants) {
                checkVariants(
                  `${file}:${lineOf(prop)} (${node.name.text}.${prop.name.text})`,
                  variants,
                  true,
                );
              }
            } else if (ts.isMethodDeclaration(prop) && ts.isIdentifier(prop.name)) {
              const variants = expandExprList(returnExprsOfFunction(prop), 0);
              if (variants) {
                checkVariants(
                  `${file}:${lineOf(prop)} (${node.name.text}.${prop.name.text})`,
                  variants,
                  true,
                );
              }
            }
          }
        } else if (/Key$/.test(node.name.text)) {
          const variants = expandExprList(exprsFromCallableOrValue(init), 0);
          if (variants) {
            checkVariants(`${file}:${lineOf(node)} (${node.name.text})`, variants, true);
          }
        }
      }
      if (
        ts.isPropertyAssignment(node) &&
        ts.isIdentifier(node.name) &&
        node.name.text === "queryKey"
      ) {
        const variants = expandArrayExpr(node.initializer);
        if (variants) {
          checkVariants(`${file}:${lineOf(node)} (queryKey)`, variants, true);
        }
      }
      if (ts.isArrayLiteralExpression(node) && node.elements.length > 0) {
        const firstEl = node.elements[0]!;
        const firstStr = ts.isSpreadElement(firstEl) ? undefined : resolveConstString(firstEl);
        if (firstStr === "public" || firstStr === "catalog") {
          const variants = expandArrayExpr(node);
          if (variants) {
            checkVariants(`${file}:${lineOf(node)} (array)`, variants, false);
          }
        } else if (ts.isSpreadElement(firstEl)) {
          const spreadHead = expandArrayExpr(firstEl.expression);
          const touchesPinnedRoot = spreadHead?.some(
            (segs) =>
              segs[0]?.kind === "literal" &&
              (segs[0].value === "public" ||
                segs[0].value === "catalog" ||
                segs[0].value === "me" ||
                segs[0].value === "tenant"),
          );
          if (touchesPinnedRoot) {
            const variants = expandArrayExpr(node);
            if (variants) {
              checkVariants(`${file}:${lineOf(node)} (array)`, variants, false);
            }
          }
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
  }

  return violations;
}
