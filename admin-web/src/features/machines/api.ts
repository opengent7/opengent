import {
  queryOptions,
  useMutation,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";
import type { SSHInstallRequest } from "~/features/machines/schema";

export const machineKeys = {
  targets: (tenant: string) => [...tenantKeys.all(tenant), "targets"] as const,
  targetList: (tenant: string, project?: string) =>
    [...machineKeys.targets(tenant), "list", project ?? ""] as const,
  target: (tenant: string, id: string) => [...machineKeys.targets(tenant), "detail", id] as const,
  nodes: (tenant: string, target: string) =>
    [...machineKeys.targets(tenant), "nodes", target] as const,
  sshInstall: (tenant: string, target: string, install: string | undefined) =>
    [...machineKeys.target(tenant, target), "ssh-installs", install ?? ""] as const,
  sandboxDrivers: (tenant: string) => [...machineKeys.targets(tenant), "sandbox-drivers"] as const,
  egressTranslation: (tenant: string, target: string) =>
    [...machineKeys.target(tenant, target), "egress-translation"] as const,
};

/** 平台资源池机器所在的保留系统租户（slug）；超级管理员以它为租户头接入与维护资源池机器（需求文档 §6.8.7）。 */
export const POOL_TENANT = "platform-pool";

/**
 * 显式的租户头：机器接口按调用方传入的租户发送，而不是依赖全局当前租户，
 * 这样平台区的资源池页（全局当前租户为空）也能复用同一套查询与接入向导。
 */
export const tenantHeaders = (tenant: string) => ({ "X-OpenGent-Tenant": tenant });

const isSSHInstallTerminal = (status: string | undefined) =>
  status === "succeeded" || status === "failed";

/** 可用的沙箱平台驱动（只有通过一致性测试的驱动，需求文档 §8.8.3）与当前租户可用的托管方式。 */
export const sandboxDriversQuery = (tenant: string) =>
  queryOptions({
    queryKey: machineKeys.sandboxDrivers(tenant),
    queryFn: () => api.targets.listSandboxDrivers({ headers: tenantHeaders(tenant) }),
  });

/** 机器列表；指定项目时只返回该项目可用的机器（租户共享 + 指定给该项目）。 */
export const targetsQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: machineKeys.targetList(tenant, project),
    queryFn: () =>
      api.targets.list({ query: { project_id: project }, headers: tenantHeaders(tenant) }),
  });

/** 沙箱目标的原生出站策略预览（M7-6，egress=platform）：翻译结果与损失。 */
export const egressTranslationQuery = (tenant: string, target: string) =>
  queryOptions({
    queryKey: machineKeys.egressTranslation(tenant, target),
    queryFn: () =>
      api.targets.getEgressTranslation({ path: { target }, headers: tenantHeaders(tenant) }),
  });

export const targetQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: machineKeys.target(tenant, id),
    queryFn: () => api.targets.get({ path: { target: id }, headers: tenantHeaders(tenant) }),
  });

export const nodesQuery = (tenant: string, target: string, poll = false) =>
  queryOptions({
    queryKey: machineKeys.nodes(tenant, target),
    queryFn: () => api.targets.listNodes({ path: { target }, headers: tenantHeaders(tenant) }),
    refetchInterval: poll ? 3000 : 30_000,
  });

export const sshInstallQuery = (tenant: string, target: string, install: string | undefined) =>
  queryOptions({
    queryKey: machineKeys.sshInstall(tenant, target, install),
    queryFn: () => api.targets.getSSHInstall({ path: { target, install: install ?? "" } }),
    enabled: Boolean(install),
    refetchInterval: (query) =>
      query.state.status === "error" || isSSHInstallTerminal(query.state.data?.status)
        ? false
        : 2000,
    refetchOnMount: (query) => !isSSHInstallTerminal(query.state.data?.status),
    refetchOnWindowFocus: (query) => !isSSHInstallTerminal(query.state.data?.status),
    refetchOnReconnect: (query) => !isSSHInstallTerminal(query.state.data?.status),
  });

/** 启动一次 SSH 安装，并把 202 响应写入同一安装记录的查询缓存。 */
export function useCreateSSHInstall(tenant: string, target: string) {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: (body: SSHInstallRequest) =>
      api.targets.createSSHInstall({ path: { target }, body }),
    gcTime: 0,
    retry: false,
    onSuccess: (install) => {
      queryClient.setQueryData(machineKeys.sshInstall(tenant, target, install.id), install);
    },
  });
}

/** 轮询 SSH 安装；成功时刷新机器详情、节点与机器列表。 */
export function useSSHInstall(tenant: string, target: string, installId: string | undefined) {
  const queryClient = useQueryClient();
  const invalidatedInstall = useRef<string | undefined>(undefined);
  const query = useQuery(sshInstallQuery(tenant, target, installId));
  const status = query.data?.status;

  useEffect(() => {
    if (status !== "succeeded" || !installId || invalidatedInstall.current === installId) return;
    invalidatedInstall.current = installId;

    void Promise.all([
      queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, target), exact: true }),
      queryClient.invalidateQueries({ queryKey: machineKeys.nodes(tenant, target), exact: true }),
      queryClient.invalidateQueries({ queryKey: [...machineKeys.targets(tenant), "list"] }),
    ]);
  }, [installId, queryClient, status, target, tenant]);

  return query;
}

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
