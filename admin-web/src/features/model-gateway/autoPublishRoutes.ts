import { collect } from "@opengent/sdk";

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

const MODEL_GAPS_RE = /[\s_-]+/g;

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
): boolean {
  if (providerProjects.length === 0) return true;
  if (groupProjects.length === 0) return false;
  const set = new Set(providerProjects);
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

function candidateRank(
  group: RouteGroup,
  provider: GatewayProvider,
  backendModel: string,
  canonical: string,
): number {
  const hasSameMember = group.members.some(
    (m) => m.provider_id === provider.id && m.backend_model === backendModel,
  );
  if (hasSameMember) return 0;
  const cleanPublished =
    group.status === "published" &&
    !group.has_unpublished_changes &&
    providerCoversRouteGroupScope(provider.allowed_project_ids, group.allowed_project_ids);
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

function findMatchingRouteGroup(
  bySlugLower: ReadonlyMap<string, RouteGroup>,
  byCanonical: ReadonlyMap<string, RouteGroup[]>,
  provider: GatewayProvider,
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
  let best = matches[0]!;
  let bestRank = candidateRank(best, provider, backendModel, canonical);
  for (let i = 1; i < matches.length; i += 1) {
    const cand = matches[i]!;
    const rank = candidateRank(cand, provider, backendModel, canonical);
    if (rank < bestRank) {
      best = cand;
      bestRank = rank;
    }
  }
  return best;
}

async function isProviderDisabled(
  tenant: string,
  providerId: string,
  cache: Map<string, boolean>,
  signalOpt: { signal?: AbortSignal },
): Promise<boolean> {
  const cached = cache.get(providerId);
  if (cached !== undefined) return cached;
  try {
    const prov = await api.modelGateway.getProvider({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { provider: providerId },
      ...signalOpt,
    });
    const disabled = prov.status === "disabled";
    cache.set(providerId, disabled);
    return disabled;
  } catch (err) {
    if (isAbortError(err, signalOpt.signal)) {
      throw err;
    }
    cache.set(providerId, false);
    return false;
  }
}

async function publishUpdatedMembers(opts: {
  tenant: string;
  current: RouteGroup;
  providerId: string;
  nextMembers: RouteMemberInput[];
  targetIndex: number;
  reviveDisabled: boolean;
  disabledProviderCache: Map<string, boolean>;
  signalOpt: { signal?: AbortSignal };
}): Promise<RouteGroup> {
  const members = opts.nextMembers.map((m) => ({ ...m }));
  const preserveAuto =
    opts.current.managed_mode === "auto" && Boolean(opts.current.auto_model_key?.trim());
  const maxRetries = opts.current.strategy === "manual" ? 0 : opts.current.members.length;
  for (let attempt = 0; attempt <= maxRetries; attempt += 1) {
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
        badIdx !== opts.targetIndex &&
        members[badIdx]!.provider_id !== opts.providerId &&
        members[badIdx]!.enabled !== false &&
        (await isProviderDisabled(
          opts.tenant,
          members[badIdx]!.provider_id,
          opts.disabledProviderCache,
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

export async function autoPublishRouteGroupsForProvider(
  tenant: string,
  provider: GatewayProvider,
  targets: readonly AutoPublishModelTarget[],
  signal?: AbortSignal,
): Promise<AutoPublishSummary> {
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
  const disabledProviderCache = new Map<string, boolean>();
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

  const buckets: TargetBucket[] = [];
  const bucketByKey = new Map<string, TargetBucket>();
  for (let i = 0; i < targets.length; i += 1) {
    const target = targets[i]!;
    const slug = target.modelSlug.trim();
    if (!slug) continue;
    const matched = findMatchingRouteGroup(
      bySlugLower,
      byCanonical,
      provider,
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

  const bucketOutcomes = await mapWithConcurrency(
    buckets,
    DEFAULT_BULK_CONCURRENCY,
    async (bucket): Promise<Outcome[]> => {
      const outcomes: Outcome[] = [];
      let current = bucket.initialGroup;
      for (const { order, slug, target } of bucket.items) {
        if (signal?.aborted) {
          throw signal.reason ?? new DOMException("Aborted", "AbortError");
        }
        const allowedProtos =
          target.protocols && target.protocols.length > 0 ? target.protocols : [target.protocol];
        const chosenProtocol =
          target.protocols && target.protocols.length > 0
            ? preferredProtocolForModel(target.backendModel, target.protocols)
            : target.protocol;
        try {
          if (current) {
            const isEmptyDisabled = current.status === "disabled" && current.members.length === 0;
            if (current.status === "disabled" && !isEmptyDisabled) {
              outcomes.push({ order, kind: "skipped" });
              continue;
            }
            if (
              !providerCoversRouteGroupScope(
                provider.allowed_project_ids,
                current.allowed_project_ids,
              ) ||
              (!isEmptyDisabled &&
                (current.status !== "published" || Boolean(current.has_unpublished_changes)))
            ) {
              outcomes.push({ order, kind: "skippedDraftsOrScope" });
              continue;
            }
            const alreadyActive = current.members.some(
              (m) =>
                m.provider_id === provider.id &&
                m.backend_model === target.backendModel &&
                m.enabled !== false &&
                (m.protocol === chosenProtocol || allowedProtos.includes(m.protocol)),
            );
            if (alreadyActive) {
              outcomes.push({ order, kind: "skipped" });
              continue;
            }
            const existingMembers = current.members.map(toMemberInput);
            let reusableIdx = current.members.findIndex(
              (m) =>
                m.provider_id === provider.id &&
                m.backend_model === target.backendModel &&
                m.protocol === chosenProtocol,
            );
            if (reusableIdx < 0) {
              reusableIdx = current.members.findIndex(
                (m) =>
                  m.provider_id === provider.id &&
                  m.backend_model === target.backendModel &&
                  allowedProtos.includes(m.protocol),
              );
            }
            if (reusableIdx < 0) {
              reusableIdx = current.members.findIndex(
                (m) => m.provider_id === provider.id && m.backend_model === target.backendModel,
              );
            }
            let nextMembers: RouteMemberInput[];
            let targetIndex: number;
            if (reusableIdx >= 0) {
              const existing = existingMembers[reusableIdx]!;
              const nextProto = allowedProtos.includes(existing.protocol)
                ? existing.protocol
                : chosenProtocol;
              nextMembers = existingMembers.map((m, idx) =>
                idx === reusableIdx ? { ...m, protocol: nextProto, enabled: true } : m,
              );
              targetIndex = reusableIdx;
            } else {
              nextMembers = [
                ...existingMembers,
                {
                  provider_id: provider.id,
                  backend_model: target.backendModel,
                  protocol: chosenProtocol,
                  weight: 1,
                  enabled: true,
                },
              ];
              targetIndex = nextMembers.length - 1;
            }
            current = await publishUpdatedMembers({
              tenant,
              current,
              providerId: provider.id,
              nextMembers,
              targetIndex,
              reviveDisabled: isEmptyDisabled,
              disabledProviderCache,
              signalOpt,
            });
            outcomes.push({ order, kind: "updated" });
          } else {
            const preferredName = (target.displayName?.trim() || slug).slice(0, 100);
            const fallbackName = slug.slice(0, 100);
            const createWith = (name: string) =>
              api.modelRouteGroups.create({
                headers,
                body: {
                  name,
                  model_slug: slug,
                  strategy: "order",
                  allowed_project_ids: provider.allowed_project_ids,
                  members: [
                    {
                      provider_id: provider.id,
                      backend_model: target.backendModel,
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
            outcomes.push({ order, kind: "created" });
          }
        } catch (error) {
          if (isAbortError(error, signal)) {
            throw error;
          }
          outcomes.push({ order, kind: "failed", model: slug, error });
        }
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
