import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { BoxIcon, CopyIcon, ExternalLinkIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorRequestId, isApiError } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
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
  isSubscriptionUpstreamProvider,
  modelGatewayKeys,
  PROTOCOLS,
  type Protocol,
  type ProviderAuthHeader,
  type UpstreamCloudConfig,
  validGatewayURL,
} from "~/features/model-gateway/api";
import { type AutoPublishModelTarget } from "~/features/model-gateway/autoPublishRoutes";
import { CatalogDialog } from "~/features/model-gateway/components/CatalogDialog";
import { type EffortRounding } from "~/features/model-gateway/components/EffortRoundingField";
import {
  ExternalConnectorEditor,
  type ExternalPluginKey,
} from "~/features/model-gateway/components/ExternalConnectorEditor";
import { ProviderAccountsSection } from "~/features/model-gateway/components/ProviderAccountsSection";
import { ProviderAdvancedSection } from "~/features/model-gateway/components/ProviderAdvancedSection";
import { ProviderBaseUrlSection } from "~/features/model-gateway/components/ProviderBaseUrlSection";
import { ProviderCloudConfigSection } from "~/features/model-gateway/components/ProviderCloudConfigSection";
import {
  defaultCloudConfigForUpstream,
  defaultPlaceholderForProtocol,
  EDITABLE_UPSTREAM_PROVIDERS,
  initialBaseApi,
  initialProtocolUrls,
  runAutoPublishRoutes,
  syncProviderCatalogModels,
} from "~/features/model-gateway/components/providerEditorHelpers";
import { ProviderModelsSection } from "~/features/model-gateway/components/ProviderModelsSection";
import { ProviderPresetPicker } from "~/features/model-gateway/components/ProviderPresetPicker";
import { SubscriptionSignInDialog } from "~/features/model-gateway/components/SubscriptionSignInDialog";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { displayHost, legacyBaseToVersionedUrl } from "~/features/model-gateway/modelFamilies";
import {
  type DraftUrls,
  effectiveConfiguredProtocols,
  isCloudUpstreamProvider,
  isValidBaseSyncUrl,
  nativeProviderDestinationChanged,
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
import { useProviderModels } from "~/features/model-gateway/useProviderModels";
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
  useFirst?: boolean;
  noStandIn?: boolean;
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
  const isSubscriptionProvider = isSubscriptionUpstreamProvider(effectiveCloudProvider);
  const [subSignInOpen, setSubSignInOpen] = useState<{ label?: string } | null>(null);
  const [refreshingUsageAccountId, setRefreshingUsageAccountId] = useState<string | null>(null);
  const [name, setName] = useState(duplicateFrom?.name ?? initial?.name ?? "");
  const [enabled, setEnabled] = useState((initial?.status ?? "active") === "active");
  const [baseApi, setBaseApi] = useState<Protocol>(initApi);
  const [chatBaseUrl, setChatBaseUrl] = useState(initUrls.chat);
  const [responsesBaseUrl, setResponsesBaseUrl] = useState(initUrls.responses);
  const [anthropicBaseUrl, setAnthropicBaseUrl] = useState(initUrls.anthropic);
  const [geminiBaseUrl, setGeminiBaseUrl] = useState(initUrls.gemini);
  const [modelsUrl, setModelsUrl] = useState(duplicateFrom?.modelsUrl ?? initial?.models_url ?? "");
  const urlSyncBaselineRef = useRef<DraftUrls>({
    chat: initUrls.chat,
    responses: initUrls.responses,
    anthropic: initUrls.anthropic,
    gemini: initUrls.gemini,
    models: duplicateFrom?.modelsUrl ?? initial?.models_url ?? "",
  });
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
  const [rebindProbeKey, setRebindProbeKey] = useState("");
  const [rebindAccountKeys, setRebindAccountKeys] = useState<Record<string, string>>({});
  const [discardCredentials, setDiscardCredentials] = useState(false);
  const [forceProbeRebind, setForceProbeRebind] = useState(false);
  const [forceSaveRebind, setForceSaveRebind] = useState(false);
  const [serverRequiredAccountIds, setServerRequiredAccountIds] = useState<string[]>([]);

  const captureRebindError = (err: unknown, source: "probe" | "save") => {
    if (!isApiError(err, "CREDENTIAL_REBIND_REQUIRED")) return;
    if (source === "save") {
      setForceSaveRebind(true);
    } else {
      setForceProbeRebind(true);
    }
    const details = (err as { details?: { account_ids?: unknown } }).details;
    if (Array.isArray(details?.account_ids)) {
      setServerRequiredAccountIds(
        details.account_ids.filter(
          (id): id is string => typeof id === "string" && id.trim() !== "",
        ),
      );
    }
  };

  const committedCatalogRef = useRef<Set<string>>(new Set());

  const tenantDetailQuery = useQuery(tenantQuery(tenant));
  const autoGroupsEnabled = Boolean(
    tenantDetailQuery.data?.security_policy.model_gateway_auto_groups,
  );
  const subscriptionAllowed = tenantDetailQuery.data
    ? Boolean(
        tenantDetailQuery.data.security_policy.platform_model_gateway_d129
          ?.allow_subscription_providers &&
        tenantDetailQuery.data.security_policy.model_gateway_subscription_providers,
      )
    : undefined;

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

  const applyDraftUrls = (nextUrls: DraftUrls, resetSyncBaseline: boolean) => {
    setChatBaseUrl(nextUrls.chat);
    setResponsesBaseUrl(nextUrls.responses);
    setAnthropicBaseUrl(nextUrls.anthropic);
    setGeminiBaseUrl(nextUrls.gemini);
    setModelsUrl(nextUrls.models);
    if (resetSyncBaseline) {
      urlSyncBaselineRef.current = nextUrls;
    }
  };

  const handleUrlInputBlur = () => {
    if (isValidBaseSyncUrl(activeBaseUrl)) {
      urlSyncBaselineRef.current = currentDraftUrls();
    }
    guard.handleUrlInputBlur(currentDraftState(), accounts.clearDraftKeysUi);
  };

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

  const buildProbeConfigSig = (
    apiKind: Protocol,
    urls: { chat: string; responses: string; anthropic: string; gemini: string; models: string },
  ) =>
    [
      apiKind,
      effectiveCloudProvider ?? "",
      JSON.stringify(upstreamConfig),
      urls.chat.trim(),
      urls.responses.trim(),
      urls.anthropic.trim(),
      urls.gemini.trim(),
      urls.models.trim(),
      advanced.authHeader,
    ].join("\0");

  const destinationChanged =
    editing &&
    nativeProviderDestinationChanged(initial, {
      upstreamProvider: editUpstreamProvider || initial?.upstream_provider,
      upstreamConfig,
      urls: currentDraftUrls(),
      urlsTouched,
    });
  const rebindTargetSig = editing
    ? [
        editUpstreamProvider || initial?.upstream_provider || "",
        JSON.stringify(upstreamConfig),
        urlsTouched ? "1" : "0",
        chatBaseUrl.trim(),
        responsesBaseUrl.trim(),
        anthropicBaseUrl.trim(),
        geminiBaseUrl.trim(),
        modelsUrl.trim(),
      ].join("\0")
    : "";
  const prevRebindTargetSigRef = useRef(rebindTargetSig);
  useEffect(() => {
    if (!editing) return;
    if (prevRebindTargetSigRef.current === rebindTargetSig && destinationChanged) return;
    prevRebindTargetSigRef.current = rebindTargetSig;
    setRebindProbeKey("");
    setRebindAccountKeys({});
    setDiscardCredentials(false);
    setForceProbeRebind(false);
    setForceSaveRebind(false);
    setServerRequiredAccountIds([]);
  }, [editing, rebindTargetSig, destinationChanged]);

  const savedCredentialAccounts = accounts.existingAccounts.filter((acc) =>
    Boolean(acc.credential_last4),
  );
  const hasNonApiKeySavedAccounts = savedCredentialAccounts.some(
    (acc) => acc.auth_kind === "oauth_subscription" || acc.auth_kind === "device_code",
  );
  const rebindDisplayAccounts = [
    ...savedCredentialAccounts.filter(
      (acc) => acc.auth_kind !== "oauth_subscription" && acc.auth_kind !== "device_code",
    ),
    ...serverRequiredAccountIds
      .filter((id) => !savedCredentialAccounts.some((acc) => acc.id === id))
      .map((id) => ({
        id,
        account_label: id,
        credential_last4: "****",
        auth_kind: "api_key" as const,
      })),
  ];
  const saveRequiresRebind =
    editing && !isSubscriptionProvider && (destinationChanged || forceSaveRebind);
  const showRebindPanel =
    editing && !isSubscriptionProvider && (saveRequiresRebind || forceProbeRebind);

  const probeConfigSig = buildProbeConfigSig(baseApi, {
    chat: chatBaseUrl,
    responses: responsesBaseUrl,
    anthropic: anthropicBaseUrl,
    gemini: geminiBaseUrl,
    models: modelsUrl,
  });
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
        headers: { "X-OpenGent-Tenant": tenant },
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
          api_key: editing
            ? showRebindPanel
              ? rebindProbeKey.trim() || undefined
              : undefined
            : accounts.firstDraftKey || undefined,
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
      captureRebindError(err, "probe");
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
        headers: { "X-OpenGent-Tenant": tenant },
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
          api_key: editing
            ? showRebindPanel
              ? rebindProbeKey.trim() || undefined
              : undefined
            : accounts.firstDraftKey || undefined,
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
      captureRebindError(err, "probe");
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

  const setProtocolUrl = (proto: Protocol, val: string, cascadeFromBase = false) => {
    guard.resetBlurKeyGuard();
    const res = transitionProtocolUrl(
      currentDraftState(),
      proto,
      val,
      cascadeFromBase ? { syncBaseline: urlSyncBaselineRef.current } : undefined,
    );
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
    applyDraftUrls(res.state.urls, !cascadeFromBase);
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
    applyDraftUrls(nextUrls, true);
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
      applyDraftUrls(res.state.urls, true);
    } else {
      const cur = currentDraftUrls();
      if (isValidBaseSyncUrl(cur[nextApi])) {
        urlSyncBaselineRef.current = cur;
      }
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
    applyDraftUrls(nextUrls, true);
    setBaseApi(nextApi);
    setProbeResultSig(buildProbeConfigSig(nextApi, nextUrls));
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
        const accountsPayload = isSubscriptionProvider ? [] : accounts.buildCreateAccountsPayload();
        let skippedUnroutableCount = 0;
        const modelsPayload = models.selectedModels.flatMap((m) => {
          const protocols = routableProtos(m.protocols, !isSubscriptionProvider);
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
          headers: { "X-OpenGent-Tenant": tenant },
          body: {
            plugin_key: "opengent",
            conversion: "opengent",
            upstream_provider: presetUpstreamProvider,
            upstream_config: isCloudProvider ? upstreamConfig : undefined,
            name: trimmedName,
            status: enabled ? "active" : "disabled",
            base_api: effectiveBaseApi,
            chat_base_url: isSubscriptionProvider ? undefined : chatBaseUrl.trim() || undefined,
            responses_base_url: isSubscriptionProvider
              ? undefined
              : responsesBaseUrl.trim() || undefined,
            anthropic_base_url: isSubscriptionProvider
              ? undefined
              : anthropicBaseUrl.trim() || undefined,
            gemini_base_url: isSubscriptionProvider ? undefined : geminiBaseUrl.trim() || undefined,
            models_url: isSubscriptionProvider ? undefined : modelsUrl.trim() || undefined,
            auth_header: isSubscriptionProvider ? undefined : advanced.authHeader || undefined,
            fetch_models: models.fetchModels,
            allowed_project_ids: advanced.allowedProjectIds,
            effort_rounding:
              advanced.effortRounding === "inherit" ? undefined : advanced.effortRounding,
            ...(parsedRate !== 1 ? { price_rate: parsedRate } : {}),
            ...(advanced.countFree ? { count_free: true } : {}),
            ...(advanced.useFirst ? { use_first: true } : {}),
            ...(advanced.noStandIn ? { no_stand_in: true } : {}),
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
            tenant,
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

      const sendPerProtocolUrls = !isLegacyUpstreamOnly || urlsTouched;
      const changedStr = (next: string, orig: string | undefined) =>
        next.trim() !== (orig ?? "") ? next.trim() : undefined;

      const upstreamChanged =
        editUpstreamProvider !== "" && editUpstreamProvider !== (initial.upstream_provider ?? "");
      const accountKeysPayload = saveRequiresRebind
        ? Object.entries(rebindAccountKeys)
            .map(([account_id, api_key]) => ({ account_id, api_key: api_key.trim() }))
            .filter((item) => item.api_key !== "")
        : [];
      const requiredAccounts =
        rebindDisplayAccounts.length > 0 ? rebindDisplayAccounts : savedCredentialAccounts;
      if (
        saveRequiresRebind &&
        (requiredAccounts.length > 0 || hasNonApiKeySavedAccounts) &&
        !discardCredentials
      ) {
        const covered = new Set(accountKeysPayload.map((item) => item.account_id));
        const missing =
          hasNonApiKeySavedAccounts || requiredAccounts.some((acc) => !covered.has(acc.id));
        if (missing) {
          setForceSaveRebind(true);
          throw new Error(t("modelGateway:providerEditor.rebindRequiredError"));
        }
      }
      const updated = await api.modelGateway
        .updateProvider({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { provider: initial.id },
          body: {
            name: trimmedName,
            status: enabled ? "active" : "disabled",
            upstream_provider: upstreamChanged
              ? (editUpstreamProvider as Exclude<GatewayProvider["upstream_provider"], "">)
              : undefined,
            upstream_config: isCloudProvider ? upstreamConfig : undefined,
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
              models.fetchModels !== (initial.fetch_models ?? true)
                ? models.fetchModels
                : undefined,
            allowed_project_ids: advanced.allowedProjectIds,
            effort_rounding:
              advanced.effortRounding !== (initial.effort_rounding ?? "inherit")
                ? advanced.effortRounding
                : undefined,
            price_rate: parsedRate !== (initial.price_rate ?? 1) ? parsedRate : undefined,
            count_free:
              advanced.countFree !== (initial.count_free ?? false) ? advanced.countFree : undefined,
            use_first:
              advanced.useFirst !== (initial.use_first ?? false) ? advanced.useFirst : undefined,
            no_stand_in:
              advanced.noStandIn !== (initial.no_stand_in ?? false)
                ? advanced.noStandIn
                : undefined,
            model_sync: advanced.modelSync ? "on" : "off",
            auto_disable_missing: advanced.autoDisableMissing,
            disable_on_empty_list: advanced.autoDisableMissing && advanced.disableOnEmptyList,
            notify_email: advanced.autoDisableMissing && advanced.notifyEmail,
            account_keys:
              saveRequiresRebind && accountKeysPayload.length > 0 ? accountKeysPayload : undefined,
            discard_credentials: (saveRequiresRebind && discardCredentials) || undefined,
          },
        })
        .catch((err: unknown) => {
          captureRebindError(err, "save");
          throw err;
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
    toastError: false,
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
      useFirst: advanced.useFirst,
      noStandIn: advanced.noStandIn,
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

  const refreshUsageMutation = useApiMutation({
    mutationFn: async (accountId: string) => {
      setRefreshingUsageAccountId(accountId);
      try {
        return await api.modelGateway.refreshAccountUsage({
          path: { account: accountId },
          headers: { "X-OpenGent-Tenant": tenant, "Idempotency-Key": crypto.randomUUID() },
        });
      } finally {
        setRefreshingUsageAccountId(null);
      }
    },
    invalidate: initial
      ? [modelGatewayKeys.accounts(tenant, initial.id), modelGatewayKeys.globalHealth(tenant)]
      : [],
    success: t("modelGateway:accounts.usageRefreshed"),
  });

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
              <SheetTitle className="truncate text-sm font-medium">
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
                subscriptionAllowed={subscriptionAllowed}
              />
            ) : null}

            {isSubscriptionProvider && subscriptionAllowed === false ? (
              <Alert variant="destructive">
                <AlertDescription className="text-xs">
                  {t("modelGateway:providerEditor.subscriptionDisabledWarning")}
                </AlertDescription>
              </Alert>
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
                    ...(initial.upstream_provider === "chatgpt"
                      ? [
                          {
                            value: "chatgpt",
                            label: t("modelGateway:upstreams.chatgpt"),
                          },
                        ]
                      : []),
                    ...(initial.upstream_provider === "copilot"
                      ? [
                          {
                            value: "copilot",
                            label: t("modelGateway:upstreams.copilot"),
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
              <ProviderCloudConfigSection
                effectiveCloudProvider={effectiveCloudProvider}
                editing={editing}
                upstreamConfig={upstreamConfig}
                onUpstreamConfigChange={setUpstreamConfig}
                currentDraftUrls={currentDraftUrls}
                onApplySyncedUrls={(urls) => {
                  setUrlsTouched(true);
                  invalidateAsyncProbes();
                  guard.reconcileKeysForUrls(
                    editing,
                    accounts.hasDraftKey,
                    urls,
                    accounts.clearDraftKeysUi,
                    { upstreamProvider: effectiveCloudProvider },
                  );
                  applyDraftUrls(urls, true);
                }}
                onBaseApiChange={setBaseApi}
              />
            ) : null}

            {isSubscriptionProvider ? (
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-start sm:gap-4">
                <Label className="text-muted-foreground sm:pt-2">
                  {t("modelGateway:providerEditor.baseUrl")}
                </Label>
                <div className="rounded-lg border bg-muted/20 px-3 py-2.5 text-xs">
                  <div className="font-medium text-foreground">
                    {t("modelGateway:providerEditor.subscriptionFixedEndpointsTitle")}
                  </div>
                  <p className="mt-1 text-muted-foreground">
                    {t("modelGateway:providerEditor.subscriptionFixedEndpointsHint")}
                  </p>
                </div>
              </div>
            ) : (
              <ProviderBaseUrlSection
                baseApi={baseApi}
                onProtocolTabChange={handleProtocolTabChange}
                activeBaseUrl={activeBaseUrl}
                onBaseUrlChange={(val) => setProtocolUrl(baseApi, val, true)}
                onUrlBlur={handleUrlInputBlur}
                detectPending={detectMutation.isPending}
                probeModel={probeModel}
                onProbeModelChange={(val) => {
                  guard.resetBlurKeyGuard();
                  setProbeModel(val);
                }}
                hasSelectedModels={models.selectedModels.length > 0}
                onDetectClick={(e, perModel) => {
                  if (consumeKeyClearGuard(e.currentTarget)) return;
                  setProbeError(null);
                  detectMutation.mutate({
                    perModel,
                    sig: probeConfigSig,
                    epoch: guard.getEpoch(),
                  });
                }}
                probeError={probeError}
                probeResult={probeResult}
                probeStale={probeStale}
                onUseDetected={handleUseDetected}
              />
            )}

            {showRebindPanel ? (
              <Alert className="border-warning/40 bg-warning/10">
                <AlertTitle>{t("modelGateway:providerEditor.rebindTitle")}</AlertTitle>
                <AlertDescription className="flex flex-col gap-3 text-xs">
                  <p>{t("modelGateway:providerEditor.rebindDescription")}</p>
                  <div className="flex flex-col gap-1.5">
                    <Label htmlFor="mgw-rebind-probe-key" className="text-xs">
                      {t("modelGateway:providerEditor.rebindProbeKeyLabel")}
                    </Label>
                    <Input
                      id="mgw-rebind-probe-key"
                      type="password"
                      autoComplete="off"
                      value={rebindProbeKey}
                      onChange={(e) => setRebindProbeKey(e.target.value)}
                      placeholder={t("modelGateway:providerEditor.rebindProbeKeyPlaceholder")}
                    />
                  </div>
                  {rebindDisplayAccounts.length > 0 || savedCredentialAccounts.length > 0 ? (
                    <div className="flex flex-col gap-2">
                      {rebindDisplayAccounts.map((acc) => (
                        <div key={acc.id} className="flex flex-col gap-1">
                          <Label htmlFor={`mgw-rebind-acct-${acc.id}`} className="text-xs">
                            {acc.account_label}
                          </Label>
                          <Input
                            id={`mgw-rebind-acct-${acc.id}`}
                            type="password"
                            autoComplete="off"
                            value={rebindAccountKeys[acc.id] ?? ""}
                            onChange={(e) =>
                              setRebindAccountKeys((prev) => ({
                                ...prev,
                                [acc.id]: e.target.value,
                              }))
                            }
                            placeholder={t(
                              "modelGateway:providerEditor.rebindAccountKeyPlaceholder",
                              {
                                name: acc.account_label,
                                last4: acc.credential_last4,
                              },
                            )}
                          />
                        </div>
                      ))}
                      <div className="flex items-start justify-between gap-3 pt-1">
                        <div className="flex flex-col gap-0.5">
                          <Label htmlFor="mgw-rebind-discard" className="text-xs font-medium">
                            {t("modelGateway:providerEditor.rebindDiscardLabel")}
                          </Label>
                          <span className="text-muted-foreground">
                            {t("modelGateway:providerEditor.rebindDiscardHint")}
                          </span>
                        </div>
                        <Switch
                          id="mgw-rebind-discard"
                          checked={discardCredentials}
                          onCheckedChange={setDiscardCredentials}
                        />
                      </div>
                    </div>
                  ) : null}
                </AlertDescription>
              </Alert>
            ) : null}

            <ProviderAccountsSection
              editing={editing}
              savePending={saveMutation.isPending}
              isSubscriptionProvider={isSubscriptionProvider}
              onStartDeviceSignIn={
                editing && isSubscriptionProvider
                  ? (label) => setSubSignInOpen({ label })
                  : undefined
              }
              onRefreshUsage={
                editing && isSubscriptionProvider
                  ? (acc) => refreshUsageMutation.mutate(acc.id)
                  : undefined
              }
              refreshingAccountId={refreshingUsageAccountId}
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
                isSubscriptionProvider={isSubscriptionProvider}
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
                  onProtocolUrlChange: (proto, val) => setProtocolUrl(proto, val, false),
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
                    applyDraftUrls(res.state.urls, true);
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
      {editing && initial && isSubscriptionProvider ? (
        <SubscriptionSignInDialog
          tenant={tenant}
          provider={initial}
          open={subSignInOpen !== null}
          onOpenChange={(o) => !o && setSubSignInOpen(null)}
          initialLabel={subSignInOpen?.label ?? ""}
        />
      ) : null}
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
