import type { components } from "@opengent/sdk";
import {
  type InvalidateQueryFilters,
  type QueryClient,
  queryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";

import { api } from "~/api/client";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { getSessionEpoch } from "~/features/auth/session";
import { tenantKeys } from "~/features/tenants/api";
import { DEFAULT_BULK_CONCURRENCY, mapWithConcurrency } from "~/lib/concurrency";

type Project = components["schemas"]["Project"];

export type TenantMemberSummary = Awaited<
  ReturnType<typeof api.members.listTenant>
>["items"][number];

export const MEMBER_NAME_CACHE_MAX = 2000;
export const MEMBER_NAME_CACHE_TTL_MS = 60_000;
const MEMBERS_BY_ID_BATCH = 200;
const MEMBER_BUCKET_CONCURRENCY = DEFAULT_BULK_CONCURRENCY;

type MemberCacheEntry = {
  member: TenantMemberSummary;
  expiresAt: number;
};

type MemberCacheStore = {
  epoch: number;
  entries: Map<string, MemberCacheEntry>;
};

const DEFAULT_CACHE_SCOPE = {};
const memberCacheByClient = new WeakMap<object, MemberCacheStore>();

function getMemberCacheStore(scope: object | undefined): MemberCacheStore {
  const key = scope ?? DEFAULT_CACHE_SCOPE;
  const epoch = getSessionEpoch();
  let store = memberCacheByClient.get(key);
  if (!store || store.epoch !== epoch) {
    store = { epoch, entries: new Map() };
    memberCacheByClient.set(key, store);
  }
  return store;
}

function cacheEntryKey(tenant: string, userId: string): string {
  return `${tenant}\0${userId}`;
}

function peekCachedMember(
  scope: object | undefined,
  tenant: string,
  userId: string,
  now = Date.now(),
): TenantMemberSummary | undefined {
  if (!tenant || !userId) return undefined;
  const store = memberCacheByClient.get(scope ?? DEFAULT_CACHE_SCOPE);
  if (!store || store.epoch !== getSessionEpoch()) return undefined;
  const entry = store.entries.get(cacheEntryKey(tenant, userId));
  if (!entry || entry.expiresAt <= now) return undefined;
  return entry.member;
}

function readCachedMember(
  scope: object | undefined,
  tenant: string,
  userId: string,
  now = Date.now(),
): TenantMemberSummary | undefined {
  if (!tenant || !userId) return undefined;
  const store = getMemberCacheStore(scope);
  const k = cacheEntryKey(tenant, userId);
  const entry = store.entries.get(k);
  if (!entry) return undefined;
  if (entry.expiresAt <= now) {
    store.entries.delete(k);
    return undefined;
  }
  store.entries.delete(k);
  store.entries.set(k, entry);
  return entry.member;
}

export function seedMemberNameCache(
  tenant: string,
  members: readonly TenantMemberSummary[],
  scope?: object,
  now = Date.now(),
): void {
  if (!tenant || members.length === 0) return;
  const store = getMemberCacheStore(scope);
  const expiresAt = now + MEMBER_NAME_CACHE_TTL_MS;
  for (const member of members) {
    if (!member.user_id) continue;
    const k = cacheEntryKey(tenant, member.user_id);
    if (store.entries.has(k)) store.entries.delete(k);
    store.entries.set(k, { member, expiresAt });
    while (store.entries.size > MEMBER_NAME_CACHE_MAX) {
      const oldest = store.entries.keys().next().value;
      if (oldest === undefined) break;
      store.entries.delete(oldest);
    }
  }
}

export function clearMemberNameCache(scope?: object): void {
  const store = memberCacheByClient.get(scope ?? DEFAULT_CACHE_SCOPE);
  if (store) store.entries.clear();
}

export function getMemberNameCacheSize(scope?: object): number {
  const store = memberCacheByClient.get(scope ?? DEFAULT_CACHE_SCOPE);
  if (!store || store.epoch !== getSessionEpoch()) return 0;
  return store.entries.size;
}

function abortError(signal: AbortSignal | undefined): unknown {
  return signal?.reason ?? new DOMException("Aborted", "AbortError");
}

type BucketWaiter = {
  ids: readonly string[];
  signal: AbortSignal | undefined;
  aborted: boolean;
  resolve: (members: TenantMemberSummary[]) => void;
  reject: (err: unknown) => void;
  cleanup?: () => void;
};

type CoalesceBucket = {
  scope: object;
  epoch: number;
  tenant: string;
  key: string;
  waiters: BucketWaiter[];
  batchAc?: AbortController;
};

const pendingBucketsByClient = new WeakMap<object, Map<string, CoalesceBucket>>();

function getPendingBuckets(scope: object): Map<string, CoalesceBucket> {
  let map = pendingBucketsByClient.get(scope);
  if (!map) {
    map = new Map();
    pendingBucketsByClient.set(scope, map);
  }
  return map;
}

function flushMemberBucket(bucket: CoalesceBucket): void {
  const buckets = getPendingBuckets(bucket.scope);
  if (buckets.get(bucket.key) === bucket) {
    buckets.delete(bucket.key);
  }

  const liveWaiters = bucket.waiters.filter((w) => !w.aborted && !w.signal?.aborted);
  if (liveWaiters.length === 0) {
    for (const w of bucket.waiters) w.cleanup?.();
    return;
  }

  if (getSessionEpoch() !== bucket.epoch) {
    for (const w of liveWaiters) {
      w.cleanup?.();
      w.reject(abortError(w.signal));
    }
    return;
  }

  const uniqueSet = new Set<string>();
  for (const w of liveWaiters) {
    for (const id of w.ids) uniqueSet.add(id);
  }
  const uniqueIds = [...uniqueSet].sort();
  const batches: string[][] = [];
  for (let i = 0; i < uniqueIds.length; i += MEMBERS_BY_ID_BATCH) {
    batches.push(uniqueIds.slice(i, i + MEMBERS_BY_ID_BATCH));
  }

  const batchAc = new AbortController();
  bucket.batchAc = batchAc;

  void mapWithConcurrency(
    batches,
    MEMBER_BUCKET_CONCURRENCY,
    (user_id) =>
      api.members.listTenant({
        path: { tenant: bucket.tenant },
        query: { user_id, page_size: MEMBERS_BY_ID_BATCH },
        signal: batchAc.signal,
      }),
    batchAc.signal,
  ).then(
    (pages) => {
      const items = pages.flatMap((p) => p.items);
      const epochValid = getSessionEpoch() === bucket.epoch;
      if (epochValid) {
        seedMemberNameCache(bucket.tenant, items, bucket.scope);
      }
      const byId = new Map(items.map((m) => [m.user_id, m]));
      for (const w of liveWaiters) {
        w.cleanup?.();
        if (w.aborted || w.signal?.aborted) continue;
        if (!epochValid) {
          w.reject(abortError(w.signal));
          continue;
        }
        const matched: TenantMemberSummary[] = [];
        for (const id of w.ids) {
          const found = byId.get(id);
          if (found) matched.push(found);
        }
        w.resolve(matched);
      }
    },
    (err: unknown) => {
      for (const w of liveWaiters) {
        w.cleanup?.();
        if (w.aborted || w.signal?.aborted) continue;
        w.reject(err);
      }
    },
  );
}

function enqueueMemberBatch(
  scope: object,
  epoch: number,
  tenant: string,
  missingIds: readonly string[],
  signal: AbortSignal | undefined,
): Promise<TenantMemberSummary[]> {
  if (signal?.aborted) return Promise.reject(abortError(signal));
  return new Promise<TenantMemberSummary[]>((resolve, reject) => {
    const buckets = getPendingBuckets(scope);
    const key = `${epoch}\0${tenant}`;
    let bucket = buckets.get(key);
    const isNew = !bucket;
    if (!bucket) {
      bucket = {
        scope,
        epoch,
        tenant,
        key,
        waiters: [],
      };
      buckets.set(key, bucket);
    }

    const waiter: BucketWaiter = {
      ids: missingIds,
      signal,
      aborted: false,
      resolve,
      reject,
    };

    if (signal) {
      const targetBucket = bucket;
      const onAbort = () => {
        if (waiter.aborted) return;
        waiter.aborted = true;
        waiter.cleanup?.();
        waiter.reject(abortError(signal));
        if (
          targetBucket.batchAc &&
          targetBucket.waiters.every((w) => w.aborted || w.signal?.aborted)
        ) {
          targetBucket.batchAc.abort(signal.reason);
        }
      };
      signal.addEventListener("abort", onAbort, { once: true });
      waiter.cleanup = () => signal.removeEventListener("abort", onAbort);
    }

    bucket.waiters.push(waiter);

    if (isNew) {
      const targetBucket = bucket;
      queueMicrotask(() => flushMemberBucket(targetBucket));
    }
  });
}

async function loadMemberNamesById(
  client: object | undefined,
  tenant: string,
  unique: readonly string[],
  signal: AbortSignal | undefined,
): Promise<TenantMemberSummary[]> {
  const scope = client ?? DEFAULT_CACHE_SCOPE;
  const epoch = getSessionEpoch();
  const now = Date.now();
  const cached: TenantMemberSummary[] = [];
  const missing: string[] = [];
  for (const id of unique) {
    const hit = readCachedMember(scope, tenant, id, now);
    if (hit) {
      cached.push(hit);
    } else {
      missing.push(id);
    }
  }
  if (missing.length === 0) return cached;
  const fetched = await enqueueMemberBatch(scope, epoch, tenant, missing, signal);
  if (cached.length === 0) return fetched;
  const byId = new Map<string, TenantMemberSummary>();
  for (const m of cached) byId.set(m.user_id, m);
  for (const m of fetched) byId.set(m.user_id, m);
  const ordered: TenantMemberSummary[] = [];
  for (const id of unique) {
    const found = byId.get(id);
    if (found) ordered.push(found);
  }
  return ordered;
}

export const projectKeys = {
  list: (tenant: string) => tenantKeys.projects(tenant),
  pages: (tenant: string) => [...tenantKeys.projects(tenant), "page"] as const,
  detail: (tenant: string, project: string) => [...tenantKeys.projects(tenant), project] as const,
  members: (tenant: string, project: string) =>
    [...projectKeys.detail(tenant, project), "members"] as const,
  llmBudget: (tenant: string, project: string) =>
    [...projectKeys.detail(tenant, project), "llmBudget"] as const,
};

function mergeProjectForCache(prev: Project | undefined, next: Project): Project {
  if (!prev) return next;
  return {
    ...next,
    ...(next.my_role === undefined && prev.my_role !== undefined ? { my_role: prev.my_role } : {}),
    member_count: next.member_count ?? prev.member_count,
    instance_count: next.instance_count ?? prev.instance_count,
  };
}

export async function upsertProjectInCache(
  queryClient: QueryClient,
  tenant: string,
  project: Project | undefined,
): Promise<boolean> {
  if (!project?.id) return false;
  const epoch = getSessionEpoch();
  const listKey = projectKeys.list(tenant);
  const detailKey = projectKeys.detail(tenant, project.id);
  await Promise.all([
    queryClient.cancelQueries({ queryKey: listKey, exact: true }),
    queryClient.cancelQueries({ queryKey: detailKey, exact: true }),
  ]);
  if (getSessionEpoch() !== epoch) return false;
  const existingDetail = queryClient.getQueryData<Project>(detailKey);
  const existingListItem = queryClient
    .getQueryData<Project[]>(listKey)
    ?.find((item) => item.id === project.id);
  const mergedDetail = mergeProjectForCache(existingDetail ?? existingListItem, project);
  queryClient.setQueryData<Project>(detailKey, mergedDetail);
  queryClient.setQueryData<Project[]>(listKey, (prev) => {
    if (!prev) return prev;
    let found = false;
    const next = prev.map((item) => {
      if (item.id !== project.id) return item;
      found = true;
      return mergeProjectForCache(item, project);
    });
    return found ? next : [mergedDetail, ...next];
  });
  void queryClient.invalidateQueries(projectListExactStaleFilter(tenant));
  return true;
}

export async function patchProjectInCache(
  queryClient: QueryClient,
  tenant: string,
  projectId: string,
  patch: Partial<Project>,
): Promise<boolean> {
  const epoch = getSessionEpoch();
  const listKey = projectKeys.list(tenant);
  const detailKey = projectKeys.detail(tenant, projectId);
  await Promise.all([
    queryClient.cancelQueries({ queryKey: listKey, exact: true }),
    queryClient.cancelQueries({ queryKey: detailKey, exact: true }),
  ]);
  if (getSessionEpoch() !== epoch) return false;
  queryClient.setQueryData<Project>(detailKey, (prev) => (prev ? { ...prev, ...patch } : prev));
  queryClient.setQueryData<Project[]>(listKey, (prev) =>
    prev ? prev.map((item) => (item.id === projectId ? { ...item, ...patch } : item)) : prev,
  );
  void queryClient.invalidateQueries(projectListExactStaleFilter(tenant));
  void queryClient.invalidateQueries({
    queryKey: detailKey,
    exact: true,
    refetchType: "none",
  });
  return true;
}

export async function removeProjectFromCache(
  queryClient: QueryClient,
  tenant: string,
  projectId: string,
): Promise<boolean> {
  const epoch = getSessionEpoch();
  const listKey = projectKeys.list(tenant);
  const detailKey = projectKeys.detail(tenant, projectId);
  await Promise.all([
    queryClient.cancelQueries({ queryKey: listKey, exact: true }),
    queryClient.cancelQueries({ queryKey: detailKey }),
  ]);
  if (getSessionEpoch() !== epoch) return false;
  queryClient.removeQueries({ queryKey: detailKey });
  queryClient.setQueryData<Project[]>(listKey, (prev) =>
    prev ? prev.filter((item) => item.id !== projectId) : prev,
  );
  void queryClient.invalidateQueries(projectListExactStaleFilter(tenant));
  return true;
}

export function projectListExactStaleFilter(tenant: string): InvalidateQueryFilters {
  return { queryKey: projectKeys.list(tenant), exact: true, refetchType: "none" };
}

export function projectListAndPagesFilters(tenant: string): InvalidateQueryFilters[] {
  return [projectListExactStaleFilter(tenant), { queryKey: projectKeys.pages(tenant) }];
}

export function projectMemberNonVerifyFilter(
  tenant: string,
  project: string,
): InvalidateQueryFilters {
  const prefix = projectKeys.members(tenant, project);
  return {
    queryKey: prefix,
    predicate: (query) => query.queryKey[prefix.length] !== "byId",
  };
}

export function projectMemberVerifyStaleFilter(
  tenant: string,
  project: string,
): InvalidateQueryFilters {
  return {
    queryKey: [...projectKeys.members(tenant, project), "byId"],
    refetchType: "none",
  };
}

export const projectLlmBudgetQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: projectKeys.llmBudget(tenant, project),
    queryFn: ({ signal }) =>
      api.projects.getLlmBudget({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project },
        signal,
      }),
  });

export const projectQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: projectKeys.detail(tenant, project),
    queryFn: ({ signal }) =>
      api.projects.get({ headers: { "X-OpenGent-Tenant": tenant }, path: { project }, signal }),
  });

export const projectMembersQuery = (tenant: string, project: string, cursor?: string, q?: string) =>
  queryOptions({
    queryKey: [...projectKeys.members(tenant, project), "page", cursor ?? "", q ?? ""] as const,
    queryFn: ({ signal }) =>
      api.projects.listMembers({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project },
        query: {
          page_size: 50,
          ...(cursor ? { page_token: cursor } : {}),
          ...(q ? { q } : {}),
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousPage(projectKeys.members(tenant, project)),
  });

export const projectMemberSearchQuery = (tenant: string, project: string, q: string) =>
  queryOptions({
    queryKey: [...projectKeys.members(tenant, project), "search", q] as const,
    queryFn: ({ signal }) =>
      api.projects.listMembers({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project },
        query: { page_size: 20, ...(q ? { q } : {}) },
        signal,
      }),
    enabled: Boolean(tenant) && Boolean(project),
    staleTime: 30_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const tenantMemberSearchQuery = (tenant: string, q: string) =>
  queryOptions({
    queryKey: [...tenantKeys.all(tenant), "members", "search", q] as const,
    queryFn: async ({ client, signal }) => {
      const epoch = getSessionEpoch();
      const res = await api.members.listTenant({
        path: { tenant },
        query: { page_size: 20, ...(q ? { q } : {}) },
        signal,
      });
      if (getSessionEpoch() === epoch) {
        seedMemberNameCache(tenant, res.items, client);
      }
      return res;
    },
    staleTime: 30_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const projectMembersByIdsQuery = (
  tenant: string,
  project: string,
  ids: readonly string[],
) => {
  const unique = [...new Set(ids.filter(Boolean))].sort();
  return queryOptions({
    queryKey: [...projectKeys.members(tenant, project), "byId", unique] as const,
    queryFn: ({ signal }) =>
      api.projects.listMembers({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project },
        query: { user_id: unique, page_size: Math.max(unique.length, 1) },
        signal,
      }),
    enabled: Boolean(tenant) && Boolean(project) && unique.length > 0,
    staleTime: 30_000,
    gcTime: LIST_QUERY_GC_TIME_MS,
  });
};

const membersByIdQuery = (tenant: string, ids: readonly (string | undefined | null)[]) => {
  const unique = [...new Set(ids.filter((id): id is string => Boolean(id)))].sort();
  return queryOptions({
    queryKey: [...tenantKeys.all(tenant), "members", "byId", unique] as const,
    queryFn: ({ client, signal }) => loadMemberNamesById(client, tenant, unique, signal),
    enabled: Boolean(tenant) && unique.length > 0,
    staleTime: MEMBER_NAME_CACHE_TTL_MS,
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
  });
};

export function useMemberNames(tenant: string, ids: readonly (string | undefined | null)[]) {
  const client = useQueryClient();
  const query = useQuery(membersByIdQuery(tenant, ids));
  const byId = new Map<string, TenantMemberSummary>();
  for (const id of ids) {
    if (!id) continue;
    const cached = peekCachedMember(client, tenant, id);
    if (cached) byId.set(id, cached);
  }
  for (const m of query.data ?? []) {
    byId.set(m.user_id, m);
  }
  return {
    query,
    member: (id: string | undefined | null) => (id ? byId.get(id) : undefined),
    name: (id: string | undefined | null, fallback?: string) => {
      const m = id ? byId.get(id) : undefined;
      return m ? m.name || m.email : (fallback ?? id ?? "");
    },
  };
}
