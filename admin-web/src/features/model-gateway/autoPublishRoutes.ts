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
  const existingGroups = await collect((page_token) =>
    api.modelRouteGroups.list({
      headers,
      query: { page_size: 200, page_token },
      ...signalOpt,
    }),
  );
  const bySlug = new Map<string, RouteGroup>(existingGroups.map((g) => [g.model_slug, g]));

  type SlugBucketItem = {
    order: number;
    slug: string;
    target: AutoPublishModelTarget;
  };
  type SlugBucket = {
    slug: string;
    items: SlugBucketItem[];
  };

  const buckets: SlugBucket[] = [];
  const bucketBySlug = new Map<string, SlugBucket>();
  for (let i = 0; i < targets.length; i += 1) {
    const target = targets[i]!;
    const slug = target.modelSlug.trim();
    if (!slug) continue;
    let bucket = bucketBySlug.get(slug);
    if (!bucket) {
      bucket = { slug, items: [] };
      bucketBySlug.set(slug, bucket);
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
      let current = bySlug.get(bucket.slug);
      for (const { order, slug, target } of bucket.items) {
        if (signal?.aborted) {
          throw signal.reason ?? new DOMException("Aborted", "AbortError");
        }
        const chosenProtocol =
          target.protocols && target.protocols.length > 0
            ? preferredProtocolForModel(target.backendModel, target.protocols)
            : target.protocol;
        try {
          if (current) {
            if (current.status === "disabled") {
              outcomes.push({ order, kind: "skipped" });
              continue;
            }
            if (
              current.status !== "published" ||
              Boolean(current.has_unpublished_changes) ||
              !providerCoversRouteGroupScope(
                provider.allowed_project_ids,
                current.allowed_project_ids,
              )
            ) {
              outcomes.push({ order, kind: "skippedDraftsOrScope" });
              continue;
            }
            const alreadyMember = current.members.some(
              (m) =>
                m.provider_id === provider.id &&
                m.backend_model === target.backendModel &&
                m.protocol === chosenProtocol,
            );
            if (alreadyMember) {
              outcomes.push({ order, kind: "skipped" });
              continue;
            }
            const nextMembers: RouteMemberInput[] = [
              ...current.members.map(toMemberInput),
              {
                provider_id: provider.id,
                backend_model: target.backendModel,
                protocol: chosenProtocol,
                weight: 1,
                enabled: true,
              },
            ];
            current = await api.modelRouteGroups.update({
              headers,
              path: { route_group: current.id },
              body: {
                expected_version: current.draft_version,
                members: nextMembers,
                publish: true,
              },
              ...signalOpt,
            });
            outcomes.push({ order, kind: "updated" });
          } else {
            current = await api.modelRouteGroups.create({
              headers,
              body: {
                name: (target.displayName?.trim() || slug).slice(0, 100),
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
            outcomes.push({ order, kind: "created" });
          }
        } catch (error) {
          const isAbort =
            signal?.aborted ||
            (typeof error === "object" &&
              error !== null &&
              "name" in error &&
              (error as { name?: unknown }).name === "AbortError");
          if (isAbort) {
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
