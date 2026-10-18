import { queryOptions, useQueries } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export const machineKeys = {
  targets: (tenant: string) => [...tenantKeys.all(tenant), "targets"] as const,
  targetList: (tenant: string, project?: string) =>
    [...machineKeys.targets(tenant), "list", project ?? ""] as const,
  target: (tenant: string, id: string) => [...machineKeys.targets(tenant), "detail", id] as const,
  nodes: (tenant: string, target: string) =>
    [...machineKeys.targets(tenant), "nodes", target] as const,
  sandboxDrivers: (tenant: string) => [...machineKeys.targets(tenant), "sandbox-drivers"] as const,
};

/** 可用的沙箱平台驱动（只有通过一致性测试的驱动，需求文档 §8.8.3）与当前租户可用的托管方式。 */
export const sandboxDriversQuery = (tenant: string) =>
  queryOptions({
    queryKey: machineKeys.sandboxDrivers(tenant),
    queryFn: () => api.targets.listSandboxDrivers(),
  });

/** 机器列表；指定项目时只返回该项目可用的机器（租户共享 + 指定给该项目）。 */
export const targetsQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: machineKeys.targetList(tenant, project),
    queryFn: () => api.targets.list({ query: { project_id: project } }),
  });

export const targetQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: machineKeys.target(tenant, id),
    queryFn: () => api.targets.get({ path: { target: id } }),
  });

export const nodesQuery = (tenant: string, target: string, poll = false) =>
  queryOptions({
    queryKey: machineKeys.nodes(tenant, target),
    queryFn: () => api.targets.listNodes({ path: { target } }),
    refetchInterval: poll ? 3000 : 30_000,
  });

/** 全部机器的节点（节点页）：逐个机器读取后合并，每项带所属机器。 */
export function useAllNodes(tenant: string, targets: { id: string; name: string }[] | undefined) {
  return useQueries({
    queries: (targets ?? []).map((t) => nodesQuery(tenant, t.id)),
    combine: (results) => ({
      isPending: targets === undefined || results.some((r) => r.isPending),
      error: results.find((r) => r.error)?.error ?? null,
      refetch: () => results.forEach((r) => void r.refetch()),
      nodes: results.flatMap((r, i) =>
        (r.data?.items ?? []).map((n) => ({ ...n, target: targets![i]! })),
      ),
    }),
  });
}
