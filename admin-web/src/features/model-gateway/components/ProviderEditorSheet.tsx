import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { BoxIcon, CopyIcon, ExternalLinkIcon, SparklesIcon } from "lucide-react";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorRequestId } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "~/components/ui/sheet";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { toast } from "~/components/ui/toast";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  allCatalogEntriesQuery,
  type CatalogEntry,
  type DetectProtocolsResponse,
  type GatewayPreset,
  type GatewayPresetRegion,
  type GatewayProvider,
  modelGatewayKeys,
  PROTOCOLS,
  type Protocol,
  type ProviderAuthHeader,
  type UpstreamCloudConfig,
  validGatewayURL,
} from "~/features/model-gateway/api";
import {
  autoPublishRouteGroupsForProvider,
  type AutoPublishModelTarget,
} from "~/features/model-gateway/autoPublishRoutes";
import { CatalogDialog } from "~/features/model-gateway/components/CatalogDialog";
import { type EffortRounding } from "~/features/model-gateway/components/EffortRoundingField";
import {
  ExternalConnectorEditor,
  type ExternalPluginKey,
} from "~/features/model-gateway/components/ExternalConnectorEditor";
import { ProviderAccountsSection } from "~/features/model-gateway/components/ProviderAccountsSection";
import { ProviderAdvancedSection } from "~/features/model-gateway/components/ProviderAdvancedSection";
import { ProviderModelsSection } from "~/features/model-gateway/components/ProviderModelsSection";
import { ProviderPresetPicker } from "~/features/model-gateway/components/ProviderPresetPicker";
import { ProviderProbeResultsPanel } from "~/features/model-gateway/components/ProviderProbeResultsPanel";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { displayHost, legacyBaseToVersionedUrl } from "~/features/model-gateway/modelFamilies";
import {
  type DraftUrls,
  effectiveConfiguredProtocols,
  isCloudUpstreamProvider,
  type ProviderDraftState,
  resolveProbeTarget,
  transitionClearPreset,
  transitionModelsUrl,
  transitionProtocolTab,
  transitionProtocolUrl,
  transitionSelectPreset,
} from "~/features/model-gateway/providerDraft";
import { useProviderAccounts } from "~/features/model-gateway/useProviderAccounts";
import { useProviderAdvancedSettings } from "~/features/model-gateway/useProviderAdvancedSettings";
import { useProviderDraftGuard } from "~/features/model-gateway/useProviderDraftGuard";
import {
  type ProviderDraftModel,
  useProviderModels,
} from "~/features/model-gateway/useProviderModels";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

export type ProviderEditorDuplicate = {
  name: string;
  upstreamProvider?: GatewayPreset["upstream_provider"];
  upstreamConfig?: UpstreamCloudConfig;
  baseApi: Protocol;
  chatBaseUrl: string;
  responsesBaseUrl: string;
  anthropicBaseUrl: string;
  geminiBaseUrl?: string;
  modelsUrl: string;
  authHeader: ProviderAuthHeader;
  fetchModels: boolean;
  allowedProjectIds: string[];
  effortRounding: EffortRounding;
  priceRateInput?: string;
  countFree?: boolean;
  modelSync?: boolean;
  autoDisableMissing?: boolean;
  disableOnEmptyList?: boolean;
  notifyEmail?: boolean;
  models: {
    id: string;
    modelSlug?: string;
    displayName?: string;
    contextTokens?: number;
    price?: CatalogEntry["price"];
    protocols: Protocol[];
  }[];
};

type ProviderEditorSheetProps = {
  tenant: string;
  initial: GatewayProvider | null;
  duplicateFrom?: ProviderEditorDuplicate | null;
  initialMode?: "native" | "external";
  initialExternalPlugin?: ExternalPluginKey;
  defaultAutoPublishRoutes?: boolean;
  onClose: () => void;
  onSaved?: (provider: GatewayProvider) => void;
  onRequestDelete?: (provider: GatewayProvider) => void;
  onRequestDuplicate?: (template: ProviderEditorDuplicate) => void;
};

function initialBaseApi(p: GatewayProvider | null): Protocol {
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

function initialProtocolUrls(p: GatewayProvider | null, baseApi: Protocol) {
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

function defaultPlaceholderForProtocol(proto: Protocol): string {
  if (proto === "anthropic") return "https://api.anthropic.com";
  if (proto === "gemini") return "https://generativelanguage.googleapis.com";
  return "https://api.openai.com/v1";
}

function vertexHostForLocation(loc: string): string {
  const clean = loc.trim().toLowerCase();
  if (!clean || clean === "global") return "aiplatform.googleapis.com";
  if (clean === "us" || clean === "eu") return `aiplatform.${clean}.rep.googleapis.com`;
  return `${clean}-aiplatform.googleapis.com`;
}

function isStandardBedrockUrl(raw: string): boolean {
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

function isStandardVertexUrl(raw: string): boolean {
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

async function runAutoPublishRoutes(opts: {
  created: GatewayProvider;
  targets: AutoPublishModelTarget[];
  invalidateRouteGroups: () => void;
  t: ReturnType<typeof useTranslation<["modelGateway", "common"]>>["t"];
}) {
  try {
    const summary = await autoPublishRouteGroupsForProvider(opts.created, opts.targets);
    opts.invalidateRouteGroups();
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
    toast.add({
      type: "warning",
      title: opts.t("modelGateway:providerEditor.autoPublishFailed", {
        failed: opts.targets.length,
        reason: gatewayErrorMessage(err, "publish"),
      }),
    });
  }
}

async function syncProviderCatalogModels(opts: {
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
  invalidateModels: () => void;
}) {
  let catalogAttempted = false;
  try {
    for (const m of opts.mergedModels) {
      if (m.existingEntry) {
        const protosChanged =
          JSON.stringify([...m.protocols].sort()) !==
          JSON.stringify([...m.existingEntry.protocols].sort());
        if (m.selected !== m.existingEntry.enabled || protosChanged) {
          catalogAttempted = true;
          await api.modelGateway.updateModelCatalogEntry({
            path: { provider: opts.providerId, model: m.existingEntry.id },
            body: {
              enabled: m.selected,
              ...(protosChanged ? { protocols: m.protocols } : {}),
            },
          });
        }
      } else if (m.selected && !opts.committedCatalog.has(m.id)) {
        const desiredProtos = opts.routableProtos(m.protocols, opts.sendPerProtocolUrls);
        if (desiredProtos.length === 0) continue;
        catalogAttempted = true;
        try {
          await api.modelGateway.createModelCatalogEntry({
            path: { provider: opts.providerId },
            body: {
              backend_model: m.id,
              model_slug: m.id,
              display_name: m.displayName || undefined,
              protocols: desiredProtos,
              context_tokens: m.contextTokens && m.contextTokens > 0 ? m.contextTokens : undefined,
              enabled: true,
            },
          });
          opts.committedCatalog.add(m.id);
        } catch (err) {
          // Reconcile server state on 409 instead of swallowing it in case a concurrent admin created it differently.
          if (
            typeof err === "object" &&
            err !== null &&
            "code" in err &&
            (err as { code?: unknown }).code === "CONFLICT"
          ) {
            // Save local overrides before reconciliation PATCH so a failed PATCH + refetch cannot revert chosen protocols.
            opts.setProtocolOverrides((prev) => ({ ...prev, [m.id]: desiredProtos }));
            opts.setSelectedOverrides((prev) => ({ ...prev, [m.id]: true }));
            const freshEntries = await opts.fetchFreshCatalog();
            const existing = freshEntries.find(
              (e) => e.backend_model === m.id && !e.backend_route_ref,
            );
            if (!existing) {
              throw err;
            }
            const sameProtos =
              JSON.stringify([...existing.protocols].sort()) ===
              JSON.stringify([...desiredProtos].sort());
            if (!existing.enabled || !sameProtos) {
              await api.modelGateway.updateModelCatalogEntry({
                path: { provider: opts.providerId, model: existing.id },
                body: {
                  enabled: true,
                  ...(sameProtos ? {} : { protocols: desiredProtos }),
                },
              });
            }
            opts.committedCatalog.add(m.id);
          } else {
            throw err;
          }
        }
      }
    }
  } finally {
    if (catalogAttempted) {
      opts.invalidateModels();
    }
  }
}

export function ProviderEditorSheet({
  tenant,
  initial,
  duplicateFrom,
  initialMode = "native",
  initialExternalPlugin,
  defaultAutoPublishRoutes = false,
  onClose,
  onSaved,
  onRequestDelete,
  onRequestDuplicate,
}: ProviderEditorSheetProps) {
  const [createExternal, setCreateExternal] = useState(initialMode === "external");

  if ((initial && initial.provider_kind === "external_connector") || (!initial && createExternal)) {
    return (
      <ExternalConnectorEditor
        tenant={tenant}
        initial={initial}
        initialPluginKey={initialExternalPlugin}
        onSwitchToNative={!initial ? () => setCreateExternal(false) : undefined}
        onClose={onClose}
        onSaved={onSaved}
      />
    );
  }

  return (
    <NativeProviderEditor
      tenant={tenant}
      initial={initial}
      duplicateFrom={duplicateFrom}
      defaultAutoPublishRoutes={defaultAutoPublishRoutes}
      onSwitchToExternal={!initial ? () => setCreateExternal(true) : undefined}
      onClose={onClose}
      onSaved={onSaved}
      onRequestDelete={onRequestDelete}
      onRequestDuplicate={onRequestDuplicate}
    />
  );
}

type NativeProviderEditorProps = Omit<
  ProviderEditorSheetProps,
  "initial" | "initialMode" | "initialExternalPlugin"
> & {
  initial: GatewayProvider | null;
  onSwitchToExternal?: () => void;
};

const EDITABLE_UPSTREAM_PROVIDERS = [
  "openai_compatible",
  "openai",
  "anthropic",
  "gemini",
  "bedrock",
  "vertex",
  "azure",
] as const;

function defaultCloudConfigForUpstream(upstream: string): UpstreamCloudConfig {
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

function NativeProviderEditor({
  tenant,
  initial,
  duplicateFrom,
  defaultAutoPublishRoutes = false,
  onSwitchToExternal,
  onClose,
  onSaved,
  onRequestDelete,
  onRequestDuplicate,
}: NativeProviderEditorProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const editing = initial !== null;
  const isLegacyUpstreamOnly = Boolean(
    initial?.upstream_base_url &&
    !initial.chat_base_url &&
    !initial.responses_base_url &&
    !initial.anthropic_base_url &&
    !initial.gemini_base_url,
  );
  const [urlsTouched, setUrlsTouched] = useState(false);

  const initApi = duplicateFrom?.baseApi ?? initialBaseApi(initial);
  const initUrls = duplicateFrom
    ? {
        chat: duplicateFrom.chatBaseUrl,
        responses: duplicateFrom.responsesBaseUrl,
        anthropic: duplicateFrom.anthropicBaseUrl,
        gemini: duplicateFrom.geminiBaseUrl ?? "",
      }
    : initialProtocolUrls(initial, initApi);

  const [selectedPresetId, setSelectedPresetId] = useState<string | null>(null);
  const [selectedRegionId, setSelectedRegionId] = useState<string | null>(null);
  const [presetUpstreamProvider, setPresetUpstreamProvider] = useState<
    GatewayPreset["upstream_provider"] | undefined
  >(duplicateFrom?.upstreamProvider);
  const [editUpstreamProvider, setEditUpstreamProvider] = useState<string>(
    initial?.upstream_provider ?? "",
  );
  const [upstreamConfig, setUpstreamConfig] = useState<UpstreamCloudConfig>(
    duplicateFrom?.upstreamConfig ?? initial?.upstream_config ?? {},
  );
  const effectiveCloudProvider = editing
    ? (editUpstreamProvider as GatewayProvider["upstream_provider"] | "")
    : presetUpstreamProvider;
  const isCloudProvider =
    effectiveCloudProvider === "bedrock" ||
    effectiveCloudProvider === "vertex" ||
    effectiveCloudProvider === "azure";
  const [name, setName] = useState(duplicateFrom?.name ?? initial?.name ?? "");
  const [enabled, setEnabled] = useState((initial?.status ?? "active") === "active");
  const [baseApi, setBaseApi] = useState<Protocol>(initApi);
  const [chatBaseUrl, setChatBaseUrl] = useState(initUrls.chat);
  const [responsesBaseUrl, setResponsesBaseUrl] = useState(initUrls.responses);
  const [anthropicBaseUrl, setAnthropicBaseUrl] = useState(initUrls.anthropic);
  const [geminiBaseUrl, setGeminiBaseUrl] = useState(initUrls.gemini);
  const [modelsUrl, setModelsUrl] = useState(duplicateFrom?.modelsUrl ?? initial?.models_url ?? "");
  // 初始化后的快照：用于判断基础字段是否存在未保存修改。
  const [baseline] = useState(() => ({
    name,
    enabled,
    upstreamProvider: editUpstreamProvider,
    baseApi,
    chatBaseUrl,
    responsesBaseUrl,
    anthropicBaseUrl,
    geminiBaseUrl,
    modelsUrl,
  }));
  const [showMoreEndpoints, setShowMoreEndpoints] = useState(
    Boolean(
      modelsUrl ||
      [chatBaseUrl, responsesBaseUrl, anthropicBaseUrl, geminiBaseUrl].filter(Boolean).length > 1,
    ),
  );

  const [probeModel, setProbeModel] = useState("");
  const [probeResult, setProbeResult] = useState<DetectProtocolsResponse | null>(null);
  const [probeResultSig, setProbeResultSig] = useState<string | null>(null);
  const [probeError, setProbeError] = useState<unknown>(null);
  const [saveError, setSaveError] = useState<unknown>(null);

  const committedCatalogRef = useRef<Set<string>>(new Set());

  const tenantDetailQuery = useQuery({
    ...tenantQuery(tenant),
    enabled: !editing,
  });
  const autoGroupsEnabled = Boolean(
    tenantDetailQuery.data?.security_policy.model_gateway_auto_groups,
  );

  const initialAnyBaseUrl =
    initial?.upstream_base_url ||
    initial?.chat_base_url ||
    initial?.responses_base_url ||
    initial?.anthropic_base_url ||
    initial?.gemini_base_url;
  const sendProbeUrls = !editing || !isLegacyUpstreamOnly || urlsTouched;
  const hasCurrentDraftUrls = Boolean(
    chatBaseUrl.trim() ||
    responsesBaseUrl.trim() ||
    anthropicBaseUrl.trim() ||
    geminiBaseUrl.trim() ||
    (!urlsTouched && initial?.upstream_base_url),
  );
  const officialUpstreamForDefaults: GatewayPreset["upstream_provider"] | undefined = editing
    ? !hasCurrentDraftUrls
      ? ((editUpstreamProvider || undefined) as GatewayPreset["upstream_provider"] | undefined)
      : undefined
    : presetUpstreamProvider;

  const currentDraftUrls = (): DraftUrls => ({
    chat: chatBaseUrl,
    responses: responsesBaseUrl,
    anthropic: anthropicBaseUrl,
    gemini: geminiBaseUrl,
    models: modelsUrl,
  });

  const guard = useProviderDraftGuard();

  const accounts = useProviderAccounts({
    tenant,
    initial,
    editing,
    onBindDraftKeyDestinations: () =>
      guard.bindKeyDestinationsIfUnbound(
        editing,
        currentDraftUrls(),
        selectedPresetId,
        selectedRegionId,
        presetUpstreamProvider,
      ),
    onAllDraftKeysCleared: () => guard.clearKeyBinding(),
  });

  const models = useProviderModels({
    tenant,
    initial,
    editing,
    duplicateModels: duplicateFrom?.models,
    initialFetchModels: duplicateFrom?.fetchModels ?? initial?.fetch_models ?? true,
    defaultAutoPublishRoutes,
    baseApi,
    currentDraftUrls,
    officialUpstreamForDefaults,
  });

  const advanced = useProviderAdvancedSettings({
    initial,
    duplicateFrom,
  });

  const activeBaseUrl =
    baseApi === "chat"
      ? chatBaseUrl
      : baseApi === "responses"
        ? responsesBaseUrl
        : baseApi === "gemini"
          ? geminiBaseUrl
          : anthropicBaseUrl;

  const currentDraftState = (): ProviderDraftState => ({
    editing,
    baseApi,
    urls: currentDraftUrls(),
    selectedPresetId,
    selectedRegionId,
    upstreamProvider: presetUpstreamProvider,
    hasDraftKey: accounts.hasDraftKey,
    keyBinding: guard.getKeyBinding(),
    contextEpoch: guard.getEpoch(),
  });

  const handleUrlInputBlur = () =>
    guard.handleUrlInputBlur(currentDraftState(), accounts.clearDraftKeysUi);

  const consumeKeyClearGuard = (clickedBtn?: HTMLButtonElement | null): boolean =>
    guard.consumeKeyClearGuard(
      editing,
      accounts.hasDraftKey,
      currentDraftUrls(),
      presetUpstreamProvider,
      accounts.clearDraftKeysUi,
      clickedBtn,
    );

  const headerHost = displayHost(
    activeBaseUrl ||
      chatBaseUrl ||
      responsesBaseUrl ||
      anthropicBaseUrl ||
      geminiBaseUrl ||
      initial?.upstream_base_url,
  );

  const probeConfigSig = [
    baseApi,
    effectiveCloudProvider ?? "",
    JSON.stringify(upstreamConfig),
    chatBaseUrl.trim(),
    responsesBaseUrl.trim(),
    anthropicBaseUrl.trim(),
    geminiBaseUrl.trim(),
    modelsUrl.trim(),
    advanced.authHeader,
  ].join("\0");
  const probeStale = probeResult !== null && probeResultSig !== probeConfigSig;

  const detectMutation = useMutation({
    mutationFn: ({ perModel }: { perModel: boolean; sig: string; epoch: number }) => {
      const fallbackModels = !models.fetchModels
        ? (models.selectedModels.length > 0 ? models.selectedModels : models.presetModels)
            .slice(0, 12)
            .map((m) => m.id)
        : undefined;
      const probeTarget = resolveProbeTarget(
        baseApi,
        currentDraftUrls(),
        officialUpstreamForDefaults,
      );
      const probeBaseUrl = probeTarget.usedOfficialFallback && editing ? "" : probeTarget.baseUrl;
      const probeUrlField = (cur: string, orig: string | undefined) => {
        const trimmed = cur.trim();
        if (trimmed !== "") return trimmed;
        return editing && orig ? "" : undefined;
      };
      return api.modelGateway.detectProtocols({
        body: {
          provider_id: initial?.id,
          upstream_provider: effectiveCloudProvider || undefined,
          upstream_config: isCloudProvider ? upstreamConfig : undefined,
          base_url: sendProbeUrls ? probeUrlField(probeBaseUrl, initialAnyBaseUrl) : undefined,
          base_api: probeTarget.protocol,
          chat_base_url: sendProbeUrls
            ? probeUrlField(chatBaseUrl, initial?.chat_base_url)
            : undefined,
          responses_base_url: sendProbeUrls
            ? probeUrlField(responsesBaseUrl, initial?.responses_base_url)
            : undefined,
          anthropic_base_url: sendProbeUrls
            ? probeUrlField(anthropicBaseUrl, initial?.anthropic_base_url)
            : undefined,
          gemini_base_url: sendProbeUrls
            ? probeUrlField(geminiBaseUrl, initial?.gemini_base_url)
            : undefined,
          models_url: probeUrlField(modelsUrl, initial?.models_url),
          api_key: !editing && accounts.firstDraftKey ? accounts.firstDraftKey : undefined,
          auth_header: advanced.authHeader || undefined,
          model: probeModel.trim() || undefined,
          models: perModel
            ? models.selectedModels.slice(0, 12).map((m) => m.id)
            : !probeModel.trim() && fallbackModels && fallbackModels.length > 0
              ? fallbackModels
              : undefined,
          per_model: perModel || undefined,
          fetch_models: models.fetchModels,
        },
      });
    },
    onSuccess: (res, vars) => {
      if (!guard.isEpochCurrent(vars.epoch)) return;
      setProbeError(null);
      setProbeResult(res);
      setProbeResultSig(vars.sig);
    },
    onError: (err, vars) => {
      if (!guard.isEpochCurrent(vars.epoch)) return;
      setProbeError(err);
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: gatewayErrorMessage(err, "providerTest"),
        description: id ? `request_id: ${id}` : undefined,
      });
    },
  });

  const fetchModelsMutation = useMutation({
    mutationFn: (vars: {
      epoch: number;
      protocol: Protocol;
      baseUrl: string;
      effectiveBaseUrl: string;
      modelsUrl: string;
    }) => {
      const probeUrlField = (cur: string, orig: string | undefined) => {
        const trimmed = cur.trim();
        if (trimmed !== "") return trimmed;
        return editing && orig ? "" : undefined;
      };
      return api.modelGateway.fetchUpstreamModels({
        body: {
          provider_id: initial?.id,
          upstream_provider: effectiveCloudProvider || undefined,
          upstream_config: isCloudProvider ? upstreamConfig : undefined,
          base_url: sendProbeUrls ? probeUrlField(vars.baseUrl, initialAnyBaseUrl) : undefined,
          base_api: vars.protocol,
          chat_base_url: sendProbeUrls
            ? probeUrlField(chatBaseUrl, initial?.chat_base_url)
            : undefined,
          responses_base_url: sendProbeUrls
            ? probeUrlField(responsesBaseUrl, initial?.responses_base_url)
            : undefined,
          anthropic_base_url: sendProbeUrls
            ? probeUrlField(anthropicBaseUrl, initial?.anthropic_base_url)
            : undefined,
          gemini_base_url: sendProbeUrls
            ? probeUrlField(geminiBaseUrl, initial?.gemini_base_url)
            : undefined,
          models_url: probeUrlField(vars.modelsUrl, initial?.models_url),
          api_key: !editing && accounts.firstDraftKey ? accounts.firstDraftKey : undefined,
          auth_header: advanced.authHeader || undefined,
        },
      });
    },
    onSuccess: (res, vars) => {
      if (!guard.isEpochCurrent(vars.epoch)) return;
      models.setFetchError(null);
      if (res.error_class) {
        toast.add({
          type: "error",
          title: t(`modelGateway:connectionTest.classes.${res.error_class}` as never),
        });
        return;
      }
      models.setDiscoveredModels(
        res.items.map((item) => ({
          ...item,
          discoveredProtocol: vars.protocol,
          discoveredBaseUrl: vars.effectiveBaseUrl.trim(),
          discoveredModelsUrl: vars.modelsUrl.trim(),
        })),
      );
      if (res.items.length === 0) {
        toast.add({ type: "info", title: t("modelGateway:upstreamModels.empty") });
      }
    },
    onError: (err, vars) => {
      if (!guard.isEpochCurrent(vars.epoch)) return;
      models.setFetchError(err);
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: gatewayErrorMessage(err, "upstreamModels"),
        description: id ? `request_id: ${id}` : undefined,
      });
    },
  });

  const invalidateAsyncProbes = (nextEpoch?: number) => {
    guard.setEpoch(nextEpoch);
    detectMutation.reset();
    fetchModelsMutation.reset();
  };

  const setProtocolUrl = (proto: Protocol, val: string) => {
    guard.resetBlurKeyGuard();
    const res = transitionProtocolUrl(currentDraftState(), proto, val);
    invalidateAsyncProbes(res.state.contextEpoch);
    setUrlsTouched(true);
    guard.setKeyBinding(res.state.keyBinding);
    if (res.clearedKeys) accounts.clearDraftKeysUi();
    if (selectedPresetId) {
      setSelectedPresetId(null);
      setSelectedRegionId(null);
    }
    if (res.state.upstreamProvider !== presetUpstreamProvider) {
      setPresetUpstreamProvider(res.state.upstreamProvider);
    }
    models.reconcileForUrls(res.state.urls, { clearPresets: res.wasPreset });
    if (proto === "chat") setChatBaseUrl(val);
    else if (proto === "responses") setResponsesBaseUrl(val);
    else if (proto === "gemini") setGeminiBaseUrl(val);
    else setAnthropicBaseUrl(val);
  };

  const handleSelectPreset = (preset: GatewayPreset, region: GatewayPresetRegion | null) => {
    guard.resetBlurKeyGuard();
    const switchingPreset = selectedPresetId !== preset.id;
    const res = transitionSelectPreset(currentDraftState(), preset, region);
    if (!res.changed) return;
    guard.setKeyBinding(res.state.keyBinding);
    if (res.clearedKeys) accounts.clearDraftKeysUi();
    invalidateAsyncProbes(res.state.contextEpoch);

    const { urls: nextUrls, baseApi: nextBaseApi } = res.state;
    const {
      configuredProtos,
      authHeader: aHeader,
      fetchModels: canFetch,
      recommendedModels: recModels,
    } = res;
    const defaultProtos: Protocol[] =
      configuredProtos.length > 0 ? configuredProtos : [nextBaseApi];

    models.applyPresetSelection(recModels, defaultProtos, configuredProtos, canFetch);
    setSelectedPresetId(res.state.selectedPresetId);
    setSelectedRegionId(res.state.selectedRegionId);
    setPresetUpstreamProvider(res.state.upstreamProvider);
    setUpstreamConfig(preset.upstream_config ?? {});
    if (switchingPreset || !name.trim()) {
      setName(preset.name);
    }
    setBaseApi(nextBaseApi);
    setChatBaseUrl(nextUrls.chat);
    setResponsesBaseUrl(nextUrls.responses);
    setAnthropicBaseUrl(nextUrls.anthropic);
    setGeminiBaseUrl(nextUrls.gemini);
    setModelsUrl(nextUrls.models);
    advanced.setAuthHeader(aHeader);
    setUrlsTouched(true);
    setShowMoreEndpoints(Boolean(nextUrls.models || configuredProtos.length > 1));
    setProbeResult(null);
    setProbeResultSig(null);
    setProbeError(null);
  };

  const handleClearPreset = () => {
    guard.resetBlurKeyGuard();
    const res = transitionClearPreset(currentDraftState());
    invalidateAsyncProbes(res.state.contextEpoch);
    guard.setKeyBinding(res.state.keyBinding);
    if (res.clearedKeys) accounts.clearDraftKeysUi();
    setSelectedPresetId(null);
    setSelectedRegionId(null);
    setPresetUpstreamProvider(undefined);
    setUpstreamConfig({});
    models.reconcileForUrls(res.state.urls, { clearPresets: true });
  };

  const handleProtocolTabChange = (nextApi: Protocol) => {
    if (nextApi === baseApi) return;
    guard.resetBlurKeyGuard();
    const res = transitionProtocolTab(currentDraftState(), nextApi);
    invalidateAsyncProbes(res.state.contextEpoch);
    models.setFetchError(null);
    setProbeError(null);
    if (res.respelled) {
      setUrlsTouched(true);
      guard.setKeyBinding(res.state.keyBinding);
      if (res.clearedKeys) accounts.clearDraftKeysUi();
      if (selectedPresetId) {
        setSelectedPresetId(null);
        setSelectedRegionId(null);
      }
      if (res.state.upstreamProvider !== presetUpstreamProvider) {
        setPresetUpstreamProvider(res.state.upstreamProvider);
      }
      models.reconcileForUrls(res.state.urls, { clearPresets: res.wasPreset });
      setChatBaseUrl(res.state.urls.chat);
      setResponsesBaseUrl(res.state.urls.responses);
      setAnthropicBaseUrl(res.state.urls.anthropic);
      setGeminiBaseUrl(res.state.urls.gemini);
    }
    setBaseApi(nextApi);
  };

  const handleUseDetected = () => {
    if (!probeResult || probeStale) return;
    let firstWorking: Protocol | null = null;
    let currentStillWorking = false;
    let nextChat = chatBaseUrl;
    let nextResponses = responsesBaseUrl;
    let nextAnthropic = anthropicBaseUrl;
    let nextGemini = geminiBaseUrl;
    let nextApi = baseApi;
    for (const r of probeResult.results) {
      if (!r.ok) continue;
      const url = (r.suggested_base_url || r.base_url).trim();
      const proto = r.protocol as Protocol;
      if (!firstWorking) firstWorking = proto;
      if (proto === baseApi) currentStillWorking = true;
      if (proto === "chat") nextChat = url;
      else if (proto === "responses") nextResponses = url;
      else if (proto === "anthropic") nextAnthropic = url;
      else if (proto === "gemini") nextGemini = url;
    }
    if (firstWorking && !currentStillWorking) {
      nextApi = firstWorking;
    }
    setUrlsTouched(true);
    invalidateAsyncProbes();
    const nextUrls: DraftUrls = {
      chat: nextChat,
      responses: nextResponses,
      anthropic: nextAnthropic,
      gemini: nextGemini,
      models: modelsUrl,
    };
    guard.reconcileKeysForUrls(editing, accounts.hasDraftKey, nextUrls, accounts.clearDraftKeysUi, {
      upstreamProvider: presetUpstreamProvider,
    });
    models.reconcileForUrls(nextUrls);
    setChatBaseUrl(nextChat);
    setResponsesBaseUrl(nextResponses);
    setAnthropicBaseUrl(nextAnthropic);
    setGeminiBaseUrl(nextGemini);
    setBaseApi(nextApi);
    setProbeResultSig(
      [
        nextApi,
        nextChat.trim(),
        nextResponses.trim(),
        nextAnthropic.trim(),
        nextGemini.trim(),
        modelsUrl.trim(),
        advanced.authHeader,
      ].join("\0"),
    );
    if (probeResult.results.filter((r) => r.ok).length > 1) {
      setShowMoreEndpoints(true);
    }
    models.applyDetectedProtocols(probeResult, probeModel);
    toast.add({ type: "success", title: t("modelGateway:providerEditor.appliedDetected") });
  };

  const saveMutation = useApiMutation({
    mutationFn: async () => {
      const trimmedName = name.trim();
      if (!trimmedName || trimmedName.length > 100) {
        throw new Error(t("modelGateway:validation.name"));
      }
      for (const u of [chatBaseUrl, responsesBaseUrl, anthropicBaseUrl, geminiBaseUrl, modelsUrl]) {
        if (u.trim() && !validGatewayURL(u.trim())) {
          throw new Error(t("modelGateway:validation.url"));
        }
      }
      const workingProtosFromProbe =
        probeResult?.results.filter((r) => r.ok).map((r) => r.protocol as Protocol) ?? [];
      const configuredProtos = effectiveConfiguredProtocols(
        currentDraftUrls(),
        officialUpstreamForDefaults,
      );
      const effectiveBaseApi: Protocol =
        configuredProtos.length > 0 && !configuredProtos.includes(baseApi)
          ? configuredProtos[0]!
          : baseApi;
      const fallbackProtos: Protocol[] =
        workingProtosFromProbe.length > 0 ? workingProtosFromProbe : [effectiveBaseApi];
      const routableProtos = (protos: Protocol[], enforceConfigured: boolean): Protocol[] => {
        const raw = protos.length > 0 ? protos : fallbackProtos;
        if (!enforceConfigured || configuredProtos.length === 0) return raw;
        return raw.filter((p) => configuredProtos.includes(p));
      };

      const parsedRate = Number(advanced.priceRateInput.trim() || "1");
      if (!Number.isFinite(parsedRate) || parsedRate < 0 || parsedRate > 100) {
        throw new Error(t("modelGateway:providerEditor.priceRateError"));
      }

      if (!initial) {
        const accountsPayload = accounts.buildCreateAccountsPayload();
        let skippedUnroutableCount = 0;
        const modelsPayload = models.selectedModels.flatMap((m) => {
          const protocols = routableProtos(m.protocols, true);
          if (protocols.length === 0) {
            skippedUnroutableCount += 1;
            return [];
          }
          return [
            {
              backend_model: m.id,
              model_slug: m.modelSlug || m.id,
              display_name: m.displayName || undefined,
              protocols,
              context_tokens: m.contextTokens && m.contextTokens > 0 ? m.contextTokens : undefined,
              ...(m.price ? { price: m.price } : {}),
              enabled: true,
            },
          ];
        });

        const created = await api.modelGateway.createProvider({
          body: {
            plugin_key: "opengent",
            conversion: "opengent",
            upstream_provider: presetUpstreamProvider,
            upstream_config: isCloudProvider ? upstreamConfig : undefined,
            name: trimmedName,
            status: enabled ? "active" : "disabled",
            base_api: effectiveBaseApi,
            chat_base_url: chatBaseUrl.trim() || undefined,
            responses_base_url: responsesBaseUrl.trim() || undefined,
            anthropic_base_url: anthropicBaseUrl.trim() || undefined,
            gemini_base_url: geminiBaseUrl.trim() || undefined,
            models_url: modelsUrl.trim() || undefined,
            auth_header: advanced.authHeader || undefined,
            fetch_models: models.fetchModels,
            allowed_project_ids: advanced.allowedProjectIds,
            effort_rounding:
              advanced.effortRounding === "inherit" ? undefined : advanced.effortRounding,
            ...(parsedRate !== 1 ? { price_rate: parsedRate } : {}),
            ...(advanced.countFree ? { count_free: true } : {}),
            model_sync: advanced.modelSync ? "on" : "off",
            auto_disable_missing: advanced.autoDisableMissing,
            disable_on_empty_list: advanced.autoDisableMissing && advanced.disableOnEmptyList,
            notify_email: advanced.autoDisableMissing && advanced.notifyEmail,
            accounts: accountsPayload.length > 0 ? accountsPayload : undefined,
            models: modelsPayload.length > 0 ? modelsPayload : undefined,
          },
        });
        if (skippedUnroutableCount > 0) {
          toast.add({
            type: "warning",
            title: t("modelGateway:providerEditor.skippedUnroutableToast", {
              count: skippedUnroutableCount,
            }),
          });
        }
        if (!autoGroupsEnabled && models.autoPublishRoutes && modelsPayload.length > 0 && enabled) {
          const targets: AutoPublishModelTarget[] = modelsPayload.map((m) => ({
            backendModel: m.backend_model,
            modelSlug: m.model_slug,
            displayName: m.display_name,
            protocol: m.protocols[0]!,
            protocols: m.protocols,
          }));
          await runAutoPublishRoutes({
            created,
            targets,
            invalidateRouteGroups: () => {
              void queryClient.invalidateQueries({
                queryKey: modelGatewayKeys.routeGroups(tenant),
              });
            },
            t,
          });
        }
        return created;
      }

      // Send URL fields only when edited to preserve untouched legacy upstream_base_url.
      const sendPerProtocolUrls = !isLegacyUpstreamOnly || urlsTouched;
      const changedStr = (next: string, orig: string | undefined) =>
        next.trim() !== (orig ?? "") ? next.trim() : undefined;

      const upstreamChanged =
        editUpstreamProvider !== "" && editUpstreamProvider !== (initial.upstream_provider ?? "");
      const updated = await api.modelGateway.updateProvider({
        path: { provider: initial.id },
        body: {
          name: trimmedName,
          status: enabled ? "active" : "disabled",
          upstream_provider: upstreamChanged
            ? (editUpstreamProvider as Exclude<GatewayProvider["upstream_provider"], "">)
            : undefined,
          upstream_config: isCloudProvider ? upstreamConfig : undefined,
          // Explicitly clear legacy upstream_base_url on URL edit so emptying all URLs fails validation instead of keeping the old URL.
          upstream_base_url: isLegacyUpstreamOnly && urlsTouched ? "" : undefined,
          base_api:
            sendPerProtocolUrls && effectiveBaseApi !== (initial.base_api ?? "")
              ? effectiveBaseApi
              : undefined,
          chat_base_url: sendPerProtocolUrls
            ? changedStr(chatBaseUrl, initial.chat_base_url)
            : undefined,
          responses_base_url: sendPerProtocolUrls
            ? changedStr(responsesBaseUrl, initial.responses_base_url)
            : undefined,
          anthropic_base_url: sendPerProtocolUrls
            ? changedStr(anthropicBaseUrl, initial.anthropic_base_url)
            : undefined,
          gemini_base_url: sendPerProtocolUrls
            ? changedStr(geminiBaseUrl, initial.gemini_base_url)
            : undefined,
          models_url: changedStr(modelsUrl, initial.models_url),
          auth_header:
            advanced.authHeader !== (initial.auth_header ?? "") ? advanced.authHeader : undefined,
          fetch_models:
            models.fetchModels !== (initial.fetch_models ?? true) ? models.fetchModels : undefined,
          allowed_project_ids: advanced.allowedProjectIds,
          effort_rounding:
            advanced.effortRounding !== (initial.effort_rounding ?? "inherit")
              ? advanced.effortRounding
              : undefined,
          price_rate: parsedRate !== (initial.price_rate ?? 1) ? parsedRate : undefined,
          count_free:
            advanced.countFree !== (initial.count_free ?? false) ? advanced.countFree : undefined,
          model_sync: advanced.modelSync ? "on" : "off",
          auto_disable_missing: advanced.autoDisableMissing,
          disable_on_empty_list: advanced.autoDisableMissing && advanced.disableOnEmptyList,
          notify_email: advanced.autoDisableMissing && advanced.notifyEmail,
        },
      });

      await syncProviderCatalogModels({
        tenant,
        providerId: initial.id,
        mergedModels: models.mergedModels,
        sendPerProtocolUrls,
        routableProtos,
        committedCatalog: committedCatalogRef.current,
        setProtocolOverrides: models.setProtocolOverrides,
        setSelectedOverrides: models.setSelectedOverrides,
        fetchFreshCatalog: () =>
          queryClient.fetchQuery({
            ...allCatalogEntriesQuery(tenant, initial.id),
            staleTime: 0,
          }),
        invalidateModels: () => {
          void queryClient.invalidateQueries({
            queryKey: modelGatewayKeys.models(tenant, initial.id),
          });
        },
      });
      return updated;
    },
    invalidate: [
      modelGatewayKeys.providers(tenant),
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.routeGroupDetails(tenant),
      modelGatewayKeys.allRevisions(tenant),
      modelGatewayKeys.globalHealth(tenant),
      ...(initial
        ? [
            modelGatewayKeys.provider(tenant, initial.id),
            modelGatewayKeys.models(tenant, initial.id),
            modelGatewayKeys.accounts(tenant, initial.id),
          ]
        : []),
    ],
    success: initial ? t("modelGateway:providers.updated") : t("modelGateway:providers.created"),
    error: (err) => gatewayErrorMessage(err, "providerSave"),
    onSuccess: (provider) => {
      void queryClient.invalidateQueries({ queryKey: modelGatewayKeys.providers(tenant) });
      onSaved?.(provider);
      if (!accounts.addAccountPending) {
        onClose();
      }
    },
  });

  const handleDuplicateClick = () => {
    if (!initial || !onRequestDuplicate || !models.catalogReady) return;
    let dupChat = chatBaseUrl;
    let dupResponses = responsesBaseUrl;
    let dupAnthropic = anthropicBaseUrl;
    let dupGemini = geminiBaseUrl;
    if (isLegacyUpstreamOnly && !urlsTouched && initial.upstream_base_url) {
      const legacyUrl = initial.upstream_base_url;
      const needed = new Set<Protocol>([baseApi]);
      for (const m of models.selectedModels) {
        for (const p of m.protocols) {
          needed.add(p);
        }
      }
      dupChat = needed.has("chat") ? legacyBaseToVersionedUrl(legacyUrl, "chat") : "";
      dupResponses = needed.has("responses")
        ? legacyBaseToVersionedUrl(legacyUrl, "responses")
        : "";
      dupAnthropic = needed.has("anthropic")
        ? legacyBaseToVersionedUrl(legacyUrl, "anthropic")
        : "";
      dupGemini = needed.has("gemini") ? legacyBaseToVersionedUrl(legacyUrl, "gemini") : "";
    }
    const hasCustomUrl = Boolean(
      initialAnyBaseUrl ||
      dupChat.trim() ||
      dupResponses.trim() ||
      dupAnthropic.trim() ||
      dupGemini.trim(),
    );
    const dupUpstream = editUpstreamProvider || initial.upstream_provider;
    const cloudUp = isCloudUpstreamProvider(dupUpstream) ? dupUpstream : undefined;
    onRequestDuplicate({
      name: `${name.trim() || initial.name} (copy)`,
      // Preserve enterprise cloud upstream_provider + upstream_config even with custom URLs;
      // carry official upstream_provider only when no custom URL exists to avoid relay-to-official fallback.
      upstreamProvider:
        cloudUp ??
        (hasCustomUrl
          ? undefined
          : ((dupUpstream || undefined) as GatewayPreset["upstream_provider"] | undefined)),
      upstreamConfig: cloudUp ? { ...upstreamConfig } : undefined,
      baseApi,
      chatBaseUrl: dupChat,
      responsesBaseUrl: dupResponses,
      anthropicBaseUrl: dupAnthropic,
      geminiBaseUrl: dupGemini,
      modelsUrl,
      authHeader: advanced.authHeader,
      fetchModels: models.fetchModels,
      allowedProjectIds: advanced.allowedProjectIds,
      effortRounding: advanced.effortRounding,
      priceRateInput: advanced.priceRateInput,
      countFree: advanced.countFree,
      modelSync: advanced.modelSync,
      autoDisableMissing: advanced.autoDisableMissing,
      disableOnEmptyList: advanced.disableOnEmptyList,
      notifyEmail: advanced.notifyEmail,
      models: models.selectedModels.map((m) => ({
        id: m.id,
        modelSlug: m.existingEntry?.model_slug || m.modelSlug,
        displayName: m.displayName,
        contextTokens: m.contextTokens,
        price: m.existingEntry?.price ?? m.price,
        protocols: m.protocols,
      })),
    });
  };

  const otherProtocols = PROTOCOLS.filter((p) => p !== baseApi);

  const isDirty =
    name !== baseline.name ||
    enabled !== baseline.enabled ||
    editUpstreamProvider !== baseline.upstreamProvider ||
    baseApi !== baseline.baseApi ||
    chatBaseUrl.trim() !== baseline.chatBaseUrl.trim() ||
    responsesBaseUrl.trim() !== baseline.responsesBaseUrl.trim() ||
    anthropicBaseUrl.trim() !== baseline.anthropicBaseUrl.trim() ||
    geminiBaseUrl.trim() !== baseline.geminiBaseUrl.trim() ||
    modelsUrl.trim() !== baseline.modelsUrl.trim() ||
    selectedPresetId !== null ||
    JSON.stringify(upstreamConfig) !== JSON.stringify(initial?.upstream_config ?? {}) ||
    accounts.hasDraftKey ||
    accounts.rotateKeyValue.trim() !== "" ||
    models.isDirty ||
    advanced.isDirty;
  const closeBlocked = saveMutation.isPending || accounts.addAccountPending;
  const closeGuard = useDirtyGuard({ dirty: isDirty, onClose, blocked: closeBlocked });
  const switchGuard = useDirtyGuard({
    dirty: isDirty,
    onClose: () => onSwitchToExternal?.(),
    blocked: closeBlocked,
  });

  return (
    <Sheet open onOpenChange={closeGuard.onOpenChange}>
      <SheetContent
        showCloseButton={false}
        className="flex h-full w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-3xl"
        {...guard.sheetCaptureProps}
      >
        <SheetHeader className="border-b px-6 py-4">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex min-w-0 items-center gap-2.5">
              <div className="flex size-8 shrink-0 items-center justify-center rounded-lg border bg-muted/50 text-foreground">
                <BoxIcon className="size-4" />
              </div>
              <SheetTitle className="truncate text-base font-semibold">
                {name.trim() || t("modelGateway:providerEditor.createTitle")}
              </SheetTitle>
              {onSwitchToExternal ? (
                <ToggleGroup
                  value={["native"]}
                  onValueChange={(vals) => {
                    if (vals[0] === "external") switchGuard.requestClose();
                  }}
                  variant="outline"
                  size="sm"
                  spacing={0}
                  className="ml-2"
                >
                  <ToggleGroupItem value="native">
                    {t("modelGateway:providerEditor.nativeMode")}
                  </ToggleGroupItem>
                  <ToggleGroupItem value="external">
                    {t("modelGateway:providerEditor.externalMode")}
                  </ToggleGroupItem>
                </ToggleGroup>
              ) : null}
            </div>
            <div className="flex items-center gap-3">
              {headerHost ? (
                <a
                  href={`https://${headerHost}`}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex items-center gap-1 font-mono text-xs text-muted-foreground transition-colors hover:text-foreground"
                >
                  <span>{headerHost}</span>
                  <ExternalLinkIcon className="size-3" />
                </a>
              ) : null}
              <Switch
                aria-label={t("modelGateway:providers.fields.enabled")}
                checked={enabled}
                onCheckedChange={setEnabled}
              />
            </div>
          </div>
        </SheetHeader>

        <div className="flex-1 overflow-y-auto px-6 py-5">
          <div className="flex flex-col gap-6">
            {saveError ? (
              <ErrorAlert
                error={saveError}
                message={
                  saveError instanceof Error && !("code" in saveError)
                    ? saveError.message
                    : gatewayErrorMessage(saveError, "providerSave")
                }
              />
            ) : null}

            {!editing && !duplicateFrom ? (
              <ProviderPresetPicker
                tenant={tenant}
                selectedPresetId={selectedPresetId}
                selectedRegionId={selectedRegionId}
                onSelectPreset={handleSelectPreset}
                onClearPreset={handleClearPreset}
                disabled={saveMutation.isPending}
              />
            ) : null}

            <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-4">
              <Label htmlFor="mgw-editor-name" className="text-muted-foreground">
                {t("modelGateway:providers.fields.name")}
              </Label>
              <Input
                id="mgw-editor-name"
                autoFocus={!editing}
                value={name}
                onChange={(e) => {
                  guard.resetBlurKeyGuard();
                  setName(e.target.value);
                }}
                placeholder="OpenAI / Anthropic / DeepSeek"
              />
            </div>

            {editing ? (
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-4">
                <Label className="text-muted-foreground">
                  {t("modelGateway:providers.fields.upstream")}
                </Label>
                <OptionSelect
                  label={t("modelGateway:providers.fields.upstream")}
                  value={editUpstreamProvider || "openai_compatible"}
                  options={[
                    ...(initial.upstream_provider === "magpie_plugin"
                      ? [
                          {
                            value: "magpie_plugin",
                            label: t("modelGateway:upstreams.magpie_plugin"),
                          },
                        ]
                      : []),
                    ...EDITABLE_UPSTREAM_PROVIDERS.map((u) => ({
                      value: u,
                      label: t(`modelGateway:upstreams.${u}`),
                    })),
                  ]}
                  onChange={(next) => {
                    guard.resetBlurKeyGuard();
                    invalidateAsyncProbes();
                    setEditUpstreamProvider(next);
                    if (next === initial.upstream_provider) {
                      setUpstreamConfig(initial.upstream_config ?? {});
                    } else {
                      setUpstreamConfig(defaultCloudConfigForUpstream(next));
                    }
                  }}
                />
              </div>
            ) : null}

            {isCloudProvider ? (
              <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3.5">
                <span className="text-xs font-semibold tracking-wide text-muted-foreground uppercase">
                  {t("modelGateway:cloudConfig.heading")}
                </span>
                {effectiveCloudProvider === "bedrock" ? (
                  <div className="flex flex-col gap-3">
                    <div className="grid gap-3 sm:grid-cols-2">
                      <div className="flex flex-col gap-1.5">
                        <Label htmlFor="mgw-cloud-aws-region" className="text-xs">
                          {t("modelGateway:cloudConfig.awsRegion")}
                        </Label>
                        <Input
                          id="mgw-cloud-aws-region"
                          className="font-mono text-xs"
                          placeholder={t("modelGateway:cloudConfig.awsRegionPlaceholder")}
                          value={upstreamConfig.aws_region ?? ""}
                          onChange={(e) => {
                            const region = e.target.value.trim();
                            const apiMode = upstreamConfig.aws_api_mode || "invoke_model";
                            setUpstreamConfig({ ...upstreamConfig, aws_region: region });
                            const canSync =
                              !editing ||
                              (isStandardBedrockUrl(chatBaseUrl) &&
                                isStandardBedrockUrl(responsesBaseUrl) &&
                                isStandardBedrockUrl(anthropicBaseUrl));
                            if (canSync && region) {
                              if (apiMode === "mantle") {
                                const url = `https://bedrock-mantle.${region}.api.aws`;
                                setChatBaseUrl(url);
                                setResponsesBaseUrl(url);
                                setAnthropicBaseUrl(url);
                              } else if (apiMode === "converse") {
                                const url = `https://bedrock-runtime.${region}.amazonaws.com`;
                                setChatBaseUrl(url);
                                setResponsesBaseUrl("");
                                setAnthropicBaseUrl("");
                              } else {
                                const url = `https://bedrock-runtime.${region}.amazonaws.com`;
                                setChatBaseUrl(url);
                                setAnthropicBaseUrl(url);
                              }
                            }
                          }}
                        />
                      </div>
                      <div className="flex flex-col gap-1.5">
                        <Label className="text-xs">
                          {t("modelGateway:cloudConfig.awsAuthMode")}
                        </Label>
                        <ToggleGroup
                          value={[upstreamConfig.aws_auth_mode || "sigv4"]}
                          onValueChange={(vals) => {
                            const next = vals[0] as "sigv4" | "bearer" | undefined;
                            if (next) setUpstreamConfig({ ...upstreamConfig, aws_auth_mode: next });
                          }}
                          variant="outline"
                          size="sm"
                          spacing={1}
                        >
                          <ToggleGroupItem value="sigv4">
                            {t("modelGateway:cloudConfig.awsAuthSigv4")}
                          </ToggleGroupItem>
                          <ToggleGroupItem value="bearer">
                            {t("modelGateway:cloudConfig.awsAuthBearer")}
                          </ToggleGroupItem>
                        </ToggleGroup>
                      </div>
                    </div>
                    <div className="flex flex-col gap-1.5">
                      <Label className="text-xs">{t("modelGateway:cloudConfig.awsApiMode")}</Label>
                      <ToggleGroup
                        value={[upstreamConfig.aws_api_mode || "invoke_model"]}
                        onValueChange={(vals) => {
                          const next = vals[0] as
                            | "invoke_model"
                            | "converse"
                            | "mantle"
                            | undefined;
                          if (!next) return;
                          setUpstreamConfig({ ...upstreamConfig, aws_api_mode: next });
                          const canSync =
                            !editing ||
                            (isStandardBedrockUrl(chatBaseUrl) &&
                              isStandardBedrockUrl(responsesBaseUrl) &&
                              isStandardBedrockUrl(anthropicBaseUrl));
                          if (canSync) {
                            const region = upstreamConfig.aws_region?.trim() || "us-east-1";
                            if (next === "mantle") {
                              const url = `https://bedrock-mantle.${region}.api.aws`;
                              setChatBaseUrl(url);
                              setResponsesBaseUrl(url);
                              setAnthropicBaseUrl(url);
                              setBaseApi("chat");
                            } else if (next === "converse") {
                              const url = `https://bedrock-runtime.${region}.amazonaws.com`;
                              setChatBaseUrl(url);
                              setResponsesBaseUrl("");
                              setAnthropicBaseUrl("");
                              setBaseApi("chat");
                            } else {
                              const url = `https://bedrock-runtime.${region}.amazonaws.com`;
                              setChatBaseUrl(url);
                              setResponsesBaseUrl("");
                              setAnthropicBaseUrl(url);
                              setBaseApi("anthropic");
                            }
                          }
                        }}
                        variant="outline"
                        size="sm"
                        spacing={1}
                        className="flex-wrap"
                      >
                        <ToggleGroupItem value="invoke_model">
                          {t("modelGateway:cloudConfig.awsApiInvokeModel")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="converse">
                          {t("modelGateway:cloudConfig.awsApiConverse")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="mantle">
                          {t("modelGateway:cloudConfig.awsApiMantle")}
                        </ToggleGroupItem>
                      </ToggleGroup>
                    </div>
                  </div>
                ) : null}
                {effectiveCloudProvider === "vertex" ? (
                  <div className="flex flex-col gap-3">
                    <div className="flex flex-col gap-1.5">
                      <Label className="text-xs">{t("modelGateway:cloudConfig.gcpAuthMode")}</Label>
                      <ToggleGroup
                        value={[upstreamConfig.gcp_auth_mode || "service_account"]}
                        onValueChange={(vals) => {
                          const next = vals[0] as "service_account" | "api_key" | undefined;
                          if (!next) return;
                          setUpstreamConfig({
                            ...upstreamConfig,
                            gcp_auth_mode: next,
                            ...(next === "api_key" && !upstreamConfig.gcp_location
                              ? { gcp_location: "global" }
                              : {}),
                          });
                          const canSync =
                            !editing ||
                            (isStandardVertexUrl(geminiBaseUrl) &&
                              isStandardVertexUrl(anthropicBaseUrl) &&
                              isStandardVertexUrl(chatBaseUrl));
                          if (canSync && next === "api_key") {
                            const url = `https://${vertexHostForLocation(upstreamConfig.gcp_location || "global")}`;
                            setGeminiBaseUrl(url);
                            setChatBaseUrl("");
                            setAnthropicBaseUrl("");
                            setBaseApi("gemini");
                          } else if (canSync && next === "service_account") {
                            const url = `https://${vertexHostForLocation(upstreamConfig.gcp_location || "global")}`;
                            setGeminiBaseUrl(url);
                            setAnthropicBaseUrl(url);
                            setChatBaseUrl(url);
                          }
                        }}
                        variant="outline"
                        size="sm"
                        spacing={1}
                        className="flex-wrap"
                      >
                        <ToggleGroupItem value="service_account">
                          {t("modelGateway:cloudConfig.gcpAuthServiceAccount")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="api_key">
                          {t("modelGateway:cloudConfig.gcpAuthApiKey")}
                        </ToggleGroupItem>
                      </ToggleGroup>
                    </div>
                    <div className="grid gap-3 sm:grid-cols-3">
                      <div className="flex flex-col gap-1.5">
                        <Label htmlFor="mgw-cloud-gcp-project" className="text-xs">
                          {t("modelGateway:cloudConfig.gcpProjectId")}
                        </Label>
                        <Input
                          id="mgw-cloud-gcp-project"
                          className="font-mono text-xs"
                          placeholder={
                            upstreamConfig.gcp_auth_mode === "api_key"
                              ? t("modelGateway:cloudConfig.gcpProjectIdOptionalPlaceholder")
                              : t("modelGateway:cloudConfig.gcpProjectIdPlaceholder")
                          }
                          value={upstreamConfig.gcp_project_id ?? ""}
                          onChange={(e) =>
                            setUpstreamConfig({
                              ...upstreamConfig,
                              gcp_project_id: e.target.value.trim(),
                            })
                          }
                        />
                      </div>
                      <div className="flex flex-col gap-1.5">
                        <Label htmlFor="mgw-cloud-gcp-location" className="text-xs">
                          {t("modelGateway:cloudConfig.gcpLocation")}
                        </Label>
                        <Input
                          id="mgw-cloud-gcp-location"
                          className="font-mono text-xs"
                          placeholder={t("modelGateway:cloudConfig.gcpLocationPlaceholder")}
                          value={upstreamConfig.gcp_location ?? ""}
                          onChange={(e) => {
                            const loc = e.target.value.trim();
                            setUpstreamConfig({ ...upstreamConfig, gcp_location: loc });
                            const canSync =
                              !editing ||
                              (isStandardVertexUrl(geminiBaseUrl) &&
                                isStandardVertexUrl(anthropicBaseUrl) &&
                                isStandardVertexUrl(chatBaseUrl));
                            if (canSync && loc) {
                              const url = `https://${vertexHostForLocation(loc)}`;
                              setGeminiBaseUrl(url);
                              if (upstreamConfig.gcp_auth_mode === "api_key") {
                                setAnthropicBaseUrl("");
                                setChatBaseUrl("");
                              } else {
                                setAnthropicBaseUrl(url);
                                setChatBaseUrl(url);
                              }
                            }
                          }}
                        />
                      </div>
                      <div className="flex flex-col gap-1.5">
                        <Label className="text-xs">
                          {t("modelGateway:cloudConfig.gcpPublisher")}
                        </Label>
                        <ToggleGroup
                          value={[upstreamConfig.gcp_publisher || "google"]}
                          onValueChange={(vals) => {
                            const next = vals[0] as "anthropic" | "google" | "openai" | undefined;
                            if (next) setUpstreamConfig({ ...upstreamConfig, gcp_publisher: next });
                          }}
                          variant="outline"
                          size="sm"
                          spacing={1}
                          className="flex-wrap"
                        >
                          <ToggleGroupItem value="google">
                            {t("modelGateway:cloudConfig.gcpPublisherGoogle")}
                          </ToggleGroupItem>
                          <ToggleGroupItem value="anthropic">
                            {t("modelGateway:cloudConfig.gcpPublisherAnthropic")}
                          </ToggleGroupItem>
                          <ToggleGroupItem value="openai">
                            {t("modelGateway:cloudConfig.gcpPublisherOpenai")}
                          </ToggleGroupItem>
                        </ToggleGroup>
                      </div>
                    </div>
                  </div>
                ) : null}
                {effectiveCloudProvider === "azure" ? (
                  <div className="grid gap-3 sm:grid-cols-2">
                    <div className="flex flex-col gap-1.5">
                      <Label htmlFor="mgw-cloud-azure-ver" className="text-xs">
                        {t("modelGateway:cloudConfig.azureApiVersion")}
                      </Label>
                      <Input
                        id="mgw-cloud-azure-ver"
                        className="font-mono text-xs"
                        placeholder={t("modelGateway:cloudConfig.azureApiVersionPlaceholder")}
                        value={upstreamConfig.azure_api_version ?? ""}
                        onChange={(e) =>
                          setUpstreamConfig({
                            ...upstreamConfig,
                            azure_api_version: e.target.value.trim(),
                          })
                        }
                      />
                    </div>
                    <div className="flex flex-col gap-1.5">
                      <Label htmlFor="mgw-cloud-azure-deploy" className="text-xs">
                        {t("modelGateway:cloudConfig.azureDeployment")}
                      </Label>
                      <Input
                        id="mgw-cloud-azure-deploy"
                        className="font-mono text-xs"
                        placeholder={t("modelGateway:cloudConfig.azureDeploymentPlaceholder")}
                        value={upstreamConfig.azure_deployment ?? ""}
                        onChange={(e) =>
                          setUpstreamConfig({
                            ...upstreamConfig,
                            azure_deployment: e.target.value.trim(),
                          })
                        }
                      />
                    </div>
                  </div>
                ) : null}
              </div>
            ) : null}

            <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-start sm:gap-4">
              <Label className="text-muted-foreground sm:pt-2">
                {t("modelGateway:providerEditor.baseUrl")}
              </Label>
              <div className="flex flex-col gap-2.5">
                <ToggleGroup
                  value={[baseApi]}
                  onValueChange={(vals) => {
                    const next = vals[0] as Protocol | undefined;
                    if (next) handleProtocolTabChange(next);
                  }}
                  variant="outline"
                  size="sm"
                  spacing={1}
                  className="flex-wrap"
                >
                  {PROTOCOLS.map((proto) => (
                    <ToggleGroupItem key={proto} value={proto}>
                      {t(`modelGateway:providerEditor.protocolTabs.${proto}`)}
                    </ToggleGroupItem>
                  ))}
                </ToggleGroup>

                <Input
                  aria-label={t("modelGateway:providerEditor.baseUrl")}
                  className="font-mono"
                  placeholder={defaultPlaceholderForProtocol(baseApi)}
                  value={activeBaseUrl}
                  onChange={(e) => setProtocolUrl(baseApi, e.target.value)}
                  onBlur={handleUrlInputBlur}
                />

                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={detectMutation.isPending}
                    onClick={(e) => {
                      if (consumeKeyClearGuard(e.currentTarget)) return;
                      setProbeError(null);
                      detectMutation.mutate({
                        perModel: false,
                        sig: probeConfigSig,
                        epoch: guard.getEpoch(),
                      });
                    }}
                  >
                    {detectMutation.isPending ? (
                      <Spinner data-icon="inline-start" />
                    ) : (
                      <SparklesIcon data-icon="inline-start" />
                    )}
                    {detectMutation.isPending
                      ? t("modelGateway:providerEditor.detecting")
                      : t("modelGateway:providerEditor.detectProtocols")}
                  </Button>
                  <Input
                    className="h-8 min-w-44 flex-1 text-xs"
                    value={probeModel}
                    onChange={(e) => {
                      guard.resetBlurKeyGuard();
                      setProbeModel(e.target.value);
                    }}
                    placeholder={t("modelGateway:providerEditor.probeModelPlaceholder")}
                  />
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={detectMutation.isPending || models.selectedModels.length === 0}
                    onClick={(e) => {
                      if (consumeKeyClearGuard(e.currentTarget)) return;
                      setProbeError(null);
                      detectMutation.mutate({
                        perModel: true,
                        sig: probeConfigSig,
                        epoch: guard.getEpoch(),
                      });
                    }}
                  >
                    {t("modelGateway:providerEditor.probeSelectedModels")}
                  </Button>
                </div>

                {probeError ? (
                  <ErrorAlert
                    error={probeError}
                    message={gatewayErrorMessage(probeError, "providerTest")}
                  />
                ) : null}

                {probeResult ? (
                  <ProviderProbeResultsPanel
                    probeResult={probeResult}
                    probeStale={probeStale}
                    onUseDetected={handleUseDetected}
                  />
                ) : null}
              </div>
            </div>

            <ProviderAccountsSection
              editing={editing}
              savePending={saveMutation.isPending}
              accounts={{
                ...accounts,
                onDraftKeyChange: (tempId, raw) => {
                  guard.resetBlurKeyGuard();
                  invalidateAsyncProbes();
                  accounts.onDraftKeyChange(tempId, raw);
                },
              }}
            />

            <ProviderModelsSection
              editing={editing}
              baseApi={baseApi}
              models={{
                ...models,
                onFetchModelsToggle: (next) => {
                  invalidateAsyncProbes();
                  models.onFetchModelsToggle(next);
                },
              }}
              fetchModelsPending={fetchModelsMutation.isPending}
              onFetchModelsClick={(e) => {
                if (consumeKeyClearGuard(e.currentTarget)) return;
                models.setFetchError(null);
                const target = resolveProbeTarget(
                  baseApi,
                  currentDraftUrls(),
                  officialUpstreamForDefaults,
                );
                fetchModelsMutation.mutate({
                  epoch: guard.getEpoch(),
                  protocol: target.protocol,
                  baseUrl: target.usedOfficialFallback && editing ? "" : target.baseUrl,
                  effectiveBaseUrl: target.baseUrl,
                  modelsUrl: modelsUrl.trim(),
                });
              }}
              autoGroupsEnabled={autoGroupsEnabled}
            >
              <ProviderAdvancedSection
                tenant={tenant}
                advanced={{
                  ...advanced,
                  onAuthHeaderChange: (next) => {
                    invalidateAsyncProbes();
                    advanced.onAuthHeaderChange(next);
                  },
                }}
                endpoints={{
                  showMoreEndpoints,
                  onToggleMoreEndpoints: () => setShowMoreEndpoints((v) => !v),
                  otherProtocols,
                  chatBaseUrl,
                  responsesBaseUrl,
                  anthropicBaseUrl,
                  geminiBaseUrl,
                  onProtocolUrlChange: setProtocolUrl,
                  modelsUrl,
                  onModelsUrlChange: (nextVal) => {
                    guard.resetBlurKeyGuard();
                    const res = transitionModelsUrl(currentDraftState(), nextVal);
                    invalidateAsyncProbes(res.state.contextEpoch);
                    guard.setKeyBinding(res.state.keyBinding);
                    if (res.clearedKeys) accounts.clearDraftKeysUi();
                    if (selectedPresetId) {
                      setSelectedPresetId(null);
                      setSelectedRegionId(null);
                    }
                    if (res.state.upstreamProvider !== presetUpstreamProvider) {
                      setPresetUpstreamProvider(res.state.upstreamProvider);
                    }
                    models.reconcileForUrls(res.state.urls, { clearPresets: res.wasPreset });
                    setModelsUrl(nextVal);
                  },
                  onUrlBlur: handleUrlInputBlur,
                  defaultPlaceholderForProtocol,
                }}
              />
            </ProviderModelsSection>
          </div>
        </div>

        <SheetFooter className="flex-row items-center justify-between border-t px-6 py-3.5">
          <div className="flex items-center gap-1">
            {editing && onRequestDelete ? (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="text-muted-foreground hover:text-destructive"
                disabled={saveMutation.isPending || accounts.addAccountPending}
                onClick={() => {
                  onClose();
                  onRequestDelete(initial);
                }}
              >
                {t("modelGateway:providerEditor.remove")}
              </Button>
            ) : null}
            {editing && onRequestDuplicate ? (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="text-muted-foreground"
                disabled={
                  saveMutation.isPending || accounts.addAccountPending || !models.catalogReady
                }
                onClick={handleDuplicateClick}
              >
                <CopyIcon data-icon="inline-start" />
                {t("modelGateway:providerEditor.duplicate")}
              </Button>
            ) : null}
          </div>
          <div className="flex items-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={closeBlocked}
              onClick={closeGuard.requestClose}
            >
              {t("modelGateway:providerEditor.close")}
            </Button>
            <Button
              type="button"
              size="sm"
              disabled={
                !advanced.scopeValid || saveMutation.isPending || accounts.addAccountPending
              }
              onClick={(e) => {
                if (consumeKeyClearGuard(e.currentTarget)) return;
                setSaveError(null);
                saveMutation.mutate(undefined, { onError: setSaveError });
              }}
            >
              {saveMutation.isPending ? <Spinner data-icon="inline-start" /> : null}
              {editing
                ? t("modelGateway:providerEditor.save")
                : t("modelGateway:providerEditor.add")}
            </Button>
          </div>
        </SheetFooter>
      </SheetContent>
      <ConfirmDialog
        open={accounts.deletingAccount !== null}
        onOpenChange={(open) => {
          if (!open) accounts.onDismissDeleteAccount();
        }}
        title={t("modelGateway:providerEditor.deleteAccountTitle")}
        description={
          accounts.deletingAccount
            ? t("modelGateway:providerEditor.deleteAccountDescription", {
                name: accounts.deletingAccount.account_label,
                last4: accounts.deletingAccount.credential_last4,
              })
            : ""
        }
        error={
          accounts.deleteAccountError ? (
            <ErrorAlert
              error={accounts.deleteAccountError}
              message={gatewayErrorMessage(accounts.deleteAccountError, "accountSave")}
            />
          ) : null
        }
        confirmLabel={t("common:actions.delete")}
        destructive
        onConfirm={accounts.onConfirmDeleteAccount}
      />
      <ConfirmDialog {...closeGuard.confirmProps} />
      <ConfirmDialog {...switchGuard.confirmProps} />
      {editing && initial && models.editingCatalogEntry ? (
        <CatalogDialog
          tenant={tenant}
          provider={initial}
          initial={models.editingCatalogEntry}
          onClose={() => models.onEditCatalogEntry(null)}
        />
      ) : null}
    </Sheet>
  );
}
