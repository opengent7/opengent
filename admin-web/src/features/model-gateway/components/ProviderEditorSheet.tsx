import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  BoxIcon,
  CheckCircle2Icon,
  CheckIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  CircleIcon,
  CopyIcon,
  ExternalLinkIcon,
  KeyRoundIcon,
  PencilIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  SparklesIcon,
  Trash2Icon,
  XCircleIcon,
  XIcon,
} from "lucide-react";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorRequestId } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "~/components/ui/sheet";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { toast } from "~/components/ui/toast";
import {
  allCatalogEntriesQuery,
  allGatewayAccountsQuery,
  API_KEY_RE,
  AUTH_HEADERS,
  BACKEND_MODEL_RE,
  type CatalogEntry,
  type DetectProtocolsResponse,
  type GatewayAccount,
  type GatewayPreset,
  type GatewayPresetRegion,
  type GatewayProvider,
  MAX_ACCOUNT_CONCURRENCY,
  MAX_ACCOUNT_RPM,
  modelGatewayKeys,
  PROTOCOLS,
  type Protocol,
  type ProviderAuthHeader,
  type UpstreamModel,
  validGatewayURL,
} from "~/features/model-gateway/api";
import {
  type EffortRounding,
  EffortRoundingField,
} from "~/features/model-gateway/components/EffortRoundingField";
import { CatalogDialog } from "~/features/model-gateway/components/CatalogDialog";
import {
  ExternalConnectorEditor,
  type ExternalPluginKey,
} from "~/features/model-gateway/components/ExternalConnectorEditor";
import { ProviderPresetPicker } from "~/features/model-gateway/components/ProviderPresetPicker";
import {
  autoPublishRouteGroupsForProvider,
  type AutoPublishModelTarget,
} from "~/features/model-gateway/autoPublishRoutes";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import {
  displayHost,
  formatContextTokens,
  groupByModelFamily,
  latestPerFamily,
  legacyBaseToVersionedUrl,
  parseBulkApiKeys,
} from "~/features/model-gateway/modelFamilies";
import {
  bindDraftKeyBinding,
  configuredProtocolsForUrls,
  type DraftKeyBinding,
  type DraftUrls,
  effectiveConfiguredProtocols,
  EMPTY_KEY_BINDING,
  isCurrentAsyncEpoch,
  officialProbeFallback,
  protocolUrlFromDraft,
  type ProviderDraftState,
  reconcileDraftKeyBinding,
  resolveProbeTarget,
  transitionBlurReconcile,
  transitionClearPreset,
  transitionModelsUrl,
  transitionProtocolTab,
  transitionProtocolUrl,
  transitionSelectPreset,
} from "~/features/model-gateway/providerDraft";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { cn } from "~/lib/utils";

type DraftAccount = {
  tempId: string;
  label: string;
  apiKey: string;
  maxConcurrency: string;
  maxRpm: string;
};

type DraftModel = {
  id: string;
  displayName?: string;
  contextTokens?: number;
  protocols: Protocol[];
  selected: boolean;
  existingEntry?: CatalogEntry;
};

export type ProviderEditorDuplicate = {
  name: string;
  upstreamProvider?: GatewayPreset["upstream_provider"];
  baseApi: Protocol;
  chatBaseUrl: string;
  responsesBaseUrl: string;
  anthropicBaseUrl: string;
  modelsUrl: string;
  authHeader: ProviderAuthHeader;
  fetchModels: boolean;
  allowedProjectIds: string[];
  effortRounding: EffortRounding;
  models: { id: string; displayName?: string; contextTokens?: number; protocols: Protocol[] }[];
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

const FAMILY_PREVIEW_LIMIT = 12;
const MAX_BULK_KEYS = 50;

function initialBaseApi(p: GatewayProvider | null): Protocol {
  if (p?.base_api === "chat" || p?.base_api === "responses" || p?.base_api === "anthropic") {
    return p.base_api;
  }
  if (p?.chat_base_url) return "chat";
  if (p?.responses_base_url) return "responses";
  if (p?.anthropic_base_url) return "anthropic";
  if (p?.upstream_provider === "anthropic") return "anthropic";
  return "chat";
}

function initialProtocolUrls(p: GatewayProvider | null, baseApi: Protocol) {
  let chat = p?.chat_base_url ?? "";
  let responses = p?.responses_base_url ?? "";
  let anthropic = p?.anthropic_base_url ?? "";
  if (p?.upstream_base_url && !chat && !responses && !anthropic) {
    if (baseApi === "anthropic") anthropic = p.upstream_base_url;
    else if (baseApi === "responses") responses = p.upstream_base_url;
    else chat = p.upstream_base_url;
  }
  return { chat, responses, anthropic };
}

function defaultPlaceholderForProtocol(proto: Protocol): string {
  if (proto === "anthropic") return "https://api.anthropic.com";
  return "https://api.openai.com/v1";
}

function protoShortTag(p: Protocol): string {
  if (p === "chat") return "C";
  if (p === "responses") return "R";
  return "A";
}

type DiscoveredDraftModel = UpstreamModel & {
  discoveredProtocol: Protocol;
  discoveredBaseUrl: string;
  discoveredModelsUrl: string;
};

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
    !initial.anthropic_base_url,
  );
  const [urlsTouched, setUrlsTouched] = useState(false);

  const initApi = duplicateFrom?.baseApi ?? initialBaseApi(initial);
  const initUrls = duplicateFrom
    ? {
        chat: duplicateFrom.chatBaseUrl,
        responses: duplicateFrom.responsesBaseUrl,
        anthropic: duplicateFrom.anthropicBaseUrl,
      }
    : initialProtocolUrls(initial, initApi);

  const [selectedPresetId, setSelectedPresetId] = useState<string | null>(null);
  const [selectedRegionId, setSelectedRegionId] = useState<string | null>(null);
  const [presetUpstreamProvider, setPresetUpstreamProvider] = useState<
    GatewayPreset["upstream_provider"] | undefined
  >(duplicateFrom?.upstreamProvider);
  const [presetModels, setPresetModels] = useState<
    { id: string; protocols: Protocol[]; defaultSelected: boolean }[]
  >([]);
  const [name, setName] = useState(duplicateFrom?.name ?? initial?.name ?? "");
  const [enabled, setEnabled] = useState((initial?.status ?? "active") === "active");
  const [baseApi, setBaseApi] = useState<Protocol>(initApi);
  const [chatBaseUrl, setChatBaseUrl] = useState(initUrls.chat);
  const [responsesBaseUrl, setResponsesBaseUrl] = useState(initUrls.responses);
  const [anthropicBaseUrl, setAnthropicBaseUrl] = useState(initUrls.anthropic);
  const [modelsUrl, setModelsUrl] = useState(duplicateFrom?.modelsUrl ?? initial?.models_url ?? "");
  const [authHeader, setAuthHeader] = useState<ProviderAuthHeader>(
    duplicateFrom?.authHeader ?? initial?.auth_header ?? "",
  );
  const [fetchModels, setFetchModels] = useState(
    duplicateFrom?.fetchModels ?? initial?.fetch_models ?? true,
  );
  const [allowedProjectIds, setAllowedProjectIds] = useState<string[]>(
    duplicateFrom?.allowedProjectIds ?? initial?.allowed_project_ids ?? [],
  );
  const [scopeValid, setScopeValid] = useState(true);
  const [effortRounding, setEffortRounding] = useState<EffortRounding>(
    duplicateFrom?.effortRounding ?? (initial?.effort_rounding as EffortRounding) ?? "inherit",
  );
  const [priceRateInput, setPriceRateInput] = useState(
    initial?.price_rate !== undefined ? String(initial.price_rate) : "1",
  );
  const [countFree, setCountFree] = useState(initial?.count_free ?? false);
  const [modelSync, setModelSync] = useState(initial?.model_sync === "on");
  const [autoDisableMissing, setAutoDisableMissing] = useState(
    initial?.auto_disable_missing ?? false,
  );
  const [disableOnEmptyList, setDisableOnEmptyList] = useState(
    initial?.disable_on_empty_list ?? false,
  );
  const [notifyEmail, setNotifyEmail] = useState(initial?.notify_email ?? false);

  const [showAdvanced, setShowAdvanced] = useState(false);
  const [showMoreEndpoints, setShowMoreEndpoints] = useState(
    Boolean(
      modelsUrl || [chatBaseUrl, responsesBaseUrl, anthropicBaseUrl].filter(Boolean).length > 1,
    ),
  );

  const [probeModel, setProbeModel] = useState("");
  const [probeResult, setProbeResult] = useState<DetectProtocolsResponse | null>(null);
  const [probeResultSig, setProbeResultSig] = useState<string | null>(null);
  const [probeError, setProbeError] = useState<unknown>(null);

  const [draftAccounts, setDraftAccounts] = useState<DraftAccount[]>([
    { tempId: "k1", label: "Key 1", apiKey: "", maxConcurrency: "", maxRpm: "" },
  ]);

  const accountsQuery = useQuery({
    ...allGatewayAccountsQuery(tenant, initial?.id ?? ""),
    enabled: editing,
  });
  const catalogQuery = useQuery({
    ...allCatalogEntriesQuery(tenant, initial?.id ?? ""),
    enabled: editing,
  });
  const tenantDetailQuery = useQuery({
    ...tenantQuery(tenant),
    enabled: !editing,
  });
  const autoGroupsEnabled = Boolean(
    tenantDetailQuery.data?.security_policy.model_gateway_auto_groups,
  );

  const catalogReady = !editing || catalogQuery.isSuccess;

  const committedCatalogRef = useRef<Set<string>>(new Set());
  const pendingKeyAttemptsRef = useRef<
    Map<
      string,
      { idempotencyKey: string; label: string; labelInput: string; conc?: number; rpm?: number }
    >
  >(new Map());
  // Keep numbered label allocation when a multi-key batch retries down to its last remaining key.
  const batchPrefixedKeysRef = useRef<Set<string>>(new Set());
  const knownOccupiedLabelsRef = useRef<Set<string>>(new Set());

  const [addingAccount, setAddingAccount] = useState(false);
  const [newAccLabel, setNewAccLabel] = useState("");
  const [newAccKey, setNewAccKey] = useState("");
  const [newAccConc, setNewAccConc] = useState("");
  const [newAccRpm, setNewAccRpm] = useState("");
  const [rotatingAccountId, setRotatingAccountId] = useState<string | null>(null);
  const [rotateKeyValue, setRotateKeyValue] = useState("");
  const [editingLimitsId, setEditingLimitsId] = useState<string | null>(null);
  const [editLabelValue, setEditLabelValue] = useState("");
  const [editConcValue, setEditConcValue] = useState("");
  const [editRpmValue, setEditRpmValue] = useState("");
  const [showCreateLimits, setShowCreateLimits] = useState(false);
  const [editingCatalogEntry, setEditingCatalogEntry] = useState<CatalogEntry | null>(null);
  const [manualModelError, setManualModelError] = useState<string | null>(null);
  const [autoPublishRoutes, setAutoPublishRoutes] = useState(!editing && defaultAutoPublishRoutes);
  const [deletingAccount, setDeletingAccount] = useState<GatewayAccount | null>(null);
  const [deleteAccountError, setDeleteAccountError] = useState<unknown>(null);

  const [discoveredModels, setDiscoveredModels] = useState<DiscoveredDraftModel[]>([]);
  const [manualModels, setManualModels] = useState<
    { id: string; displayName?: string; contextTokens?: number; protocols: Protocol[] }[]
  >(() => duplicateFrom?.models ?? []);
  const [selectedOverrides, setSelectedOverrides] = useState<Record<string, boolean>>({});
  const [protocolOverrides, setProtocolOverrides] = useState<Record<string, Protocol[]>>({});
  const [modelTab, setModelTab] = useState<"all" | "selected" | "latest">("all");
  const [modelFilter, setModelFilter] = useState("");
  const [manualModelInput, setManualModelInput] = useState("");
  const [expandedFamilies, setExpandedFamilies] = useState<Record<string, boolean>>({});
  const [fetchError, setFetchError] = useState<unknown>(null);
  const [saveError, setSaveError] = useState<unknown>(null);

  const activeBaseUrl =
    baseApi === "chat"
      ? chatBaseUrl
      : baseApi === "responses"
        ? responsesBaseUrl
        : anthropicBaseUrl;

  const contextEpochRef = useRef(0);
  const keyBindingRef = useRef<DraftKeyBinding>(EMPTY_KEY_BINDING);
  const blurClearedKeysRef = useRef(false);
  const blurClearedTargetRef = useRef<HTMLButtonElement | null>(null);
  const pointerDownButtonRef = useRef<HTMLButtonElement | null>(null);

  const resetBlurKeyGuard = () => {
    blurClearedKeysRef.current = false;
    blurClearedTargetRef.current = null;
  };

  const currentDraftUrls = (): DraftUrls => ({
    chat: chatBaseUrl,
    responses: responsesBaseUrl,
    anthropic: anthropicBaseUrl,
    models: modelsUrl,
  });

  const currentDraftState = (): ProviderDraftState => ({
    editing,
    baseApi,
    urls: currentDraftUrls(),
    selectedPresetId,
    selectedRegionId,
    upstreamProvider: presetUpstreamProvider,
    hasDraftKey: draftAccounts.some((a) => a.apiKey.trim() !== ""),
    keyBinding: keyBindingRef.current,
    contextEpoch: contextEpochRef.current,
  });

  const clearDraftKeysUi = () => {
    setDraftAccounts((prev) => prev.map((a) => (a.apiKey ? { ...a, apiKey: "" } : a)));
    toast.add({
      type: "info",
      title: t("modelGateway:providerPresets.keysCleared"),
    });
  };

  const bindDraftKeyDestinations = (
    urls: DraftUrls,
    presetId: string | null,
    regionId: string | null,
    upstreamProvider?: GatewayPreset["upstream_provider"],
  ) => {
    if (editing) return;
    keyBindingRef.current = bindDraftKeyBinding(
      keyBindingRef.current,
      urls,
      presetId,
      regionId,
      upstreamProvider,
    );
  };

  const reconcileDraftKeysForUrls = (
    nextUrls: DraftUrls,
    opts?: {
      nextPresetPlan?: string | null;
      presetOrPlanSwitched?: boolean;
      upstreamProvider?: GatewayPreset["upstream_provider"];
      allowPendingVersionPrefix?: boolean;
    },
  ): boolean => {
    if (editing) return false;
    const { binding, shouldClearKeys } = reconcileDraftKeyBinding(
      keyBindingRef.current,
      draftAccounts.some((a) => a.apiKey.trim() !== ""),
      nextUrls,
      opts,
    );
    keyBindingRef.current = binding;
    if (shouldClearKeys) {
      clearDraftKeysUi();
    }
    return shouldClearKeys;
  };

  const invalidateAsyncProbes = (nextEpoch = contextEpochRef.current + 1) => {
    contextEpochRef.current = nextEpoch;
    detectMutation.reset();
    fetchModelsMutation.reset();
  };

  const handleUrlInputBlur = () => {
    const clickedBtn = pointerDownButtonRef.current;
    pointerDownButtonRef.current = null;
    const res = transitionBlurReconcile(currentDraftState());
    keyBindingRef.current = res.state.keyBinding;
    if (res.clearedKeys) {
      clearDraftKeysUi();
      // Arm one-shot click guard only for pointer-caused blur; keyboard Tab clears the key without swallowing Enter.
      if (clickedBtn) {
        blurClearedTargetRef.current = clickedBtn;
        blurClearedKeysRef.current = true;
      } else {
        resetBlurKeyGuard();
      }
    }
  };

  const consumeKeyClearGuard = (clickedBtn?: HTMLButtonElement | null): boolean => {
    if (blurClearedKeysRef.current) {
      const expectedBtn = blurClearedTargetRef.current;
      resetBlurKeyGuard();
      if (!expectedBtn || !clickedBtn || expectedBtn === clickedBtn) {
        return true;
      }
    }
    return reconcileDraftKeysForUrls(currentDraftUrls(), {
      upstreamProvider: presetUpstreamProvider,
    });
  };

  const reconcileModelsForUrls = (nextUrls: DraftUrls, opts?: { clearPresets?: boolean }) => {
    const configured = configuredProtocolsForUrls(nextUrls);
    const catalogIds = new Set((catalogQuery.data ?? []).map((e) => e.backend_model));
    const manualIds = new Set(manualModels.map((m) => m.id));
    const clearPresets = Boolean(opts?.clearPresets);
    const clearedPresetIds = clearPresets
      ? new Set(presetModels.map((m) => m.id))
      : new Set<string>();
    const survivingPresetIds = clearPresets
      ? new Set<string>()
      : new Set(presetModels.map((m) => m.id));
    if (clearPresets && presetModels.length > 0) {
      setPresetModels([]);
    }
    const keptDiscovered: DiscoveredDraftModel[] = [];
    const removedDiscoveredIds = new Set<string>();
    for (const m of discoveredModels) {
      const hasExplicitProtoUrl = Boolean(
        nextUrls.chat.trim() || nextUrls.responses.trim() || nextUrls.anthropic.trim(),
      );
      const curProtoUrl =
        protocolUrlFromDraft(nextUrls, m.discoveredProtocol) ||
        (!hasExplicitProtoUrl
          ? (officialProbeFallback(officialUpstreamForDefaults, m.discoveredProtocol)?.baseUrl ??
            "")
          : "");
      const endpointIntact =
        curProtoUrl !== "" &&
        curProtoUrl.replace(/\/+$/, "") === m.discoveredBaseUrl.replace(/\/+$/, "") &&
        nextUrls.models.trim() === m.discoveredModelsUrl;
      if (endpointIntact) {
        keptDiscovered.push(m);
      } else {
        removedDiscoveredIds.add(m.id);
      }
    }
    const keptDiscoveredIds = new Set(keptDiscovered.map((m) => m.id));
    if (removedDiscoveredIds.size > 0) {
      setDiscoveredModels(keptDiscovered);
    }
    const staleIds = new Set<string>();
    for (const id of [...removedDiscoveredIds, ...clearedPresetIds]) {
      if (
        !catalogIds.has(id) &&
        !manualIds.has(id) &&
        !keptDiscoveredIds.has(id) &&
        !survivingPresetIds.has(id)
      ) {
        staleIds.add(id);
      }
    }
    if (staleIds.size > 0) {
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const id of staleIds) {
          delete next[id];
        }
        return next;
      });
    }
    if (staleIds.size > 0 || configured.length > 0) {
      setProtocolOverrides((prev) => {
        let changed = false;
        const next: Record<string, Protocol[]> = {};
        for (const [id, protos] of Object.entries(prev)) {
          if (staleIds.has(id)) {
            changed = true;
            continue;
          }
          if (configured.length > 0 && !catalogIds.has(id)) {
            const filtered = protos.filter((p) => configured.includes(p));
            if (filtered.length !== protos.length) {
              changed = true;
              if (filtered.length > 0) next[id] = filtered;
              continue;
            }
          }
          next[id] = protos;
        }
        return changed ? next : prev;
      });
    }
    if (configured.length > 0 && manualModels.length > 0) {
      setManualModels((prev) => {
        let changed = false;
        const next = prev.map((m) => {
          const filtered = m.protocols.filter((p) => configured.includes(p));
          const updated = filtered.length > 0 ? filtered : [configured[0]!];
          if (
            updated.length !== m.protocols.length ||
            updated.some((p, i) => p !== m.protocols[i])
          ) {
            changed = true;
            return { ...m, protocols: updated };
          }
          return m;
        });
        return changed ? next : prev;
      });
    }
  };

  const setProtocolUrl = (proto: Protocol, val: string) => {
    resetBlurKeyGuard();
    const res = transitionProtocolUrl(currentDraftState(), proto, val);
    invalidateAsyncProbes(res.state.contextEpoch);
    setUrlsTouched(true);
    keyBindingRef.current = res.state.keyBinding;
    if (res.clearedKeys) clearDraftKeysUi();
    if (selectedPresetId) {
      setSelectedPresetId(null);
      setSelectedRegionId(null);
    }
    if (presetUpstreamProvider !== undefined) {
      setPresetUpstreamProvider(undefined);
    }
    reconcileModelsForUrls(res.state.urls, { clearPresets: res.wasPreset });
    if (proto === "chat") setChatBaseUrl(val);
    else if (proto === "responses") setResponsesBaseUrl(val);
    else setAnthropicBaseUrl(val);
  };

  const handleSelectPreset = (preset: GatewayPreset, region: GatewayPresetRegion | null) => {
    resetBlurKeyGuard();
    const switchingPreset = selectedPresetId !== preset.id;
    const res = transitionSelectPreset(currentDraftState(), preset, region);
    if (!res.changed) return;
    keyBindingRef.current = res.state.keyBinding;
    if (res.clearedKeys) clearDraftKeysUi();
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

    const prevTransientIds = new Set([
      ...presetModels.map((m) => m.id),
      ...discoveredModels.map((m) => m.id),
    ]);
    const manualIds = new Set(manualModels.map((m) => m.id));
    const catalogIds = new Set((catalogQuery.data ?? []).map((e) => e.backend_model));
    if (prevTransientIds.size > 0) {
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const id of prevTransientIds) {
          if (!manualIds.has(id) && !catalogIds.has(id)) delete next[id];
        }
        return next;
      });
    }
    if (prevTransientIds.size > 0 || configuredProtos.length > 0) {
      setProtocolOverrides((prev) => {
        let changed = false;
        const next: Record<string, Protocol[]> = {};
        for (const [id, protos] of Object.entries(prev)) {
          if (prevTransientIds.has(id) && !manualIds.has(id) && !catalogIds.has(id)) {
            changed = true;
            continue;
          }
          if (configuredProtos.length > 0 && !catalogIds.has(id)) {
            const filtered = protos.filter((p) => configuredProtos.includes(p));
            if (filtered.length !== protos.length) {
              changed = true;
              if (filtered.length > 0) next[id] = filtered;
              continue;
            }
          }
          next[id] = protos;
        }
        return changed ? next : prev;
      });
    }
    if (configuredProtos.length > 0 && manualModels.length > 0) {
      setManualModels((prev) => {
        let changed = false;
        const next = prev.map((m) => {
          const filtered = m.protocols.filter((p) => configuredProtos.includes(p));
          const updated = filtered.length > 0 ? filtered : [configuredProtos[0]!];
          if (
            updated.length !== m.protocols.length ||
            updated.some((p, i) => p !== m.protocols[i])
          ) {
            changed = true;
            return { ...m, protocols: updated };
          }
          return m;
        });
        return changed ? next : prev;
      });
    }

    setSelectedPresetId(res.state.selectedPresetId);
    setSelectedRegionId(res.state.selectedRegionId);
    setPresetUpstreamProvider(res.state.upstreamProvider);
    if (switchingPreset || !name.trim()) {
      setName(preset.name);
    }
    setBaseApi(nextBaseApi);
    setChatBaseUrl(nextUrls.chat);
    setResponsesBaseUrl(nextUrls.responses);
    setAnthropicBaseUrl(nextUrls.anthropic);
    setModelsUrl(nextUrls.models);
    setAuthHeader(aHeader);
    setFetchModels(canFetch);
    setUrlsTouched(true);
    setShowMoreEndpoints(Boolean(nextUrls.models || configuredProtos.length > 1));
    setProbeResult(null);
    setProbeResultSig(null);
    setProbeError(null);
    setFetchError(null);
    setDiscoveredModels([]);
    setPresetModels(
      recModels.map((id) => ({
        id,
        protocols: defaultProtos,
        defaultSelected: !canFetch,
      })),
    );
  };

  const handleClearPreset = () => {
    resetBlurKeyGuard();
    const res = transitionClearPreset(currentDraftState());
    invalidateAsyncProbes(res.state.contextEpoch);
    keyBindingRef.current = res.state.keyBinding;
    if (res.clearedKeys) clearDraftKeysUi();
    setSelectedPresetId(null);
    setSelectedRegionId(null);
    setPresetUpstreamProvider(undefined);
    reconcileModelsForUrls(res.state.urls, { clearPresets: true });
  };

  const setActiveBaseUrl = (val: string) => setProtocolUrl(baseApi, val);

  const handleProtocolTabChange = (nextApi: Protocol) => {
    if (nextApi === baseApi) return;
    resetBlurKeyGuard();
    const res = transitionProtocolTab(currentDraftState(), nextApi);
    invalidateAsyncProbes(res.state.contextEpoch);
    setFetchError(null);
    setProbeError(null);
    if (res.respelled) {
      setUrlsTouched(true);
      keyBindingRef.current = res.state.keyBinding;
      if (res.clearedKeys) clearDraftKeysUi();
      if (selectedPresetId) {
        setSelectedPresetId(null);
        setSelectedRegionId(null);
      }
      if (presetUpstreamProvider !== undefined) {
        setPresetUpstreamProvider(undefined);
      }
      reconcileModelsForUrls(res.state.urls, { clearPresets: res.wasPreset });
      setChatBaseUrl(res.state.urls.chat);
      setResponsesBaseUrl(res.state.urls.responses);
      setAnthropicBaseUrl(res.state.urls.anthropic);
    }
    setBaseApi(nextApi);
  };

  const mergedModelsMap = new Map<string, DraftModel>();

  for (const entry of catalogQuery.data ?? []) {
    mergedModelsMap.set(entry.backend_model, {
      id: entry.backend_model,
      displayName: entry.display_name || undefined,
      contextTokens: entry.context_tokens ?? undefined,
      protocols: protocolOverrides[entry.backend_model] ?? (entry.protocols as Protocol[]),
      selected: selectedOverrides[entry.backend_model] ?? entry.enabled,
      existingEntry: entry,
    });
  }
  for (const m of presetModels) {
    if (!mergedModelsMap.has(m.id)) {
      mergedModelsMap.set(m.id, {
        id: m.id,
        protocols: protocolOverrides[m.id] ?? m.protocols,
        selected: selectedOverrides[m.id] ?? m.defaultSelected,
      });
    }
  }
  for (const m of discoveredModels) {
    const existing = mergedModelsMap.get(m.id);
    if (existing) {
      if (!existing.contextTokens && m.context_tokens) existing.contextTokens = m.context_tokens;
      if (!existing.displayName && m.display_name) existing.displayName = m.display_name;
    } else {
      mergedModelsMap.set(m.id, {
        id: m.id,
        displayName: m.display_name || undefined,
        contextTokens: m.context_tokens ?? undefined,
        protocols: protocolOverrides[m.id] ?? [m.discoveredProtocol],
        selected: selectedOverrides[m.id] ?? false,
      });
    }
  }
  for (const m of manualModels) {
    const existing = mergedModelsMap.get(m.id);
    if (existing) {
      existing.selected = selectedOverrides[m.id] ?? true;
      if (protocolOverrides[m.id]) existing.protocols = protocolOverrides[m.id]!;
    } else {
      mergedModelsMap.set(m.id, {
        id: m.id,
        displayName: m.displayName,
        contextTokens: m.contextTokens,
        protocols: protocolOverrides[m.id] ?? m.protocols,
        selected: selectedOverrides[m.id] ?? true,
      });
    }
  }
  const mergedModels: DraftModel[] = [...mergedModelsMap.values()];

  const selectedModels = mergedModels.filter((m) => m.selected);

  let filteredModels = mergedModels;
  if (modelTab === "selected") {
    filteredModels = filteredModels.filter((m) => m.selected);
  } else if (modelTab === "latest") {
    filteredModels = latestPerFamily(filteredModels, (m) => m.id);
  }
  const modelFilterQuery = modelFilter.trim().toLowerCase();
  if (modelFilterQuery) {
    filteredModels = filteredModels.filter(
      (m) =>
        m.id.toLowerCase().includes(modelFilterQuery) ||
        (m.displayName?.toLowerCase().includes(modelFilterQuery) ?? false),
    );
  }

  const familyGroups = groupByModelFamily(filteredModels, (m) => m.id);

  const firstDraftKey = draftAccounts.map((a) => a.apiKey.trim()).find(Boolean) ?? "";

  const headerHost = displayHost(
    activeBaseUrl ||
      chatBaseUrl ||
      responsesBaseUrl ||
      anthropicBaseUrl ||
      initial?.upstream_base_url,
  );

  const probeConfigSig = [
    baseApi,
    chatBaseUrl.trim(),
    responsesBaseUrl.trim(),
    anthropicBaseUrl.trim(),
    modelsUrl.trim(),
    authHeader,
  ].join("\0");
  const probeStale = probeResult !== null && probeResultSig !== probeConfigSig;

  const sendProbeUrls = !editing || !isLegacyUpstreamOnly || urlsTouched;
  const initialAnyBaseUrl =
    initial?.upstream_base_url ||
    initial?.chat_base_url ||
    initial?.responses_base_url ||
    initial?.anthropic_base_url;

  const officialUpstreamForDefaults: GatewayPreset["upstream_provider"] | undefined = editing
    ? !initialAnyBaseUrl
      ? ((initial.upstream_provider || undefined) as GatewayPreset["upstream_provider"] | undefined)
      : undefined
    : presetUpstreamProvider;

  const detectMutation = useMutation({
    mutationFn: ({ perModel }: { perModel: boolean; sig: string; epoch: number }) => {
      const fallbackModels = !fetchModels
        ? (selectedModels.length > 0 ? selectedModels : presetModels).slice(0, 12).map((m) => m.id)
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
          models_url: probeUrlField(modelsUrl, initial?.models_url),
          api_key: !editing && firstDraftKey ? firstDraftKey : undefined,
          auth_header: authHeader || undefined,
          model: probeModel.trim() || undefined,
          models: perModel
            ? selectedModels.slice(0, 12).map((m) => m.id)
            : !probeModel.trim() && fallbackModels && fallbackModels.length > 0
              ? fallbackModels
              : undefined,
          per_model: perModel || undefined,
          fetch_models: fetchModels,
        },
      });
    },
    onSuccess: (res, vars) => {
      if (!isCurrentAsyncEpoch(vars.epoch, contextEpochRef.current)) return;
      setProbeError(null);
      setProbeResult(res);
      setProbeResultSig(vars.sig);
    },
    onError: (err, vars) => {
      if (!isCurrentAsyncEpoch(vars.epoch, contextEpochRef.current)) return;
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
          models_url: probeUrlField(vars.modelsUrl, initial?.models_url),
          api_key: !editing && firstDraftKey ? firstDraftKey : undefined,
          auth_header: authHeader || undefined,
        },
      });
    },
    onSuccess: (res, vars) => {
      if (!isCurrentAsyncEpoch(vars.epoch, contextEpochRef.current)) return;
      setFetchError(null);
      if (res.error_class) {
        toast.add({
          type: "error",
          title: t(`modelGateway:connectionTest.classes.${res.error_class}` as never),
        });
        return;
      }
      setDiscoveredModels(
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
      if (!isCurrentAsyncEpoch(vars.epoch, contextEpochRef.current)) return;
      setFetchError(err);
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: gatewayErrorMessage(err, "upstreamModels"),
        description: id ? `request_id: ${id}` : undefined,
      });
    },
  });

  const handleUseDetected = () => {
    if (!probeResult || probeStale) return;
    let firstWorking: Protocol | null = null;
    let currentStillWorking = false;
    let nextChat = chatBaseUrl;
    let nextResponses = responsesBaseUrl;
    let nextAnthropic = anthropicBaseUrl;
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
      models: modelsUrl,
    };
    reconcileDraftKeysForUrls(nextUrls, { upstreamProvider: presetUpstreamProvider });
    reconcileModelsForUrls(nextUrls);
    setChatBaseUrl(nextChat);
    setResponsesBaseUrl(nextResponses);
    setAnthropicBaseUrl(nextAnthropic);
    setBaseApi(nextApi);
    setProbeResultSig(
      [
        nextApi,
        nextChat.trim(),
        nextResponses.trim(),
        nextAnthropic.trim(),
        modelsUrl.trim(),
        authHeader,
      ].join("\0"),
    );
    if (probeResult.results.filter((r) => r.ok).length > 1) {
      setShowMoreEndpoints(true);
    }
    if (probeResult.model_matrix && probeResult.model_matrix.length > 0) {
      setProtocolOverrides((prev) => {
        const next = { ...prev };
        for (const row of probeResult.model_matrix!) {
          const okProtos = row.results.filter((r) => r.ok).map((r) => r.protocol as Protocol);
          if (okProtos.length > 0) next[row.model] = okProtos;
        }
        return next;
      });
    } else {
      const byModel = new Map<string, Protocol[]>();
      for (const r of probeResult.results) {
        if (!r.ok) continue;
        const m = r.model?.trim() || probeModel.trim();
        if (!m) continue;
        const list = byModel.get(m) ?? [];
        const proto = r.protocol as Protocol;
        if (!list.includes(proto)) list.push(proto);
        byModel.set(m, list);
      }
      if (byModel.size > 0) {
        setProtocolOverrides((prev) => {
          const next = { ...prev };
          for (const [m, protos] of byModel.entries()) {
            next[m] = protos;
          }
          return next;
        });
      }
    }
    toast.add({ type: "success", title: t("modelGateway:providerEditor.appliedDetected") });
  };

  const addExistingAccount = useApiMutation({
    mutationFn: async () => {
      if (!initial) return;
      const keys = parseBulkApiKeys(newAccKey);
      if (keys.length === 0) throw new Error(t("modelGateway:validation.apiKey"));
      if (keys.length > MAX_BULK_KEYS) {
        throw new Error(t("modelGateway:providerEditor.maxBulkKeys", { max: MAX_BULK_KEYS }));
      }
      for (const key of keys) {
        if (!API_KEY_RE.test(key)) throw new Error(t("modelGateway:validation.apiKeyFormat"));
      }
      const conc = newAccConc.trim() === "" ? undefined : Number.parseInt(newAccConc, 10);
      if (
        conc !== undefined &&
        (!Number.isInteger(conc) || conc < 0 || conc > MAX_ACCOUNT_CONCURRENCY)
      ) {
        throw new Error(t("modelGateway:validation.maxConcurrency"));
      }
      const rpm = newAccRpm.trim() === "" ? undefined : Number.parseInt(newAccRpm, 10);
      if (rpm !== undefined && (!Number.isInteger(rpm) || rpm < 0 || rpm > MAX_ACCOUNT_RPM)) {
        throw new Error(t("modelGateway:validation.maxRpm"));
      }
      const existingCount = accountsQuery.data?.length ?? 0;
      const trimmedLabelInput = newAccLabel.trim();
      const keySet = new Set(keys);
      for (const k of pendingKeyAttemptsRef.current.keys()) {
        if (!keySet.has(k)) pendingKeyAttemptsRef.current.delete(k);
      }
      for (const k of batchPrefixedKeysRef.current) {
        if (!keySet.has(k)) batchPrefixedKeysRef.current.delete(k);
      }
      if (keys.length > 1) {
        for (const k of keys) batchPrefixedKeysRef.current.add(k);
      }
      // Pre-lock batch labels and Idempotency-Keys before the first write so retries never collide or duplicate.
      const reservedLabels = new Set<string>(knownOccupiedLabelsRef.current);
      for (const a of accountsQuery.data ?? []) {
        const norm = a.account_label.trim().toLowerCase();
        if (norm) reservedLabels.add(norm);
      }
      for (const k of keys) {
        const existing = pendingKeyAttemptsRef.current.get(k);
        if (
          existing &&
          existing.labelInput === trimmedLabelInput &&
          existing.conc === conc &&
          existing.rpm === rpm
        ) {
          reservedLabels.add(existing.label.trim().toLowerCase());
        }
      }
      let nextSeq = existingCount + 1;
      for (const k of keys) {
        const existing = pendingKeyAttemptsRef.current.get(k);
        if (
          existing &&
          existing.labelInput === trimmedLabelInput &&
          existing.conc === conc &&
          existing.rpm === rpm
        ) {
          continue;
        }
        const fromBatch = keys.length > 1 || batchPrefixedKeysRef.current.has(k);
        let label: string;
        if (!fromBatch && trimmedLabelInput) {
          label = trimmedLabelInput;
        } else {
          do {
            label = `${trimmedLabelInput || "Key"} ${nextSeq}`;
            nextSeq += 1;
          } while (reservedLabels.has(label.toLowerCase()));
        }
        reservedLabels.add(label.toLowerCase());
        const idempotencyKey =
          typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
            ? crypto.randomUUID()
            : `acc-${Date.now()}-${Math.random().toString(36).slice(2)}`;
        pendingKeyAttemptsRef.current.set(k, {
          idempotencyKey,
          label,
          labelInput: trimmedLabelInput,
          conc,
          rpm,
        });
      }
      const batchAttempts = new Map(pendingKeyAttemptsRef.current);
      let created = 0;
      let labelConflict = false;
      try {
        for (const [idx, key] of keys.entries()) {
          const attempt = batchAttempts.get(key)!;
          try {
            await api.modelGateway.createAccount({
              path: { provider: initial.id },
              headers: { "Idempotency-Key": attempt.idempotencyKey },
              body: {
                auth_kind: "api_key",
                account_label: attempt.label,
                api_key: key,
                status: "active",
                limits:
                  attempt.conc !== undefined || attempt.rpm !== undefined
                    ? { max_concurrency: attempt.conc, max_rpm: attempt.rpm }
                    : undefined,
              },
            });
          } catch (err) {
            const details =
              typeof err === "object" && err !== null && "details" in err
                ? (err as { details?: Record<string, unknown> }).details
                : undefined;
            const isLabelConflict =
              typeof err === "object" &&
              err !== null &&
              (("code" in err && (err as { code?: unknown }).code === "CONFLICT") ||
                ("status" in err && (err as { status?: unknown }).status === 409)) &&
              details?.field === "account_label";
            if (isLabelConflict) {
              // Release only on account_label 409; keep Idempotency-Key on pending 409 so retries replay instead of duplicating.
              knownOccupiedLabelsRef.current.add(attempt.label.trim().toLowerCase());
              pendingKeyAttemptsRef.current.delete(key);
              labelConflict = true;
            }
            throw err;
          }
          pendingKeyAttemptsRef.current.delete(key);
          batchPrefixedKeysRef.current.delete(key);
          created += 1;
          // Remove committed key immediately; join remaining keys with "," because <input type="password"> strips newlines.
          setNewAccKey(keys.slice(idx + 1).join(","));
        }
      } finally {
        if (created > 0 || labelConflict) {
          void queryClient.invalidateQueries({
            queryKey: modelGatewayKeys.accounts(tenant, initial.id),
          });
        }
      }
      return keys.length;
    },
    invalidate: initial ? [modelGatewayKeys.accounts(tenant, initial.id)] : [],
    success: (count) =>
      count && count > 1
        ? t("modelGateway:providerEditor.bulkKeysAdded", { count })
        : t("modelGateway:accounts.updated"),
    error: (err) => gatewayErrorMessage(err, "accountSave"),
    onSuccess: () => {
      pendingKeyAttemptsRef.current.clear();
      batchPrefixedKeysRef.current.clear();
      knownOccupiedLabelsRef.current.clear();
      setNewAccLabel("");
      setNewAccKey("");
      setNewAccConc("");
      setNewAccRpm("");
      setAddingAccount(false);
    },
  });

  const toggleAccountStatus = useApiMutation({
    mutationFn: (acc: GatewayAccount) =>
      api.modelGateway.updateAccount({
        path: { provider: initial!.id, account: acc.id },
        body: { status: acc.status === "active" ? "disabled" : "active" },
      }),
    invalidate: initial ? [modelGatewayKeys.accounts(tenant, initial.id)] : [],
    error: (err) => gatewayErrorMessage(err, "accountSave"),
  });

  const rotateAccountKey = useApiMutation({
    mutationFn: ({ accountId, apiKey }: { accountId: string; apiKey: string }) =>
      api.modelGateway.updateAccount({
        path: { provider: initial!.id, account: accountId },
        body: { api_key: apiKey },
      }),
    invalidate: initial ? [modelGatewayKeys.accounts(tenant, initial.id)] : [],
    success: t("modelGateway:accounts.updated"),
    error: (err) => gatewayErrorMessage(err, "accountSave"),
    onSuccess: () => {
      setRotatingAccountId(null);
      setRotateKeyValue("");
    },
  });

  const saveAccountLimits = useApiMutation({
    mutationFn: ({
      accountId,
      label,
      conc,
      rpm,
    }: {
      accountId: string;
      label: string;
      conc: string;
      rpm: string;
    }) => {
      const trimmedLabel = label.trim();
      if (!trimmedLabel || trimmedLabel.length > 100) {
        throw new Error(t("modelGateway:validation.accountLabel"));
      }
      const limits: { max_concurrency?: number; max_rpm?: number } = {};
      if (conc.trim() !== "") {
        const parsed = Number(conc.trim());
        if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACCOUNT_CONCURRENCY) {
          throw new Error(
            t("modelGateway:validation.limitRange", { max: MAX_ACCOUNT_CONCURRENCY }),
          );
        }
        limits.max_concurrency = parsed;
      }
      if (rpm.trim() !== "") {
        const parsed = Number(rpm.trim());
        if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACCOUNT_RPM) {
          throw new Error(t("modelGateway:validation.limitRange", { max: MAX_ACCOUNT_RPM }));
        }
        limits.max_rpm = parsed;
      }
      return api.modelGateway.updateAccount({
        path: { provider: initial!.id, account: accountId },
        body: { account_label: trimmedLabel, limits },
      });
    },
    invalidate: initial ? [modelGatewayKeys.accounts(tenant, initial.id)] : [],
    success: t("modelGateway:accounts.updated"),
    error: (err) =>
      err instanceof Error && !("code" in err)
        ? err.message
        : gatewayErrorMessage(err, "accountSave"),
    onSuccess: () => setEditingLimitsId(null),
  });

  const deleteAccountMutation = useApiMutation({
    mutationFn: (accountId: string) =>
      api.modelGateway.deleteAccount({ path: { provider: initial!.id, account: accountId } }),
    invalidate: initial ? [modelGatewayKeys.accounts(tenant, initial.id)] : [],
    success: t("modelGateway:accounts.deleted"),
    error: (err) => gatewayErrorMessage(err, "accountSave"),
  });

  const saveMutation = useApiMutation({
    mutationFn: async () => {
      const trimmedName = name.trim();
      if (!trimmedName || trimmedName.length > 100) {
        throw new Error(t("modelGateway:validation.name"));
      }
      for (const u of [chatBaseUrl, responsesBaseUrl, anthropicBaseUrl, modelsUrl]) {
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

      if (!initial) {
        const accountsPayload = draftAccounts
          .filter((a) => a.apiKey.trim() !== "")
          .map((a, idx) => {
            const key = a.apiKey.trim();
            if (!API_KEY_RE.test(key)) throw new Error(t("modelGateway:validation.apiKeyFormat"));
            let conc: number | undefined;
            if (a.maxConcurrency.trim() !== "") {
              const parsed = Number(a.maxConcurrency.trim());
              if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACCOUNT_CONCURRENCY) {
                throw new Error(
                  t("modelGateway:validation.limitRange", { max: MAX_ACCOUNT_CONCURRENCY }),
                );
              }
              conc = parsed;
            }
            let rpm: number | undefined;
            if (a.maxRpm.trim() !== "") {
              const parsed = Number(a.maxRpm.trim());
              if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACCOUNT_RPM) {
                throw new Error(t("modelGateway:validation.limitRange", { max: MAX_ACCOUNT_RPM }));
              }
              rpm = parsed;
            }
            return {
              auth_kind: "api_key" as const,
              account_label: a.label.trim() || `Key ${idx + 1}`,
              api_key: key,
              status: "active" as const,
              limits:
                conc !== undefined || rpm !== undefined
                  ? { max_concurrency: conc, max_rpm: rpm }
                  : undefined,
            };
          });

        let skippedUnroutableCount = 0;
        const modelsPayload = selectedModels.flatMap((m) => {
          const protocols = routableProtos(m.protocols, true);
          if (protocols.length === 0) {
            skippedUnroutableCount += 1;
            return [];
          }
          return [
            {
              backend_model: m.id,
              model_slug: m.id,
              display_name: m.displayName || undefined,
              protocols,
              context_tokens: m.contextTokens && m.contextTokens > 0 ? m.contextTokens : undefined,
              enabled: true,
            },
          ];
        });

        const parsedRate = Number(priceRateInput.trim() || "1");
        if (!Number.isFinite(parsedRate) || parsedRate < 0 || parsedRate > 100) {
          throw new Error(t("modelGateway:providerEditor.priceRateError"));
        }
        const created = await api.modelGateway.createProvider({
          body: {
            plugin_key: "opengent",
            conversion: "opengent",
            upstream_provider: presetUpstreamProvider,
            name: trimmedName,
            status: enabled ? "active" : "disabled",
            base_api: effectiveBaseApi,
            chat_base_url: chatBaseUrl.trim() || undefined,
            responses_base_url: responsesBaseUrl.trim() || undefined,
            anthropic_base_url: anthropicBaseUrl.trim() || undefined,
            models_url: modelsUrl.trim() || undefined,
            auth_header: authHeader || undefined,
            fetch_models: fetchModels,
            allowed_project_ids: allowedProjectIds,
            effort_rounding: effortRounding === "inherit" ? undefined : effortRounding,
            ...(parsedRate !== 1 ? { price_rate: parsedRate } : {}),
            ...(countFree ? { count_free: true } : {}),
            model_sync: modelSync ? "on" : "off",
            auto_disable_missing: autoDisableMissing,
            disable_on_empty_list: autoDisableMissing && disableOnEmptyList,
            notify_email: autoDisableMissing && notifyEmail,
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
        if (!autoGroupsEnabled && autoPublishRoutes && modelsPayload.length > 0 && enabled) {
          const targets: AutoPublishModelTarget[] = modelsPayload.map((m) => ({
            backendModel: m.backend_model,
            modelSlug: m.model_slug,
            displayName: m.display_name,
            protocol: m.protocols[0]!,
            protocols: m.protocols,
          }));
          try {
            const summary = await autoPublishRouteGroupsForProvider(created, targets);
            void queryClient.invalidateQueries({ queryKey: modelGatewayKeys.routeGroups(tenant) });
            if (summary.created > 0 || summary.updated > 0) {
              toast.add({
                type: summary.failed.length > 0 ? "warning" : "success",
                title: t("modelGateway:providerEditor.autoPublishDone", {
                  created: summary.created,
                  updated: summary.updated,
                  failed: summary.failed.length,
                }),
              });
            }
            if (summary.skippedDraftsOrScope > 0) {
              toast.add({
                type: "info",
                title: t("modelGateway:providerEditor.autoPublishSkippedDrafts", {
                  count: summary.skippedDraftsOrScope,
                }),
              });
            }
            if (summary.failed.length > 0) {
              toast.add({
                type: "warning",
                title: t("modelGateway:providerEditor.autoPublishFailed", {
                  failed: summary.failed.length,
                  reason: gatewayErrorMessage(summary.failed[0]!.error, "publish"),
                }),
              });
            }
          } catch (err) {
            toast.add({
              type: "warning",
              title: t("modelGateway:providerEditor.autoPublishFailed", {
                failed: targets.length,
                reason: gatewayErrorMessage(err, "publish"),
              }),
            });
          }
        }
        return created;
      }

      // Send URL fields only when edited to preserve in-use 409 guards and untouched legacy upstream_base_url.
      const sendPerProtocolUrls = !isLegacyUpstreamOnly || urlsTouched;
      const changedStr = (next: string, orig: string | undefined) =>
        next.trim() !== (orig ?? "") ? next.trim() : undefined;

      const parsedRate = Number(priceRateInput.trim() || "1");
      if (!Number.isFinite(parsedRate) || parsedRate < 0 || parsedRate > 100) {
        throw new Error(t("modelGateway:providerEditor.priceRateError"));
      }
      const updated = await api.modelGateway.updateProvider({
        path: { provider: initial.id },
        body: {
          name: trimmedName,
          status: enabled ? "active" : "disabled",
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
          models_url: changedStr(modelsUrl, initial.models_url),
          auth_header: authHeader !== (initial.auth_header ?? "") ? authHeader : undefined,
          fetch_models: fetchModels !== (initial.fetch_models ?? true) ? fetchModels : undefined,
          allowed_project_ids: allowedProjectIds,
          effort_rounding:
            effortRounding !== (initial.effort_rounding ?? "inherit") ? effortRounding : undefined,
          price_rate: parsedRate !== (initial.price_rate ?? 1) ? parsedRate : undefined,
          count_free: countFree !== (initial.count_free ?? false) ? countFree : undefined,
          model_sync: modelSync ? "on" : "off",
          auto_disable_missing: autoDisableMissing,
          disable_on_empty_list: autoDisableMissing && disableOnEmptyList,
          notify_email: autoDisableMissing && notifyEmail,
        },
      });

      let catalogAttempted = false;
      try {
        for (const m of mergedModels) {
          if (m.existingEntry) {
            const protosChanged =
              JSON.stringify([...m.protocols].sort()) !==
              JSON.stringify([...m.existingEntry.protocols].sort());
            if (m.selected !== m.existingEntry.enabled || protosChanged) {
              catalogAttempted = true;
              await api.modelGateway.updateModelCatalogEntry({
                path: { provider: initial.id, model: m.existingEntry.id },
                body: {
                  enabled: m.selected,
                  ...(protosChanged ? { protocols: m.protocols } : {}),
                },
              });
            }
          } else if (m.selected && !committedCatalogRef.current.has(m.id)) {
            const desiredProtos = routableProtos(m.protocols, sendPerProtocolUrls);
            if (desiredProtos.length === 0) continue;
            catalogAttempted = true;
            try {
              await api.modelGateway.createModelCatalogEntry({
                path: { provider: initial.id },
                body: {
                  backend_model: m.id,
                  model_slug: m.id,
                  display_name: m.displayName || undefined,
                  protocols: desiredProtos,
                  context_tokens:
                    m.contextTokens && m.contextTokens > 0 ? m.contextTokens : undefined,
                  enabled: true,
                },
              });
              committedCatalogRef.current.add(m.id);
            } catch (err) {
              // Reconcile server state on 409 instead of swallowing it in case a concurrent admin created it differently.
              if (
                typeof err === "object" &&
                err !== null &&
                "code" in err &&
                (err as { code?: unknown }).code === "CONFLICT"
              ) {
                // Save local overrides before reconciliation PATCH so a failed PATCH + refetch cannot revert chosen protocols.
                setProtocolOverrides((prev) => ({ ...prev, [m.id]: desiredProtos }));
                setSelectedOverrides((prev) => ({ ...prev, [m.id]: true }));
                const freshEntries = await queryClient.fetchQuery({
                  ...allCatalogEntriesQuery(tenant, initial.id),
                  staleTime: 0,
                });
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
                    path: { provider: initial.id, model: existing.id },
                    body: {
                      enabled: true,
                      ...(sameProtos ? {} : { protocols: desiredProtos }),
                    },
                  });
                }
                committedCatalogRef.current.add(m.id);
              } else {
                throw err;
              }
            }
          }
        }
      } finally {
        if (catalogAttempted) {
          void queryClient.invalidateQueries({
            queryKey: modelGatewayKeys.models(tenant, initial.id),
          });
        }
      }
      return updated;
    },
    invalidate: [
      modelGatewayKeys.providers(tenant),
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
      if (!addExistingAccount.isPending) {
        onClose();
      }
    },
  });

  const handleAddManualModel = () => {
    const id = manualModelInput.trim();
    if (!id) return;
    if (!BACKEND_MODEL_RE.test(id)) {
      setManualModelError(t("modelGateway:validation.backendModel"));
      return;
    }
    setManualModelError(null);
    const configured = effectiveConfiguredProtocols(
      currentDraftUrls(),
      officialUpstreamForDefaults,
    );
    const defaultProto =
      configured.length > 0 && !configured.includes(baseApi) ? configured[0]! : baseApi;
    setManualModels((prev) =>
      prev.some((m) => m.id === id) ? prev : [...prev, { id, protocols: [defaultProto] }],
    );
    setSelectedOverrides((prev) => ({ ...prev, [id]: true }));
    setManualModelInput("");
  };

  const handleDraftKeyChange = (tempId: string, raw: string) => {
    resetBlurKeyGuard();
    invalidateAsyncProbes();
    const keys = parseBulkApiKeys(raw);
    if (keys.length > 1) {
      if (keyBindingRef.current.origins === null) {
        bindDraftKeyDestinations(
          currentDraftUrls(),
          selectedPresetId,
          selectedRegionId,
          presetUpstreamProvider,
        );
      }
      setDraftAccounts((prev) => {
        const idx = prev.findIndex((a) => a.tempId === tempId);
        if (idx < 0) return prev;
        const orig = prev[idx]!;
        const usedLabels = new Set(prev.map((a) => a.label.trim().toLowerCase()).filter(Boolean));
        let nextSeq = prev.length + 1;
        const nextFreeLabel = () => {
          let candidate: string;
          do {
            candidate = `Key ${nextSeq}`;
            nextSeq += 1;
          } while (usedLabels.has(candidate.toLowerCase()));
          usedLabels.add(candidate.toLowerCase());
          return candidate;
        };
        const expanded: DraftAccount[] = keys.map((k, kIdx) => ({
          tempId: kIdx === 0 ? tempId : `k_${Date.now()}_${kIdx}`,
          label: kIdx === 0 ? orig.label : nextFreeLabel(),
          apiKey: k,
          maxConcurrency: kIdx === 0 ? orig.maxConcurrency : "",
          maxRpm: kIdx === 0 ? orig.maxRpm : "",
        }));
        return [...prev.slice(0, idx), ...expanded, ...prev.slice(idx + 1)];
      });
      toast.add({
        type: "success",
        title: t("modelGateway:providerEditor.bulkKeysAdded", { count: keys.length }),
      });
      return;
    }
    const nextAccounts = draftAccounts.map((a) =>
      a.tempId === tempId ? { ...a, apiKey: raw } : a,
    );
    if (raw.trim() !== "") {
      if (keyBindingRef.current.origins === null) {
        bindDraftKeyDestinations(
          currentDraftUrls(),
          selectedPresetId,
          selectedRegionId,
          presetUpstreamProvider,
        );
      }
    } else if (!nextAccounts.some((a) => a.apiKey.trim() !== "")) {
      keyBindingRef.current = EMPTY_KEY_BINDING;
    }
    setDraftAccounts(nextAccounts);
  };

  const handleDuplicateClick = () => {
    if (!initial || !onRequestDuplicate || !catalogReady) return;
    let dupChat = chatBaseUrl;
    let dupResponses = responsesBaseUrl;
    let dupAnthropic = anthropicBaseUrl;
    if (isLegacyUpstreamOnly && !urlsTouched && initial.upstream_base_url) {
      const legacyUrl = initial.upstream_base_url;
      const needed = new Set<Protocol>([baseApi]);
      for (const m of selectedModels) {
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
    }
    const hasCustomUrl = Boolean(
      initialAnyBaseUrl || dupChat.trim() || dupResponses.trim() || dupAnthropic.trim(),
    );
    onRequestDuplicate({
      name: `${name.trim() || initial.name} (copy)`,
      // Carry official upstream_provider only when no custom URL exists, preventing relay-to-official fallback on duplicate.
      upstreamProvider: hasCustomUrl ? undefined : initial.upstream_provider || undefined,
      baseApi,
      chatBaseUrl: dupChat,
      responsesBaseUrl: dupResponses,
      anthropicBaseUrl: dupAnthropic,
      modelsUrl,
      authHeader,
      fetchModels,
      allowedProjectIds,
      effortRounding,
      models: selectedModels.map((m) => ({
        id: m.id,
        displayName: m.displayName,
        contextTokens: m.contextTokens,
        protocols: m.protocols,
      })),
    });
  };

  const otherProtocols = PROTOCOLS.filter((p) => p !== baseApi);

  return (
    <Sheet
      open
      onOpenChange={(o) =>
        !o && !saveMutation.isPending && !addExistingAccount.isPending && onClose()
      }
    >
      <SheetContent
        showCloseButton={false}
        className="flex h-full w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-3xl"
        onPointerDownCapture={(e) => {
          const btn = e.target instanceof HTMLElement ? e.target.closest("button") : null;
          pointerDownButtonRef.current = btn;
          if (!btn) resetBlurKeyGuard();
        }}
        onMouseDownCapture={(e) => {
          const btn = e.target instanceof HTMLElement ? e.target.closest("button") : null;
          if (btn) pointerDownButtonRef.current = btn;
        }}
        onKeyDownCapture={() => {
          pointerDownButtonRef.current = null;
          resetBlurKeyGuard();
        }}
        onFocusCapture={(e) => {
          if (!(e.target instanceof HTMLElement) || !e.target.closest("button")) {
            resetBlurKeyGuard();
          }
        }}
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
                    if (vals[0] === "external") onSwitchToExternal();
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
                  resetBlurKeyGuard();
                  setName(e.target.value);
                }}
                placeholder="OpenAI / Anthropic / TokenRhythm"
              />
            </div>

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
                  onChange={(e) => setActiveBaseUrl(e.target.value)}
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
                        epoch: contextEpochRef.current,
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
                      resetBlurKeyGuard();
                      setProbeModel(e.target.value);
                    }}
                    placeholder={t("modelGateway:providerEditor.probeModelPlaceholder")}
                  />
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={detectMutation.isPending || selectedModels.length === 0}
                    onClick={(e) => {
                      if (consumeKeyClearGuard(e.currentTarget)) return;
                      setProbeError(null);
                      detectMutation.mutate({
                        perModel: true,
                        sig: probeConfigSig,
                        epoch: contextEpochRef.current,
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
                  <div
                    data-testid="protocol-probe-results"
                    className="flex flex-col gap-2 rounded-lg border bg-muted/25 p-3"
                  >
                    <div className="flex flex-col gap-1.5">
                      {probeResult.results.map((r) => (
                        <div
                          key={r.protocol}
                          className="flex flex-wrap items-center justify-between gap-2 text-xs"
                        >
                          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-3 gap-y-0.5">
                            <span className="w-20 shrink-0 font-medium text-muted-foreground">
                              {r.protocol === "chat"
                                ? "OpenAI"
                                : r.protocol === "responses"
                                  ? "Responses"
                                  : "Anthropic"}
                            </span>
                            <span className="truncate font-mono text-foreground">
                              {r.suggested_base_url || r.base_url || "—"}
                            </span>
                            {r.model ? (
                              <span
                                className="truncate font-mono text-muted-foreground"
                                title={r.model}
                              >
                                {r.model}
                              </span>
                            ) : null}
                          </div>
                          {r.ok ? (
                            <Badge
                              variant="outline"
                              className="border-success/30 bg-success/10 text-success-foreground"
                            >
                              <CheckIcon className="mr-1 size-3" />
                              {t("modelGateway:providerEditor.latencyMs", {
                                ms: r.latency_ms ?? 0,
                              })}
                            </Badge>
                          ) : (
                            <Badge
                              variant="outline"
                              className="border-destructive/40 bg-destructive/10 text-destructive"
                            >
                              <XCircleIcon className="mr-1 size-3" />
                              {[
                                r.status_code ? String(r.status_code) : null,
                                r.error_class
                                  ? t(
                                      `modelGateway:connectionTest.classes.${r.error_class}` as never,
                                      { defaultValue: r.error_class },
                                    )
                                  : null,
                              ]
                                .filter(Boolean)
                                .join(" · ")}
                            </Badge>
                          )}
                        </div>
                      ))}
                    </div>

                    {probeResult.model_matrix && probeResult.model_matrix.length > 0 ? (
                      <div className="mt-1 border-t pt-2">
                        <p className="mb-1.5 text-xs font-medium text-muted-foreground">
                          {t("modelGateway:providerEditor.probeMatrixTitle")}
                        </p>
                        <div className="overflow-x-auto">
                          <table className="w-full text-xs">
                            <thead>
                              <tr className="text-left text-muted-foreground">
                                <th className="py-1 pr-2 font-normal">
                                  {t("modelGateway:providerEditor.modelsTitle")}
                                </th>
                                <th className="px-2 py-1 text-center font-normal">
                                  {t("modelGateway:providerEditor.protocolTabs.chat")}
                                </th>
                                <th className="px-2 py-1 text-center font-normal">
                                  {t("modelGateway:providerEditor.protocolTabs.responses")}
                                </th>
                                <th className="px-2 py-1 text-center font-normal">
                                  {t("modelGateway:providerEditor.protocolTabs.anthropic")}
                                </th>
                              </tr>
                            </thead>
                            <tbody className="divide-y">
                              {probeResult.model_matrix.map((row) => (
                                <tr key={row.model}>
                                  <td className="py-1 pr-2 font-mono">{row.model}</td>
                                  {PROTOCOLS.map((proto) => {
                                    const cell = row.results.find((x) => x.protocol === proto);
                                    return (
                                      <td key={proto} className="px-2 py-1 text-center">
                                        {cell?.ok ? (
                                          <span className="text-success">
                                            ✓ {cell.latency_ms ?? 0}ms
                                          </span>
                                        ) : (
                                          <span className="text-destructive/80">
                                            × {cell?.status_code ?? ""}
                                          </span>
                                        )}
                                      </td>
                                    );
                                  })}
                                </tr>
                              ))}
                            </tbody>
                          </table>
                        </div>
                      </div>
                    ) : null}

                    {probeResult.results.some((r) => r.ok) ? (
                      <div className="flex flex-wrap items-center gap-2 pt-1">
                        <Button
                          type="button"
                          size="sm"
                          variant="secondary"
                          disabled={probeStale}
                          onClick={handleUseDetected}
                        >
                          {t("modelGateway:providerEditor.useDetected")}
                        </Button>
                        {probeStale ? (
                          <span className="text-xs text-muted-foreground">
                            {t("modelGateway:providerEditor.probeStaleNotice")}
                          </span>
                        ) : null}
                      </div>
                    ) : null}
                  </div>
                ) : null}
              </div>
            </div>

            <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-start sm:gap-4">
              <Label className="text-muted-foreground sm:pt-2">
                {t("modelGateway:providerEditor.accountsTitle")}
              </Label>
              <div className="flex flex-col gap-1.5">
                <div className="divide-y rounded-lg border bg-muted/15">
                  {editing ? (
                    <>
                      {(accountsQuery.data ?? []).map((acc) => {
                        const active = acc.status === "active";
                        const hasLimits =
                          acc.limits.max_concurrency != null || acc.limits.max_rpm != null;
                        return (
                          <div key={acc.id} className="flex flex-col gap-2 px-3 py-2.5">
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="flex min-w-0 items-center gap-2">
                                <button
                                  type="button"
                                  className="text-muted-foreground transition-colors hover:text-foreground"
                                  title={
                                    active
                                      ? t("modelGateway:providerEditor.accountActive")
                                      : t("modelGateway:providerEditor.accountDisabled")
                                  }
                                  onClick={() => toggleAccountStatus.mutate(acc)}
                                >
                                  {active ? (
                                    <CheckCircle2Icon className="size-4 text-success" />
                                  ) : (
                                    <CircleIcon className="size-4" />
                                  )}
                                </button>
                                <span className="font-mono text-xs font-medium">
                                  ••••{acc.credential_last4}
                                </span>
                                <span className="truncate text-xs text-muted-foreground">
                                  {acc.account_label}
                                </span>
                                <button
                                  type="button"
                                  className="rounded px-1.5 py-0.5 text-xs text-muted-foreground hover:bg-muted hover:text-foreground"
                                  onClick={() => {
                                    if (editingLimitsId === acc.id) {
                                      setEditingLimitsId(null);
                                    } else {
                                      setEditingLimitsId(acc.id);
                                      setEditLabelValue(acc.account_label);
                                      setEditConcValue(
                                        acc.limits.max_concurrency != null
                                          ? String(acc.limits.max_concurrency)
                                          : "",
                                      );
                                      setEditRpmValue(
                                        acc.limits.max_rpm != null
                                          ? String(acc.limits.max_rpm)
                                          : "",
                                      );
                                    }
                                  }}
                                >
                                  {hasLimits
                                    ? t("modelGateway:accounts.limitsSummary", {
                                        concurrency:
                                          acc.limits.max_concurrency === 0
                                            ? t("modelGateway:accounts.limitUnlimited")
                                            : (acc.limits.max_concurrency ??
                                              t("modelGateway:accounts.limitDefault")),
                                        rpm:
                                          acc.limits.max_rpm === 0
                                            ? t("modelGateway:accounts.limitUnlimited")
                                            : (acc.limits.max_rpm ??
                                              t("modelGateway:accounts.limitDefault")),
                                      })
                                    : t("modelGateway:providerEditor.limitsUnlimited")}
                                </button>
                              </div>
                              <div className="flex items-center gap-1">
                                <Badge
                                  variant={active ? "secondary" : "outline"}
                                  className="text-[11px]"
                                >
                                  {active
                                    ? t("modelGateway:providerEditor.accountActive")
                                    : t("modelGateway:providerEditor.accountDisabled")}
                                </Badge>
                                <Button
                                  type="button"
                                  variant="ghost"
                                  size="icon-sm"
                                  aria-label={t("modelGateway:accounts.rotate")}
                                  onClick={() => {
                                    setRotatingAccountId(
                                      rotatingAccountId === acc.id ? null : acc.id,
                                    );
                                    setRotateKeyValue("");
                                  }}
                                >
                                  <PencilIcon className="size-3.5" />
                                </Button>
                                <Button
                                  type="button"
                                  variant="ghost"
                                  size="icon-sm"
                                  aria-label={t("common:actions.delete")}
                                  onClick={() => {
                                    setDeleteAccountError(null);
                                    setDeletingAccount(acc);
                                  }}
                                >
                                  <Trash2Icon className="size-3.5 text-muted-foreground hover:text-destructive" />
                                </Button>
                              </div>
                            </div>

                            {rotatingAccountId === acc.id ? (
                              <div className="flex items-center gap-2 pl-6">
                                <Input
                                  type="password"
                                  autoComplete="off"
                                  className="h-8 flex-1 font-mono text-xs"
                                  placeholder={t("modelGateway:currentKey", {
                                    last4: acc.credential_last4,
                                  })}
                                  value={rotateKeyValue}
                                  onChange={(e) => setRotateKeyValue(e.target.value)}
                                />
                                <Button
                                  type="button"
                                  size="sm"
                                  disabled={!rotateKeyValue.trim() || rotateAccountKey.isPending}
                                  onClick={() =>
                                    rotateAccountKey.mutate({
                                      accountId: acc.id,
                                      apiKey: rotateKeyValue.trim(),
                                    })
                                  }
                                >
                                  {t("common:actions.save")}
                                </Button>
                                <Button
                                  type="button"
                                  size="sm"
                                  variant="ghost"
                                  onClick={() => setRotatingAccountId(null)}
                                >
                                  <XIcon className="size-3.5" />
                                </Button>
                              </div>
                            ) : null}

                            {editingLimitsId === acc.id ? (
                              <div className="flex flex-wrap items-center gap-2 pl-6">
                                <Input
                                  className="h-8 w-36 text-xs"
                                  aria-label={t("modelGateway:accounts.fields.label")}
                                  placeholder={t("modelGateway:accounts.fields.label")}
                                  value={editLabelValue}
                                  onChange={(e) => setEditLabelValue(e.target.value)}
                                />
                                <Input
                                  type="number"
                                  min={0}
                                  max={MAX_ACCOUNT_CONCURRENCY}
                                  className="h-8 w-32 text-xs"
                                  placeholder={t("modelGateway:accounts.fields.maxConcurrency")}
                                  value={editConcValue}
                                  onChange={(e) => setEditConcValue(e.target.value)}
                                />
                                <Input
                                  type="number"
                                  min={0}
                                  max={MAX_ACCOUNT_RPM}
                                  className="h-8 w-32 text-xs"
                                  placeholder={t("modelGateway:accounts.fields.maxRpm")}
                                  value={editRpmValue}
                                  onChange={(e) => setEditRpmValue(e.target.value)}
                                />
                                <Button
                                  type="button"
                                  size="sm"
                                  disabled={saveAccountLimits.isPending}
                                  onClick={() =>
                                    saveAccountLimits.mutate({
                                      accountId: acc.id,
                                      label: editLabelValue,
                                      conc: editConcValue,
                                      rpm: editRpmValue,
                                    })
                                  }
                                >
                                  {t("common:actions.save")}
                                </Button>
                              </div>
                            ) : null}
                          </div>
                        );
                      })}

                      {addingAccount ? (
                        <div className="flex flex-col gap-2 px-3 py-2.5">
                          <div className="flex flex-wrap gap-2">
                            <Input
                              className="h-8 w-36 text-xs"
                              placeholder={t("modelGateway:providerEditor.keyLabelPlaceholder")}
                              value={newAccLabel}
                              onChange={(e) => setNewAccLabel(e.target.value)}
                            />
                            <Input
                              type="password"
                              autoComplete="off"
                              className="h-8 min-w-48 flex-1 font-mono text-xs"
                              placeholder={t("modelGateway:providerEditor.keyInputPlaceholder")}
                              value={newAccKey}
                              onChange={(e) => setNewAccKey(e.target.value)}
                              onPaste={(e) => {
                                const pasted = e.clipboardData.getData("text");
                                if (!/[\r\n]/.test(pasted)) return;
                                e.preventDefault();
                                const start = e.currentTarget.selectionStart ?? newAccKey.length;
                                const end = e.currentTarget.selectionEnd ?? newAccKey.length;
                                const combined =
                                  newAccKey.slice(0, start) + pasted + newAccKey.slice(end);
                                setNewAccKey(parseBulkApiKeys(combined).join(","));
                              }}
                            />
                          </div>
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <div className="flex items-center gap-2">
                              <Input
                                type="number"
                                min={0}
                                max={1000}
                                className="h-7 w-28 text-xs"
                                placeholder={t("modelGateway:accounts.fields.maxConcurrency")}
                                value={newAccConc}
                                onChange={(e) => setNewAccConc(e.target.value)}
                              />
                              <Input
                                type="number"
                                min={0}
                                max={10000}
                                className="h-7 w-28 text-xs"
                                placeholder={t("modelGateway:accounts.fields.maxRpm")}
                                value={newAccRpm}
                                onChange={(e) => setNewAccRpm(e.target.value)}
                              />
                            </div>
                            <div className="flex items-center gap-1.5">
                              <Button
                                type="button"
                                size="sm"
                                variant="ghost"
                                disabled={addExistingAccount.isPending || saveMutation.isPending}
                                onClick={() => {
                                  pendingKeyAttemptsRef.current.clear();
                                  batchPrefixedKeysRef.current.clear();
                                  knownOccupiedLabelsRef.current.clear();
                                  setNewAccLabel("");
                                  setNewAccKey("");
                                  setNewAccConc("");
                                  setNewAccRpm("");
                                  setAddingAccount(false);
                                }}
                              >
                                {t("common:actions.cancel")}
                              </Button>
                              <Button
                                type="button"
                                size="sm"
                                disabled={
                                  !newAccKey.trim() ||
                                  addExistingAccount.isPending ||
                                  saveMutation.isPending
                                }
                                onClick={() => {
                                  if (saveMutation.isPending || addExistingAccount.isPending) {
                                    return;
                                  }
                                  addExistingAccount.mutate();
                                }}
                              >
                                {addExistingAccount.isPending ? (
                                  <Spinner data-icon="inline-start" />
                                ) : null}
                                {t("modelGateway:providerEditor.add")}
                              </Button>
                            </div>
                          </div>
                        </div>
                      ) : (
                        <button
                          type="button"
                          disabled={saveMutation.isPending}
                          className="flex w-full items-center gap-2 px-3 py-2.5 text-xs text-muted-foreground transition-colors hover:bg-muted/40 hover:text-foreground disabled:pointer-events-none disabled:opacity-50"
                          onClick={() => setAddingAccount(true)}
                        >
                          <PlusIcon className="size-3.5" />
                          <span>{t("modelGateway:providerEditor.addAnotherKey")}</span>
                        </button>
                      )}
                    </>
                  ) : (
                    <>
                      {draftAccounts.map((acc, idx) => (
                        <div key={acc.tempId} className="flex flex-col gap-1.5 px-3 py-2">
                          <div className="flex flex-wrap items-center gap-2">
                            <KeyRoundIcon className="size-3.5 shrink-0 text-muted-foreground" />
                            <Input
                              className="h-8 w-28 text-xs"
                              aria-label={`${t("modelGateway:accounts.fields.label")} ${idx + 1}`}
                              placeholder={`Key ${idx + 1}`}
                              value={acc.label}
                              onChange={(e) =>
                                setDraftAccounts((prev) =>
                                  prev.map((a) =>
                                    a.tempId === acc.tempId ? { ...a, label: e.target.value } : a,
                                  ),
                                )
                              }
                            />
                            <Input
                              type="password"
                              autoComplete="off"
                              className="h-8 min-w-44 flex-1 font-mono text-xs"
                              aria-label={`${t("modelGateway:accounts.fields.apiKey")} ${idx + 1}`}
                              placeholder={t("modelGateway:providerEditor.keyInputPlaceholder")}
                              value={acc.apiKey}
                              onChange={(e) => handleDraftKeyChange(acc.tempId, e.target.value)}
                              onPaste={(e) => {
                                const pasted = e.clipboardData.getData("text");
                                if (!/[\r\n]/.test(pasted)) return;
                                e.preventDefault();
                                const start = e.currentTarget.selectionStart ?? acc.apiKey.length;
                                const end = e.currentTarget.selectionEnd ?? acc.apiKey.length;
                                const combined =
                                  acc.apiKey.slice(0, start) + pasted + acc.apiKey.slice(end);
                                const parsed = parseBulkApiKeys(combined);
                                handleDraftKeyChange(
                                  acc.tempId,
                                  parsed.length > 1 ? combined : (parsed[0] ?? ""),
                                );
                              }}
                            />
                            {draftAccounts.length > 1 ? (
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={t("common:actions.delete")}
                                onClick={() =>
                                  setDraftAccounts((prev) =>
                                    prev.filter((a) => a.tempId !== acc.tempId),
                                  )
                                }
                              >
                                <XIcon className="size-3.5" />
                              </Button>
                            ) : null}
                          </div>
                          {showCreateLimits ? (
                            <div className="flex flex-wrap items-center gap-2 pl-5">
                              <Input
                                type="number"
                                min={0}
                                max={MAX_ACCOUNT_CONCURRENCY}
                                className="h-7 w-32 text-xs"
                                aria-label={`${t("modelGateway:accounts.fields.maxConcurrency")} ${idx + 1}`}
                                placeholder={t("modelGateway:accounts.fields.maxConcurrency")}
                                value={acc.maxConcurrency}
                                onChange={(e) =>
                                  setDraftAccounts((prev) =>
                                    prev.map((a) =>
                                      a.tempId === acc.tempId
                                        ? { ...a, maxConcurrency: e.target.value }
                                        : a,
                                    ),
                                  )
                                }
                              />
                              <Input
                                type="number"
                                min={0}
                                max={MAX_ACCOUNT_RPM}
                                className="h-7 w-32 text-xs"
                                aria-label={`${t("modelGateway:accounts.fields.maxRpm")} ${idx + 1}`}
                                placeholder={t("modelGateway:accounts.fields.maxRpm")}
                                value={acc.maxRpm}
                                onChange={(e) =>
                                  setDraftAccounts((prev) =>
                                    prev.map((a) =>
                                      a.tempId === acc.tempId
                                        ? { ...a, maxRpm: e.target.value }
                                        : a,
                                    ),
                                  )
                                }
                              />
                            </div>
                          ) : null}
                        </div>
                      ))}
                      <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
                        <button
                          type="button"
                          className="inline-flex items-center gap-2 text-xs text-muted-foreground transition-colors hover:text-foreground"
                          onClick={() =>
                            setDraftAccounts((prev) => {
                              const used = new Set(
                                prev.map((a) => a.label.trim().toLowerCase()).filter(Boolean),
                              );
                              let seq = prev.length + 1;
                              let label = `Key ${seq}`;
                              while (used.has(label.toLowerCase())) {
                                seq += 1;
                                label = `Key ${seq}`;
                              }
                              return [
                                ...prev,
                                {
                                  tempId: `k_${Date.now()}`,
                                  label,
                                  apiKey: "",
                                  maxConcurrency: "",
                                  maxRpm: "",
                                },
                              ];
                            })
                          }
                        >
                          <PlusIcon className="size-3.5" />
                          <span>{t("modelGateway:providerEditor.addAnotherKey")}</span>
                        </button>
                        <button
                          type="button"
                          className="text-xs text-muted-foreground transition-colors hover:text-foreground"
                          onClick={() => setShowCreateLimits((v) => !v)}
                        >
                          {showCreateLimits
                            ? t("modelGateway:providerEditor.hideDraftLimits")
                            : t("modelGateway:providerEditor.showDraftLimits")}
                        </button>
                      </div>
                    </>
                  )}
                </div>
                <p className="text-xs text-muted-foreground">
                  {t("modelGateway:providerEditor.keyWriteOnlyNote")}
                </p>
              </div>
            </div>

            <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-start sm:gap-4">
              <Label className="text-muted-foreground sm:pt-2">
                {t("modelGateway:providerEditor.modelsTitle")}
              </Label>
              <div className="flex flex-col gap-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <ToggleGroup
                    value={[modelTab]}
                    onValueChange={(vals) => {
                      const next = vals[0] as "all" | "selected" | "latest" | undefined;
                      if (next) setModelTab(next);
                    }}
                    variant="outline"
                    size="sm"
                    spacing={1}
                  >
                    <ToggleGroupItem value="all">
                      {t("modelGateway:providerEditor.modelTabs.all")}
                    </ToggleGroupItem>
                    <ToggleGroupItem value="selected">
                      {t("modelGateway:providerEditor.modelTabs.selected")}
                    </ToggleGroupItem>
                    <ToggleGroupItem value="latest">
                      {t("modelGateway:providerEditor.modelTabs.latest")}
                    </ToggleGroupItem>
                  </ToggleGroup>
                  {selectedModels.length > 0 ? (
                    <Badge variant="secondary" className="tabular-nums">
                      {t("modelGateway:providerEditor.modelSelectedCount", {
                        count: selectedModels.length,
                      })}
                    </Badge>
                  ) : null}
                </div>

                {mergedModels.length > 0 ? (
                  <div className="flex flex-wrap items-center gap-2">
                    <div className="relative min-w-44 flex-1">
                      <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                      <Input
                        className="h-8 pl-8 text-xs"
                        value={modelFilter}
                        onChange={(e) => setModelFilter(e.target.value)}
                        placeholder={t("modelGateway:providerEditor.filterModelsPlaceholder", {
                          count: mergedModels.length,
                        })}
                      />
                    </div>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        setSelectedOverrides((prev) => {
                          const next = { ...prev };
                          for (const m of filteredModels) next[m.id] = true;
                          return next;
                        });
                      }}
                    >
                      {t("modelGateway:providerEditor.selectAll")}
                    </Button>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        setSelectedOverrides((prev) => {
                          const next = { ...prev };
                          for (const m of filteredModels) next[m.id] = false;
                          return next;
                        });
                      }}
                    >
                      {t("modelGateway:providerEditor.selectNone")}
                    </Button>
                  </div>
                ) : null}

                {editing && catalogQuery.isError ? (
                  <div className="flex flex-col gap-2">
                    <ErrorAlert error={catalogQuery.error} />
                    <div>
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        disabled={catalogQuery.isFetching}
                        onClick={() => void catalogQuery.refetch()}
                      >
                        {catalogQuery.isFetching ? (
                          <Spinner data-icon="inline-start" />
                        ) : (
                          <RefreshCwIcon data-icon="inline-start" />
                        )}
                        {t("common:actions.retry")}
                      </Button>
                    </div>
                  </div>
                ) : null}

                {fetchError ? (
                  <ErrorAlert
                    error={fetchError}
                    message={gatewayErrorMessage(fetchError, "upstreamModels")}
                  />
                ) : null}

                {familyGroups.length > 0 ? (
                  <div className="flex flex-col gap-3 rounded-lg border bg-muted/15 p-3">
                    {familyGroups.map((group) => {
                      const expanded = expandedFamilies[group.family] ?? false;
                      const visibleItems = expanded
                        ? group.items
                        : group.items.slice(0, FAMILY_PREVIEW_LIMIT);
                      const hiddenCount = group.items.length - visibleItems.length;
                      return (
                        <div key={group.family} className="flex flex-col gap-1.5">
                          <span className="text-xs font-medium text-muted-foreground">
                            {group.family === "other"
                              ? t("modelGateway:providerEditor.otherFamily")
                              : group.family}
                          </span>
                          <div className="flex flex-wrap gap-1.5">
                            {visibleItems.map((m) => {
                              const ctx = formatContextTokens(m.contextTokens);
                              const price = m.existingEntry?.price;
                              return (
                                <div
                                  key={m.id}
                                  className={cn(
                                    "inline-flex items-center rounded-full border text-xs transition-colors",
                                    m.selected
                                      ? "border-primary/60 bg-primary/10 font-medium text-foreground"
                                      : "border-border bg-background/70 text-muted-foreground hover:border-foreground/30 hover:text-foreground",
                                  )}
                                >
                                  <button
                                    type="button"
                                    aria-pressed={m.selected}
                                    onClick={() =>
                                      setSelectedOverrides((prev) => ({
                                        ...prev,
                                        [m.id]: !m.selected,
                                      }))
                                    }
                                    className="inline-flex items-center gap-1.5 px-2.5 py-1"
                                  >
                                    {m.selected ? (
                                      <CheckIcon className="size-3 text-primary" />
                                    ) : null}
                                    <span className="font-mono">{m.id}</span>
                                    {ctx ? (
                                      <span className="rounded bg-muted px-1 text-[10px] font-normal text-muted-foreground tabular-nums">
                                        {ctx}
                                      </span>
                                    ) : null}
                                    {price ? (
                                      <span className="rounded bg-muted px-1 text-[10px] font-normal text-muted-foreground tabular-nums">
                                        ${price.input_per_mtok}/${price.output_per_mtok}
                                      </span>
                                    ) : null}
                                    {m.protocols.length > 1 ||
                                    protocolOverrides[m.id] ||
                                    m.protocols[0] !== baseApi ? (
                                      <span className="text-[10px] text-muted-foreground">
                                        {m.protocols.map(protoShortTag).join("/")}
                                      </span>
                                    ) : null}
                                  </button>
                                  {editing && m.existingEntry ? (
                                    <button
                                      type="button"
                                      aria-label={t("modelGateway:providerEditor.editModelMeta")}
                                      title={t("modelGateway:providerEditor.editModelDetails", {
                                        model: m.id,
                                      })}
                                      onClick={() => setEditingCatalogEntry(m.existingEntry!)}
                                      className="mr-1 rounded-full p-1 text-muted-foreground hover:bg-muted hover:text-foreground"
                                    >
                                      <PencilIcon className="size-3" />
                                    </button>
                                  ) : null}
                                </div>
                              );
                            })}
                            {hiddenCount > 0 ? (
                              <button
                                type="button"
                                onClick={() =>
                                  setExpandedFamilies((prev) => ({
                                    ...prev,
                                    [group.family]: true,
                                  }))
                                }
                                className="inline-flex items-center rounded-full border border-dashed px-2.5 py-1 text-xs text-muted-foreground hover:border-foreground/40 hover:text-foreground"
                              >
                                {t("modelGateway:providerEditor.showMore", { count: hiddenCount })}
                              </button>
                            ) : expanded && group.items.length > FAMILY_PREVIEW_LIMIT ? (
                              <button
                                type="button"
                                onClick={() =>
                                  setExpandedFamilies((prev) => ({
                                    ...prev,
                                    [group.family]: false,
                                  }))
                                }
                                className="inline-flex items-center rounded-full border border-dashed px-2.5 py-1 text-xs text-muted-foreground hover:border-foreground/40 hover:text-foreground"
                              >
                                {t("modelGateway:providerEditor.showLess")}
                              </button>
                            ) : null}
                          </div>
                        </div>
                      );
                    })}
                  </div>
                ) : (
                  <p className="rounded-lg border border-dashed px-3 py-3 text-xs text-muted-foreground">
                    {t("modelGateway:providerEditor.noModelsHint")}
                  </p>
                )}

                <div className="flex flex-wrap items-center gap-2">
                  <Input
                    className="h-8 min-w-44 flex-1 font-mono text-xs"
                    value={manualModelInput}
                    aria-invalid={Boolean(manualModelError)}
                    onChange={(e) => {
                      setManualModelInput(e.target.value);
                      if (manualModelError) setManualModelError(null);
                    }}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        handleAddManualModel();
                      }
                    }}
                    placeholder={t("modelGateway:providerEditor.addModelPlaceholder")}
                  />
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={!manualModelInput.trim()}
                    onClick={handleAddManualModel}
                  >
                    {t("modelGateway:providerEditor.addModelButton")}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={fetchModelsMutation.isPending || !fetchModels}
                    onClick={(e) => {
                      if (consumeKeyClearGuard(e.currentTarget)) return;
                      setFetchError(null);
                      const target = resolveProbeTarget(
                        baseApi,
                        currentDraftUrls(),
                        officialUpstreamForDefaults,
                      );
                      fetchModelsMutation.mutate({
                        epoch: contextEpochRef.current,
                        protocol: target.protocol,
                        baseUrl: target.usedOfficialFallback && editing ? "" : target.baseUrl,
                        effectiveBaseUrl: target.baseUrl,
                        modelsUrl: modelsUrl.trim(),
                      });
                    }}
                  >
                    {fetchModelsMutation.isPending ? (
                      <Spinner data-icon="inline-start" />
                    ) : (
                      <RefreshCwIcon data-icon="inline-start" />
                    )}
                    {fetchModelsMutation.isPending
                      ? t("modelGateway:providerEditor.fetchingModels")
                      : discoveredModels.length > 0
                        ? t("modelGateway:providerEditor.refetchModels")
                        : t("modelGateway:providerEditor.fetchModels")}
                  </Button>
                  {discoveredModels.length > 0 ? (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => setDiscoveredModels([])}
                    >
                      {t("modelGateway:providerEditor.clearModels")}
                    </Button>
                  ) : null}
                </div>

                <div className="flex flex-col gap-1.5 pt-1">
                  <label className="inline-flex w-fit cursor-pointer items-center gap-2 text-xs">
                    <Checkbox
                      checked={fetchModels}
                      onCheckedChange={(v) => {
                        invalidateAsyncProbes();
                        setFetchModels(Boolean(v));
                      }}
                    />
                    <span>{t("modelGateway:providerEditor.fetchModelsToggle")}</span>
                  </label>
                  {!fetchModels ? (
                    <p className="text-xs text-muted-foreground">
                      {t("modelGateway:providerEditor.fetchModelsDisabledHint")}
                    </p>
                  ) : null}
                  <p className="text-xs text-muted-foreground">
                    {t("modelGateway:providerEditor.routeGroupOnlyHint")}
                  </p>
                  {manualModelError ? (
                    <p role="alert" className="text-xs text-destructive">
                      {manualModelError}
                    </p>
                  ) : null}
                  {!editing ? (
                    autoGroupsEnabled ? (
                      <p className="mt-1 rounded-md border bg-muted/20 px-2.5 py-1.5 text-xs text-muted-foreground">
                        {t("modelGateway:providerEditor.autoGroupsManagedHint")}
                      </p>
                    ) : (
                      <label className="mt-1 inline-flex w-fit cursor-pointer items-center gap-2 rounded-md border bg-muted/20 px-2.5 py-1.5 text-xs">
                        <Checkbox
                          checked={autoPublishRoutes}
                          onCheckedChange={(v) => setAutoPublishRoutes(Boolean(v))}
                        />
                        <span>{t("modelGateway:providerEditor.autoPublishRoutesLabel")}</span>
                      </label>
                    )
                  ) : null}
                </div>

                <div className="border-t pt-2">
                  <button
                    type="button"
                    className="flex items-center gap-1.5 py-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
                    onClick={() => setShowAdvanced((v) => !v)}
                  >
                    <span>{t("modelGateway:providerEditor.advanced")}</span>
                    {showAdvanced ? (
                      <ChevronDownIcon className="size-3.5" />
                    ) : (
                      <ChevronRightIcon className="size-3.5" />
                    )}
                  </button>
                  {showAdvanced ? (
                    <div className="mt-3 flex flex-col gap-4 rounded-lg border bg-muted/15 p-3.5">
                      <div className="flex flex-col gap-1.5">
                        <Label className="text-xs">{t("modelGateway:authHeader.label")}</Label>
                        <ToggleGroup
                          value={[authHeader]}
                          onValueChange={(vals) => {
                            if (vals[0] !== undefined && vals[0] !== authHeader) {
                              invalidateAsyncProbes();
                              setAuthHeader(vals[0] as ProviderAuthHeader);
                            }
                          }}
                          variant="outline"
                          size="sm"
                          spacing={1}
                          className="flex-wrap"
                        >
                          {AUTH_HEADERS.map((ah) => (
                            <ToggleGroupItem key={ah || "default"} value={ah}>
                              {t(`modelGateway:authHeader.${ah || "default"}` as never)}
                            </ToggleGroupItem>
                          ))}
                        </ToggleGroup>
                        <p className="text-xs text-muted-foreground">
                          {t("modelGateway:authHeader.hint")}
                        </p>
                      </div>

                      <div className="flex flex-col gap-1.5">
                        <Label className="text-xs">
                          {t("modelGateway:providers.fields.projects")}
                        </Label>
                        <ProjectScopePicker
                          tenant={tenant}
                          idPrefix="mgw-editor-project"
                          label={t("modelGateway:providers.fields.projects")}
                          value={allowedProjectIds}
                          onChange={setAllowedProjectIds}
                          onValidChange={setScopeValid}
                        />
                      </div>

                      <EffortRoundingField value={effortRounding} onChange={setEffortRounding} />

                      <div className="flex flex-col gap-3 border-t pt-3">
                        <div className="flex flex-col gap-1.5">
                          <Label htmlFor="mgw-ed-price-rate" className="text-xs">
                            {t("modelGateway:providerEditor.priceRateLabel")}
                          </Label>
                          <Input
                            id="mgw-ed-price-rate"
                            type="number"
                            step="0.05"
                            min={0}
                            max={100}
                            className="h-8 w-36 tabular-nums"
                            value={priceRateInput}
                            disabled={countFree}
                            onChange={(e) => setPriceRateInput(e.target.value)}
                          />
                          <p className="text-xs text-muted-foreground">
                            {t("modelGateway:providerEditor.priceRateHint")}
                          </p>
                        </div>
                        <div className="flex flex-col gap-1">
                          <div className="flex items-center gap-2">
                            <Switch
                              id="mgw-ed-count-free"
                              checked={countFree}
                              onCheckedChange={setCountFree}
                            />
                            <Label htmlFor="mgw-ed-count-free" className="text-xs font-normal">
                              {t("modelGateway:providerEditor.countFreeLabel")}
                            </Label>
                          </div>
                          <p className="pl-10 text-xs text-muted-foreground">
                            {t("modelGateway:providerEditor.countFreeHint")}
                          </p>
                        </div>
                      </div>

                      <div className="flex flex-col gap-2.5 border-t pt-3">
                        <div className="flex items-center gap-2">
                          <Switch
                            id="mgw-ed-sync"
                            checked={modelSync}
                            onCheckedChange={setModelSync}
                          />
                          <Label htmlFor="mgw-ed-sync" className="text-xs font-normal">
                            {t("modelGateway:modelSync.periodic")}
                          </Label>
                        </div>
                        <div className="flex items-center gap-2">
                          <Switch
                            id="mgw-ed-autodisable"
                            checked={autoDisableMissing}
                            onCheckedChange={setAutoDisableMissing}
                          />
                          <Label htmlFor="mgw-ed-autodisable" className="text-xs font-normal">
                            {t("modelGateway:modelSync.autoDisable")}
                          </Label>
                        </div>
                        {autoDisableMissing ? (
                          <div className="flex flex-col gap-2 pl-6">
                            <div className="flex items-center gap-2">
                              <Switch
                                id="mgw-ed-empty"
                                checked={disableOnEmptyList}
                                onCheckedChange={setDisableOnEmptyList}
                              />
                              <Label htmlFor="mgw-ed-empty" className="text-xs font-normal">
                                {t("modelGateway:modelSync.disableOnEmpty")}
                              </Label>
                            </div>
                            <div className="flex items-center gap-2">
                              <Switch
                                id="mgw-ed-mail"
                                checked={notifyEmail}
                                onCheckedChange={setNotifyEmail}
                              />
                              <Label htmlFor="mgw-ed-mail" className="text-xs font-normal">
                                {t("modelGateway:modelSync.notifyEmail")}
                              </Label>
                            </div>
                          </div>
                        ) : null}
                      </div>
                    </div>
                  ) : null}
                </div>

                <div className="border-t pt-2">
                  <button
                    type="button"
                    className="flex items-center gap-1.5 py-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
                    onClick={() => setShowMoreEndpoints((v) => !v)}
                  >
                    <span>{t("modelGateway:providerEditor.moreEndpoints")}</span>
                    {showMoreEndpoints ? (
                      <ChevronDownIcon className="size-3.5" />
                    ) : (
                      <ChevronRightIcon className="size-3.5" />
                    )}
                  </button>
                  {showMoreEndpoints ? (
                    <div className="mt-2.5 flex flex-col gap-2.5">
                      {otherProtocols.map((proto) => {
                        const labelKey =
                          proto === "chat"
                            ? "chatUrlLabel"
                            : proto === "responses"
                              ? "responsesUrlLabel"
                              : "anthropicUrlLabel";
                        const val =
                          proto === "chat"
                            ? chatBaseUrl
                            : proto === "responses"
                              ? responsesBaseUrl
                              : anthropicBaseUrl;
                        const inputId = `mgw-ed-url-${proto}`;
                        return (
                          <div
                            key={proto}
                            className="grid grid-cols-1 gap-1.5 sm:grid-cols-[120px_1fr] sm:items-center sm:gap-3"
                          >
                            <Label htmlFor={inputId} className="text-xs text-muted-foreground">
                              {t(`modelGateway:providerEditor.${labelKey}`)}
                            </Label>
                            <Input
                              id={inputId}
                              className="h-8 font-mono text-xs"
                              placeholder={defaultPlaceholderForProtocol(proto)}
                              value={val}
                              onChange={(e) => setProtocolUrl(proto, e.target.value)}
                              onBlur={handleUrlInputBlur}
                            />
                          </div>
                        );
                      })}
                      <div className="grid grid-cols-1 gap-1.5 sm:grid-cols-[120px_1fr] sm:items-center sm:gap-3">
                        <Label
                          htmlFor="mgw-ed-url-models"
                          className="text-xs text-muted-foreground"
                        >
                          {t("modelGateway:providerEditor.modelsUrlLabel")}
                        </Label>
                        <Input
                          id="mgw-ed-url-models"
                          className="h-8 font-mono text-xs"
                          placeholder="https://.../v1/models"
                          value={modelsUrl}
                          onChange={(e) => {
                            const nextVal = e.target.value;
                            resetBlurKeyGuard();
                            const res = transitionModelsUrl(currentDraftState(), nextVal);
                            invalidateAsyncProbes(res.state.contextEpoch);
                            keyBindingRef.current = res.state.keyBinding;
                            if (res.clearedKeys) clearDraftKeysUi();
                            if (selectedPresetId) {
                              setSelectedPresetId(null);
                              setSelectedRegionId(null);
                            }
                            if (res.state.upstreamProvider !== presetUpstreamProvider) {
                              setPresetUpstreamProvider(res.state.upstreamProvider);
                            }
                            reconcileModelsForUrls(res.state.urls, { clearPresets: res.wasPreset });
                            setModelsUrl(nextVal);
                          }}
                          onBlur={handleUrlInputBlur}
                        />
                      </div>
                    </div>
                  ) : null}
                </div>
              </div>
            </div>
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
                disabled={saveMutation.isPending || addExistingAccount.isPending}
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
                disabled={saveMutation.isPending || addExistingAccount.isPending || !catalogReady}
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
              disabled={saveMutation.isPending || addExistingAccount.isPending}
              onClick={onClose}
            >
              {t("modelGateway:providerEditor.close")}
            </Button>
            <Button
              type="button"
              size="sm"
              disabled={!scopeValid || saveMutation.isPending || addExistingAccount.isPending}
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
        open={deletingAccount !== null}
        onOpenChange={(open) => {
          if (!open) {
            setDeletingAccount(null);
            setDeleteAccountError(null);
          }
        }}
        title={t("modelGateway:providerEditor.deleteAccountTitle")}
        description={
          deletingAccount
            ? t("modelGateway:providerEditor.deleteAccountDescription", {
                name: deletingAccount.account_label,
                last4: deletingAccount.credential_last4,
              })
            : ""
        }
        error={
          deleteAccountError ? (
            <ErrorAlert
              error={deleteAccountError}
              message={gatewayErrorMessage(deleteAccountError, "accountSave")}
            />
          ) : null
        }
        confirmLabel={t("common:actions.delete")}
        destructive
        onConfirm={async () => {
          if (!deletingAccount) return;
          setDeleteAccountError(null);
          try {
            await deleteAccountMutation.mutateAsync(deletingAccount.id);
            setDeletingAccount(null);
          } catch (err) {
            setDeleteAccountError(err);
            throw err;
          }
        }}
      />
      {editing && initial && editingCatalogEntry ? (
        <CatalogDialog
          tenant={tenant}
          provider={initial}
          initial={editingCatalogEntry}
          onClose={() => setEditingCatalogEntry(null)}
        />
      ) : null}
    </Sheet>
  );
}
