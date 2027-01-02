import type { QueryClient } from "@tanstack/react-query";
import type { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import {
  type GatewayProvider,
  modelGatewayKeys,
  type Protocol,
  type RouteGroup,
  type UpstreamCloudConfig,
} from "~/features/model-gateway/api";
import {
  autoPublishRouteGroupsForProvider,
  type AutoPublishModelTarget,
  isExplicitModelAlias,
} from "~/features/model-gateway/autoPublishRoutes";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import type { DraftUrls } from "~/features/model-gateway/providerDraft";
import type { ProviderDraftModel } from "~/features/model-gateway/useProviderModels";
import { DEFAULT_BULK_CONCURRENCY, mapWithConcurrency } from "~/lib/concurrency";

export const EDITABLE_UPSTREAM_PROVIDERS = [
  "openai_compatible",
  "openai",
  "anthropic",
  "gemini",
  "bedrock",
  "vertex",
  "azure",
] as const;

export function defaultCloudConfigForUpstream(upstream: string): UpstreamCloudConfig {
  if (upstream === "bedrock") {
    return { aws_region: "us-east-1", aws_auth_mode: "sigv4", aws_api_mode: "invoke_model" };
  }
  if (upstream === "vertex") {
    return { gcp_auth_mode: "service_account", gcp_location: "global", gcp_publisher: "google" };
  }
  if (upstream === "azure") {
    return { azure_api_version: "2025-04-01-preview" };
  }
  return {};
}

export function initialBaseApi(p: GatewayProvider | null): Protocol {
  if (
    p?.base_api === "chat" ||
    p?.base_api === "responses" ||
    p?.base_api === "anthropic" ||
    p?.base_api === "gemini"
  ) {
    return p.base_api;
  }
  if (p?.chat_base_url) return "chat";
  if (p?.responses_base_url) return "responses";
  if (p?.anthropic_base_url) return "anthropic";
  if (p?.gemini_base_url) return "gemini";
  if (p?.upstream_provider === "anthropic") return "anthropic";
  if (p?.upstream_provider === "gemini") return "gemini";
  return "chat";
}

export function initialProtocolUrls(p: GatewayProvider | null, baseApi: Protocol) {
  let chat = p?.chat_base_url ?? "";
  let responses = p?.responses_base_url ?? "";
  let anthropic = p?.anthropic_base_url ?? "";
  let gemini = p?.gemini_base_url ?? "";
  if (p?.upstream_base_url && !chat && !responses && !anthropic && !gemini) {
    if (baseApi === "anthropic") anthropic = p.upstream_base_url;
    else if (baseApi === "responses") responses = p.upstream_base_url;
    else if (baseApi === "gemini") gemini = p.upstream_base_url;
    else chat = p.upstream_base_url;
  }
  return { chat, responses, anthropic, gemini };
}

export function defaultPlaceholderForProtocol(proto: Protocol): string {
  if (proto === "anthropic") return "https://api.anthropic.com";
  if (proto === "gemini") return "https://generativelanguage.googleapis.com";
  return "https://api.openai.com/v1";
}

export function vertexHostForLocation(loc: string): string {
  const clean = loc.trim().toLowerCase();
  if (!clean || clean === "global") return "aiplatform.googleapis.com";
  if (clean === "us" || clean === "eu") return `aiplatform.${clean}.rep.googleapis.com`;
  return `${clean}-aiplatform.googleapis.com`;
}

export function isStandardBedrockUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return true;
  try {
    const host = new URL(trimmed).hostname.toLowerCase();
    return (
      (host.startsWith("bedrock-runtime.") && host.endsWith(".amazonaws.com")) ||
      (host.startsWith("bedrock-mantle.") && host.endsWith(".api.aws"))
    );
  } catch {
    return false;
  }
}

export function isStandardVertexUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return true;
  try {
    const host = new URL(trimmed).hostname.toLowerCase();
    return (
      host === "aiplatform.googleapis.com" ||
      host.endsWith("-aiplatform.googleapis.com") ||
      (host.startsWith("aiplatform.") && host.endsWith(".rep.googleapis.com"))
    );
  } catch {
    return false;
  }
}

export function computeBedrockSyncedUrls(opts: {
  editing: boolean;
  urls: DraftUrls;
  region: string;
  apiMode: "invoke_model" | "converse" | "mantle";
  modeChanged: boolean;
}): { urls: DraftUrls; baseApi?: Protocol } | null {
  const canSync =
    !opts.editing ||
    (isStandardBedrockUrl(opts.urls.chat) &&
      isStandardBedrockUrl(opts.urls.responses) &&
      isStandardBedrockUrl(opts.urls.anthropic));
  if (!canSync || !opts.region) return null;
  if (opts.apiMode === "mantle") {
    const url = `https://bedrock-mantle.${opts.region}.api.aws`;
    return {
      urls: { ...opts.urls, chat: url, responses: url, anthropic: url },
      ...(opts.modeChanged ? { baseApi: "chat" as const } : {}),
    };
  }
  const url = `https://bedrock-runtime.${opts.region}.amazonaws.com`;
  if (opts.apiMode === "converse") {
    return {
      urls: { ...opts.urls, chat: url, responses: "", anthropic: "" },
      ...(opts.modeChanged ? { baseApi: "chat" as const } : {}),
    };
  }
  return {
    urls: {
      ...opts.urls,
      chat: url,
      ...(opts.modeChanged ? { responses: "" } : {}),
      anthropic: url,
    },
    ...(opts.modeChanged ? { baseApi: "anthropic" as const } : {}),
  };
}

export function computeVertexSyncedUrls(opts: {
  editing: boolean;
  urls: DraftUrls;
  location: string;
  authMode: "service_account" | "api_key";
  authModeChanged: boolean;
}): { urls: DraftUrls; baseApi?: Protocol } | null {
  const canSync =
    !opts.editing ||
    (isStandardVertexUrl(opts.urls.gemini) &&
      isStandardVertexUrl(opts.urls.anthropic) &&
      isStandardVertexUrl(opts.urls.chat));
  if (!canSync) return null;
  const loc = opts.authModeChanged ? opts.location || "global" : opts.location;
  if (!loc) return null;
  const url = `https://${vertexHostForLocation(loc)}`;
  if (opts.authMode === "api_key") {
    return {
      urls: { ...opts.urls, gemini: url, chat: "", anthropic: "" },
      ...(opts.authModeChanged ? { baseApi: "gemini" as const } : {}),
    };
  }
  return {
    urls: { ...opts.urls, gemini: url, anthropic: url, chat: url },
  };
}

export function projectScopeWidened(
  prevProjects: readonly string[],
  nextProjects: readonly string[],
): boolean {
  if (prevProjects.length === 0) return false;
  if (nextProjects.length === 0) return true;
  const prevSet = new Set(prevProjects);
  return nextProjects.some((id) => !prevSet.has(id));
}

function sameProtocolList(a: readonly string[], b: readonly string[]): boolean {
  if (a.length !== b.length) return false;
  if (a.length === 1) return a[0] === b[0];
  const sortedA = [...a].sort();
  const sortedB = [...b].sort();
  return sortedA.every((p, i) => p === sortedB[i]);
}

export function selectEditAutoPublishTargets(opts: {
  initial: GatewayProvider;
  updated: GatewayProvider;
  selectedModels: readonly ProviderDraftModel[];
  sendPerProtocolUrls: boolean;
  routableProtos: (protos: Protocol[], enforceConfigured: boolean) => Protocol[];
  explicitlyEnabledAutoPublish?: boolean;
}): AutoPublishModelTarget[] {
  const becameActive = opts.initial.status !== "active" && opts.updated.status === "active";
  const widened = projectScopeWidened(
    opts.initial.allowed_project_ids,
    opts.updated.allowed_project_ids,
  );
  let hasRoutingChange = becameActive || widened || Boolean(opts.explicitlyEnabledAutoPublish);
  const targets: AutoPublishModelTarget[] = [];
  for (const m of opts.selectedModels) {
    const protocols = opts.routableProtos(m.protocols, opts.sendPerProtocolUrls);
    if (protocols.length === 0) continue;
    const slug = m.modelSlug?.trim() || m.id;
    if (!hasRoutingChange) {
      if (
        !m.existingEntry ||
        !m.existingEntry.enabled ||
        slug !== m.existingEntry.model_slug ||
        !sameProtocolList(protocols, m.existingEntry.protocols)
      ) {
        hasRoutingChange = true;
      }
    }
    targets.push({
      backendModel: m.id,
      modelSlug: slug,
      displayName: isExplicitModelAlias(m.id, slug)
        ? undefined
        : m.existingEntry?.display_name || m.displayName,
      protocol: protocols[0]!,
      protocols,
    });
  }
  return hasRoutingChange ? targets : [];
}

export function collectKnownProviderStatuses(
  queryClient: QueryClient,
  tenant: string,
): Map<string, GatewayProvider["status"]> {
  const statuses = new Map<string, GatewayProvider["status"]>();
  for (const [, data] of queryClient.getQueriesData<
    GatewayProvider[] | { items?: GatewayProvider[] }
  >({ queryKey: modelGatewayKeys.providers(tenant) })) {
    const list = Array.isArray(data) ? data : data?.items;
    if (!list) continue;
    for (const item of list) {
      if (item && typeof item.id === "string" && item.status) {
        statuses.set(item.id, item.status);
      }
    }
  }
  for (const [, data] of queryClient.getQueriesData<GatewayProvider>({
    queryKey: [...modelGatewayKeys.all(tenant), "provider"],
  })) {
    if (data && typeof data.id === "string" && data.status) {
      statuses.set(data.id, data.status);
    }
  }
  return statuses;
}

function isAbortErr(err: unknown, signal?: AbortSignal): boolean {
  return (
    Boolean(signal?.aborted) ||
    (typeof err === "object" &&
      err !== null &&
      "name" in err &&
      (err as { name?: unknown }).name === "AbortError")
  );
}

export async function runAutoPublishRoutes(opts: {
  tenant: string;
  created: GatewayProvider;
  targets: AutoPublishModelTarget[];
  invalidateRouteGroups?: () => void;
  signal?: AbortSignal;
  knownProviderStatuses?: ReadonlyMap<string, GatewayProvider["status"]>;
  onGroupMutated?: (group: RouteGroup) => void;
  t: ReturnType<typeof useTranslation<["modelGateway", "common"]>>["t"];
}) {
  try {
    const summary = await autoPublishRouteGroupsForProvider(
      opts.tenant,
      opts.created,
      opts.targets,
      {
        signal: opts.signal,
        knownProviderStatuses: opts.knownProviderStatuses,
        onGroupMutated: opts.onGroupMutated,
      },
    );
    if (opts.signal?.aborted) return;
    opts.invalidateRouteGroups?.();
    if (summary.created > 0 || summary.updated > 0) {
      toast.add({
        type: summary.failed.length > 0 ? "warning" : "success",
        title: opts.t("modelGateway:providerEditor.autoPublishDone", {
          created: summary.created,
          updated: summary.updated,
          failed: summary.failed.length,
        }),
      });
    }
    if (summary.skippedDraftsOrScope > 0) {
      toast.add({
        type: "info",
        title: opts.t("modelGateway:providerEditor.autoPublishSkippedDrafts", {
          count: summary.skippedDraftsOrScope,
        }),
      });
    }
    if (summary.failed.length > 0) {
      toast.add({
        type: "warning",
        title: opts.t("modelGateway:providerEditor.autoPublishFailed", {
          failed: summary.failed.length,
          reason: gatewayErrorMessage(summary.failed[0]!.error, "publish"),
        }),
      });
    }
  } catch (err) {
    if (isAbortErr(err, opts.signal)) return;
    toast.add({
      type: "warning",
      title: opts.t("modelGateway:providerEditor.autoPublishFailed", {
        failed: opts.targets.length,
        reason: gatewayErrorMessage(err, "publish"),
      }),
    });
  }
}

export async function syncProviderCatalogModels(opts: {
  tenant: string;
  providerId: string;
  mergedModels: ProviderDraftModel[];
  sendPerProtocolUrls: boolean;
  routableProtos: (protos: Protocol[], enforceConfigured: boolean) => Protocol[];
  committedCatalog: Set<string>;
  setProtocolOverrides: (
    updater: (prev: Record<string, Protocol[]>) => Record<string, Protocol[]>,
  ) => void;
  setSelectedOverrides: (
    updater: (prev: Record<string, boolean>) => Record<string, boolean>,
  ) => void;
  fetchFreshCatalog: () => Promise<
    Awaited<ReturnType<typeof api.modelGateway.listModelCatalogEntries>>["items"]
  >;
  invalidateModels?: () => void;
  signal?: AbortSignal;
}) {
  type CatalogListItem = Awaited<
    ReturnType<typeof api.modelGateway.listModelCatalogEntries>
  >["items"][number];
  type SyncOp =
    | {
        kind: "update";
        existingId: string;
        enabled: boolean;
        protocols?: Protocol[];
        modelSlug?: string;
      }
    | {
        kind: "create";
        model: ProviderDraftModel;
        desiredProtos: Protocol[];
        desiredSlug: string;
      };

  const ops: SyncOp[] = [];
  for (const m of opts.mergedModels) {
    const desiredSlug = m.modelSlug?.trim() || m.id;
    if (m.existingEntry) {
      const protosChanged =
        JSON.stringify([...m.protocols].sort()) !==
        JSON.stringify([...m.existingEntry.protocols].sort());
      const slugChanged = desiredSlug !== m.existingEntry.model_slug;
      if (m.selected !== m.existingEntry.enabled || protosChanged || slugChanged) {
        ops.push({
          kind: "update",
          existingId: m.existingEntry.id,
          enabled: m.selected,
          ...(protosChanged ? { protocols: m.protocols } : {}),
          ...(slugChanged ? { modelSlug: desiredSlug } : {}),
        });
      }
    } else if (m.selected && !opts.committedCatalog.has(m.id)) {
      const desiredProtos = opts.routableProtos(m.protocols, opts.sendPerProtocolUrls);
      if (desiredProtos.length === 0) continue;
      ops.push({
        kind: "create",
        model: m,
        desiredProtos,
        desiredSlug,
      });
    }
  }
  if (ops.length === 0) return;

  let freshCatalogByModelPromise: Promise<Map<string, CatalogListItem>> | null = null;
  const getFreshCatalogByModel = () => {
    if (!freshCatalogByModelPromise) {
      freshCatalogByModelPromise = opts.fetchFreshCatalog().then((entries) => {
        const byModel = new Map<string, CatalogListItem>();
        for (const entry of entries) {
          if (!entry.backend_route_ref && !byModel.has(entry.backend_model)) {
            byModel.set(entry.backend_model, entry);
          }
        }
        return byModel;
      });
    }
    return freshCatalogByModelPromise;
  };

  try {
    await mapWithConcurrency(
      ops,
      DEFAULT_BULK_CONCURRENCY,
      async (op) => {
        if (opts.signal?.aborted) {
          throw opts.signal.reason ?? new DOMException("Aborted", "AbortError");
        }
        if (op.kind === "update") {
          await api.modelGateway.updateModelCatalogEntry({
            headers: { "X-OpenGent-Tenant": opts.tenant },
            path: { provider: opts.providerId, model: op.existingId },
            body: {
              enabled: op.enabled,
              ...(op.protocols ? { protocols: op.protocols } : {}),
              ...(op.modelSlug ? { model_slug: op.modelSlug } : {}),
            },
          });
          return;
        }

        const { model: m, desiredProtos, desiredSlug } = op;
        try {
          await api.modelGateway.createModelCatalogEntry({
            headers: { "X-OpenGent-Tenant": opts.tenant },
            path: { provider: opts.providerId },
            body: {
              backend_model: m.id,
              model_slug: desiredSlug,
              display_name: m.displayName || undefined,
              protocols: desiredProtos,
              context_tokens: m.contextTokens && m.contextTokens > 0 ? m.contextTokens : undefined,
              enabled: true,
            },
          });
          opts.committedCatalog.add(m.id);
        } catch (err) {
          if (isAbortErr(err, opts.signal)) {
            throw err;
          }
          if (
            typeof err === "object" &&
            err !== null &&
            "code" in err &&
            (err as { code?: unknown }).code === "CONFLICT"
          ) {
            opts.setProtocolOverrides((prev) => ({ ...prev, [m.id]: desiredProtos }));
            opts.setSelectedOverrides((prev) => ({ ...prev, [m.id]: true }));
            const byModel = await getFreshCatalogByModel();
            if (opts.signal?.aborted) {
              throw opts.signal.reason ?? new DOMException("Aborted", "AbortError");
            }
            const existing = byModel.get(m.id);
            if (!existing) {
              throw err;
            }
            const sameProtos =
              JSON.stringify([...existing.protocols].sort()) ===
              JSON.stringify([...desiredProtos].sort());
            const sameSlug = existing.model_slug === desiredSlug;
            if (!existing.enabled || !sameProtos || !sameSlug) {
              await api.modelGateway.updateModelCatalogEntry({
                headers: { "X-OpenGent-Tenant": opts.tenant },
                path: { provider: opts.providerId, model: existing.id },
                body: {
                  enabled: true,
                  ...(sameProtos ? {} : { protocols: desiredProtos }),
                  ...(sameSlug ? {} : { model_slug: desiredSlug }),
                },
              });
            }
            opts.committedCatalog.add(m.id);
          } else {
            throw err;
          }
        }
      },
      opts.signal,
    );
  } catch (err) {
    opts.invalidateModels?.();
    throw err;
  }
}
