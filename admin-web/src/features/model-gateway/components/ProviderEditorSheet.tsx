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
import { useMemo, useRef, useState } from "react";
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
import { ProviderDialog } from "~/features/model-gateway/components/ProviderDialog";
import { ProviderPresetPicker } from "~/features/model-gateway/components/ProviderPresetPicker";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import {
  displayHost,
  formatContextTokens,
  groupByModelFamily,
  latestPerFamily,
  legacyBaseToVersionedUrl,
  parseBulkApiKeys,
  respellBaseUrl,
} from "~/features/model-gateway/modelFamilies";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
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
  /** Null when creating a new provider; existing native provider when editing. */
  initial: GatewayProvider | null;
  /** Optional non-secret template when clicking Duplicate on an existing provider. */
  duplicateFrom?: ProviderEditorDuplicate | null;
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
  if (p === "chat") return "O";
  if (p === "responses") return "R";
  return "A";
}

/**
 * Unified Magpie-style provider editor for OpenGent built-in providers (D-124):
 * per-protocol base URL tabs, live protocol detection & per-model probe matrix,
 * inline write-only API key management (with bulk paste), family-grouped model chips,
 * and collapsible Advanced / More Endpoints sections.
 * When creating new, also provides a top switch to open the External Connector form.
 */
function urlDestinationKey(raw: string, allowPendingVersionPrefix = false): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const u = new URL(trimmed);
    if (u.protocol !== "http:" && u.protocol !== "https:") return null;
    // Strip trailing slashes and trailing API version segment (/v1, /v1beta, /v3, etc.) so
    // sibling protocol paths on the same backend stay grouped (/api/v1 vs /api) while
    // distinct billing-plan or tenant prefixes on the same host (/api/coding/v3 vs /api/v3)
    // produce distinct keys and clear unsaved draft API keys (D-125).
    // During active typing, also tolerate incomplete version prefixes (/v, /v1b, /v1be, /v1bet)
    // so typing `/v1` or `/v1beta` character-by-character does not wipe keys mid-keystroke;
    // strict reconciliation runs on blur and before any probe/fetch/save action.
    const versionRe = allowPendingVersionPrefix
      ? /\/v(?:\d+(?:b(?:e(?:t(?:a)?)?)?)?)?$/i
      : /\/v\d+(?:beta)?$/i;
    const cleanPath = u.pathname.replace(/\/+$/, "").replace(versionRe, "");
    return `${u.origin}${cleanPath}`;
  } catch {
    return null;
  }
}

function officialDestinationUrls(
  upstreamProvider: GatewayPreset["upstream_provider"] | undefined,
): string[] {
  if (upstreamProvider === "anthropic") return ["https://api.anthropic.com"];
  if (upstreamProvider === "openai") return ["https://api.openai.com/v1"];
  if (upstreamProvider === "gemini") {
    return ["https://generativelanguage.googleapis.com/v1beta/openai"];
  }
  return [];
}

function officialProbeFallback(
  upstreamProvider: GatewayPreset["upstream_provider"] | undefined,
  preferred: Protocol,
): { protocol: Protocol; baseUrl: string } | null {
  if (upstreamProvider === "openai") {
    return {
      protocol: preferred === "responses" ? "responses" : "chat",
      baseUrl: "https://api.openai.com/v1",
    };
  }
  if (upstreamProvider === "anthropic") {
    return { protocol: "anthropic", baseUrl: "https://api.anthropic.com" };
  }
  if (upstreamProvider === "gemini") {
    return {
      protocol: "chat",
      baseUrl: "https://generativelanguage.googleapis.com/v1beta/openai",
    };
  }
  return null;
}

type DraftUrls = {
  chat: string;
  responses: string;
  anthropic: string;
  models: string;
};

type DiscoveredDraftModel = UpstreamModel & {
  discoveredProtocol: Protocol;
  discoveredBaseUrl: string;
  discoveredModelsUrl: string;
};

function configuredProtocolsForUrls(urls: DraftUrls): Protocol[] {
  const out: Protocol[] = [];
  if (urls.chat.trim()) out.push("chat");
  if (urls.responses.trim()) out.push("responses");
  if (urls.anthropic.trim()) out.push("anthropic");
  return out;
}

// Mirrors domain.OfficialProviderURL: when no custom per-protocol URLs are configured, official
// Gemini only resolves the OpenAI-compatible Chat endpoint so manual models & saves never emit
// unpublishable Responses/Anthropic entries (v15 P2-2).
function effectiveConfiguredProtocols(
  urls: DraftUrls,
  upstreamProvider?: GatewayPreset["upstream_provider"],
): Protocol[] {
  const explicit = configuredProtocolsForUrls(urls);
  if (explicit.length > 0) return explicit;
  if (upstreamProvider === "gemini") return ["chat"];
  return [];
}

function protocolUrlFromDraft(urls: DraftUrls, proto: Protocol): string {
  if (proto === "chat") return urls.chat.trim();
  if (proto === "responses") return urls.responses.trim();
  return urls.anthropic.trim();
}

// Match Gateway fetchTransientModels fallback order so discovered models are always tagged with
// the real protocol & URL that Gateway used to fetch them (D-125).
function effectiveFetchProtocol(
  preferred: Protocol,
  urls: DraftUrls,
): { protocol: Protocol; baseUrl: string } {
  const order: Protocol[] =
    preferred === "anthropic"
      ? ["anthropic", "chat", "responses"]
      : preferred === "responses"
        ? ["responses", "chat", "anthropic"]
        : ["chat", "responses", "anthropic"];
  for (const proto of order) {
    const u = protocolUrlFromDraft(urls, proto);
    if (u) return { protocol: proto, baseUrl: u };
  }
  return { protocol: preferred, baseUrl: "" };
}

const MANUAL_PRESET_PLAN = "__manual__";

function effectiveDestinationOrigins(
  urls: DraftUrls,
  upstreamProvider?: GatewayPreset["upstream_provider"],
  allowPendingVersionPrefix = false,
): Set<string> {
  const out = new Set<string>();
  const hasProtoUrl = Boolean(urls.chat.trim() || urls.responses.trim() || urls.anthropic.trim());
  for (const raw of [urls.chat, urls.responses, urls.anthropic, urls.models]) {
    const key = urlDestinationKey(raw, allowPendingVersionPrefix);
    if (key) out.add(key);
  }
  if (!hasProtoUrl && upstreamProvider) {
    for (const raw of officialDestinationUrls(upstreamProvider)) {
      const key = urlDestinationKey(raw, allowPendingVersionPrefix);
      if (key) out.add(key);
    }
  }
  return out;
}

function originSetsEqual(a: Set<string>, b: Set<string>): boolean {
  if (a.size !== b.size) return false;
  for (const v of a) {
    if (!b.has(v)) return false;
  }
  return true;
}

export function ProviderEditorSheet({
  tenant,
  initial,
  duplicateFrom,
  onClose,
  onSaved,
  onRequestDelete,
  onRequestDuplicate,
}: ProviderEditorSheetProps) {
  const [createExternal, setCreateExternal] = useState(false);

  // External connections keep their dedicated connector dialog with management tiers & reconciliation options.
  if ((initial && initial.provider_kind === "external_connector") || (!initial && createExternal)) {
    return <ProviderDialog tenant={tenant} initial={initial} onClose={onClose} onSaved={onSaved} />;
  }

  return (
    <NativeProviderEditor
      tenant={tenant}
      initial={initial}
      duplicateFrom={duplicateFrom}
      onSwitchToExternal={!initial ? () => setCreateExternal(true) : undefined}
      onClose={onClose}
      onSaved={onSaved}
      onRequestDelete={onRequestDelete}
      onRequestDuplicate={onRequestDuplicate}
    />
  );
}

type NativeProviderEditorProps = Omit<ProviderEditorSheetProps, "initial"> & {
  initial: GatewayProvider | null;
  onSwitchToExternal?: () => void;
};

function NativeProviderEditor({
  tenant,
  initial,
  duplicateFrom,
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

  // Core provider fields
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
  const [effortRounding, setEffortRounding] = useState<EffortRounding>(
    duplicateFrom?.effortRounding ?? (initial?.effort_rounding as EffortRounding) ?? "inherit",
  );
  const [modelSync, setModelSync] = useState(initial?.model_sync === "on");
  const [autoDisableMissing, setAutoDisableMissing] = useState(
    initial?.auto_disable_missing ?? false,
  );
  const [disableOnEmptyList, setDisableOnEmptyList] = useState(
    initial?.disable_on_empty_list ?? false,
  );
  const [notifyEmail, setNotifyEmail] = useState(initial?.notify_email ?? false);

  // Collapsible sections (matching Magpie: Advanced collapsed, More Endpoints expandable)
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [showMoreEndpoints, setShowMoreEndpoints] = useState(
    Boolean(
      modelsUrl || [chatBaseUrl, responsesBaseUrl, anthropicBaseUrl].filter(Boolean).length > 1,
    ),
  );

  // Live protocol detection state
  const [probeModel, setProbeModel] = useState("");
  const [probeResult, setProbeResult] = useState<DetectProtocolsResponse | null>(null);
  const [probeResultSig, setProbeResultSig] = useState<string | null>(null);
  const [probeError, setProbeError] = useState<unknown>(null);

  // Draft accounts (create mode)
  const [draftAccounts, setDraftAccounts] = useState<DraftAccount[]>([
    { tempId: "k1", label: "Key 1", apiKey: "", maxConcurrency: "", maxRpm: "" },
  ]);

  // Existing accounts & catalog entries (edit mode)
  const accountsQuery = useQuery({
    ...allGatewayAccountsQuery(tenant, initial?.id ?? ""),
    enabled: editing,
  });
  const catalogQuery = useQuery({
    ...allCatalogEntriesQuery(tenant, initial?.id ?? ""),
    enabled: editing,
  });

  const catalogReady = !editing || catalogQuery.isSuccess;

  // Track newly created catalog entries across retries so partial failure never 409s on retry.
  const committedCatalogRef = useRef<Set<string>>(new Set());
  // Retain per-key Idempotency-Key + computed payload metadata across manual retries after a lost response.
  const pendingKeyAttemptsRef = useRef<
    Map<
      string,
      { idempotencyKey: string; label: string; labelInput: string; conc?: number; rpm?: number }
    >
  >(new Map());
  // Remember keys that originated from a multi-key batch so if earlier keys commit and the last remaining
  // key hits an account_label conflict, retrying keeps numbered prefix allocation ("Team 4") instead of
  // collapsing back to the bare prefix ("Team").
  const batchPrefixedKeysRef = useRef<Set<string>>(new Set());
  // Remember labels confirmed occupied by a server 409 (details.field === "account_label") even before
  // accountsQuery finishes refetching.
  const knownOccupiedLabelsRef = useRef<Set<string>>(new Set());

  // Inline add / rotate / delete account state (edit mode)
  const [addingAccount, setAddingAccount] = useState(false);
  const [newAccLabel, setNewAccLabel] = useState("");
  const [newAccKey, setNewAccKey] = useState("");
  const [newAccConc, setNewAccConc] = useState("");
  const [newAccRpm, setNewAccRpm] = useState("");
  const [rotatingAccountId, setRotatingAccountId] = useState<string | null>(null);
  const [rotateKeyValue, setRotateKeyValue] = useState("");
  const [editingLimitsId, setEditingLimitsId] = useState<string | null>(null);
  const [editConcValue, setEditConcValue] = useState("");
  const [editRpmValue, setEditRpmValue] = useState("");
  const [deletingAccount, setDeletingAccount] = useState<GatewayAccount | null>(null);
  const [deleteAccountError, setDeleteAccountError] = useState<unknown>(null);

  // Models state (fetched + manual + catalog merged)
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

  // Active primary URL accessor
  const activeBaseUrl =
    baseApi === "chat"
      ? chatBaseUrl
      : baseApi === "responses"
        ? responsesBaseUrl
        : anthropicBaseUrl;

  // Monotonic context epoch to drop stale async fetch/detect responses after preset, tab, or endpoint switches (D-125).
  const contextEpochRef = useRef(0);
  // Destination origins & preset/plan bound to unsaved draft API keys in create mode (D-125).
  const keyBoundOriginsRef = useRef<Set<string> | null>(null);
  const keyBoundPresetPlanRef = useRef<string | null>(null);
  // Set when a URL input blur triggered by a pointer click onto a button immediately cleared a
  // mismatched draft API key (e.g. clicking Save/Detect directly from `/api/v`), so only that
  // pointer click aborts while keyboard Tab + Enter stays deliberate (v15 P3-3).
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

  const bindDraftKeyDestinations = (
    urls: DraftUrls,
    presetId: string | null,
    regionId: string | null,
    upstreamProvider?: GatewayPreset["upstream_provider"],
  ) => {
    if (editing) return;
    const origins = effectiveDestinationOrigins(urls, upstreamProvider);
    // Keep refs null when the editor has neither a preset nor any URL/official fallback configured yet.
    if (origins.size === 0 && !presetId) return;
    if (origins.size > 0) {
      keyBoundOriginsRef.current = origins;
    }
    keyBoundPresetPlanRef.current = presetId ? `${presetId}:${regionId ?? ""}` : MANUAL_PRESET_PLAN;
  };

  const clearDraftKeysIfPresent = (): boolean => {
    if (editing) return false;
    keyBoundOriginsRef.current = null;
    keyBoundPresetPlanRef.current = null;
    if (!draftAccounts.some((a) => a.apiKey.trim() !== "")) return false;
    setDraftAccounts((prev) => prev.map((a) => (a.apiKey ? { ...a, apiKey: "" } : a)));
    toast.add({
      type: "info",
      title: t("modelGateway:providerPresets.keysCleared"),
    });
    return true;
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
    if (!draftAccounts.some((a) => a.apiKey.trim() !== "")) {
      keyBoundOriginsRef.current = null;
      keyBoundPresetPlanRef.current = null;
      return false;
    }
    const nextOrigins = effectiveDestinationOrigins(
      nextUrls,
      opts?.upstreamProvider,
      opts?.allowPendingVersionPrefix ?? false,
    );
    const boundOrigins = keyBoundOriginsRef.current;
    const planChanged =
      opts?.presetOrPlanSwitched === true &&
      opts.nextPresetPlan !== undefined &&
      keyBoundPresetPlanRef.current !== null &&
      opts.nextPresetPlan !== keyBoundPresetPlanRef.current;
    const originsChanged =
      boundOrigins !== null && nextOrigins.size > 0 && !originSetsEqual(nextOrigins, boundOrigins);
    if (planChanged || originsChanged) {
      return clearDraftKeysIfPresent();
    }
    // If key was typed while all URLs were empty and unbound, bind it to the first selected preset/plan.
    if (
      boundOrigins === null &&
      keyBoundPresetPlanRef.current === null &&
      opts?.nextPresetPlan !== undefined &&
      nextOrigins.size > 0
    ) {
      keyBoundOriginsRef.current = nextOrigins;
      keyBoundPresetPlanRef.current = opts.nextPresetPlan;
    }
    return false;
  };

  const invalidateAsyncProbes = () => {
    contextEpochRef.current += 1;
    detectMutation.reset();
    fetchModelsMutation.reset();
  };

  const handleUrlInputBlur = () => {
    const clickedBtn = pointerDownButtonRef.current;
    pointerDownButtonRef.current = null;
    if (editing) return;
    if (!draftAccounts.some((a) => a.apiKey.trim() !== "")) return;
    if (keyBoundOriginsRef.current === null) {
      bindDraftKeyDestinations(
        currentDraftUrls(),
        selectedPresetId,
        selectedRegionId,
        presetUpstreamProvider,
      );
    } else if (
      reconcileDraftKeysForUrls(currentDraftUrls(), {
        upstreamProvider: presetUpstreamProvider,
      })
    ) {
      // Only arm the one-shot click guard when a pointer press on a button caused this blur
      // (direct mouse/touch click from `/api/v` -> button). Keyboard Tab blurs clear the key
      // immediately without swallowing a subsequent deliberate Enter/Space press (v15 P3-3).
      if (clickedBtn) {
        blurClearedTargetRef.current = clickedBtn;
        blurClearedKeysRef.current = true;
      } else {
        resetBlurKeyGuard();
      }
    }
  };

  // Strict pre-action guard: aborts Detect/Fetch/Save if a pending URL mismatch just wiped draft keys
  // (either on the preceding blur into that button or synchronously before the action).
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
    // Preserve overrides for any model still backed by catalog, manual models, surviving preset models,
    // or discovered models whose endpoint remains intact (e.g. a discovered model that also appeared in a preset).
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
    invalidateAsyncProbes();
    setUrlsTouched(true);
    const wasPreset = Boolean(selectedPresetId);
    if (selectedPresetId) {
      setSelectedPresetId(null);
      setSelectedRegionId(null);
    }
    // Any manual URL edit clears inherited preset/duplicate upstream_provider so clearing the last
    // custom endpoint can never silently fall back to an official vendor URL (v12 P1).
    if (presetUpstreamProvider !== undefined) {
      setPresetUpstreamProvider(undefined);
    }
    const nextUrls: DraftUrls = {
      chat: proto === "chat" ? val : chatBaseUrl,
      responses: proto === "responses" ? val : responsesBaseUrl,
      anthropic: proto === "anthropic" ? val : anthropicBaseUrl,
      models: modelsUrl,
    };
    reconcileDraftKeysForUrls(nextUrls, {
      ...(wasPreset ? { nextPresetPlan: MANUAL_PRESET_PLAN, presetOrPlanSwitched: true } : {}),
      upstreamProvider: undefined,
      allowPendingVersionPrefix: true,
    });
    reconcileModelsForUrls(nextUrls, { clearPresets: wasPreset });
    if (proto === "chat") setChatBaseUrl(val);
    else if (proto === "responses") setResponsesBaseUrl(val);
    else setAnthropicBaseUrl(val);
  };

  const handleSelectPreset = (preset: GatewayPreset, region: GatewayPresetRegion | null) => {
    resetBlurKeyGuard();
    const switchingPreset = selectedPresetId !== preset.id;
    const nextRegionId = region?.id ?? null;
    // Re-clicking the already-selected preset + plan card is a no-op so user model toggles are preserved.
    if (!switchingPreset && selectedRegionId === nextRegionId) {
      return;
    }
    const chat = region ? (region.chat_base_url ?? "") : (preset.chat_base_url ?? "");
    const responses = region
      ? (region.responses_base_url ?? "")
      : (preset.responses_base_url ?? "");
    const anthropic = region
      ? (region.anthropic_base_url ?? "")
      : (preset.anthropic_base_url ?? "");
    const mUrl = region ? (region.models_url ?? "") : (preset.models_url ?? "");
    const aHeader = (
      region ? (region.auth_header ?? preset.auth_header ?? "") : (preset.auth_header ?? "")
    ) as ProviderAuthHeader;
    const canFetch = region ? region.fetch_models : preset.fetch_models;
    const recModels = region
      ? (region.recommended_models ?? [])
      : (preset.recommended_models ?? []);

    const nextPresetPlan = `${preset.id}:${region?.id ?? ""}`;
    const destinationChanged =
      switchingPreset ||
      selectedRegionId !== (region?.id ?? null) ||
      chat !== chatBaseUrl ||
      responses !== responsesBaseUrl ||
      anthropic !== anthropicBaseUrl ||
      mUrl !== modelsUrl;
    reconcileDraftKeysForUrls(
      { chat, responses, anthropic, models: mUrl },
      {
        nextPresetPlan,
        presetOrPlanSwitched: destinationChanged,
        upstreamProvider: preset.upstream_provider,
      },
    );
    invalidateAsyncProbes();

    const configuredProtos: Protocol[] = [];
    if (chat) configuredProtos.push("chat");
    if (responses) configuredProtos.push("responses");
    if (anthropic) configuredProtos.push("anthropic");
    const nextBaseApi: Protocol =
      (preset.base_api === "chat" && chat) ||
      (preset.base_api === "responses" && responses) ||
      (preset.base_api === "anthropic" && anthropic)
        ? preset.base_api
        : (configuredProtos[0] ?? "chat");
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

    setSelectedPresetId(preset.id);
    setSelectedRegionId(region?.id ?? null);
    setPresetUpstreamProvider(preset.upstream_provider);
    if (switchingPreset || !name.trim()) {
      setName(preset.name);
    }
    setBaseApi(nextBaseApi);
    setChatBaseUrl(chat);
    setResponsesBaseUrl(responses);
    setAnthropicBaseUrl(anthropic);
    setModelsUrl(mUrl);
    setAuthHeader(aHeader);
    setFetchModels(canFetch);
    setUrlsTouched(true);
    setShowMoreEndpoints(Boolean(mUrl || configuredProtos.length > 1));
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
    invalidateAsyncProbes();
    const urls = currentDraftUrls();
    reconcileDraftKeysForUrls(urls, {
      nextPresetPlan: MANUAL_PRESET_PLAN,
      presetOrPlanSwitched: true,
      upstreamProvider: undefined,
    });
    setSelectedPresetId(null);
    setSelectedRegionId(null);
    setPresetUpstreamProvider(undefined);
    reconcileModelsForUrls(urls, { clearPresets: true });
  };

  const setActiveBaseUrl = (val: string) => setProtocolUrl(baseApi, val);

  const handleProtocolTabChange = (nextApi: Protocol) => {
    if (nextApi === baseApi) return;
    resetBlurKeyGuard();
    invalidateAsyncProbes();
    setFetchError(null);
    setProbeError(null);
    const targetCurrent =
      nextApi === "chat"
        ? chatBaseUrl
        : nextApi === "responses"
          ? responsesBaseUrl
          : anthropicBaseUrl;
    // Magpie behavior: if user only typed one Base URL and switches tabs, respell it automatically.
    const otherFilledCount = [chatBaseUrl, responsesBaseUrl, anthropicBaseUrl].filter(
      (u) => u.trim() !== "",
    ).length;
    if (!targetCurrent.trim() && activeBaseUrl.trim() && otherFilledCount === 1) {
      setUrlsTouched(true);
      const wasPreset = Boolean(selectedPresetId);
      if (selectedPresetId) {
        setSelectedPresetId(null);
        setSelectedRegionId(null);
      }
      if (presetUpstreamProvider !== undefined) {
        setPresetUpstreamProvider(undefined);
      }
      const respelled = respellBaseUrl(activeBaseUrl, baseApi, nextApi);
      const nextUrls: DraftUrls = {
        chat: nextApi === "chat" ? respelled : baseApi === "chat" ? "" : chatBaseUrl,
        responses:
          nextApi === "responses" ? respelled : baseApi === "responses" ? "" : responsesBaseUrl,
        anthropic:
          nextApi === "anthropic" ? respelled : baseApi === "anthropic" ? "" : anthropicBaseUrl,
        models: modelsUrl,
      };
      reconcileDraftKeysForUrls(nextUrls, {
        ...(wasPreset ? { nextPresetPlan: MANUAL_PRESET_PLAN, presetOrPlanSwitched: true } : {}),
        upstreamProvider: undefined,
      });
      reconcileModelsForUrls(nextUrls, { clearPresets: wasPreset });
      setChatBaseUrl(nextUrls.chat);
      setResponsesBaseUrl(nextUrls.responses);
      setAnthropicBaseUrl(nextUrls.anthropic);
    }
    setBaseApi(nextApi);
  };

  // Merge catalog entries + discovered upstream models + manual models into a unified view
  const mergedModels: DraftModel[] = useMemo(() => {
    const map = new Map<string, DraftModel>();

    for (const entry of catalogQuery.data ?? []) {
      map.set(entry.backend_model, {
        id: entry.backend_model,
        displayName: entry.display_name || undefined,
        contextTokens: entry.context_tokens ?? undefined,
        protocols: protocolOverrides[entry.backend_model] ?? (entry.protocols as Protocol[]),
        selected: selectedOverrides[entry.backend_model] ?? entry.enabled,
        existingEntry: entry,
      });
    }
    for (const m of presetModels) {
      if (!map.has(m.id)) {
        map.set(m.id, {
          id: m.id,
          protocols: protocolOverrides[m.id] ?? m.protocols,
          selected: selectedOverrides[m.id] ?? m.defaultSelected,
        });
      }
    }
    for (const m of discoveredModels) {
      const existing = map.get(m.id);
      if (existing) {
        if (!existing.contextTokens && m.context_tokens) existing.contextTokens = m.context_tokens;
        if (!existing.displayName && m.display_name) existing.displayName = m.display_name;
      } else {
        map.set(m.id, {
          id: m.id,
          displayName: m.display_name || undefined,
          contextTokens: m.context_tokens ?? undefined,
          // Preserve the protocol that discovered this model so switching tabs never mutates its saved protocol (D-125).
          protocols: protocolOverrides[m.id] ?? [m.discoveredProtocol],
          selected: selectedOverrides[m.id] ?? false,
        });
      }
    }
    for (const m of manualModels) {
      const existing = map.get(m.id);
      if (existing) {
        existing.selected = selectedOverrides[m.id] ?? true;
        if (protocolOverrides[m.id]) existing.protocols = protocolOverrides[m.id]!;
      } else {
        map.set(m.id, {
          id: m.id,
          displayName: m.displayName,
          contextTokens: m.contextTokens,
          protocols: protocolOverrides[m.id] ?? m.protocols,
          selected: selectedOverrides[m.id] ?? true,
        });
      }
    }
    return [...map.values()];
  }, [
    catalogQuery.data,
    presetModels,
    discoveredModels,
    manualModels,
    selectedOverrides,
    protocolOverrides,
  ]);

  const selectedModels = useMemo(() => mergedModels.filter((m) => m.selected), [mergedModels]);

  const filteredModels = useMemo(() => {
    let list = mergedModels;
    if (modelTab === "selected") {
      list = list.filter((m) => m.selected);
    } else if (modelTab === "latest") {
      list = latestPerFamily(list, (m) => m.id);
    }
    const q = modelFilter.trim().toLowerCase();
    if (q) {
      list = list.filter(
        (m) =>
          m.id.toLowerCase().includes(q) || (m.displayName?.toLowerCase().includes(q) ?? false),
      );
    }
    return list;
  }, [mergedModels, modelTab, modelFilter]);

  const familyGroups = useMemo(
    () => groupByModelFamily(filteredModels, (m) => m.id),
    [filteredModels],
  );

  // First transient API key for pre-save probe / fetch
  const firstDraftKey = useMemo(
    () => draftAccounts.map((a) => a.apiKey.trim()).find(Boolean) ?? "",
    [draftAccounts],
  );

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

  // Protocol detect mutation (epoch-guarded so stale responses from a prior preset never overwrite current state)
  const officialUpstreamForDefaults: GatewayPreset["upstream_provider"] | undefined = editing
    ? !initialAnyBaseUrl
      ? ((initial.upstream_provider || undefined) as GatewayPreset["upstream_provider"] | undefined)
      : undefined
    : presetUpstreamProvider;

  const detectMutation = useMutation({
    mutationFn: ({ perModel }: { perModel: boolean; sig: string; epoch: number }) => {
      const fallbackProbeModel = !fetchModels
        ? (selectedModels[0]?.id ?? presetModels[0]?.id)
        : undefined;
      const rawTarget = effectiveFetchProtocol(baseApi, currentDraftUrls());
      const officialFallback = !rawTarget.baseUrl
        ? officialProbeFallback(officialUpstreamForDefaults, rawTarget.protocol)
        : null;
      const probeTarget = officialFallback ?? rawTarget;
      const probeBaseUrl = rawTarget.baseUrl || (!editing ? (officialFallback?.baseUrl ?? "") : "");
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
          model: probeModel.trim() || fallbackProbeModel || undefined,
          models: perModel ? selectedModels.slice(0, 12).map((m) => m.id) : undefined,
          per_model: perModel || undefined,
          fetch_models: fetchModels,
        },
      });
    },
    onSuccess: (res, vars) => {
      if (vars.epoch !== contextEpochRef.current) return;
      setProbeError(null);
      setProbeResult(res);
      setProbeResultSig(vars.sig);
    },
    onError: (err, vars) => {
      if (vars.epoch !== contextEpochRef.current) return;
      setProbeError(err);
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: gatewayErrorMessage(err, "providerTest"),
        description: id ? `request_id: ${id}` : undefined,
      });
    },
  });

  // Fetch upstream models mutation (pre-save or post-save; epoch-guarded and tagged with discovery protocol/endpoint)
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
      if (vars.epoch !== contextEpochRef.current) return;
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
      if (vars.epoch !== contextEpochRef.current) return;
      setFetchError(err);
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: gatewayErrorMessage(err, "upstreamModels"),
        description: id ? `request_id: ${id}` : undefined,
      });
    },
  });

  // Apply detected protocol URLs + per-model supported protocols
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
    // Apply per-model supported protocols from model_matrix, or group single-probe successes strictly by each result's own model.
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

  // Inline existing account mutations (edit mode)
  const addExistingAccount = useApiMutation({
    mutationFn: async () => {
      if (!initial) return;
      const keys = parseBulkApiKeys(newAccKey);
      if (keys.length === 0) throw new Error(t("modelGateway:validation.apiKey"));
      if (keys.length > MAX_BULK_KEYS) {
        throw new Error(t("modelGateway:providerEditor.maxBulkKeys", { max: MAX_BULK_KEYS }));
      }
      // Pre-validate every key and limit before sending any request so bad input never partially commits.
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
      // Prune stale pending entries no longer in the input, and record multi-key batches.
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
      // Lock labels and Idempotency-Keys for the entire batch BEFORE the first write so retrying after
      // a lost response (before or after accountsQuery refreshes) never collides labels across remaining keys.
      // Seed reservedLabels with actual saved account labels and any label confirmed occupied by 409 so
      // deleting an earlier key or concurrent creation never loops on an occupied label.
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
              // Release ONLY on account_label conflict (never on Idempotency-Key status=pending 409,
              // which MUST keep the original Idempotency-Key so retry replays instead of duplicating).
              knownOccupiedLabelsRef.current.add(attempt.label.trim().toLowerCase());
              pendingKeyAttemptsRef.current.delete(key);
              labelConflict = true;
            }
            throw err;
          }
          pendingKeyAttemptsRef.current.delete(key);
          batchPrefixedKeysRef.current.delete(key);
          created += 1;
          // Drop each committed key immediately so a mid-batch failure leaves only uncommitted keys for safe retry.
          // Join with "," rather than "\n" because HTML <input type="password"> strips newline characters.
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
    mutationFn: ({ accountId, conc, rpm }: { accountId: string; conc: string; rpm: string }) => {
      const limits: { max_concurrency?: number; max_rpm?: number } = {};
      if (conc.trim() !== "") limits.max_concurrency = Number.parseInt(conc, 10);
      if (rpm.trim() !== "") limits.max_rpm = Number.parseInt(rpm, 10);
      return api.modelGateway.updateAccount({
        path: { provider: initial!.id, account: accountId },
        body: { limits },
      });
    },
    invalidate: initial ? [modelGatewayKeys.accounts(tenant, initial.id)] : [],
    success: t("modelGateway:accounts.updated"),
    error: (err) => gatewayErrorMessage(err, "accountSave"),
    onSuccess: () => setEditingLimitsId(null),
  });

  const deleteAccountMutation = useApiMutation({
    mutationFn: (accountId: string) =>
      api.modelGateway.deleteAccount({ path: { provider: initial!.id, account: accountId } }),
    invalidate: initial ? [modelGatewayKeys.accounts(tenant, initial.id)] : [],
    success: t("modelGateway:accounts.deleted"),
    error: (err) => gatewayErrorMessage(err, "accountSave"),
  });

  // Main Save / Create mutation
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
        // Atomic create: provider + draft accounts + selected models
        const accountsPayload = draftAccounts
          .filter((a) => a.apiKey.trim() !== "")
          .map((a, idx) => {
            const key = a.apiKey.trim();
            if (!API_KEY_RE.test(key)) throw new Error(t("modelGateway:validation.apiKeyFormat"));
            const conc =
              a.maxConcurrency.trim() === "" ? undefined : Number.parseInt(a.maxConcurrency, 10);
            const rpm = a.maxRpm.trim() === "" ? undefined : Number.parseInt(a.maxRpm, 10);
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

        const modelsPayload = selectedModels.flatMap((m) => {
          const protocols = routableProtos(m.protocols, true);
          if (protocols.length === 0) return [];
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

        return api.modelGateway.createProvider({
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
            model_sync: modelSync ? "on" : "off",
            auto_disable_missing: autoDisableMissing,
            disable_on_empty_list: autoDisableMissing && disableOnEmptyList,
            notify_email: autoDisableMissing && notifyEmail,
            accounts: accountsPayload.length > 0 ? accountsPayload : undefined,
            models: modelsPayload.length > 0 ? modelsPayload : undefined,
          },
        });
      }

      // Edit existing native provider: only send changed URL fields to preserve in-use conflict guard
      // and avoid overwriting legacy upstream_base_url when endpoints were not edited.
      const sendPerProtocolUrls = !isLegacyUpstreamOnly || urlsTouched;
      const changedStr = (next: string, orig: string | undefined) =>
        next.trim() !== (orig ?? "") ? next.trim() : undefined;

      const updated = await api.modelGateway.updateProvider({
        path: { provider: initial.id },
        body: {
          name: trimmedName,
          status: enabled ? "active" : "disabled",
          // When a legacy upstream_base_url-only provider's URL is edited or cleared, explicitly
          // clear upstream_base_url so clearing the last URL fails validation instead of silently
          // retaining the old legacy address (and replacing it re-synthesizes cleanly on save).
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
          model_sync: modelSync ? "on" : "off",
          auto_disable_missing: autoDisableMissing,
          disable_on_empty_list: autoDisableMissing && disableOnEmptyList,
          notify_email: autoDisableMissing && notifyEmail,
        },
      });

      // Sync catalog model toggles & protocol updates made in the chip grid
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
              // On 409 CONFLICT, verify the server's existing row for this backend_model instead of blindly
              // swallowing it: reconcile enabled/protocols if a concurrent admin created it with different state.
              if (
                typeof err === "object" &&
                err !== null &&
                "code" in err &&
                (err as { code?: unknown }).code === "CONFLICT"
              ) {
                // Persist desired selection/protocols in local override state BEFORE attempting reconciliation
                // so a failed PATCH + catalog refetch never reverts the user's chosen protocols on the next save.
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
    if (!id || !BACKEND_MODEL_RE.test(id)) return;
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
      if (keyBoundOriginsRef.current === null) {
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
      if (keyBoundOriginsRef.current === null) {
        bindDraftKeyDestinations(
          currentDraftUrls(),
          selectedPresetId,
          selectedRegionId,
          presetUpstreamProvider,
        );
      }
    } else if (!nextAccounts.some((a) => a.apiKey.trim() !== "")) {
      keyBoundOriginsRef.current = null;
      keyBoundPresetPlanRef.current = null;
    }
    setDraftAccounts(nextAccounts);
  };

  const handleDuplicateClick = () => {
    if (!initial || !onRequestDuplicate || !catalogReady) return;
    let dupChat = chatBaseUrl;
    let dupResponses = responsesBaseUrl;
    let dupAnthropic = anthropicBaseUrl;
    // When duplicating a legacy upstream_base_url-only provider, convert its base URL via
    // legacyBaseToVersionedUrl across baseApi and every protocol used by selected catalog models
    // so both routability AND exact wire paths (/api -> /api/v1 for Chat/Responses, /api for
    // Anthropic) stay identical after saving in per-protocol versioned mode (v12 P2-4).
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
      // Only carry official upstream_provider when neither the source provider nor the copy
      // has any custom endpoint URLs, preventing clearing a relay URL before clicking Duplicate
      // from restoring an official vendor fallback (v13 P1).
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
        {/* Header: Magpie-style title + host link + top-right enable switch */}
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

        {/* Scrollable Body */}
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

            {/* Name row */}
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

            {/* Base URL & Live Protocol Detection */}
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

                {/* Probe toolbar */}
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

                {/* Probe Results Box */}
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
                          <div className="flex min-w-0 flex-1 items-center gap-3">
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
                          </div>
                          {r.ok ? (
                            <Badge
                              variant="outline"
                              className="border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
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
                                          <span className="text-emerald-600 dark:text-emerald-400">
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

            {/* Accounts / API Keys Section (write-only, masked last4 only) */}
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
                                    <CheckCircle2Icon className="size-4 text-emerald-500" />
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

                            {/* Inline write-only key rotation */}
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

                            {/* Inline limits editor */}
                            {editingLimitsId === acc.id ? (
                              <div className="flex flex-wrap items-center gap-2 pl-6">
                                <Input
                                  type="number"
                                  min={0}
                                  max={1000}
                                  className="h-8 w-32 text-xs"
                                  placeholder={t("modelGateway:accounts.fields.maxConcurrency")}
                                  value={editConcValue}
                                  onChange={(e) => setEditConcValue(e.target.value)}
                                />
                                <Input
                                  type="number"
                                  min={0}
                                  max={10000}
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

                      {/* Inline "+ Add another key" for existing provider */}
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
                        <div
                          key={acc.tempId}
                          className="flex flex-wrap items-center gap-2 px-3 py-2"
                        >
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
                      ))}
                      <button
                        type="button"
                        className="flex w-full items-center gap-2 px-3 py-2 text-xs text-muted-foreground transition-colors hover:bg-muted/40 hover:text-foreground"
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
                    </>
                  )}
                </div>
                <p className="text-xs text-muted-foreground">
                  {t("modelGateway:providerEditor.keyWriteOnlyNote")}
                </p>
              </div>
            </div>

            {/* Models Section: Magpie family-grouped chips */}
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-start sm:gap-4">
              <Label className="text-muted-foreground sm:pt-2">
                {t("modelGateway:providerEditor.modelsTitle")}
              </Label>
              <div className="flex flex-col gap-3">
                {/* Filter tabs + selected count */}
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

                {/* Search + select all / none */}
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

                {/* Family-grouped model chips */}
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
                              return (
                                <button
                                  key={m.id}
                                  type="button"
                                  aria-pressed={m.selected}
                                  onClick={() =>
                                    setSelectedOverrides((prev) => ({
                                      ...prev,
                                      [m.id]: !m.selected,
                                    }))
                                  }
                                  className={cn(
                                    "inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs transition-colors",
                                    m.selected
                                      ? "border-primary/60 bg-primary/10 font-medium text-foreground"
                                      : "border-border bg-background/70 text-muted-foreground hover:border-foreground/30 hover:text-foreground",
                                  )}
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
                                  {m.protocols.length > 1 ||
                                  protocolOverrides[m.id] ||
                                  m.protocols[0] !== baseApi ? (
                                    <span className="text-[10px] text-muted-foreground">
                                      {m.protocols.map(protoShortTag).join("/")}
                                    </span>
                                  ) : null}
                                </button>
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

                {/* Manual model add + Fetch models toolbar */}
                <div className="flex flex-wrap items-center gap-2">
                  <Input
                    className="h-8 min-w-44 flex-1 font-mono text-xs"
                    value={manualModelInput}
                    onChange={(e) => setManualModelInput(e.target.value)}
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
                      const rawTarget = effectiveFetchProtocol(baseApi, currentDraftUrls());
                      const officialFallback = !rawTarget.baseUrl
                        ? officialProbeFallback(officialUpstreamForDefaults, rawTarget.protocol)
                        : null;
                      const target = officialFallback ?? rawTarget;
                      fetchModelsMutation.mutate({
                        epoch: contextEpochRef.current,
                        protocol: target.protocol,
                        baseUrl:
                          rawTarget.baseUrl || (!editing ? (officialFallback?.baseUrl ?? "") : ""),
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

                {/* Fetch models checkbox + honest route-group-only notice */}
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
                </div>

                {/* Collapsible Advanced > */}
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
                        />
                      </div>

                      <EffortRoundingField value={effortRounding} onChange={setEffortRounding} />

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

                {/* Collapsible More Endpoints v */}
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
                            invalidateAsyncProbes();
                            const wasPreset = Boolean(selectedPresetId);
                            if (selectedPresetId) {
                              setSelectedPresetId(null);
                              setSelectedRegionId(null);
                            }
                            // Only clear presetUpstreamProvider when inference endpoints are already
                            // explicitly configured; editing models_url on an official duplicate with
                            // default inference endpoints must keep its official upstream_provider (v14 P2-2).
                            const hasInferenceUrl = Boolean(
                              chatBaseUrl.trim() ||
                              responsesBaseUrl.trim() ||
                              anthropicBaseUrl.trim(),
                            );
                            const nextUpstreamProvider = hasInferenceUrl
                              ? undefined
                              : presetUpstreamProvider;
                            if (hasInferenceUrl && presetUpstreamProvider !== undefined) {
                              setPresetUpstreamProvider(undefined);
                            }
                            const nextUrls: DraftUrls = {
                              chat: chatBaseUrl,
                              responses: responsesBaseUrl,
                              anthropic: anthropicBaseUrl,
                              models: nextVal,
                            };
                            reconcileDraftKeysForUrls(nextUrls, {
                              ...(wasPreset
                                ? { nextPresetPlan: MANUAL_PRESET_PLAN, presetOrPlanSwitched: true }
                                : {}),
                              upstreamProvider: nextUpstreamProvider,
                              allowPendingVersionPrefix: true,
                            });
                            reconcileModelsForUrls(nextUrls, { clearPresets: wasPreset });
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

        {/* Sticky Footer matching Magpie: Left Remove/Duplicate; Right Close/Save */}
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
              disabled={saveMutation.isPending || addExistingAccount.isPending}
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
    </Sheet>
  );
}
