import type {
  GatewayPreset,
  GatewayPresetRegion,
  GatewayProvider,
  Protocol,
  ProviderAuthHeader,
  UpstreamCloudConfig,
} from "~/features/model-gateway/api";
import { respellBaseUrl } from "~/features/model-gateway/modelFamilies";

export type DraftUrls = {
  chat: string;
  responses: string;
  anthropic: string;
  gemini: string;
  models: string;
};

export type DraftKeyBinding = {
  origins: Set<string> | null;
  presetPlan: string | null;
};

export type ProviderDraftState = {
  editing: boolean;
  baseApi: Protocol;
  urls: DraftUrls;
  selectedPresetId: string | null;
  selectedRegionId: string | null;
  upstreamProvider: GatewayPreset["upstream_provider"] | undefined;
  hasDraftKey: boolean;
  keyBinding: DraftKeyBinding;
  contextEpoch: number;
};

export const MANUAL_PRESET_PLAN = "__manual__";

export const EMPTY_KEY_BINDING: DraftKeyBinding = { origins: null, presetPlan: null };

export function presetPlanKey(presetId: string | null, regionId: string | null): string {
  return presetId ? `${presetId}:${regionId ?? ""}` : MANUAL_PRESET_PLAN;
}

export function urlDestinationKey(raw: string, allowPendingVersionPrefix = false): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const u = new URL(trimmed);
    if (u.protocol !== "http:" && u.protocol !== "https:") return null;
    // Strip trailing version segments so sibling paths share a key while distinct plan prefixes (/api/coding vs /api) wipe draft keys.
    // Allow partial version prefixes (/v, /v1b…) while typing; strict reconciliation runs on blur and before actions.
    const versionRe = allowPendingVersionPrefix
      ? /\/v(?:\d+(?:b(?:e(?:t(?:a)?)?)?)?)?$/i
      : /\/v\d+(?:beta)?$/i;
    const cleanPath = u.pathname.replace(/\/+$/, "").replace(versionRe, "");
    return `${u.origin}${cleanPath}`;
  } catch {
    return null;
  }
}

export function officialDestinationUrls(
  upstreamProvider: GatewayPreset["upstream_provider"] | undefined,
): string[] {
  if (upstreamProvider === "anthropic") return ["https://api.anthropic.com"];
  if (upstreamProvider === "openai") return ["https://api.openai.com/v1"];
  if (upstreamProvider === "gemini") {
    return [
      "https://generativelanguage.googleapis.com",
      "https://generativelanguage.googleapis.com/v1beta/openai",
    ];
  }
  return [];
}

export function officialProbeFallback(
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
    if (preferred === "gemini") {
      return {
        protocol: "gemini",
        baseUrl: "https://generativelanguage.googleapis.com",
      };
    }
    return {
      protocol: "chat",
      baseUrl: "https://generativelanguage.googleapis.com/v1beta/openai",
    };
  }
  return null;
}

export function configuredProtocolsForUrls(urls: DraftUrls): Protocol[] {
  const out: Protocol[] = [];
  if (urls.chat.trim()) out.push("chat");
  if (urls.responses.trim()) out.push("responses");
  if (urls.anthropic.trim()) out.push("anthropic");
  if (urls.gemini.trim()) out.push("gemini");
  return out;
}

// Official Gemini without custom URLs resolves native Gemini and OpenAI Chat.
export function effectiveConfiguredProtocols(
  urls: DraftUrls,
  upstreamProvider?: GatewayPreset["upstream_provider"],
): Protocol[] {
  const explicit = configuredProtocolsForUrls(urls);
  if (explicit.length > 0) return explicit;
  if (upstreamProvider === "gemini") return ["gemini", "chat"];
  return [];
}

export function protocolUrlFromDraft(urls: DraftUrls, proto: Protocol): string {
  if (proto === "chat") return urls.chat.trim();
  if (proto === "responses") return urls.responses.trim();
  if (proto === "gemini") return urls.gemini.trim();
  return urls.anthropic.trim();
}

// Match Gateway fetchTransientModels fallback order so discovered models keep their actual fetch protocol.
export function effectiveFetchProtocol(
  preferred: Protocol,
  urls: DraftUrls,
): { protocol: Protocol; baseUrl: string } {
  const order: Protocol[] =
    preferred === "anthropic"
      ? ["anthropic", "chat", "responses", "gemini"]
      : preferred === "responses"
        ? ["responses", "chat", "anthropic", "gemini"]
        : preferred === "gemini"
          ? ["gemini", "chat", "responses", "anthropic"]
          : ["chat", "responses", "anthropic", "gemini"];
  for (const proto of order) {
    const u = protocolUrlFromDraft(urls, proto);
    if (u) return { protocol: proto, baseUrl: u };
  }
  return { protocol: preferred, baseUrl: "" };
}

export function resolveProbeTarget(
  preferred: Protocol,
  urls: DraftUrls,
  officialUpstream?: GatewayPreset["upstream_provider"],
): { protocol: Protocol; baseUrl: string; usedOfficialFallback: boolean } {
  const raw = effectiveFetchProtocol(preferred, urls);
  if (raw.baseUrl) {
    return { ...raw, usedOfficialFallback: false };
  }
  const fallback = officialProbeFallback(officialUpstream, raw.protocol);
  if (fallback) {
    return { ...fallback, usedOfficialFallback: true };
  }
  return { ...raw, usedOfficialFallback: false };
}

export function effectiveDestinationOrigins(
  urls: DraftUrls,
  upstreamProvider?: GatewayPreset["upstream_provider"],
  allowPendingVersionPrefix = false,
): Set<string> {
  const out = new Set<string>();
  const hasProtoUrl = Boolean(
    urls.chat.trim() || urls.responses.trim() || urls.anthropic.trim() || urls.gemini.trim(),
  );
  for (const raw of [urls.chat, urls.responses, urls.anthropic, urls.gemini, urls.models]) {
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

export function originSetsEqual(a: Set<string>, b: Set<string>): boolean {
  if (a.size !== b.size) return false;
  for (const v of a) {
    if (!b.has(v)) return false;
  }
  return true;
}

export function bindDraftKeyBinding(
  current: DraftKeyBinding,
  urls: DraftUrls,
  presetId: string | null,
  regionId: string | null,
  upstreamProvider?: GatewayPreset["upstream_provider"],
): DraftKeyBinding {
  const origins = effectiveDestinationOrigins(urls, upstreamProvider);
  if (origins.size === 0 && !presetId) return current;
  return {
    origins: origins.size > 0 ? origins : current.origins,
    presetPlan: presetPlanKey(presetId, regionId),
  };
}

export function reconcileDraftKeyBinding(
  current: DraftKeyBinding,
  hasDraftKey: boolean,
  nextUrls: DraftUrls,
  opts?: {
    nextPresetPlan?: string | null;
    presetOrPlanSwitched?: boolean;
    upstreamProvider?: GatewayPreset["upstream_provider"];
    allowPendingVersionPrefix?: boolean;
  },
): { binding: DraftKeyBinding; shouldClearKeys: boolean } {
  if (!hasDraftKey) {
    return { binding: EMPTY_KEY_BINDING, shouldClearKeys: false };
  }
  const nextOrigins = effectiveDestinationOrigins(
    nextUrls,
    opts?.upstreamProvider,
    opts?.allowPendingVersionPrefix ?? false,
  );
  const planChanged =
    opts?.presetOrPlanSwitched === true &&
    opts.nextPresetPlan !== undefined &&
    current.presetPlan !== null &&
    opts.nextPresetPlan !== current.presetPlan;
  const originsChanged =
    current.origins !== null &&
    nextOrigins.size > 0 &&
    !originSetsEqual(nextOrigins, current.origins);
  if (planChanged || originsChanged) {
    return { binding: EMPTY_KEY_BINDING, shouldClearKeys: true };
  }
  if (
    current.origins === null &&
    current.presetPlan === null &&
    opts?.nextPresetPlan !== undefined &&
    nextOrigins.size > 0
  ) {
    return {
      binding: { origins: nextOrigins, presetPlan: opts.nextPresetPlan },
      shouldClearKeys: false,
    };
  }
  return { binding: current, shouldClearKeys: false };
}

export function isCurrentAsyncEpoch(requestEpoch: number, currentEpoch: number): boolean {
  return requestEpoch === currentEpoch;
}

export function transitionSetDraftKey(
  state: ProviderDraftState,
  hasNonEmptyKey: boolean,
): ProviderDraftState {
  const nextEpoch = state.contextEpoch + 1;
  if (state.editing) {
    return { ...state, hasDraftKey: hasNonEmptyKey, contextEpoch: nextEpoch };
  }
  const keyBinding = hasNonEmptyKey
    ? state.keyBinding.origins === null
      ? bindDraftKeyBinding(
          state.keyBinding,
          state.urls,
          state.selectedPresetId,
          state.selectedRegionId,
          state.upstreamProvider,
        )
      : state.keyBinding
    : EMPTY_KEY_BINDING;
  return { ...state, hasDraftKey: hasNonEmptyKey, keyBinding, contextEpoch: nextEpoch };
}

export function isCloudUpstreamProvider(
  up: GatewayPreset["upstream_provider"] | string | undefined,
): up is "bedrock" | "vertex" | "azure" {
  return up === "bedrock" || up === "vertex" || up === "azure";
}

type DraftUrlKey = keyof DraftUrls;

const ALL_DRAFT_URL_KEYS: readonly DraftUrlKey[] = [
  "chat",
  "responses",
  "anthropic",
  "gemini",
  "models",
];

type ParsedHttpUrl = {
  origin: string;
  cleanPath: string;
  rootPath: string;
  exact: string;
  root: string;
  search: string;
  hash: string;
};

const TRAILING_VERSION_RE = /\/v\d+(?:(?:alpha|beta)\d*)?$/i;
const LEADING_VERSION_SEG_RE = /^\/v\d+(?:(?:alpha|beta)\d*)?(?:\/|$)/i;

const DOTTED_QUAD_IPV4_RE = /^(?:\d{1,3}\.){3}\d{1,3}$/;
const NUMERIC_SHORTHAND_HOST_RE = /^(?:\d+|0x[0-9a-f]+)(?:\.(?:\d+|0x[0-9a-f]+))*$/i;

function extractRawHost(trimmed: string): string | null {
  if (/[\t\r\n]/.test(trimmed)) return null;
  // WHATWG URL treats "\" as an authority terminator for http/https just like "/", "?", and "#".
  const m = /^https?:\/\/([^/?#\\]+)/i.exec(trimmed);
  if (!m?.[1]) return null;
  let authority = m[1];
  const atIdx = authority.lastIndexOf("@");
  if (atIdx >= 0) authority = authority.slice(atIdx + 1);
  if (authority.startsWith("[")) {
    const end = authority.indexOf("]");
    return end > 0 ? authority.slice(0, end + 1) : null;
  }
  const colonIdx = authority.indexOf(":");
  return colonIdx >= 0 ? authority.slice(0, colonIdx) : authority;
}

function isCompleteSyncHostname(rawHost: string, u: URL): boolean {
  const raw = rawHost.toLowerCase();
  const host = u.hostname.toLowerCase();
  if (!raw || !host || raw === "." || raw.startsWith(".") || raw.endsWith(".")) {
    return false;
  }
  if (host.startsWith("[")) return true;
  if (DOTTED_QUAD_IPV4_RE.test(host) || NUMERIC_SHORTHAND_HOST_RE.test(raw)) {
    // Whenever URL() parses the authority as IPv4 (including hex/percent-encoded/numeric shorthand like
    // "https://192", "https://192.0x", or "https://192.0.%32"), require verbatim 4-octet dotted-quad input.
    return DOTTED_QUAD_IPV4_RE.test(raw) && raw === host;
  }
  // Reject bare single-label typing prefixes like "https://a" (no dot, no explicit port, not localhost/IPv6)
  // so blurring or cascading mid-backspace never rewrites siblings or corrupts syncBaseline.
  return raw.includes(".") || raw === "localhost" || u.port !== "";
}

function parseHttpUrl(raw: string): ParsedHttpUrl | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const rawHost = extractRawHost(trimmed);
  if (!rawHost) return null;
  try {
    const u = new URL(trimmed);
    if (u.protocol !== "http:" && u.protocol !== "https:") return null;
    if (!isCompleteSyncHostname(rawHost, u)) {
      return null;
    }
    const cleanPath = u.pathname.replace(/\/+$/, "");
    const rootPath = cleanPath.replace(TRAILING_VERSION_RE, "");
    return {
      origin: u.origin,
      cleanPath,
      rootPath,
      exact: `${u.origin}${cleanPath}`,
      root: `${u.origin}${rootPath}`,
      search: u.search,
      hash: u.hash,
    };
  } catch {
    return null;
  }
}

export function isValidBaseSyncUrl(raw: string): boolean {
  return parseHttpUrl(raw) !== null;
}

function isRootPreferredEndpoint(kind: DraftUrlKey): boolean {
  return kind === "anthropic" || kind === "gemini";
}

function rewriteDependentUrl(
  siblingRaw: string,
  oldBase: ParsedHttpUrl,
  newBase: ParsedHttpUrl,
  baseApi: Protocol,
  targetKind: DraftUrlKey,
): string {
  const sib = parseHttpUrl(siblingRaw);
  if (!sib) return siblingRaw;
  const tail = `${sib.search}${sib.hash}`;

  // 1. Sibling matched the old Base URL exactly (e.g. responses === chat, or Azure/Bedrock same URL).
  if (sib.exact === oldBase.exact) {
    if (
      !isRootPreferredEndpoint(baseApi) &&
      isRootPreferredEndpoint(targetKind) &&
      oldBase.exact === oldBase.root
    ) {
      return `${newBase.root}${tail}`;
    }
    return `${newBase.exact}${tail}`;
  }

  // 2. Sibling is a sub-path under oldBase.exact (e.g. models = <oldBase>/models, or chat = <oldAnthropic>/v1).
  if (sib.exact.startsWith(`${oldBase.exact}/`)) {
    const rest = sib.exact.slice(oldBase.exact.length);
    const prefix =
      newBase.exact !== newBase.root && LEADING_VERSION_SEG_RE.test(rest)
        ? newBase.root
        : newBase.exact;
    return `${prefix}${rest}${tail}`;
  }

  // 3. Sibling matched oldBase.root or is a sub-path under oldBase.root (e.g. anthropic = https://a.com or /anthropic, gemini = /v1beta).
  if (sib.exact === oldBase.root) {
    return `${newBase.root}${tail}`;
  }
  if (sib.exact.startsWith(`${oldBase.root}/`)) {
    const rest = sib.exact.slice(oldBase.root.length);
    return `${newBase.root}${rest}${tail}`;
  }

  // 4. Same origin as oldBase with a different top-level path (e.g. DashScope /compatible-mode/v1 vs /apps/anthropic).
  if (sib.origin === oldBase.origin) {
    let addedPrefix = "";
    if (
      oldBase.cleanPath !== "" &&
      newBase.cleanPath.endsWith(oldBase.cleanPath) &&
      newBase.cleanPath.length > oldBase.cleanPath.length
    ) {
      const candidate = newBase.cleanPath.slice(
        0,
        newBase.cleanPath.length - oldBase.cleanPath.length,
      );
      if (candidate.startsWith("/") && !candidate.endsWith("/")) {
        addedPrefix = candidate;
      }
    }
    return `${newBase.origin}${addedPrefix}${sib.cleanPath}${tail}`;
  }

  // 5. Sibling had a different origin (e.g. stale endpoint left from an earlier edit).
  if (newBase.root !== oldBase.root) {
    const hasNewRootPrefix =
      newBase.rootPath !== "" &&
      (sib.cleanPath === newBase.rootPath || sib.cleanPath.startsWith(`${newBase.rootPath}/`));
    const base = hasNewRootPrefix ? newBase.origin : newBase.root;
    return `${base}${sib.cleanPath}${tail}`;
  }
  return siblingRaw;
}

export function cascadeUrlsFromBaseChange(
  currentUrls: DraftUrls,
  syncBaseline: DraftUrls,
  baseApi: Protocol,
  nextVal: string,
): DraftUrls {
  const oldBase = parseHttpUrl(syncBaseline[baseApi]);
  if (!oldBase) {
    return { ...currentUrls, [baseApi]: nextVal };
  }
  const newBase = parseHttpUrl(nextVal);
  if (!newBase) {
    // Base URL cleared or incomplete mid-edit (e.g. char-by-char backspace to "https://" or ""):
    // restore sibling URLs from syncBaseline so intermediate partial hostnames like "https://a" never stick.
    return { ...syncBaseline, [baseApi]: nextVal };
  }
  const nextUrls: DraftUrls = { ...currentUrls, [baseApi]: nextVal };
  for (const key of ALL_DRAFT_URL_KEYS) {
    if (key === baseApi) continue;
    const baseSibling = syncBaseline[key];
    if (!baseSibling.trim()) continue;
    nextUrls[key] = rewriteDependentUrl(baseSibling, oldBase, newBase, baseApi, key);
  }
  return nextUrls;
}

export function transitionProtocolUrl(
  state: ProviderDraftState,
  proto: Protocol,
  val: string,
  opts?: { syncBaseline?: DraftUrls },
): { state: ProviderDraftState; wasPreset: boolean; clearedKeys: boolean } {
  const wasPreset = Boolean(state.selectedPresetId);
  const nextUrls: DraftUrls = opts?.syncBaseline
    ? cascadeUrlsFromBaseChange(state.urls, opts.syncBaseline, proto, val)
    : {
        ...state.urls,
        [proto]: val,
      };
  // Preserve enterprise cloud upstream_provider (bedrock/vertex/azure) when editing custom/placeholder endpoints
  // (e.g. replacing Azure's https://my-resource.openai.azure.com); clear official providers so removing URLs never falls back.
  const nextUpstreamProvider = isCloudUpstreamProvider(state.upstreamProvider)
    ? state.upstreamProvider
    : undefined;
  const { binding, shouldClearKeys } = state.editing
    ? { binding: state.keyBinding, shouldClearKeys: false }
    : reconcileDraftKeyBinding(state.keyBinding, state.hasDraftKey, nextUrls, {
        ...(wasPreset ? { nextPresetPlan: MANUAL_PRESET_PLAN, presetOrPlanSwitched: true } : {}),
        upstreamProvider: nextUpstreamProvider,
        allowPendingVersionPrefix: true,
      });
  return {
    wasPreset,
    clearedKeys: shouldClearKeys,
    state: {
      ...state,
      urls: nextUrls,
      selectedPresetId: null,
      selectedRegionId: null,
      upstreamProvider: nextUpstreamProvider,
      hasDraftKey: shouldClearKeys ? false : state.hasDraftKey,
      keyBinding: binding,
      contextEpoch: state.contextEpoch + 1,
    },
  };
}

export function transitionModelsUrl(
  state: ProviderDraftState,
  nextVal: string,
): { state: ProviderDraftState; wasPreset: boolean; clearedKeys: boolean } {
  const wasPreset = Boolean(state.selectedPresetId);
  const hasInferenceUrl = Boolean(
    state.urls.chat.trim() ||
    state.urls.responses.trim() ||
    state.urls.anthropic.trim() ||
    state.urls.gemini.trim(),
  );
  // Keep cloud upstream_provider always, and keep official upstream_provider when inference endpoints remain default.
  const nextUpstreamProvider = isCloudUpstreamProvider(state.upstreamProvider)
    ? state.upstreamProvider
    : hasInferenceUrl
      ? undefined
      : state.upstreamProvider;
  const nextUrls: DraftUrls = { ...state.urls, models: nextVal };
  const { binding, shouldClearKeys } = state.editing
    ? { binding: state.keyBinding, shouldClearKeys: false }
    : reconcileDraftKeyBinding(state.keyBinding, state.hasDraftKey, nextUrls, {
        ...(wasPreset ? { nextPresetPlan: MANUAL_PRESET_PLAN, presetOrPlanSwitched: true } : {}),
        upstreamProvider: nextUpstreamProvider,
        allowPendingVersionPrefix: true,
      });
  return {
    wasPreset,
    clearedKeys: shouldClearKeys,
    state: {
      ...state,
      urls: nextUrls,
      selectedPresetId: null,
      selectedRegionId: null,
      upstreamProvider: nextUpstreamProvider,
      hasDraftKey: shouldClearKeys ? false : state.hasDraftKey,
      keyBinding: binding,
      contextEpoch: state.contextEpoch + 1,
    },
  };
}

export function transitionSelectPreset(
  state: ProviderDraftState,
  preset: GatewayPreset,
  region: GatewayPresetRegion | null,
): {
  changed: boolean;
  clearedKeys: boolean;
  state: ProviderDraftState;
  authHeader: ProviderAuthHeader;
  fetchModels: boolean;
  recommendedModels: string[];
  configuredProtos: Protocol[];
} {
  const switchingPreset = state.selectedPresetId !== preset.id;
  const nextRegionId = region?.id ?? null;
  const authHeader = (
    region ? (region.auth_header ?? preset.auth_header ?? "") : (preset.auth_header ?? "")
  ) as ProviderAuthHeader;
  const fetchModels = region ? region.fetch_models : preset.fetch_models;
  const recommendedModels = region
    ? (region.recommended_models ?? [])
    : (preset.recommended_models ?? []);

  if (!switchingPreset && state.selectedRegionId === nextRegionId) {
    return {
      changed: false,
      clearedKeys: false,
      state,
      authHeader,
      fetchModels,
      recommendedModels,
      configuredProtos: configuredProtocolsForUrls(state.urls),
    };
  }

  const nextUrls: DraftUrls = {
    chat: region ? (region.chat_base_url ?? "") : (preset.chat_base_url ?? ""),
    responses: region ? (region.responses_base_url ?? "") : (preset.responses_base_url ?? ""),
    anthropic: region ? (region.anthropic_base_url ?? "") : (preset.anthropic_base_url ?? ""),
    gemini: region ? (region.gemini_base_url ?? "") : (preset.gemini_base_url ?? ""),
    models: region ? (region.models_url ?? "") : (preset.models_url ?? ""),
  };
  const nextPresetPlan = presetPlanKey(preset.id, nextRegionId);
  const destinationChanged =
    switchingPreset ||
    state.selectedRegionId !== nextRegionId ||
    nextUrls.chat !== state.urls.chat ||
    nextUrls.responses !== state.urls.responses ||
    nextUrls.anthropic !== state.urls.anthropic ||
    nextUrls.gemini !== state.urls.gemini ||
    nextUrls.models !== state.urls.models;

  const { binding, shouldClearKeys } = state.editing
    ? { binding: state.keyBinding, shouldClearKeys: false }
    : reconcileDraftKeyBinding(state.keyBinding, state.hasDraftKey, nextUrls, {
        nextPresetPlan,
        presetOrPlanSwitched: destinationChanged,
        upstreamProvider: preset.upstream_provider,
      });

  const configuredProtos = configuredProtocolsForUrls(nextUrls);
  const nextBaseApi: Protocol =
    (preset.base_api === "chat" && nextUrls.chat) ||
    (preset.base_api === "responses" && nextUrls.responses) ||
    (preset.base_api === "anthropic" && nextUrls.anthropic) ||
    (preset.base_api === "gemini" && nextUrls.gemini)
      ? preset.base_api
      : (configuredProtos[0] ?? "chat");

  return {
    changed: true,
    clearedKeys: shouldClearKeys,
    authHeader,
    fetchModels,
    recommendedModels,
    configuredProtos,
    state: {
      ...state,
      baseApi: nextBaseApi,
      urls: nextUrls,
      selectedPresetId: preset.id,
      selectedRegionId: nextRegionId,
      upstreamProvider: preset.upstream_provider,
      hasDraftKey: shouldClearKeys ? false : state.hasDraftKey,
      keyBinding: binding,
      contextEpoch: state.contextEpoch + 1,
    },
  };
}

export function transitionClearPreset(state: ProviderDraftState): {
  state: ProviderDraftState;
  clearedKeys: boolean;
} {
  const { binding, shouldClearKeys } = state.editing
    ? { binding: state.keyBinding, shouldClearKeys: false }
    : reconcileDraftKeyBinding(state.keyBinding, state.hasDraftKey, state.urls, {
        nextPresetPlan: MANUAL_PRESET_PLAN,
        presetOrPlanSwitched: true,
        upstreamProvider: undefined,
      });
  return {
    clearedKeys: shouldClearKeys,
    state: {
      ...state,
      selectedPresetId: null,
      selectedRegionId: null,
      upstreamProvider: undefined,
      hasDraftKey: shouldClearKeys ? false : state.hasDraftKey,
      keyBinding: binding,
      contextEpoch: state.contextEpoch + 1,
    },
  };
}

export function transitionProtocolTab(
  state: ProviderDraftState,
  nextApi: Protocol,
): {
  changed: boolean;
  respelled: boolean;
  wasPreset: boolean;
  clearedKeys: boolean;
  state: ProviderDraftState;
} {
  if (nextApi === state.baseApi) {
    return { changed: false, respelled: false, wasPreset: false, clearedKeys: false, state };
  }
  const activeUrl = state.urls[state.baseApi];
  const targetCurrent = state.urls[nextApi];
  const otherFilledCount = [
    state.urls.chat,
    state.urls.responses,
    state.urls.anthropic,
    state.urls.gemini,
  ].filter((u) => u.trim() !== "").length;
  if (!targetCurrent.trim() && activeUrl.trim() && otherFilledCount === 1) {
    const wasPreset = Boolean(state.selectedPresetId);
    const respelledUrl = respellBaseUrl(activeUrl, state.baseApi, nextApi);
    const nextUrls: DraftUrls = {
      chat: nextApi === "chat" ? respelledUrl : state.baseApi === "chat" ? "" : state.urls.chat,
      responses:
        nextApi === "responses"
          ? respelledUrl
          : state.baseApi === "responses"
            ? ""
            : state.urls.responses,
      anthropic:
        nextApi === "anthropic"
          ? respelledUrl
          : state.baseApi === "anthropic"
            ? ""
            : state.urls.anthropic,
      gemini:
        nextApi === "gemini" ? respelledUrl : state.baseApi === "gemini" ? "" : state.urls.gemini,
      models: state.urls.models,
    };
    const nextUpstreamProvider = isCloudUpstreamProvider(state.upstreamProvider)
      ? state.upstreamProvider
      : undefined;
    const { binding, shouldClearKeys } = state.editing
      ? { binding: state.keyBinding, shouldClearKeys: false }
      : reconcileDraftKeyBinding(state.keyBinding, state.hasDraftKey, nextUrls, {
          ...(wasPreset ? { nextPresetPlan: MANUAL_PRESET_PLAN, presetOrPlanSwitched: true } : {}),
          upstreamProvider: nextUpstreamProvider,
        });
    return {
      changed: true,
      respelled: true,
      wasPreset,
      clearedKeys: shouldClearKeys,
      state: {
        ...state,
        baseApi: nextApi,
        urls: nextUrls,
        selectedPresetId: null,
        selectedRegionId: null,
        upstreamProvider: nextUpstreamProvider,
        hasDraftKey: shouldClearKeys ? false : state.hasDraftKey,
        keyBinding: binding,
        contextEpoch: state.contextEpoch + 1,
      },
    };
  }
  return {
    changed: true,
    respelled: false,
    wasPreset: false,
    clearedKeys: false,
    state: {
      ...state,
      baseApi: nextApi,
      contextEpoch: state.contextEpoch + 1,
    },
  };
}

export function transitionBlurReconcile(state: ProviderDraftState): {
  state: ProviderDraftState;
  clearedKeys: boolean;
} {
  if (state.editing || !state.hasDraftKey) {
    return { state, clearedKeys: false };
  }
  if (state.keyBinding.origins === null) {
    return {
      clearedKeys: false,
      state: {
        ...state,
        keyBinding: bindDraftKeyBinding(
          state.keyBinding,
          state.urls,
          state.selectedPresetId,
          state.selectedRegionId,
          state.upstreamProvider,
        ),
      },
    };
  }
  const { binding, shouldClearKeys } = reconcileDraftKeyBinding(
    state.keyBinding,
    state.hasDraftKey,
    state.urls,
    { upstreamProvider: state.upstreamProvider },
  );
  return {
    clearedKeys: shouldClearKeys,
    state: {
      ...state,
      hasDraftKey: shouldClearKeys ? false : state.hasDraftKey,
      keyBinding: binding,
    },
  };
}

// D-150: 与后端 domain.CredentialDestinationKey / CatalogDestinationKey 保持一致，
// 用于在编辑态即时提示跨目标改址需要重新提供凭据或临时探测 Key。
export function strictDestinationKey(raw: string, isCatalog = false): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const schemeMatch = /^(https?):\/\/([^/?#]*)(.*)$/i.exec(trimmed);
    if (!schemeMatch) return null;
    const rawRest = schemeMatch[3] ?? "";
    const rawPathOnly = rawRest.split(/[?#]/, 1)[0] ?? "";
    if (/(^|\/)\.\.?(\/|$)/.test(rawPathOnly)) return null;
    if (/%2f/i.test(rawPathOnly)) return null;
    const u = new URL(trimmed);
    if (u.protocol !== "http:" && u.protocol !== "https:") return null;
    if (u.username !== "" || u.password !== "") return null;
    const scheme = u.protocol.slice(0, -1).toLowerCase();
    const host = u.hostname.toLowerCase().replace(/\.+$/, "");
    if (!host) return null;
    const formattedHost = host.includes(":") && !host.startsWith("[") ? `[${host}]` : host;
    const port = u.port;
    const includePort =
      port !== "" &&
      !((scheme === "https" && port === "443") || (scheme === "http" && port === "80"));
    for (const seg of u.pathname.split("/")) {
      if (seg === "." || seg === "..") return null;
    }
    let path = u.pathname.replace(/\/+$/, "");
    if (isCatalog && path.endsWith("/models")) {
      path = path.slice(0, -"/models".length).replace(/\/+$/, "");
    }
    if (path.endsWith("/v1beta")) {
      path = path.slice(0, -"/v1beta".length).replace(/\/+$/, "");
    } else if (path.endsWith("/v1")) {
      path = path.slice(0, -"/v1".length).replace(/\/+$/, "");
    }
    return `${scheme}://${formattedHost}${includePort ? `:${port}` : ""}${path}`;
  } catch {
    return null;
  }
}

export function sameDestination(a: string, b: string, isCatalog = false): boolean {
  const ka = strictDestinationKey(a, isCatalog);
  const kb = strictDestinationKey(b, isCatalog);
  return ka !== null && kb !== null && ka === kb;
}

function cloudOfficialUrls(
  upstreamProvider: string | undefined,
  cfg?: UpstreamCloudConfig,
): string[] {
  if (upstreamProvider === "bedrock" && cfg?.aws_region) {
    return cfg.aws_api_mode === "mantle"
      ? [`https://bedrock-mantle.${cfg.aws_region}.api.aws`]
      : [`https://bedrock-runtime.${cfg.aws_region}.amazonaws.com`];
  }
  if (upstreamProvider === "vertex" && (cfg?.gcp_location || cfg?.gcp_auth_mode === "api_key")) {
    const loc = (cfg.gcp_location?.trim() || "global").toLowerCase();
    const host =
      loc === "global"
        ? "aiplatform.googleapis.com"
        : loc === "us" || loc === "eu"
          ? `aiplatform.${loc}.rep.googleapis.com`
          : `${loc}-aiplatform.googleapis.com`;
    return [`https://${host}`];
  }
  return [];
}

function destinationKeysForNativeSpec(spec: {
  upstreamProvider?: string;
  upstreamConfig?: UpstreamCloudConfig;
  upstreamBaseUrl?: string;
  chatBaseUrl?: string;
  responsesBaseUrl?: string;
  anthropicBaseUrl?: string;
  geminiBaseUrl?: string;
  modelsUrl?: string;
}): Set<string> | null {
  const up = spec.upstreamProvider ?? "";
  if (up === "magpie_plugin") {
    const pid = spec.upstreamConfig?.plugin_id?.trim();
    const pspec = spec.upstreamConfig?.plugin_spec?.trim();
    const out = new Set<string>();
    if (pid) out.add(`magpie-plugin:${pid}`);
    else if (pspec) out.add(`magpie-plugin-spec:${pspec}`);
    else return null;
    const sentinel = "https://magpie-plugin.invalid";
    const rawProtoUrls = [
      spec.chatBaseUrl?.trim() ?? "",
      spec.responsesBaseUrl?.trim() ?? "",
      spec.anthropicBaseUrl?.trim() ?? "",
      spec.geminiBaseUrl?.trim() ?? "",
    ].filter(Boolean);
    const candidates = (
      rawProtoUrls.length > 0
        ? rawProtoUrls
        : spec.upstreamBaseUrl?.trim()
          ? [spec.upstreamBaseUrl.trim()]
          : []
    ).filter((u) => u !== sentinel);
    for (const raw of candidates) {
      const k = strictDestinationKey(raw, false);
      if (!k) return null;
      out.add(k);
    }
    const modelsRaw = spec.modelsUrl?.trim() ?? "";
    if (modelsRaw && modelsRaw !== sentinel) {
      const mk = strictDestinationKey(modelsRaw, true);
      if (!mk) return null;
      out.add(mk);
    }
    return out;
  }
  if (up === "chatgpt" || up === "copilot") {
    return new Set([`subscription:${up}`]);
  }
  const suffix =
    up === "vertex" && spec.upstreamConfig?.gcp_project_id?.trim()
      ? `/projects/${spec.upstreamConfig.gcp_project_id.trim()}`
      : "";
  const out = new Set<string>();
  const protoUrls = [
    spec.chatBaseUrl?.trim() ?? "",
    spec.responsesBaseUrl?.trim() ?? "",
    spec.anthropicBaseUrl?.trim() ?? "",
    spec.geminiBaseUrl?.trim() ?? "",
  ].filter(Boolean);
  const candidates =
    protoUrls.length > 0
      ? protoUrls
      : spec.upstreamBaseUrl?.trim()
        ? [spec.upstreamBaseUrl.trim()]
        : (() => {
            const cloud = cloudOfficialUrls(up, spec.upstreamConfig);
            return cloud.length > 0
              ? cloud
              : officialDestinationUrls(up as GatewayPreset["upstream_provider"]);
          })();
  for (const raw of candidates) {
    const k = strictDestinationKey(raw, false);
    if (!k) return null;
    out.add(`${k}${suffix}`);
  }
  const modelsRaw = spec.modelsUrl?.trim() ?? "";
  if (modelsRaw) {
    const mk = strictDestinationKey(modelsRaw, true);
    if (!mk) return null;
    out.add(`${mk}${suffix}`);
  }
  return out.size > 0 ? out : null;
}

export function nativeProviderDestinationChanged(
  initial: GatewayProvider | null,
  draft: {
    upstreamProvider?: string;
    upstreamConfig?: UpstreamCloudConfig;
    urls: DraftUrls;
    urlsTouched: boolean;
  },
): boolean {
  if (!initial) return false;
  const oldSet = destinationKeysForNativeSpec({
    upstreamProvider: initial.upstream_provider,
    upstreamConfig: initial.upstream_config,
    upstreamBaseUrl: initial.upstream_base_url,
    chatBaseUrl: initial.chat_base_url,
    responsesBaseUrl: initial.responses_base_url,
    anthropicBaseUrl: initial.anthropic_base_url,
    geminiBaseUrl: initial.gemini_base_url,
    modelsUrl: initial.models_url,
  });
  const isLegacyOnly =
    Boolean(initial.upstream_base_url) &&
    !initial.chat_base_url &&
    !initial.responses_base_url &&
    !initial.anthropic_base_url &&
    !initial.gemini_base_url;
  const newSet = destinationKeysForNativeSpec({
    upstreamProvider: draft.upstreamProvider || initial.upstream_provider,
    upstreamConfig: draft.upstreamConfig,
    upstreamBaseUrl: isLegacyOnly && !draft.urlsTouched ? initial.upstream_base_url : "",
    chatBaseUrl: isLegacyOnly && !draft.urlsTouched ? "" : draft.urls.chat,
    responsesBaseUrl: isLegacyOnly && !draft.urlsTouched ? "" : draft.urls.responses,
    anthropicBaseUrl: isLegacyOnly && !draft.urlsTouched ? "" : draft.urls.anthropic,
    geminiBaseUrl: isLegacyOnly && !draft.urlsTouched ? "" : draft.urls.gemini,
    modelsUrl: draft.urls.models,
  });
  if (!oldSet || !newSet) return true;
  for (const k of newSet) {
    if (!oldSet.has(k)) return true;
  }
  return false;
}

export function legacyModelProviderDestinationChanged(
  initialType: "anthropic" | "openai",
  initialBaseUrl: string,
  nextType: "anthropic" | "openai",
  nextBaseUrl: string,
): boolean {
  if (initialType !== nextType) return true;
  const resolve = (type: "anthropic" | "openai", raw: string) =>
    raw.trim() ||
    (type === "anthropic" ? "https://api.anthropic.com" : "https://api.openai.com/v1");
  return !sameDestination(resolve(initialType, initialBaseUrl), resolve(nextType, nextBaseUrl));
}
