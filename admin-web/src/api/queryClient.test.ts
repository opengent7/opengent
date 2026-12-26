import { type InvalidateQueryFilters, type QueryKey, QueryObserver } from "@tanstack/react-query";
import { describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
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
import { keepPreviousPage, createQueryClient, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { auditQuery, dashboardAuditQuery, mcpProxyAuditQuery } from "~/features/audit/api";
import { catalogRouteFilters, modelGatewayKeys } from "~/features/model-gateway/api";
import { runtimesQuery, tenantPageQuery } from "~/features/platform/api";
import { projectMembersQuery } from "~/features/projects/api";
import { tenantKeys } from "~/features/tenants/api";
import {
  llmRequestAttemptsQuery,
  llmRequestPayloadQuery,
  llmUsageRequestsQuery,
  usageReportQuery,
} from "~/features/usage/api";
import { membersPageQuery } from "~/features/users/api";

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
