import type { components } from "@opengent/sdk";
import {
  type InvalidateQueryFilters,
  type QueryClient,
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { getSessionEpoch } from "~/features/auth/session";
import { tenantKeys } from "~/features/tenants/api";
import type { SSHInstallRequest } from "~/features/machines/schema";

export const machineKeys = {
  targets: (tenant: string) => [...tenantKeys.all(tenant), "targets"] as const,
  targetLists: (tenant: string) => [...machineKeys.targets(tenant), "list"] as const,
  targetList: (tenant: string, project?: string) =>
    [...machineKeys.targetLists(tenant), project ?? ""] as const,
  target: (tenant: string, id: string) => [...machineKeys.targets(tenant), "detail", id] as const,
  nodes: (tenant: string, target: string) =>
    [...machineKeys.targets(tenant), "nodes", target] as const,
  allNodes: (tenant: string) => [...machineKeys.targets(tenant), "all-nodes"] as const,
  sshInstall: (tenant: string, target: string, install: string | undefined) =>
    [...machineKeys.target(tenant, target), "ssh-installs", install ?? ""] as const,
  sandboxDrivers: (tenant: string) => [...machineKeys.targets(tenant), "sandbox-drivers"] as const,
  k8sRbacManifest: (tenant: string) => [...machineKeys.targets(tenant), "k8s-rbac"] as const,
  egressTranslation: (tenant: string, target: string) =>
    [...machineKeys.target(tenant, target), "egress-translation"] as const,
  reclaimable: (tenant: string, target: string) =>
    [...machineKeys.target(tenant, target), "reclaimable"] as const,
};

export const nodeMutationFilters = (tenant: string, id: string): InvalidateQueryFilters[] => [
  { queryKey: machineKeys.nodes(tenant, id) },
  { queryKey: machineKeys.allNodes(tenant) },
  { queryKey: machineKeys.targetLists(tenant) },
  { queryKey: machineKeys.target(tenant, id), exact: true },
];

export const POOL_TENANT = "platform-pool";

export const tenantHeaders = (tenant: string) => ({ "X-OpenGent-Tenant": tenant });

const isSSHInstallTerminal = (status: string | undefined) =>
  status === "succeeded" || status === "failed";

type Target = components["schemas"]["Target"];

type BuiltinDriver = components["schemas"]["SandboxDriverSettings"]["hidden_drivers"][number];

const legacyDriverKeys = {
  opensandbox: true,
  e2b: true,
  cubesandbox: true,
  space: true,
  vercel: true,
  daytona: true,
} satisfies Record<BuiltinDriver, boolean>;
export function isBuiltinDriver(driver: string): driver is BuiltinDriver {
  return Object.hasOwn(legacyDriverKeys, driver);
}

export function hasDriverSchema(schema?: components["schemas"]["SandboxConfigurationSchema"]) {
  if (!schema || !Array.isArray(schema.option_specs)) return false;
  const flags = [
    schema.private_http_allowed,
    schema.uses_traffic_url,
    schema.saas_requires_https,
    schema.allows_cluster_egress,
    schema.supports_templates,
    schema.supports_session_cap,
    schema.supports_snapshot_settings,
    schema.supports_resource_shape,
    schema.requires_public_entry,
  ];
  return (
    flags.every((flag) => typeof flag === "boolean") &&
    schema.option_specs.every(
      (spec) =>
        spec &&
        typeof spec.key === "string" &&
        typeof spec.required === "boolean" &&
        typeof spec.addressing === "boolean" &&
        Number.isInteger(spec.max_length) &&
        spec.max_length > 0 &&
        ["text", "identifier", "duration"].includes(spec.format) &&
        (spec.storage === "extra_options" ||
          (spec.storage === "options" &&
            ["team_id", "project_id", "region", "session_cap"].includes(spec.key))),
    )
  );
}

export function normalizeTarget(target: Target): Target {
  return target.extension_sandbox && !target.sandbox
    ? { ...target, sandbox: target.extension_sandbox }
    : target;
}

export const sandboxDriversQuery = (tenant: string) =>
  queryOptions({
    queryKey: machineKeys.sandboxDrivers(tenant),
    queryFn: ({ signal }) =>
      api.targets.listSandboxDrivers({ headers: tenantHeaders(tenant), signal }),
    select: (data) => {
      const extensions = (data.extension_items ?? []).filter((d) => !isBuiltinDriver(d.driver));
      const items = [...data.items, ...extensions];
      const unsupported = items.filter((d) =>
        isBuiltinDriver(d.driver)
          ? d.configuration_schema !== undefined && !hasDriverSchema(d.configuration_schema)
          : !extensions.includes(d) || !hasDriverSchema(d.configuration_schema),
      );
      return {
        ...data,
        items,
        unsupported,
        selectable: items.filter((d) => !unsupported.includes(d)),
      };
    },
  });

export const k8sRbacManifestQuery = (tenant: string) =>
  queryOptions({
    queryKey: machineKeys.k8sRbacManifest(tenant),
    queryFn: ({ signal }) =>
      api.targets.getK8sRbacManifest({ headers: tenantHeaders(tenant), signal }),
    staleTime: Number.POSITIVE_INFINITY,
  });

export const targetsQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: machineKeys.targetList(tenant, project),
    queryFn: ({ signal }) =>
      api.targets.list({ query: { project_id: project }, headers: tenantHeaders(tenant), signal }),
    select: (data) => ({ ...data, items: data.items.map(normalizeTarget) }),
    refetchInterval: (q) =>
      backoffPollInterval(
        q.state.data?.items.some((t) => t.status === "pending") ? 5000 : false,
        q,
      ),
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

export const reclaimablePlacementsQuery = (tenant: string, target: string) =>
  queryOptions({
    queryKey: machineKeys.reclaimable(tenant, target),
    queryFn: ({ signal }) =>
      api.targets.listReclaimablePlacements({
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
    select: normalizeTarget,
    refetchInterval: (q) =>
      backoffPollInterval(q.state.data?.status === "pending" ? 5000 : false, q),
  });

export const nodesQuery = (tenant: string, target: string, poll = false) =>
  queryOptions({
    queryKey: machineKeys.nodes(tenant, target),
    queryFn: ({ signal }) =>
      api.targets.listNodes({ path: { target }, headers: tenantHeaders(tenant), signal }),
    refetchInterval: (q) => backoffPollInterval(poll ? 3000 : 30_000, q),
  });

export const sshInstallQuery = (tenant: string, target: string, install: string | undefined) =>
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
      backoffPollInterval(isSSHInstallTerminal(query.state.data?.status) ? false : 2000, query),
    refetchOnMount: (query) => !isSSHInstallTerminal(query.state.data?.status),
    refetchOnWindowFocus: false,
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
      queryClient.invalidateQueries({ queryKey: machineKeys.allNodes(tenant) }),
      queryClient.invalidateQueries({ queryKey: machineKeys.targetLists(tenant) }),
    ]);
  }, [installId, queryClient, status, target, tenant]);

  return query;
}

export const ALL_NODES_CONCURRENCY = 6;
export const ALL_NODES_POLL_INTERVAL_MS = 60_000;

export type UseAllNodesOptions = {
  poll?: boolean;
};

type AllNodesTarget = {
  id: string;
  name: string;
  type?: string;
  status?: string;
  capabilities?: { nodes?: boolean };
};

type AllNodesFetchResult = {
  byTarget: Record<string, components["schemas"]["Node"][]>;
  firstError: unknown;
  failedCount: number;
};

export function isNodeTransitional(
  node: Pick<components["schemas"]["Node"], "status" | "draining">,
): boolean {
  return node.draining || node.status !== "ready";
}

function isPagePollable(): boolean {
  const visible = typeof document === "undefined" || document.visibilityState !== "hidden";
  const online = typeof navigator === "undefined" || navigator.onLine !== false;
  return visible && online;
}

function getTransitionalTargetIds(
  targets: readonly AllNodesTarget[],
  data: AllNodesFetchResult | undefined,
): string[] {
  if (!data) return [];
  const ids: string[] = [];
  for (const t of targets) {
    if (t.status === "pending" || !Object.hasOwn(data.byTarget, t.id)) {
      ids.push(t.id);
      continue;
    }
    const items = data.byTarget[t.id];
    if (items?.some(isNodeTransitional)) {
      ids.push(t.id);
    }
  }
  ids.sort();
  return ids;
}

function startTransitionalNodesPoller(args: {
  tenant: string;
  targetIds: readonly string[];
  allTargetIds: readonly string[];
  queryKey: readonly unknown[];
  queryClient: QueryClient;
}): () => void {
  const { tenant, targetIds, allTargetIds, queryKey, queryClient } = args;
  let disposed = false;
  let timer: ReturnType<typeof setTimeout> | null = null;
  let controller: AbortController | null = null;
  let consecutiveFailures = 0;

  const clearScheduled = () => {
    if (timer !== null) {
      clearTimeout(timer);
      timer = null;
    }
  };

  const schedule = () => {
    if (disposed || timer !== null || controller !== null || !isPagePollable()) return;
    const multiplier = consecutiveFailures === 0 ? 1 : Math.min(2 ** consecutiveFailures, 8);
    const delay = ALL_NODES_POLL_INTERVAL_MS * multiplier;
    timer = setTimeout(() => {
      timer = null;
      void runPoll();
    }, delay);
  };

  const runPoll = async () => {
    if (disposed || !isPagePollable()) return;
    const nextController = new AbortController();
    controller = nextController;
    try {
      const res = await fetchNodesForTargets(tenant, targetIds, nextController.signal);
      if (disposed || nextController.signal.aborted) return;
      consecutiveFailures = res.failedCount > 0 ? consecutiveFailures + 1 : 0;
      queryClient.setQueryData<AllNodesFetchResult>(queryKey, (prev) => {
        if (!prev) return res;
        const nextByTarget = { ...prev.byTarget, ...res.byTarget };
        let stillFailed = 0;
        for (const id of allTargetIds) {
          if (!Object.hasOwn(nextByTarget, id)) stillFailed += 1;
        }
        const firstError =
          res.failedCount > 0 ? res.firstError : stillFailed > 0 ? prev.firstError : null;
        return { byTarget: nextByTarget, firstError, failedCount: stillFailed };
      });
    } catch {
      if (disposed || nextController.signal.aborted) return;
      consecutiveFailures += 1;
    } finally {
      if (controller === nextController) {
        controller = null;
      }
      if (!disposed) {
        schedule();
      }
    }
  };

  const onStateChange = () => {
    if (!isPagePollable()) {
      clearScheduled();
      controller?.abort();
      controller = null;
      return;
    }
    schedule();
  };

  schedule();
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", onStateChange);
  }
  if (typeof window !== "undefined") {
    window.addEventListener("online", onStateChange);
    window.addEventListener("offline", onStateChange);
  }

  return () => {
    disposed = true;
    clearScheduled();
    controller?.abort();
    controller = null;
    if (typeof document !== "undefined") {
      document.removeEventListener("visibilitychange", onStateChange);
    }
    if (typeof window !== "undefined") {
      window.removeEventListener("online", onStateChange);
      window.removeEventListener("offline", onStateChange);
    }
  };
}

async function fetchNodesForTargets(
  tenant: string,
  targetIds: readonly string[],
  signal: AbortSignal | undefined,
): Promise<AllNodesFetchResult> {
  const byTarget: Record<string, components["schemas"]["Node"][]> = {};
  if (targetIds.length === 0) return { byTarget, firstError: null, failedCount: 0 };
  let nextIndex = 0;
  let firstError: unknown = null;
  let hasError = false;
  let failedCount = 0;
  const workerCount = Math.min(ALL_NODES_CONCURRENCY, targetIds.length);
  await Promise.all(
    Array.from({ length: workerCount }, async () => {
      for (;;) {
        if (signal?.aborted) return;
        const index = nextIndex;
        if (index >= targetIds.length) return;
        nextIndex += 1;
        const targetId = targetIds[index]!;
        try {
          const res = await api.targets.listNodes({
            path: { target: targetId },
            headers: tenantHeaders(tenant),
            signal,
          });
          byTarget[targetId] = res.items;
        } catch (err) {
          if (signal?.aborted) return;
          failedCount += 1;
          if (!hasError) {
            hasError = true;
            firstError = err;
          }
        }
      }
    }),
  );
  if (signal?.aborted) {
    throw signal.reason ?? new DOMException("Aborted", "AbortError");
  }
  if (failedCount === targetIds.length) {
    throw firstError;
  }
  return { byTarget, firstError, failedCount };
}

export function useAllNodes(
  tenant: string,
  targets: AllNodesTarget[] | undefined,
  options?: UseAllNodesOptions,
) {
  const queryClient = useQueryClient();
  const nodeTargets = (targets ?? []).filter(
    (t) => t.capabilities?.nodes !== false && t.type !== "sandbox",
  );
  const sortedTargetIds = nodeTargets.map((t) => t.id).toSorted();
  const poll = options?.poll ?? false;
  const enabled = targets !== undefined && sortedTargetIds.length > 0;
  const query = useQuery({
    queryKey: [...machineKeys.allNodes(tenant), sortedTargetIds] as const,
    queryFn: ({ signal }) => fetchNodesForTargets(tenant, sortedTargetIds, signal),
    enabled,
    refetchInterval: false,
  });

  const transitionalTargetIds =
    poll && enabled && query.isSuccess ? getTransitionalTargetIds(nodeTargets, query.data) : [];
  const allTargetIdsKey = sortedTargetIds.join("\0");
  const transitionalIdsKey = transitionalTargetIds.join("\0");

  useEffect(() => {
    if (!poll || !enabled || transitionalIdsKey === "") return undefined;
    const allIds = allTargetIdsKey ? allTargetIdsKey.split("\0") : [];
    const targetIds = transitionalIdsKey.split("\0");
    return startTransitionalNodesPoller({
      tenant,
      targetIds,
      allTargetIds: allIds,
      queryKey: [...machineKeys.allNodes(tenant), allIds] as const,
      queryClient,
    });
  }, [allTargetIdsKey, enabled, poll, queryClient, tenant, transitionalIdsKey]);

  const nodesByTarget = query.data?.byTarget;
  const nodes =
    enabled && nodesByTarget
      ? nodeTargets.flatMap((target) =>
          (nodesByTarget[target.id] ?? []).map((n) => ({ ...n, target })),
        )
      : [];
  const error = enabled ? (query.error ?? query.data?.firstError ?? null) : null;
  return {
    isPending: targets === undefined || (enabled && query.isPending),
    isError: Boolean(error),
    error,
    refetch: () => {
      if (enabled) void query.refetch();
    },
    nodes,
  };
}
