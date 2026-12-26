import { OpenGentApiError } from "@opengent/sdk";
import {
  type EnsureQueryDataOptions,
  keepPreviousData,
  type Query,
  QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

export const LIST_QUERY_GC_TIME_MS = 30_000;
export const MAX_INACTIVE_QUERIES = 48;

export function keepPreviousPage(scope: QueryKey) {
  return <T>(previous: T | undefined, query: { queryKey: QueryKey } | undefined) =>
    query && scope.every((part, i) => query.queryKey[i] === part)
      ? keepPreviousData(previous)
      : undefined;
}

export function shouldRetry(failureCount: number, error: unknown): boolean {
  if (error instanceof DOMException && error.name === "AbortError") {
    return false;
  }
  if (typeof navigator !== "undefined" && navigator.onLine === false) {
    return false;
  }
  if (error instanceof OpenGentApiError && error.status >= 400 && error.status < 500) {
    return error.status === 408 || error.status === 429 ? failureCount < 2 : false;
  }
  return failureCount < 2;
}

export async function ensureRouteQueryData<TQueryFnData, TError, TData, TQueryKey extends QueryKey>(
  queryClient: QueryClient,
  options: EnsureQueryDataOptions<TQueryFnData, TError, TData, TQueryKey>,
): Promise<TData> {
  const state = queryClient.getQueryState(options.queryKey);
  if (state?.data !== undefined && !state.isInvalidated) {
    const defaultStaleTime = queryClient.getDefaultOptions().queries?.staleTime;
    const staleTime =
      typeof options.staleTime === "number"
        ? options.staleTime
        : typeof defaultStaleTime === "number"
          ? defaultStaleTime
          : 0;
    if (Date.now() - state.dataUpdatedAt < staleTime) {
      return state.data as TData;
    }
  }
  if (typeof navigator !== "undefined" && navigator.onLine === false) {
    throw new TypeError("Network offline");
  }
  return queryClient.ensureQueryData({ ...options, networkMode: "always" });
}

function isPinnedQueryKey(queryKey: QueryKey): boolean {
  const root = queryKey[0];
  if (
    root === "me" ||
    root === "public" ||
    (root === "catalog" && (queryKey[1] !== "runtimes" || queryKey.length === 2))
  )
    return true;
  if (root === "tenant" && (queryKey[2] === "detail" || queryKey[2] === "projects")) return true;
  return false;
}

export function createQueryClient(options?: { maxInactiveQueries?: number }): QueryClient {
  const maxInactive = Math.max(0, options?.maxInactiveQueries ?? MAX_INACTIVE_QUERIES);
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: shouldRetry, staleTime: 15_000, refetchOnWindowFocus: false },
      mutations: { retry: false, networkMode: "always" },
    },
  });

  const cache = client.getQueryCache();
  const inactiveQueries = new Set<Query>();

  const trackInactive = (query: Query) => {
    if (query.getObserversCount() > 0 || isPinnedQueryKey(query.queryKey)) {
      inactiveQueries.delete(query);
      return;
    }
    inactiveQueries.delete(query);
    inactiveQueries.add(query);
    while (inactiveQueries.size > maxInactive) {
      const oldest = inactiveQueries.values().next().value;
      if (!oldest) break;
      inactiveQueries.delete(oldest);
      if (oldest.getObserversCount() === 0 && oldest.state.fetchStatus !== "fetching") {
        cache.remove(oldest);
      }
    }
  };

  cache.subscribe((event) => {
    if (event.type === "removed" || event.type === "observerAdded") {
      inactiveQueries.delete(event.query);
      return;
    }
    if (event.type === "observerRemoved") {
      if (event.query.getObserversCount() === 0) {
        trackInactive(event.query);
      }
      return;
    }
    if (
      event.type === "updated" &&
      event.action.type === "success" &&
      event.query.getObserversCount() === 0
    ) {
      trackInactive(event.query);
    }
  });

  return client;
}
