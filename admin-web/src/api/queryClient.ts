import { OpenGentApiError } from "@opengent/sdk";
import {
  type EnsureQueryDataOptions,
  keepPreviousData,
  onlineManager,
  type Query,
  QueryClient,
  type QueryKey,
  replaceEqualDeep,
} from "@tanstack/react-query";

export const LIST_QUERY_GC_TIME_MS = 30_000;
export const MAX_INACTIVE_QUERIES = 48;
export const MAX_PINNED_TENANT_QUERIES = 2;
export const MAX_RETRY_AFTER_SECONDS = 120;
export const STRUCTURAL_SHARING_MAX_ITEMS = 200;

const MAX_INLINE_RETRY_AFTER_MS = 5_000;
const MAX_RETRY_AFTER_JSON_BYTES = 65_536;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isLargeCollectionPayload(value: unknown): boolean {
  if (Array.isArray(value)) {
    return value.length > STRUCTURAL_SHARING_MAX_ITEMS;
  }
  if (isRecord(value) && Array.isArray(value.items)) {
    return value.items.length > STRUCTURAL_SHARING_MAX_ITEMS;
  }
  return false;
}

export function boundedStructuralSharing(oldData: unknown, newData: unknown): unknown {
  if (oldData === newData) return newData;
  if (isLargeCollectionPayload(newData) || isLargeCollectionPayload(oldData)) {
    return newData;
  }
  return replaceEqualDeep(oldData, newData);
}

export function parseRetryAfterSeconds(
  header: string | null | undefined,
  nowMs = Date.now(),
): number | undefined {
  if (!header) return undefined;
  const trimmed = header.trim();
  if (!trimmed) return undefined;
  if (/^[+-]?(?:\d+\.?\d*|\.\d+)$/.test(trimmed)) {
    if (trimmed.startsWith("+") || trimmed.startsWith("-")) return undefined;
    const seconds = Number(trimmed);
    if (!Number.isFinite(seconds) || seconds <= 0) return undefined;
    return Math.min(seconds, MAX_RETRY_AFTER_SECONDS);
  }
  if (!trimmed.includes(":")) return undefined;
  const targetMs = Date.parse(trimmed);
  if (!Number.isFinite(targetMs)) return undefined;
  const deltaSeconds = (targetMs - nowMs) / 1000;
  if (deltaSeconds <= 0) return undefined;
  return Math.min(deltaSeconds, MAX_RETRY_AFTER_SECONDS);
}

export function retryAfterMs(error: unknown): number {
  if (!(error instanceof OpenGentApiError)) return 0;
  const details = error.details;
  if (!details || typeof details !== "object") return 0;
  const raw = (details as Record<string, unknown>).retry_after_seconds;
  if (typeof raw !== "number" || !Number.isFinite(raw) || raw <= 0) return 0;
  return Math.round(Math.min(raw, MAX_RETRY_AFTER_SECONDS) * 1000);
}

function buildWrapped429Response(response: Response, body: string, forceJsonContentType: boolean) {
  const headers = new Headers(response.headers);
  headers.delete("content-length");
  headers.delete("content-encoding");
  if (forceJsonContentType) {
    headers.set("content-type", "application/json");
  }
  const wrapped = new Response(body, {
    status: response.status,
    statusText: response.statusText,
    headers,
  });
  for (const key of ["url", "redirected", "type"] as const) {
    Object.defineProperty(wrapped, key, { value: response[key] });
  }
  return wrapped;
}

function synthesizeRateLimitBody(response: Response, retryAfterSeconds: number): string {
  return JSON.stringify({
    error: {
      code: "UNKNOWN",
      message: response.statusText || "request failed",
      details: { retry_after_seconds: retryAfterSeconds },
    },
  });
}

async function readBoundedText(response: Response, maxBytes: number): Promise<string | null> {
  const declaredLength = Number(response.headers.get("Content-Length"));
  if (Number.isFinite(declaredLength) && declaredLength > maxBytes) {
    void response.body?.cancel().catch(() => undefined);
    return null;
  }
  if (response.body) {
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let totalBytes = 0;
    let text = "";
    try {
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        if (!value) continue;
        totalBytes += value.byteLength;
        if (totalBytes > maxBytes) {
          void reader.cancel().catch(() => undefined);
          return null;
        }
        text += decoder.decode(value, { stream: true });
      }
      text += decoder.decode();
      return text;
    } catch {
      void reader.cancel().catch(() => undefined);
      return null;
    } finally {
      reader.releaseLock();
    }
  }
  try {
    const text = await response.text();
    if (new TextEncoder().encode(text).byteLength > maxBytes) {
      return null;
    }
    return text;
  } catch {
    return null;
  }
}

export function wrapFetchWithRetryAfter(baseFetch?: typeof fetch): typeof fetch {
  return async (input, init) => {
    const response = await (baseFetch ?? globalThis.fetch)(input, init);
    if (response.status !== 429 || !response.headers.has("Retry-After")) {
      return response;
    }
    const retryAfterSeconds = parseRetryAfterSeconds(response.headers.get("Retry-After"));
    if (retryAfterSeconds === undefined) {
      return response;
    }
    const contentType = response.headers.get("Content-Type")?.split(";")[0]?.trim().toLowerCase();
    const isJson = contentType === "application/json" || Boolean(contentType?.endsWith("+json"));
    if (!isJson) {
      void response.body?.cancel().catch(() => undefined);
      return buildWrapped429Response(
        response,
        synthesizeRateLimitBody(response, retryAfterSeconds),
        true,
      );
    }
    const text = await readBoundedText(response, MAX_RETRY_AFTER_JSON_BYTES);
    if (text === null) {
      return buildWrapped429Response(
        response,
        synthesizeRateLimitBody(response, retryAfterSeconds),
        true,
      );
    }
    try {
      const parsed: unknown = JSON.parse(text);
      if (isRecord(parsed) && isRecord(parsed.error) && typeof parsed.error.code === "string") {
        const existingDetails = isRecord(parsed.error.details) ? parsed.error.details : {};
        const existingRetry = existingDetails.retry_after_seconds;
        const hasValidBodyRetry =
          typeof existingRetry === "number" && Number.isFinite(existingRetry) && existingRetry > 0;
        if (hasValidBodyRetry) {
          return buildWrapped429Response(response, text, false);
        }
        parsed.error.details = {
          ...existingDetails,
          retry_after_seconds: retryAfterSeconds,
        };
        return buildWrapped429Response(response, JSON.stringify(parsed), false);
      }
    } catch {}
    return buildWrapped429Response(
      response,
      synthesizeRateLimitBody(response, retryAfterSeconds),
      true,
    );
  };
}

export function keepPreviousPage(scope: QueryKey) {
  return <T>(previous: T | undefined, query: { queryKey: QueryKey } | undefined) =>
    query && scope.every((part, i) => query.queryKey[i] === part)
      ? keepPreviousData(previous)
      : undefined;
}

function isAbortOrTimeoutError(error: unknown): boolean {
  if (
    !(
      error instanceof DOMException ||
      error instanceof Error ||
      Object.prototype.toString.call(error) === "[object DOMException]"
    )
  ) {
    return false;
  }
  const name = (error as { name?: unknown }).name;
  return name === "AbortError" || name === "TimeoutError";
}

export function isConnectivityError(error: unknown): boolean {
  if (!error) return false;
  if (error instanceof OpenGentApiError) return false;
  if (error instanceof TypeError) return true;
  if (
    error instanceof DOMException ||
    error instanceof Error ||
    Object.prototype.toString.call(error) === "[object DOMException]"
  ) {
    const name = (error as { name?: unknown }).name;
    if (name === "TimeoutError" || name === "AbortError") return true;
    const message = (error as { message?: unknown }).message;
    if (
      typeof message === "string" &&
      /network|offline|failed to fetch|load failed|connection|econn|etimedout/i.test(message)
    ) {
      return true;
    }
  }
  return false;
}

export function shouldRetry(failureCount: number, error: unknown): boolean {
  if (isAbortOrTimeoutError(error)) {
    return false;
  }
  if (typeof navigator !== "undefined" && navigator.onLine === false) {
    return false;
  }
  if (error instanceof OpenGentApiError && error.status >= 400 && error.status < 500) {
    if (error.status === 408) return failureCount < 2;
    if (error.status === 429) {
      if (retryAfterMs(error) > MAX_INLINE_RETRY_AFTER_MS) return false;
      return failureCount < 2;
    }
    return false;
  }
  return failureCount < 2;
}

export function queryRetryDelay(attemptIndex: number, error: unknown): number {
  const exponential = Math.min(1000 * 2 ** attemptIndex, 30_000);
  const hint = retryAfterMs(error);
  return hint > exponential ? hint : exponential;
}

export function isRateLimitCooldownActive(
  state:
    | {
        status?: string;
        error?: unknown;
        errorUpdatedAt?: number;
        dataUpdatedAt?: number;
      }
    | undefined,
  nowMs = Date.now(),
): boolean {
  if (!state?.error || !state.errorUpdatedAt) return false;
  if (state.dataUpdatedAt && state.dataUpdatedAt >= state.errorUpdatedAt) return false;
  const delayMs = retryAfterMs(state.error);
  return delayMs > 0 && state.errorUpdatedAt + delayMs > nowMs;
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
  if (state && state.data === undefined && isRateLimitCooldownActive(state)) {
    throw state.error;
  }
  if (typeof navigator !== "undefined" && navigator.onLine === false) {
    throw new TypeError("Network offline");
  }
  return queryClient.ensureQueryData({ ...options, networkMode: "always" });
}

export type ActiveTenantScope = { id?: string; slug?: string };

const activeTenantSetterByClient = new WeakMap<
  QueryClient,
  (scope: ActiveTenantScope | null) => void
>();

export function setQueryClientActiveTenant(
  queryClient: QueryClient,
  scope: ActiveTenantScope | null,
): void {
  activeTenantSetterByClient.get(queryClient)?.(scope);
}

export function isPinnedSingletonKey(queryKey: QueryKey): boolean {
  const root = queryKey[0];
  if (root === "me") {
    if (queryKey.length === 1) return true;
    if (queryKey.length === 2) {
      return queryKey[1] === "profile" || queryKey[1] === "notifications";
    }
    return (
      queryKey.length === 3 &&
      queryKey[1] === "notifications" &&
      (queryKey[2] === "all" || queryKey[2] === "unread")
    );
  }
  if (root === "public") {
    return (
      queryKey.length === 2 && (queryKey[1] === "branding" || queryKey[1] === "signup-options")
    );
  }
  if (root === "catalog") {
    return (
      queryKey.length === 2 &&
      (queryKey[1] === "runtimes" || queryKey[1] === "agents" || queryKey[1] === "providers")
    );
  }
  return false;
}

export function isPinnedTenantKey(queryKey: QueryKey): boolean {
  return (
    queryKey[0] === "tenant" &&
    queryKey.length === 3 &&
    typeof queryKey[1] === "string" &&
    queryKey[1].length > 0 &&
    (queryKey[2] === "detail" || queryKey[2] === "projects")
  );
}

function syncOnlineManager(): void {
  if (typeof window === "undefined" || typeof window.addEventListener !== "function") return;
  onlineManager.setEventListener((setOnline) => {
    const sync = () => setOnline(typeof navigator === "undefined" || navigator.onLine !== false);
    const onOnline = () => setOnline(true);
    const onOffline = () => setOnline(false);
    sync();
    window.addEventListener("online", onOnline, false);
    window.addEventListener("offline", onOffline, false);
    return () => {
      window.removeEventListener("online", onOnline);
      window.removeEventListener("offline", onOffline);
    };
  });
}

export function createQueryClient(options?: { maxInactiveQueries?: number }): QueryClient {
  syncOnlineManager();
  const maxInactive = Math.max(0, options?.maxInactiveQueries ?? MAX_INACTIVE_QUERIES);
  const client = new QueryClient({
    defaultOptions: {
      queries: {
        retry: shouldRetry,
        retryDelay: queryRetryDelay,
        retryOnMount: (query) => !isRateLimitCooldownActive(query.state),
        refetchOnMount: (query) => !isRateLimitCooldownActive(query.state),
        staleTime: 15_000,
        structuralSharing: boundedStructuralSharing,
        refetchOnWindowFocus: false,
        refetchOnReconnect: (query) =>
          query.state.status === "error" && isConnectivityError(query.state.error)
            ? "always"
            : false,
      },
      mutations: { retry: false, networkMode: "always" },
    },
  });

  const basePrefetchQuery = client.prefetchQuery.bind(client);
  client.prefetchQuery = ((options) => {
    const state = client.getQueryState(options.queryKey);
    if (isRateLimitCooldownActive(state)) {
      return Promise.resolve();
    }
    return basePrefetchQuery(options);
  }) as typeof client.prefetchQuery;

  const basePrefetchInfiniteQuery = client.prefetchInfiniteQuery.bind(client);
  client.prefetchInfiniteQuery = ((options) => {
    const state = client.getQueryState(options.queryKey);
    if (isRateLimitCooldownActive(state)) {
      return Promise.resolve();
    }
    return basePrefetchInfiniteQuery(options);
  }) as typeof client.prefetchInfiniteQuery;

  const cache = client.getQueryCache();
  const inactiveQueries = new Set<Query>();
  const pinnedTenantQueries = new Set<Query>();
  let activeTenantManaged = false;
  const activeTenantKeys = new Set<string>();

  const isActivePinnedTenant = (queryKey: QueryKey): boolean =>
    isPinnedTenantKey(queryKey) && activeTenantKeys.has(queryKey[1] as string);

  const evictOverflow = (protectedQuery?: Query) => {
    if (inactiveQueries.size <= maxInactive) return;
    for (const candidate of inactiveQueries) {
      if (inactiveQueries.size <= maxInactive) break;
      if (
        candidate.getObserversCount() > 0 ||
        isPinnedSingletonKey(candidate.queryKey) ||
        (activeTenantManaged && isActivePinnedTenant(candidate.queryKey)) ||
        pinnedTenantQueries.has(candidate)
      ) {
        inactiveQueries.delete(candidate);
        continue;
      }
      if (candidate.state.fetchStatus === "fetching") {
        continue;
      }
      if (protectedQuery && candidate === protectedQuery && maxInactive > 0) {
        continue;
      }
      inactiveQueries.delete(candidate);
      cache.remove(candidate);
    }
  };

  const trackInactive = (query: Query) => {
    if (query.getObserversCount() > 0) {
      inactiveQueries.delete(query);
      pinnedTenantQueries.delete(query);
      return;
    }
    if (isPinnedSingletonKey(query.queryKey)) {
      inactiveQueries.delete(query);
      return;
    }
    if (isPinnedTenantKey(query.queryKey)) {
      if (activeTenantManaged) {
        if (activeTenantKeys.has(query.queryKey[1] as string)) {
          inactiveQueries.delete(query);
          pinnedTenantQueries.delete(query);
          pinnedTenantQueries.add(query);
          return;
        }
        pinnedTenantQueries.delete(query);
      } else {
        inactiveQueries.delete(query);
        pinnedTenantQueries.delete(query);
        pinnedTenantQueries.add(query);
        while (pinnedTenantQueries.size > MAX_PINNED_TENANT_QUERIES) {
          const oldestPinned = pinnedTenantQueries.values().next().value;
          if (!oldestPinned) break;
          pinnedTenantQueries.delete(oldestPinned);
          if (
            oldestPinned.getObserversCount() === 0 &&
            cache.get(oldestPinned.queryHash) === oldestPinned
          ) {
            inactiveQueries.delete(oldestPinned);
            inactiveQueries.add(oldestPinned);
          }
        }
        evictOverflow();
        return;
      }
    }
    inactiveQueries.delete(query);
    inactiveQueries.add(query);
    evictOverflow(query);
  };

  activeTenantSetterByClient.set(client, (scope) => {
    activeTenantManaged = true;
    activeTenantKeys.clear();
    if (scope?.slug) activeTenantKeys.add(scope.slug);
    if (scope?.id) activeTenantKeys.add(scope.id);

    for (const query of pinnedTenantQueries) {
      if (!isActivePinnedTenant(query.queryKey)) {
        pinnedTenantQueries.delete(query);
        if (query.getObserversCount() === 0 && cache.get(query.queryHash) === query) {
          inactiveQueries.delete(query);
          inactiveQueries.add(query);
        }
      }
    }
    for (const query of inactiveQueries) {
      if (isActivePinnedTenant(query.queryKey)) {
        inactiveQueries.delete(query);
        pinnedTenantQueries.add(query);
      }
    }
    evictOverflow();
  });

  cache.subscribe((event) => {
    if (event.type === "removed" || event.type === "observerAdded") {
      inactiveQueries.delete(event.query);
      pinnedTenantQueries.delete(event.query);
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
      event.query.getObserversCount() === 0 &&
      event.query.state.fetchStatus !== "fetching"
    ) {
      if (event.action.type === "invalidate" && inactiveQueries.has(event.query)) {
        return;
      }
      trackInactive(event.query);
    }
  });

  return client;
}
