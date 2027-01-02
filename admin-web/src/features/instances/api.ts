import {
  type InfiniteData,
  type InvalidateQueryFilters,
  type QueryClient,
  type QueryKey,
  hashKey,
  infiniteQueryOptions,
  queryOptions,
  useInfiniteQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect } from "react";

import { runtimeCatalogQuery } from "~/api/runtimes";
import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { LIST_QUERY_GC_TIME_MS, retryAfterMs } from "~/api/queryClient";
import { isTransitional } from "~/features/instances/actions";
import { tenantKeys } from "~/features/tenants/api";

export type InstanceFilters = {
  project?: string;
  state?: string[];
  owner?: string;
  target?: string;
  q?: string;
  cursor?: string;
};

export const instanceKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "instances"] as const,
  lists: (tenant: string) => [...instanceKeys.all(tenant), "list"] as const,
  list: (tenant: string, f: InstanceFilters) =>
    [
      ...instanceKeys.lists(tenant),
      {
        project: f.project,
        state: f.state,
        owner: f.owner,
        target: f.target,
        q: f.q || undefined,
        cursor: f.cursor,
      },
    ] as const,
  detail: (tenant: string, id: string) => [...instanceKeys.all(tenant), "detail", id] as const,
  logs: (tenant: string, id: string, tail: number) =>
    [...tenantKeys.all(tenant), "instance-logs", id, tail] as const,
};

export const instanceCapabilityFilter = (tenant: string) => ({
  queryKey: [...instanceKeys.all(tenant), "detail"],
  predicate: ({ queryKey }: { queryKey: readonly unknown[] }) => queryKey[5] === "capabilities",
});

export const instanceSummaryFilters = (tenant: string, id: string): InvalidateQueryFilters[] => [
  { queryKey: instanceKeys.lists(tenant) },
  { queryKey: instanceKeys.detail(tenant, id), exact: true },
];

const pollWhileTransitional = (states: string[]) =>
  states.some((s) => isTransitional(s as never)) ? 3000 : false;

export const instancesQuery = (tenant: string, f: InstanceFilters) =>
  queryOptions({
    queryKey: instanceKeys.list(tenant, f),
    queryFn: ({ signal }) =>
      api.instances.list({
        headers: { "X-OpenGent-Tenant": tenant },
        query: {
          scope: "tenant",
          page_size: 50,
          page_token: f.cursor,
          project_id: f.project,
          state: f.state as never,
          owner_id: f.owner,
          target_id: f.target,
          q: f.q || undefined,
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: (previous, query) => (query?.queryKey[1] === tenant ? previous : undefined),
    refetchInterval: (q) =>
      backoffPollInterval(
        pollWhileTransitional((q.state.data?.items ?? []).map((i) => i.state)),
        q,
      ),
  });

const INFINITE_MULTI_PAGE_POLL_MS = 15_000;
const INFINITE_MULTI_PAGE_POLL_MAX_MS = 60_000;

export type CursorListPage<TItem> = {
  items: TItem[];
  next_page_token?: string;
};

export type MergeFirstPageResult<TPage> =
  | { kind: "merged"; data: InfiniteData<TPage, string | undefined> }
  | { kind: "refetch" };

function hasTransitionalSnapshot(items: readonly { status: string }[] | undefined): boolean {
  return Boolean(items?.some((s) => ["pending", "uploading", "deleting"].includes(s.status)));
}

export function mergeInfiniteFirstPage<
  TPage extends CursorListPage<TItem>,
  TItem = TPage["items"][number],
>(
  cached: InfiniteData<TPage, string | undefined>,
  firstPage: TPage,
  getItemId: (item: TPage["items"][number]) => string | number,
  options?: { preserveDisplaced?: boolean },
): MergeFirstPageResult<TPage> {
  if (firstPage.items.length === 0 || firstPage.next_page_token == null) {
    return {
      kind: "merged",
      data: {
        pages: [firstPage],
        pageParams: [cached.pageParams[0]],
      },
    };
  }
  if (!options?.preserveDisplaced) {
    const cachedIndexById = new Map<string | number, number>();
    let globalIdx = 0;
    for (const page of cached.pages) {
      for (const item of page.items) {
        const id = getItemId(item);
        if (!cachedIndexById.has(id)) {
          cachedIndexById.set(id, globalIdx);
        }
        globalIdx += 1;
      }
    }
    let lastCoveredIdx = -1;
    for (const item of firstPage.items) {
      const idx = cachedIndexById.get(getItemId(item));
      if (idx === undefined || idx <= lastCoveredIdx) {
        return { kind: "refetch" };
      }
      lastCoveredIdx = idx;
    }
    const pages: TPage[] = [firstPage];
    const pageParams: (string | undefined)[] = [cached.pageParams[0]];
    let cursorIdx = cached.pages[0]?.items.length ?? 0;
    for (let pageIdx = 1; pageIdx < cached.pages.length; pageIdx += 1) {
      const cachedPage = cached.pages[pageIdx]!;
      const kept: TItem[] = [];
      for (const item of cachedPage.items) {
        const itemIdx = cursorIdx;
        cursorIdx += 1;
        if (itemIdx > lastCoveredIdx) {
          kept.push(item);
        }
      }
      if (kept.length > 0) {
        pages.push({ ...cachedPage, items: kept });
        pageParams.push(cached.pageParams[pageIdx]);
      }
    }
    return {
      kind: "merged",
      data: { pages, pageParams },
    };
  }
  const oldFirstItems = cached.pages[0]?.items ?? [];
  const seenIds = new Set<string | number>(firstPage.items.map(getItemId));
  if (oldFirstItems.length > 0 && !oldFirstItems.some((item) => seenIds.has(getItemId(item)))) {
    return { kind: "refetch" };
  }
  const displacedFromFirst: TItem[] = [];
  for (const item of oldFirstItems) {
    const id = getItemId(item);
    if (!seenIds.has(id)) {
      seenIds.add(id);
      displacedFromFirst.push(item);
    }
  }
  const tailPages = cached.pages.slice(1).map((cachedPage, idx) => {
    const items: TItem[] = idx === 0 ? [...displacedFromFirst] : [];
    for (const item of cachedPage.items) {
      const id = getItemId(item);
      if (!seenIds.has(id)) {
        seenIds.add(id);
        items.push(item);
      }
    }
    return { ...cachedPage, items };
  });
  return {
    kind: "merged",
    data: {
      pages: [firstPage, ...tailPages],
      pageParams: cached.pageParams,
    },
  };
}

type InfinitePage0PollConfig<TItem, TPage extends CursorListPage<TItem>> = {
  queryClient: QueryClient;
  queryKey: QueryKey;
  fetchFirstPage: (signal: AbortSignal) => Promise<TPage>;
  getItemId: (item: TItem) => string | number;
  preserveDisplaced?: boolean;
};

type PollerEntry = {
  refCount: number;
  stop: () => void;
};

const pollersByClient = new WeakMap<QueryClient, Map<string, PollerEntry>>();

function startInfinitePage0Poll<TItem, TPage extends CursorListPage<TItem>>(
  config: InfinitePage0PollConfig<TItem, TPage>,
): () => void {
  let disposed = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let inFlight: AbortController | undefined;
  let failures = 0;
  let retryNotBefore = 0;

  const clearTimer = () => {
    if (timer !== undefined) {
      clearTimeout(timer);
      timer = undefined;
    }
  };

  const isHidden = () => typeof document !== "undefined" && document.hidden === true;
  const isOffline = () => typeof navigator !== "undefined" && navigator.onLine === false;
  const isPaused = () => isHidden() || isOffline();

  const schedule = () => {
    clearTimer();
    if (disposed || isPaused()) return;
    const expDelay = Math.min(
      INFINITE_MULTI_PAGE_POLL_MS * 2 ** Math.min(failures, 4),
      INFINITE_MULTI_PAGE_POLL_MAX_MS,
    );
    const retryWait = Math.max(0, retryNotBefore - Date.now());
    const delay = Math.max(expDelay, retryWait);
    timer = setTimeout(() => {
      timer = undefined;
      void tick();
    }, delay);
  };

  const tick = async () => {
    if (disposed || isPaused()) return;
    const state = config.queryClient.getQueryState<InfiniteData<TPage, string | undefined>>(
      config.queryKey,
    );
    if (
      !state ||
      state.fetchStatus !== "idle" ||
      state.isInvalidated ||
      state.status !== "success" ||
      (state.data?.pages.length ?? 0) <= 1
    ) {
      schedule();
      return;
    }
    const baselineUpdateCount = state.dataUpdateCount;
    const ac = new AbortController();
    inFlight = ac;
    try {
      const firstPage = await config.fetchFirstPage(ac.signal);
      if (disposed || ac.signal.aborted) return;
      failures = 0;
      retryNotBefore = 0;
      const latest = config.queryClient.getQueryState<InfiniteData<TPage, string | undefined>>(
        config.queryKey,
      );
      if (
        latest &&
        latest.fetchStatus === "idle" &&
        !latest.isInvalidated &&
        latest.status === "success" &&
        latest.dataUpdateCount === baselineUpdateCount &&
        latest.data &&
        latest.data.pages.length > 1
      ) {
        const merged = mergeInfiniteFirstPage(latest.data, firstPage, config.getItemId, {
          preserveDisplaced: config.preserveDisplaced,
        });
        if (merged.kind === "refetch") {
          void config.queryClient.refetchQueries({ queryKey: config.queryKey, exact: true });
        } else {
          config.queryClient.setQueryData<InfiniteData<TPage, string | undefined>>(
            config.queryKey,
            merged.data,
          );
        }
      }
    } catch (err) {
      if (disposed || ac.signal.aborted) return;
      failures += 1;
      const hintMs = retryAfterMs(err);
      if (hintMs > 0) {
        retryNotBefore = Math.max(retryNotBefore, Date.now() + hintMs);
      }
    } finally {
      if (inFlight === ac) inFlight = undefined;
    }
    if (!disposed) schedule();
  };

  const onAvailabilityChange = () => {
    if (disposed) return;
    if (isPaused()) {
      clearTimer();
    } else if (!inFlight && timer === undefined) {
      schedule();
    }
  };

  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", onAvailabilityChange);
  }
  if (typeof window !== "undefined") {
    window.addEventListener("online", onAvailabilityChange);
    window.addEventListener("offline", onAvailabilityChange);
  }
  schedule();

  return () => {
    disposed = true;
    clearTimer();
    inFlight?.abort();
    inFlight = undefined;
    if (typeof document !== "undefined") {
      document.removeEventListener("visibilitychange", onAvailabilityChange);
    }
    if (typeof window !== "undefined") {
      window.removeEventListener("online", onAvailabilityChange);
      window.removeEventListener("offline", onAvailabilityChange);
    }
  };
}

function acquireInfinitePage0Poll<TItem, TPage extends CursorListPage<TItem>>(
  config: InfinitePage0PollConfig<TItem, TPage>,
): () => void {
  const key = hashKey(config.queryKey);
  let byKey = pollersByClient.get(config.queryClient);
  if (!byKey) {
    byKey = new Map<string, PollerEntry>();
    pollersByClient.set(config.queryClient, byKey);
  }
  let entry = byKey.get(key);
  if (!entry) {
    entry = {
      refCount: 0,
      stop: startInfinitePage0Poll(config),
    };
    byKey.set(key, entry);
  }
  entry.refCount += 1;
  let released = false;
  return () => {
    if (released) return;
    released = true;
    const current = byKey.get(key);
    if (current !== entry) return;
    current.refCount -= 1;
    if (current.refCount <= 0) {
      byKey.delete(key);
      if (byKey.size === 0) {
        pollersByClient.delete(config.queryClient);
      }
      current.stop();
    }
  };
}

function useMultiPageFirstPagePoll<TItem, TPage extends CursorListPage<TItem>>(
  enabled: boolean,
  tenant: string,
  id: string,
  feed: "snapshots" | "operations" | "events",
  fetchFirstPage: (tenant: string, id: string, signal: AbortSignal) => Promise<TPage>,
  getItemId: (item: TItem) => string | number,
  preserveDisplaced?: boolean,
) {
  const queryClient = useQueryClient();
  useEffect(() => {
    if (!enabled) return;
    return acquireInfinitePage0Poll({
      queryClient,
      queryKey: [...instanceKeys.detail(tenant, id), feed],
      fetchFirstPage: (signal) => fetchFirstPage(tenant, id, signal),
      getItemId,
      preserveDisplaced,
    });
  }, [enabled, feed, fetchFirstPage, getItemId, id, preserveDisplaced, queryClient, tenant]);
}

const fetchSnapshotsPage0 = (tenant: string, id: string, signal: AbortSignal) =>
  api.snapshots.listInstance({
    headers: { "X-OpenGent-Tenant": tenant },
    path: { instance: id },
    query: { page_size: 50, page_token: undefined },
    signal,
  });

const fetchOperationsPage0 = (tenant: string, id: string, signal: AbortSignal) =>
  api.instances.listOperations({
    headers: { "X-OpenGent-Tenant": tenant },
    path: { instance: id },
    query: { page_size: 20, page_token: undefined },
    signal,
  });

const fetchEventsPage0 = (tenant: string, id: string, signal: AbortSignal) =>
  api.instances.listEvents({
    headers: { "X-OpenGent-Tenant": tenant },
    path: { instance: id },
    query: {
      type: ["instance.updated", "instance.warning"],
      page_size: 20,
      page_token: undefined,
    },
    signal,
  });

const getSnapshotId = (s: { id: string }) => s.id;
const getOperationId = (op: { id: string }) => op.id;
const getEventSeq = (evt: { seq: number }) => evt.seq;

export const instanceSnapshotsQuery = (tenant: string, id: string) =>
  infiniteQueryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "snapshots"] as const,
    queryFn: ({ pageParam, signal }) =>
      api.snapshots.listInstance({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { instance: id },
        query: { page_size: 50, page_token: pageParam },
        signal,
      }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_page_token,
    refetchInterval: (q) => {
      const pages = q.state.data?.pages ?? [];
      const hasTransitional =
        q.state.status === "error"
          ? pages.some((page) => hasTransitionalSnapshot(page.items))
          : hasTransitionalSnapshot(pages[0]?.items);
      if (!hasTransitional) return false;
      const multiPage = pages.length > 1;
      if (multiPage && q.state.status !== "error") return false;
      return backoffPollInterval(multiPage ? INFINITE_MULTI_PAGE_POLL_MS : 3000, q);
    },
  });

export function useInstanceSnapshots(
  tenant: string,
  id: string,
  options?: { enabled?: boolean; retry?: boolean | number },
) {
  const query = useInfiniteQuery({
    ...instanceSnapshotsQuery(tenant, id),
    ...(options?.enabled !== undefined ? { enabled: options.enabled } : {}),
    ...(options?.retry !== undefined ? { retry: options.retry } : {}),
  });
  const pages = query.data?.pages ?? [];
  useMultiPageFirstPagePoll(
    options?.enabled !== false &&
      query.status === "success" &&
      pages.length > 1 &&
      hasTransitionalSnapshot(pages[0]?.items),
    tenant,
    id,
    "snapshots",
    fetchSnapshotsPage0,
    getSnapshotId,
  );
  return query;
}

export const instanceQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: instanceKeys.detail(tenant, id),
    queryFn: ({ signal }) =>
      api.instances.get({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { instance: id },
        signal,
      }),
    refetchInterval: (q) =>
      backoffPollInterval(
        pollWhileTransitional(q.state.data ? [q.state.data.state] : []) ||
          (q.state.data?.policy_application?.state === "pending" ? 15000 : false),
        q,
      ),
  });

export const instanceRuntimesQuery = (_tenantId: string) => runtimeCatalogQuery();

export const instanceOperationsQuery = (tenant: string, id: string, transitional: boolean) =>
  infiniteQueryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "operations"] as const,
    queryFn: ({ pageParam, signal }) =>
      api.instances.listOperations({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { instance: id },
        query: { page_size: 20, page_token: pageParam },
        signal,
      }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_page_token,
    refetchInterval: (q) => {
      if (!transitional) return false;
      const multiPage = (q.state.data?.pages.length ?? 0) > 1;
      if (multiPage && q.state.status !== "error") return false;
      return backoffPollInterval(multiPage ? INFINITE_MULTI_PAGE_POLL_MS : 3000, q);
    },
  });

export function useInstanceOperations(tenant: string, id: string, transitional: boolean) {
  const query = useInfiniteQuery(instanceOperationsQuery(tenant, id, transitional));
  const pages = query.data?.pages ?? [];
  useMultiPageFirstPagePoll(
    transitional && query.status === "success" && pages.length > 1,
    tenant,
    id,
    "operations",
    fetchOperationsPage0,
    getOperationId,
    true,
  );
  return query;
}

export const instanceEventsQuery = (tenant: string, id: string, transitional: boolean) =>
  infiniteQueryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "events"] as const,
    queryFn: ({ pageParam, signal }) =>
      api.instances.listEvents({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { instance: id },
        query: {
          type: ["instance.updated", "instance.warning"],
          page_size: 20,
          page_token: pageParam,
        },
        signal,
      }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_page_token,
    refetchInterval: (q) => {
      if (!transitional) return false;
      const multiPage = (q.state.data?.pages.length ?? 0) > 1;
      if (multiPage && q.state.status !== "error") return false;
      return backoffPollInterval(multiPage ? INFINITE_MULTI_PAGE_POLL_MS : 3000, q);
    },
  });

export function useInstanceEvents(tenant: string, id: string, transitional: boolean) {
  const query = useInfiniteQuery(instanceEventsQuery(tenant, id, transitional));
  const pages = query.data?.pages ?? [];
  useMultiPageFirstPagePoll(
    transitional && query.status === "success" && pages.length > 1,
    tenant,
    id,
    "events",
    fetchEventsPage0,
    getEventSeq,
    true,
  );
  return query;
}

export const instanceLogsQuery = (tenant: string, id: string, tail: number) =>
  queryOptions({
    queryKey: instanceKeys.logs(tenant, id, tail),
    queryFn: ({ signal }) =>
      api.instances.getLogs({
        path: { instance: id },
        query: { tail },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
    staleTime: Infinity,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
  });

export const instanceCapabilitiesQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "capabilities"] as const,
    queryFn: ({ signal }) =>
      api.capabilities.listInstance({
        path: { instance: id },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
  });

export const instanceSecretBindingsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "secret-bindings"] as const,
    queryFn: ({ signal }) =>
      api.secrets.listInstanceBindings({
        path: { instance: id },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
  });

export const instanceAgentVersionsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "agent-versions"] as const,
    queryFn: ({ signal }) =>
      api.instances.getAgentVersions({
        path: { instance: id },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
  });
