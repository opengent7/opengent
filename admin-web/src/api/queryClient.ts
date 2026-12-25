import { OpenGentApiError } from "@opengent/sdk";
import { type EnsureQueryDataOptions, QueryClient, type QueryKey } from "@tanstack/react-query";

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

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: shouldRetry, staleTime: 15_000, refetchOnWindowFocus: false },
      mutations: { retry: false, networkMode: "always" },
    },
  });
}
