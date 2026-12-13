import {
  queryOptions,
  useMutation,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { api } from "~/api/client";
import { getSessionEpoch } from "~/features/auth/session";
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
  k8sRbacManifest: (tenant: string) => [...machineKeys.targets(tenant), "k8s-rbac"] as const,
  egressTranslation: (tenant: string, target: string) =>
    [...machineKeys.target(tenant, target), "egress-translation"] as const,
};

export const POOL_TENANT = "platform-pool";

/** 显式传租户头而非读全局租户，使平台资源池页（无全局租户）可复用查询与向导。 */
export const tenantHeaders = (tenant: string) => ({ "X-OpenGent-Tenant": tenant });

const isSSHInstallTerminal = (status: string | undefined) =>
  status === "succeeded" || status === "failed";

export const sandboxDriversQuery = (tenant: string) =>
  queryOptions({
    queryKey: machineKeys.sandboxDrivers(tenant),
    queryFn: ({ signal }) =>
      api.targets.listSandboxDrivers({ headers: tenantHeaders(tenant), signal }),
  });

export const k8sRbacManifestQuery = (tenant: string) =>
  queryOptions({
    queryKey: machineKeys.k8sRbacManifest(tenant),
    queryFn: ({ signal }) =>
      api.targets.getK8sRbacManifest({ headers: tenantHeaders(tenant), signal }),
  });

export const targetsQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: machineKeys.targetList(tenant, project),
    queryFn: ({ signal }) =>
      api.targets.list({ query: { project_id: project }, headers: tenantHeaders(tenant), signal }),
    refetchInterval: (q) =>
      q.state.data?.items.some((t) => t.status === "pending") ? 5000 : false,
  });

export const egressTranslationQuery = (tenant: string, target: string) =>
  queryOptions({
    queryKey: machineKeys.egressTranslation(tenant, target),
    queryFn: ({ signal }) =>
      api.targets.getEgressTranslation({
        path: { target },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const targetQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: machineKeys.target(tenant, id),
    queryFn: ({ signal }) =>
      api.targets.get({ path: { target: id }, headers: tenantHeaders(tenant), signal }),
    refetchInterval: (q) => (q.state.data?.status === "pending" ? 5000 : false),
  });

export const nodesQuery = (tenant: string, target: string, poll = false) =>
  queryOptions({
    queryKey: machineKeys.nodes(tenant, target),
    queryFn: ({ signal }) =>
      api.targets.listNodes({ path: { target }, headers: tenantHeaders(tenant), signal }),
    refetchInterval: poll ? 3000 : 30_000,
  });

const sshInstallQuery = (tenant: string, target: string, install: string | undefined) =>
  queryOptions({
    queryKey: machineKeys.sshInstall(tenant, target, install),
    queryFn: ({ signal }) =>
      api.targets.getSSHInstall({
        path: { target, install: install ?? "" },
        headers: tenantHeaders(tenant),
        signal,
      }),
    enabled: Boolean(install),
    refetchInterval: (query) =>
      query.state.status === "error" || isSSHInstallTerminal(query.state.data?.status)
        ? false
        : 2000,
    refetchOnMount: (query) => !isSSHInstallTerminal(query.state.data?.status),
    refetchOnWindowFocus: (query) => !isSSHInstallTerminal(query.state.data?.status),
    refetchOnReconnect: (query) => !isSSHInstallTerminal(query.state.data?.status),
  });

export function useCreateSSHInstall(tenant: string, target: string) {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: (body: SSHInstallRequest) =>
      api.targets.createSSHInstall({ path: { target }, headers: tenantHeaders(tenant), body }),
    gcTime: 0,
    retry: false,
    onMutate: () => getSessionEpoch(),
    onSuccess: (install, _vars, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      queryClient.setQueryData(machineKeys.sshInstall(tenant, target, install.id), install);
    },
  });
}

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

export function useAllNodes(
  tenant: string,
  targets:
    | { id: string; name: string; type?: string; capabilities?: { nodes?: boolean } }[]
    | undefined,
) {
  // 跳过无节点概念的目标（如 Sandbox / capabilities.nodes === false），消除无效 N+1 轮询。
  const nodeTargets = (targets ?? []).filter(
    (t) => t.capabilities?.nodes !== false && t.type !== "sandbox",
  );
  return useQueries({
    queries: nodeTargets.map((t) => nodesQuery(tenant, t.id)),
    combine: (results) => ({
      isPending: targets === undefined || results.some((r) => r.isPending),
      error: results.find((r) => r.error)?.error ?? null,
      refetch: () => results.forEach((r) => void r.refetch()),
      nodes: results.flatMap((r, i) =>
        (r.data?.items ?? []).map((n) => ({ ...n, target: nodeTargets[i]! })),
      ),
    }),
  });
}
