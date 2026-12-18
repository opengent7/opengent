import { collect } from "@opengent/sdk";

import { api } from "~/api/client";
import type { GatewayProvider, Protocol, RouteMemberInput } from "~/features/model-gateway/api";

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
  const existingGroups = await collect((page_token) =>
    api.modelRouteGroups.list({ headers, query: { page_size: 50, page_token } }),
  );
  const bySlug = new Map(existingGroups.map((g) => [g.model_slug, g]));

  for (const target of targets) {
    const slug = target.modelSlug.trim();
    if (!slug) continue;
    const chosenProtocol =
      target.protocols && target.protocols.length > 0
        ? preferredProtocolForModel(target.backendModel, target.protocols)
        : target.protocol;
    try {
      const existing = bySlug.get(slug);
      if (existing) {
        if (existing.status === "disabled") {
          summary.skipped += 1;
          continue;
        }
        if (
          existing.status !== "published" ||
          Boolean(existing.has_unpublished_changes) ||
          !providerCoversRouteGroupScope(provider.allowed_project_ids, existing.allowed_project_ids)
        ) {
          summary.skippedDraftsOrScope += 1;
          continue;
        }
        const alreadyMember = existing.members.some(
          (m) =>
            m.provider_id === provider.id &&
            m.backend_model === target.backendModel &&
            m.protocol === chosenProtocol,
        );
        if (alreadyMember) {
          summary.skipped += 1;
          continue;
        }
        const nextMembers: RouteMemberInput[] = [
          ...existing.members.map((m) => ({
            id: m.id,
            provider_id: m.provider_id,
            backend_model: m.backend_model,
            ...(m.backend_route_ref ? { backend_route_ref: m.backend_route_ref } : {}),
            protocol: m.protocol,
            weight: m.weight,
            enabled: m.enabled,
            ...(m.reasoning_effort ? { reasoning_effort: m.reasoning_effort } : {}),
          })),
          {
            provider_id: provider.id,
            backend_model: target.backendModel,
            protocol: chosenProtocol,
            weight: 1,
            enabled: true,
          },
        ];
        const updated = await api.modelRouteGroups.update({
          headers,
          path: { route_group: existing.id },
          body: {
            expected_version: existing.draft_version,
            members: nextMembers,
            publish: true,
          },
        });
        bySlug.set(slug, updated);
        summary.updated += 1;
      } else {
        const created = await api.modelRouteGroups.create({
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
        });
        bySlug.set(slug, created);
        summary.created += 1;
      }
    } catch (error) {
      summary.failed.push({ model: slug, error });
    }
  }

  return summary;
}
