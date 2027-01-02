import { collect, OpenGentApiError } from "@opengent/sdk";

import { api } from "~/api/client";
import {
  type GatewayProvider,
  type Protocol,
  type RouteGroup,
  type RouteMemberInput,
  toMemberInput,
} from "~/features/model-gateway/api";
import { DEFAULT_BULK_CONCURRENCY, mapWithConcurrency } from "~/lib/concurrency";

export type AutoPublishModelTarget = {
  backendModel: string;
  modelSlug: string;
  displayName?: string;
  protocol: Protocol;
  protocols?: readonly Protocol[];
};

export type AutoPublishSummary = {
  created: number;
  updated: number;
  skipped: number;
  skippedDraftsOrScope: number;
  failed: { model: string; error: unknown }[];
};

export type AutoPublishOptions = {
  signal?: AbortSignal;
  onGroupMutated?: (group: RouteGroup) => void;
};

const MODEL_GAPS_RE = /[\s_-]+/g;
const CIRCUIT_BREAKER_THRESHOLD = 3;
const MAX_ROUTE_MEMBERS = 20;

function isDigitChar(ch: string): boolean {
  return ch >= "0" && ch <= "9";
}

function isSnapshotDate(s: string): boolean {
  if (!/^\d+$/.test(s)) return false;
  if (s.length === 8 && s.startsWith("20")) {
    const mm = Number(s.slice(4, 6));
    const dd = Number(s.slice(6, 8));
    return mm >= 1 && mm <= 12 && dd >= 1 && dd <= 31;
  }
  if (s.length === 6) {
    const yy = Number(s.slice(0, 2));
    const mm = Number(s.slice(2, 4));
    const dd = Number(s.slice(4, 6));
    return yy >= 23 && yy <= 39 && mm >= 1 && mm <= 12 && dd >= 1 && dd <= 31;
  }
  return false;
}

export function canonicalModelKey(id: string): string {
  let k = id.trim().toLowerCase();
  const slash = k.lastIndexOf("/");
  if (slash >= 0) {
    k = k.slice(slash + 1);
  }
  k = k.replace(MODEL_GAPS_RE, "-").replace(/^-+|-+$/g, "");
  if (k.length >= 3) {
    const chars = Array.from(k);
    for (let i = 1; i + 1 < chars.length; i += 1) {
      const ch = chars[i]!;
      if ((ch === "." || ch === "p") && isDigitChar(chars[i - 1]!) && isDigitChar(chars[i + 1]!)) {
        chars[i] = "-";
      }
    }
    k = chars.join("");
  }
  const sep = Math.max(k.lastIndexOf("-"), k.lastIndexOf("@"));
  if (sep > 0 && isSnapshotDate(k.slice(sep + 1))) {
    k = k.slice(0, sep);
  }
  return k;
}

export function isExplicitModelAlias(backendModel: string, modelSlug: string): boolean {
  const slug = modelSlug.trim();
  const backend = backendModel.trim();
  if (!slug || !backend) return false;
  if (slug.toLowerCase() === backend.toLowerCase()) return false;
  const slugCanon = canonicalModelKey(slug);
  const backendCanon = canonicalModelKey(backend);
  return Boolean(slugCanon && backendCanon && slugCanon !== backendCanon);
}

export function preferredProtocolForModel(
  backendModel: string,
  protocols: readonly Protocol[],
): Protocol {
  const low = backendModel.toLowerCase();
  const order: Protocol[] = low.includes("claude")
    ? ["anthropic", "chat", "responses", "gemini"]
    : low.includes("gemini")
      ? ["gemini", "chat", "responses", "anthropic"]
      : low.startsWith("gpt-") ||
          low.startsWith("o1") ||
          low.startsWith("o3") ||
          low.startsWith("o4")
        ? ["responses", "chat", "anthropic", "gemini"]
        : ["chat", "anthropic", "responses", "gemini"];
  for (const p of order) {
    if (protocols.includes(p)) return p;
  }
  return protocols[0]!;
}

export function providerCoversRouteGroupScope(
  providerProjects: readonly string[],
  groupProjects: readonly string[],
  providerProjectSet?: ReadonlySet<string>,
): boolean {
  if (providerProjects.length === 0) return true;
  if (groupProjects.length === 0) return false;
  const set = providerProjectSet ?? new Set(providerProjects);
  return groupProjects.every((id) => set.has(id));
}

function isAbortError(error: unknown, signal?: AbortSignal): boolean {
  return (
    Boolean(signal?.aborted) ||
    (typeof error === "object" &&
      error !== null &&
      "name" in error &&
      (error as { name?: unknown }).name === "AbortError")
  );
}

function isTransientConnectivityError(error: unknown): boolean {
  if (typeof error === "object" && error !== null) {
    const rec = error as { status?: unknown; code?: unknown; name?: unknown };
    if (typeof rec.status === "number") {
      return rec.status >= 500 || rec.status === 408 || rec.status === 429;
    }
    if (rec.name === "AbortError") {
      return false;
    }
    if (rec.name === "TimeoutError") {
      return true;
    }
    if (error instanceof TypeError) {
      return true;
    }
    if (rec.code === "INTERNAL" || rec.code === "UNAVAILABLE" || rec.code === "DEADLINE_EXCEEDED") {
      return true;
    }
    if (typeof rec.code === "string" && rec.code !== "") {
      return false;
    }
  }
  if (error instanceof TypeError) return true;
  if (typeof navigator !== "undefined" && navigator.onLine === false) return true;
  return false;
}

function invalidMemberIndexFromError(error: unknown): number | null {
  if (typeof error !== "object" || error === null) return null;
  const rec = error as { code?: unknown; details?: unknown };
  if (rec.code !== "INVALID_STATE") return null;
  if (typeof rec.details !== "object" || rec.details === null) return null;
  const idx = (rec.details as { member_index?: unknown }).member_index;
  return typeof idx === "number" && Number.isInteger(idx) ? idx : null;
}

function isConflictError(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "code" in error &&
    (error as { code?: unknown }).code === "CONFLICT"
  );
}

function staticCandidateRank(
  group: RouteGroup,
  provider: GatewayProvider,
  canonical: string,
  providerProjectSet: ReadonlySet<string> | undefined,
): number {
  const cleanPublished =
    group.status === "published" &&
    !group.has_unpublished_changes &&
    providerCoversRouteGroupScope(
      provider.allowed_project_ids,
      group.allowed_project_ids,
      providerProjectSet,
    );
  if (cleanPublished) {
    if (group.managed_mode === "auto" && group.auto_model_key?.toLowerCase() === canonical) {
      return 1;
    }
    return 2;
  }
  if (group.status === "published") return 3;
  if (group.status === "disabled" && group.members.length === 0) return 4;
  return 5;
}

type CanonicalIndexEntry = {
  bestStatic: RouteGroup;
  byMemberModel: Map<string, RouteGroup>;
};

function findMatchingRouteGroup(
  bySlugLower: ReadonlyMap<string, RouteGroup>,
  byCanonical: ReadonlyMap<string, RouteGroup[]>,
  canonicalIndexCache: Map<string, CanonicalIndexEntry>,
  provider: GatewayProvider,
  providerProjectSet: ReadonlySet<string> | undefined,
  slug: string,
  backendModel: string,
): RouteGroup | undefined {
  const exact = bySlugLower.get(slug.toLowerCase());
  if (exact) return exact;
  const canonical = isExplicitModelAlias(backendModel, slug)
    ? canonicalModelKey(slug)
    : canonicalModelKey(backendModel) || canonicalModelKey(slug);
  if (!canonical) return undefined;
  const matches = byCanonical.get(canonical);
  if (!matches || matches.length === 0) return undefined;
  if (matches.length === 1) return matches[0];
  let entry = canonicalIndexCache.get(canonical);
  if (!entry) {
    const byMemberModel = new Map<string, RouteGroup>();
    let bestStatic = matches[0]!;
    let bestRank = staticCandidateRank(bestStatic, provider, canonical, providerProjectSet);
    for (let i = 0; i < matches.length; i += 1) {
      const cand = matches[i]!;
      for (const m of cand.members) {
        if (m.provider_id === provider.id && !byMemberModel.has(m.backend_model)) {
          byMemberModel.set(m.backend_model, cand);
        }
      }
      if (i > 0) {
        const rank = staticCandidateRank(cand, provider, canonical, providerProjectSet);
        if (rank < bestRank) {
          bestStatic = cand;
          bestRank = rank;
        }
      }
    }
    entry = { bestStatic, byMemberModel };
    canonicalIndexCache.set(canonical, entry);
  }
  return entry.byMemberModel.get(backendModel) ?? entry.bestStatic;
}

function isProviderDisabled(
  tenant: string,
  providerId: string,
  cache: Map<string, Promise<boolean>>,
  verifiedDisabledIds: Set<string>,
  signalOpt: { signal?: AbortSignal },
): Promise<boolean> {
  const cached = cache.get(providerId);
  if (cached) return cached;
  const pending = api.modelGateway
    .getProvider({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { provider: providerId },
      ...signalOpt,
    })
    .then(
      (prov) => {
        const disabled = prov.status === "disabled";
        if (disabled) {
          verifiedDisabledIds.add(providerId);
        }
        return disabled;
      },
      (err: unknown) => {
        if (cache.get(providerId) === pending) {
          cache.delete(providerId);
        }
        if (isAbortError(err, signalOpt.signal)) {
          throw err;
        }
        return false;
      },
    );
  cache.set(providerId, pending);
  return pending;
}

async function publishUpdatedMembers(opts: {
  tenant: string;
  current: RouteGroup;
  providerId: string;
  nextMembers: RouteMemberInput[];
  targetIndices: ReadonlySet<number>;
  reviveDisabled: boolean;
  disabledProviderCache: Map<string, Promise<boolean>>;
  verifiedDisabledIds: Set<string>;
  signalOpt: { signal?: AbortSignal };
}): Promise<RouteGroup> {
  const members = opts.nextMembers.map((m) => ({ ...m }));
  const preserveAuto =
    opts.current.managed_mode === "auto" && Boolean(opts.current.auto_model_key?.trim());
  const maxRetries = opts.current.strategy === "manual" ? 0 : opts.current.members.length;

  const disableVerifiedMembers = () => {
    if (opts.current.strategy === "manual" || opts.verifiedDisabledIds.size === 0) return;
    for (let i = 0; i < members.length; i += 1) {
      const m = members[i]!;
      if (
        !opts.targetIndices.has(i) &&
        m.provider_id !== opts.providerId &&
        m.enabled !== false &&
        opts.verifiedDisabledIds.has(m.provider_id)
      ) {
        members[i] = { ...m, enabled: false };
      }
    }
  };

  for (let attempt = 0; attempt <= maxRetries; attempt += 1) {
    disableVerifiedMembers();
    try {
      return await api.modelRouteGroups.update({
        headers: { "X-OpenGent-Tenant": opts.tenant },
        path: { route_group: opts.current.id },
        body: {
          expected_version: opts.current.draft_version,
          ...(opts.reviveDisabled ? { status: "published" as const } : {}),
          ...(preserveAuto ? { managed_mode: "auto" as const } : {}),
          members,
          publish: true,
        },
        ...opts.signalOpt,
      });
    } catch (error) {
      const badIdx = invalidMemberIndexFromError(error);
      if (
        attempt < maxRetries &&
        badIdx !== null &&
        badIdx >= 0 &&
        badIdx < members.length &&
        !opts.targetIndices.has(badIdx) &&
        members[badIdx]!.provider_id !== opts.providerId &&
        members[badIdx]!.enabled !== false &&
        (await isProviderDisabled(
          opts.tenant,
          members[badIdx]!.provider_id,
          opts.disabledProviderCache,
          opts.verifiedDisabledIds,
          opts.signalOpt,
        ))
      ) {
        members[badIdx] = { ...members[badIdx]!, enabled: false };
        continue;
      }
      throw error;
    }
  }
  throw new Error("unreachable");
}

function resolveTargetProtocols(target: AutoPublishModelTarget): {
  allowedProtos: readonly Protocol[];
  chosenProtocol: Protocol;
} {
  const allowedProtos =
    target.protocols && target.protocols.length > 0 ? target.protocols : [target.protocol];
  const chosenProtocol =
    target.protocols && target.protocols.length > 0
      ? preferredProtocolForModel(target.backendModel, target.protocols)
      : target.protocol;
  return { allowedProtos, chosenProtocol };
}

function normalizeOptions(signalOrOpts?: AbortSignal | AutoPublishOptions): AutoPublishOptions {
  if (!signalOrOpts) return {};
  if (typeof signalOrOpts === "object" && "aborted" in signalOrOpts) {
    return { signal: signalOrOpts };
  }
  return signalOrOpts;
}

export async function autoPublishRouteGroupsForProvider(
  tenant: string,
  provider: GatewayProvider,
  targets: readonly AutoPublishModelTarget[],
  signalOrOpts?: AbortSignal | AutoPublishOptions,
): Promise<AutoPublishSummary> {
  const opts = normalizeOptions(signalOrOpts);
  const { signal } = opts;
  const summary: AutoPublishSummary = {
    created: 0,
    updated: 0,
    skipped: 0,
    skippedDraftsOrScope: 0,
    failed: [],
  };
  if (targets.length === 0 || provider.status !== "active") {
    return summary;
  }

  const headers = { "X-OpenGent-Tenant": tenant };
  const signalOpt = signal ? { signal } : {};
  const providerProjectSet =
    provider.allowed_project_ids.length > 0 ? new Set(provider.allowed_project_ids) : undefined;
  const disabledProviderCache = new Map<string, Promise<boolean>>();
  const verifiedDisabledIds = new Set<string>();

  const existingGroups = await collect((page_token) =>
    api.modelRouteGroups.list({
      headers,
      query: { page_size: 200, page_token },
      ...signalOpt,
    }),
  );
  const bySlugLower = new Map<string, RouteGroup>();
  const byCanonical = new Map<string, RouteGroup[]>();
  const addCanonical = (key: string, group: RouteGroup) => {
    if (!key) return;
    const list = byCanonical.get(key);
    if (!list) {
      byCanonical.set(key, [group]);
    } else if (!list.some((g) => g.id === group.id)) {
      list.push(group);
    }
  };
  for (const g of existingGroups) {
    const lowSlug = g.model_slug.toLowerCase();
    if (!bySlugLower.has(lowSlug)) {
      bySlugLower.set(lowSlug, g);
    }
    if (g.auto_model_key) {
      addCanonical(g.auto_model_key.toLowerCase(), g);
    }
    addCanonical(canonicalModelKey(g.model_slug), g);
  }

  type TargetBucketItem = {
    order: number;
    slug: string;
    target: AutoPublishModelTarget;
  };
  type TargetBucket = {
    initialGroup?: RouteGroup;
    items: TargetBucketItem[];
  };

  const canonicalIndexCache = new Map<string, CanonicalIndexEntry>();
  const buckets: TargetBucket[] = [];
  const bucketByKey = new Map<string, TargetBucket>();
  for (let i = 0; i < targets.length; i += 1) {
    const target = targets[i]!;
    const slug = target.modelSlug.trim();
    if (!slug) continue;
    const matched = findMatchingRouteGroup(
      bySlugLower,
      byCanonical,
      canonicalIndexCache,
      provider,
      providerProjectSet,
      slug,
      target.backendModel,
    );
    const key = matched ? `existing:${matched.id}` : `new:${slug.toLowerCase()}`;
    let bucket = bucketByKey.get(key);
    if (!bucket) {
      bucket = { initialGroup: matched, items: [] };
      bucketByKey.set(key, bucket);
      buckets.push(bucket);
    }
    bucket.items.push({ order: i, slug, target });
  }

  type Outcome =
    | { order: number; kind: "created" | "updated" | "skipped" | "skippedDraftsOrScope" }
    | { order: number; kind: "failed"; model: string; error: unknown };

  let consecutiveTransientFailures = 0;
  let circuitTrippedError: unknown = null;

  const recordSuccess = () => {
    consecutiveTransientFailures = 0;
  };

  const recordFailure = (error: unknown) => {
    if (isTransientConnectivityError(error)) {
      consecutiveTransientFailures += 1;
      if (
        consecutiveTransientFailures >= CIRCUIT_BREAKER_THRESHOLD &&
        circuitTrippedError === null
      ) {
        circuitTrippedError = error;
      }
    } else {
      consecutiveTransientFailures = 0;
    }
  };

  const mergeAndPublishExisting = async (
    current: RouteGroup,
    items: readonly TargetBucketItem[],
  ): Promise<Outcome[]> => {
    const first = items[0]!;
    if (signal?.aborted) {
      throw signal.reason ?? new DOMException("Aborted", "AbortError");
    }
    if (circuitTrippedError !== null) {
      return [
        { order: first.order, kind: "failed", model: first.slug, error: circuitTrippedError },
      ];
    }
    const isEmptyDisabled = current.status === "disabled" && current.members.length === 0;
    if (current.status === "disabled" && !isEmptyDisabled) {
      return [{ order: first.order, kind: "skipped" }];
    }
    if (
      !providerCoversRouteGroupScope(
        provider.allowed_project_ids,
        current.allowed_project_ids,
        providerProjectSet,
      ) ||
      (!isEmptyDisabled &&
        (current.status !== "published" || Boolean(current.has_unpublished_changes)))
    ) {
      return [{ order: first.order, kind: "skippedDraftsOrScope" }];
    }

    const workingMembers = current.members.map(toMemberInput);
    const memberIndicesByBackend = new Map<string, number[]>();
    for (let i = 0; i < workingMembers.length; i += 1) {
      const m = workingMembers[i]!;
      if (m.provider_id !== provider.id) continue;
      const list = memberIndicesByBackend.get(m.backend_model);
      if (list) list.push(i);
      else memberIndicesByBackend.set(m.backend_model, [i]);
    }
    const targetIndices = new Set<number>();
    const pendingItems: TargetBucketItem[] = [];
    const overflowOutcomes: Outcome[] = [];

    for (const item of items) {
      const { allowedProtos, chosenProtocol } = resolveTargetProtocols(item.target);
      const matchingIndices = memberIndicesByBackend.get(item.target.backendModel);
      const alreadyActive =
        matchingIndices !== undefined &&
        matchingIndices.some((idx) => {
          const m = workingMembers[idx]!;
          return (
            m.enabled !== false &&
            (m.protocol === chosenProtocol || allowedProtos.includes(m.protocol))
          );
        });
      if (alreadyActive) continue;

      let reusableIdx = -1;
      if (matchingIndices) {
        for (const idx of matchingIndices) {
          if (workingMembers[idx]!.protocol === chosenProtocol) {
            reusableIdx = idx;
            break;
          }
        }
        if (reusableIdx < 0) {
          for (const idx of matchingIndices) {
            if (allowedProtos.includes(workingMembers[idx]!.protocol)) {
              reusableIdx = idx;
              break;
            }
          }
        }
        if (reusableIdx < 0 && matchingIndices.length > 0) {
          reusableIdx = matchingIndices[0]!;
        }
      }

      if (reusableIdx >= 0) {
        const existing = workingMembers[reusableIdx]!;
        const nextProto = allowedProtos.includes(existing.protocol)
          ? existing.protocol
          : chosenProtocol;
        workingMembers[reusableIdx] = { ...existing, protocol: nextProto, enabled: true };
        targetIndices.add(reusableIdx);
      } else if (workingMembers.length >= MAX_ROUTE_MEMBERS) {
        overflowOutcomes.push({
          order: item.order,
          kind: "failed",
          model: item.slug,
          error: new OpenGentApiError(
            400,
            "INVALID_ARGUMENT",
            `members must have at most ${MAX_ROUTE_MEMBERS} members`,
            { field: "members" },
          ),
        });
        continue;
      } else {
        const newIdx = workingMembers.length;
        workingMembers.push({
          provider_id: provider.id,
          backend_model: item.target.backendModel,
          protocol: chosenProtocol,
          weight: 1,
          enabled: true,
        });
        if (matchingIndices) matchingIndices.push(newIdx);
        else memberIndicesByBackend.set(item.target.backendModel, [newIdx]);
        targetIndices.add(newIdx);
      }
      pendingItems.push(item);
    }

    if (pendingItems.length === 0) {
      if (overflowOutcomes.length > 0) {
        return overflowOutcomes;
      }
      return [{ order: first.order, kind: "skipped" }];
    }

    try {
      const updated = await publishUpdatedMembers({
        tenant,
        current,
        providerId: provider.id,
        nextMembers: workingMembers,
        targetIndices,
        reviveDisabled: isEmptyDisabled,
        disabledProviderCache,
        verifiedDisabledIds,
        signalOpt,
      });
      recordSuccess();
      opts.onGroupMutated?.(updated);
      return [{ order: pendingItems[0]!.order, kind: "updated" }, ...overflowOutcomes];
    } catch (error) {
      if (isAbortError(error, signal)) {
        throw error;
      }
      recordFailure(error);
      return [
        { order: pendingItems[0]!.order, kind: "failed", model: pendingItems[0]!.slug, error },
        ...overflowOutcomes,
      ];
    }
  };

  const bucketOutcomes = await mapWithConcurrency(
    buckets,
    DEFAULT_BULK_CONCURRENCY,
    async (bucket): Promise<Outcome[]> => {
      if (bucket.initialGroup) {
        return mergeAndPublishExisting(bucket.initialGroup, bucket.items);
      }
      const outcomes: Outcome[] = [];
      let current: RouteGroup | undefined;
      let startIdx = 0;

      while (startIdx < bucket.items.length && !current) {
        const item = bucket.items[startIdx]!;
        startIdx += 1;
        if (signal?.aborted) {
          throw signal.reason ?? new DOMException("Aborted", "AbortError");
        }
        if (circuitTrippedError !== null) {
          outcomes.push({
            order: item.order,
            kind: "failed",
            model: item.slug,
            error: circuitTrippedError,
          });
          continue;
        }
        const { chosenProtocol } = resolveTargetProtocols(item.target);
        try {
          const preferredName = (item.target.displayName?.trim() || item.slug).slice(0, 100);
          const fallbackName = item.slug.slice(0, 100);
          const createWith = (name: string) =>
            api.modelRouteGroups.create({
              headers,
              body: {
                name,
                model_slug: item.slug,
                strategy: "order",
                allowed_project_ids: provider.allowed_project_ids,
                members: [
                  {
                    provider_id: provider.id,
                    backend_model: item.target.backendModel,
                    protocol: chosenProtocol,
                    weight: 1,
                    enabled: true,
                  },
                ],
                publish: true,
              },
              ...signalOpt,
            });
          try {
            current = await createWith(preferredName);
          } catch (createErr) {
            if (preferredName !== fallbackName && isConflictError(createErr)) {
              current = await createWith(fallbackName);
            } else {
              throw createErr;
            }
          }
          recordSuccess();
          opts.onGroupMutated?.(current);
          outcomes.push({ order: item.order, kind: "created" });
        } catch (error) {
          if (isAbortError(error, signal)) {
            throw error;
          }
          recordFailure(error);
          outcomes.push({ order: item.order, kind: "failed", model: item.slug, error });
        }
      }

      if (current && startIdx < bucket.items.length) {
        const restOutcomes = await mergeAndPublishExisting(current, bucket.items.slice(startIdx));
        outcomes.push(...restOutcomes);
      }

      return outcomes;
    },
    signal,
  );

  const orderedOutcomes = bucketOutcomes.flat().sort((a, b) => a.order - b.order);
  for (const outcome of orderedOutcomes) {
    if (outcome.kind === "failed") {
      summary.failed.push({ model: outcome.model, error: outcome.error });
    } else {
      summary[outcome.kind] += 1;
    }
  }

  return summary;
}
