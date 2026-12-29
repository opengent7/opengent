import {
  type InfiniteData,
  type InvalidateQueryFilters,
  type QueryClient,
  type QueryKey,
  infiniteQueryOptions,
  queryOptions,
} from "@tanstack/react-query";

import { runtimeCatalogQuery } from "~/api/runtimes";
import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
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

type CursorListPage<TItem> = {
  items: TItem[];
  next_page_token?: string;
};

type TailReuseState<TItem> = {
  pages: readonly CursorListPage<TItem>[];
  nextIndex: number;
  seenIds: Set<string | number>;
  displacedFromFirst: TItem[];
};

const tailReuseBySignal = new WeakMap<AbortSignal, TailReuseState<unknown>>();

async function fetchInfinitePageReusingTail<
  TPage extends CursorListPage<TItem>,
  TItem = TPage["items"][number],
>(
  ctx: {
    client: QueryClient;
    queryKey: QueryKey;
    pageParam: string | undefined;
    signal: AbortSignal;
  },
  fetchPage: (pageParam: string | undefined) => Promise<TPage>,
  getItemId: (item: TPage["items"][number]) => string | number,
  options?: { preserveDisplaced?: boolean },
): Promise<TPage> {
  if (ctx.pageParam === undefined) {
    const firstPage = await fetchPage(undefined);
    const cached = ctx.client.getQueryData<InfiniteData<TPage, string | undefined>>(ctx.queryKey);
    const state = ctx.client.getQueryState(ctx.queryKey);
    if (cached && cached.pages.length > 1 && !state?.isInvalidated && state?.status !== "error") {
      const seenIds = new Set<string | number>(firstPage.items.map(getItemId));
      const displacedFromFirst: TItem[] = [];
      if (options?.preserveDisplaced) {
        for (const item of cached.pages[0]?.items ?? []) {
          const id = getItemId(item);
          if (!seenIds.has(id)) {
            seenIds.add(id);
            displacedFromFirst.push(item);
          }
        }
      }
      tailReuseBySignal.set(ctx.signal, {
        pages: cached.pages,
        nextIndex: 1,
        seenIds,
        displacedFromFirst,
      });
    }
    return firstPage;
  }
  const reuse = tailReuseBySignal.get(ctx.signal) as TailReuseState<TItem> | undefined;
  if (reuse && reuse.nextIndex < reuse.pages.length) {
    const cachedPage = reuse.pages[reuse.nextIndex] as TPage;
    const isFirstTailPage = reuse.nextIndex === 1;
    reuse.nextIndex += 1;
    const items: TItem[] = isFirstTailPage ? [...reuse.displacedFromFirst] : [];
    for (const item of cachedPage.items) {
      const id = getItemId(item);
      if (!reuse.seenIds.has(id)) {
        reuse.seenIds.add(id);
        items.push(item);
      }
    }
    return { ...cachedPage, items };
  }
  return fetchPage(ctx.pageParam);
}

export const instanceSnapshotsQuery = (tenant: string, id: string) =>
  infiniteQueryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "snapshots"] as const,
    queryFn: ({ client, queryKey, pageParam, signal }) =>
      fetchInfinitePageReusingTail(
        { client, queryKey, pageParam, signal },
        (token) =>
          api.snapshots.listInstance({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { instance: id },
            query: { page_size: 50, page_token: token },
            signal,
          }),
        (s) => s.id,
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_page_token,
    refetchInterval: (q) => {
      const pages = q.state.data?.pages ?? [];
      const hasTransitional = pages[0]?.items.some((s) =>
        ["pending", "uploading", "deleting"].includes(s.status),
      );
      if (!hasTransitional) return false;
      return backoffPollInterval(pages.length > 1 ? 15_000 : 3000, q);
    },
  });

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
    queryFn: ({ client, queryKey, pageParam, signal }) =>
      fetchInfinitePageReusingTail(
        { client, queryKey, pageParam, signal },
        (token) =>
          api.instances.listOperations({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { instance: id },
            query: { page_size: 20, page_token: token },
            signal,
          }),
        (op) => op.id,
        { preserveDisplaced: true },
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_page_token,
    refetchInterval: (q) =>
      backoffPollInterval(
        !transitional ? false : (q.state.data?.pages.length ?? 0) > 1 ? 15_000 : 3000,
        q,
      ),
  });

export const instanceEventsQuery = (tenant: string, id: string, transitional: boolean) =>
  infiniteQueryOptions({
    queryKey: [...instanceKeys.detail(tenant, id), "events"] as const,
    queryFn: ({ client, queryKey, pageParam, signal }) =>
      fetchInfinitePageReusingTail(
        { client, queryKey, pageParam, signal },
        (token) =>
          api.instances.listEvents({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { instance: id },
            query: {
              type: ["instance.updated", "instance.warning"],
              page_size: 20,
              page_token: token,
            },
            signal,
          }),
        (evt) => evt.seq,
        { preserveDisplaced: true },
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.next_page_token,
    refetchInterval: (q) =>
      backoffPollInterval(
        !transitional ? false : (q.state.data?.pages.length ?? 0) > 1 ? 15_000 : 3000,
        q,
      ),
  });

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
