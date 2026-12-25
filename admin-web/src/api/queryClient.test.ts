import { QueryObserver } from "@tanstack/react-query";
import { describe, expect, it } from "vite-plus/test";

import { createQueryClient, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { auditQuery, mcpProxyAuditQuery } from "~/features/audit/api";
import { instancesQuery } from "~/features/instances/api";
import { tenantPageQuery } from "~/features/platform/api";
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
    expect(mcpProxyAuditQuery("acme").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(instancesQuery("acme", { q: "web" }).gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(membersPageQuery("acme", "c1", "alice").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(projectMembersQuery("acme", "prj_1", "c1").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(tenantPageQuery("c1", "acme").gcTime).toBe(LIST_QUERY_GC_TIME_MS);
  });
});
