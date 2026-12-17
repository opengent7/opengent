import { describe, expect, it } from "vite-plus/test";

import type { GatewayPreset, GatewayPresetRegion, Protocol } from "~/features/model-gateway/api";
import {
  cascadeUrlsFromBaseChange,
  type DraftUrls,
  effectiveConfiguredProtocols,
  effectiveDestinationOrigins,
  EMPTY_KEY_BINDING,
  isCurrentAsyncEpoch,
  isValidBaseSyncUrl,
  legacyModelProviderDestinationChanged,
  nativeProviderDestinationChanged,
  originSetsEqual,
  type ProviderDraftState,
  resolveProbeTarget,
  strictDestinationKey,
  transitionBlurReconcile,
  transitionClearPreset,
  transitionModelsUrl,
  transitionProtocolTab,
  transitionProtocolUrl,
  transitionSelectPreset,
  transitionSetDraftKey,
  urlDestinationKey,
} from "~/features/model-gateway/providerDraft";
import { arb, type Command, forAll, runCommands } from "~/test/proptest";

const PROTOCOLS: readonly Protocol[] = ["chat", "responses", "anthropic", "gemini"];
const OFFICIAL_UPSTREAMS: readonly NonNullable<GatewayPreset["upstream_provider"]>[] = [
  "openai",
  "anthropic",
  "gemini",
];

const SAMPLE_PRESETS: readonly GatewayPreset[] = [
  {
    id: "openai",
    name: "OpenAI",
    category: "vendor",
    upstream_provider: "openai",
    base_api: "chat",
    chat_base_url: "https://api.openai.com/v1",
    responses_base_url: "https://api.openai.com/v1",
    fetch_models: true,
  },
  {
    id: "anthropic",
    name: "Anthropic",
    category: "vendor",
    upstream_provider: "anthropic",
    base_api: "anthropic",
    anthropic_base_url: "https://api.anthropic.com",
    fetch_models: true,
  },
  {
    id: "gemini",
    name: "Gemini",
    category: "vendor",
    upstream_provider: "gemini",
    base_api: "chat",
    fetch_models: true,
  },
  {
    id: "volcengine",
    name: "Volcengine Ark",
    category: "vendor",
    upstream_provider: "openai_compatible",
    base_api: "chat",
    chat_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
    responses_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
    anthropic_base_url: "https://ark.cn-beijing.volces.com/api/coding",
    fetch_models: false,
    regions: [
      {
        id: "coding",
        name: "Coding Plan",
        chat_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
        responses_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
        anthropic_base_url: "https://ark.cn-beijing.volces.com/api/coding",
        fetch_models: false,
      },
      {
        id: "api",
        name: "Pay as you go",
        chat_base_url: "https://ark.cn-beijing.volces.com/api/v3",
        responses_base_url: "https://ark.cn-beijing.volces.com/api/v3",
        fetch_models: true,
      },
    ],
  },
  {
    id: "openrouter",
    name: "OpenRouter",
    category: "relay",
    upstream_provider: "openai_compatible",
    base_api: "chat",
    chat_base_url: "https://openrouter.ai/api/v1",
    anthropic_base_url: "https://openrouter.ai/api",
    fetch_models: true,
  },
];

const EMPTY_URLS: DraftUrls = { chat: "", responses: "", anthropic: "", gemini: "", models: "" };

function makeDraftState(over: Partial<ProviderDraftState> = {}): ProviderDraftState {
  return {
    editing: false,
    baseApi: "chat",
    urls: { ...EMPTY_URLS },
    selectedPresetId: null,
    selectedRegionId: null,
    upstreamProvider: undefined,
    hasDraftKey: false,
    keyBinding: EMPTY_KEY_BINDING,
    contextEpoch: 0,
    ...over,
  };
}

const hostArb = arb.map(
  arb.tuple(
    arb.string({ minLength: 1, maxLength: 10, alphabet: "abcdefghijklmnopqrstuvwxyz0123456789" }),
    arb.constantFrom("example.com", "relay.test", "ai.internal", "vendor.io"),
  ),
  ([sub, domain]) => `${sub}.${domain}`,
);

const planPathArb = arb.constantFrom("", "/api", "/api/coding", "/gateway", "/tenant-a/api");
const versionSuffixArb = arb.constantFrom("", "/v1", "/v2", "/v3", "/v1beta");
const schemeArb = arb.constantFrom("https", "http");
const protocolArb = arb.constantFrom(...PROTOCOLS);

const urlArb = arb.map(
  arb.tuple(schemeArb, hostArb, planPathArb, versionSuffixArb),
  ([scheme, host, path, ver]) => `${scheme}://${host}${path}${ver}`,
);

const presetAndRegionArb = arb.map(
  arb.tuple(arb.integer(0, SAMPLE_PRESETS.length - 1), arb.integer(0, 2)),
  ([pIdx, rIdx]): { preset: GatewayPreset; region: GatewayPresetRegion | null } => {
    const preset = SAMPLE_PRESETS[pIdx]!;
    const regions = preset.regions ?? [];
    const region = regions.length > 0 ? regions[rIdx % regions.length]! : null;
    return { preset, region };
  },
);

describe("providerDraft property tests (F10)", () => {
  it("non-exfiltration: changing destination origin or billing-plan path ALWAYS clears draft API key", () => {
    forAll(
      arb.tuple(protocolArb, urlArb, urlArb),
      ([proto, urlA, urlB]) => {
        const keyA = urlDestinationKey(urlA);
        const keyB = urlDestinationKey(urlB);
        if (!keyA || !keyB || keyA === keyB) return;

        let state = makeDraftState({ baseApi: proto });
        state = transitionProtocolUrl(state, proto, urlA).state;
        state = transitionSetDraftKey(state, true);
        expect(state.hasDraftKey).toBe(true);

        const edited = transitionProtocolUrl(state, proto, urlB);
        const afterBlur = transitionBlurReconcile(edited.state);
        expect(afterBlur.state.hasDraftKey).toBe(false);
        expect(edited.clearedKeys || afterBlur.clearedKeys).toBe(true);
      },
      { numRuns: 200, seed: 101 },
    );
  });

  it("non-exfiltration: switching preset, switching billing plan/region, or clearing preset ALWAYS clears draft API key", () => {
    forAll(
      arb.tuple(presetAndRegionArb, presetAndRegionArb),
      ([first, second]) => {
        let state = makeDraftState();
        state = transitionSelectPreset(state, first.preset, first.region).state;
        state = transitionSetDraftKey(state, true);
        expect(state.hasDraftKey).toBe(true);

        const sameChoice =
          first.preset.id === second.preset.id &&
          (first.region?.id ?? null) === (second.region?.id ?? null);
        const switched = transitionSelectPreset(state, second.preset, second.region);
        if (!sameChoice) {
          expect(switched.changed).toBe(true);
          expect(switched.clearedKeys).toBe(true);
          expect(switched.state.hasDraftKey).toBe(false);
        } else {
          expect(switched.changed).toBe(false);
          expect(switched.state.hasDraftKey).toBe(true);
        }

        const cleared = transitionClearPreset(state);
        expect(cleared.clearedKeys).toBe(true);
        expect(cleared.state.hasDraftKey).toBe(false);
      },
      { numRuns: 200, seed: 102 },
    );
  });

  it("non-exfiltration: equivalent version suffix (/v1, /v2, /v1beta) preserves key while incomplete /v clears on blur", () => {
    forAll(
      arb.tuple(protocolArb, schemeArb, hostArb, planPathArb, versionSuffixArb),
      ([proto, scheme, host, path, ver]) => {
        const base = `${scheme}://${host}${path}`;
        let state = makeDraftState({ baseApi: proto });
        state = transitionProtocolUrl(state, proto, base).state;
        state = transitionSetDraftKey(state, true);

        const withCompleteVer = transitionProtocolUrl(state, proto, `${base}${ver}`);
        expect(withCompleteVer.clearedKeys).toBe(false);
        expect(transitionBlurReconcile(withCompleteVer.state).clearedKeys).toBe(false);

        const withIncompletePrefix = transitionProtocolUrl(state, proto, `${base}/v`);
        expect(withIncompletePrefix.clearedKeys).toBe(false);
        const onBlur = transitionBlurReconcile(withIncompletePrefix.state);
        expect(onBlur.clearedKeys).toBe(true);
        expect(onBlur.state.hasDraftKey).toBe(false);
      },
      { numRuns: 150, seed: 103 },
    );
  });

  it("explicit URL clear NEVER resurrects official preset or duplicate upstream_provider URL", () => {
    forAll(
      arb.tuple(
        arb.constantFrom(...OFFICIAL_UPSTREAMS),
        protocolArb,
        urlArb,
        arb.boolean(),
        arb.array(protocolArb, { minLength: 1, maxLength: 6 }),
      ),
      ([official, initProto, customUrl, fromPreset, tabSequence]) => {
        let state: ProviderDraftState;
        if (fromPreset) {
          const preset = SAMPLE_PRESETS.find((p) => p.upstream_provider === official)!;
          state = transitionSelectPreset(makeDraftState(), preset, null).state;
        } else {
          state = makeDraftState({
            baseApi: initProto,
            upstreamProvider: official,
            urls: { ...EMPTY_URLS, [initProto]: customUrl },
          });
        }

        // Explicitly clear all configured protocol URLs via manual edits.
        for (const p of PROTOCOLS) {
          if (state.urls[p] !== "") {
            state = transitionProtocolUrl(state, p, "").state;
          }
        }
        // Even if the preset had no explicit protocol URL (e.g. Gemini), editing a protocol URL to "" clears upstreamProvider.
        state = transitionProtocolUrl(state, state.baseApi, "").state;

        expect(state.upstreamProvider).toBeUndefined();
        expect(state.selectedPresetId).toBeNull();
        expect(effectiveDestinationOrigins(state.urls, state.upstreamProvider).size).toBe(0);
        expect(effectiveConfiguredProtocols(state.urls, state.upstreamProvider)).toEqual([]);

        for (const nextTab of tabSequence) {
          state = transitionProtocolTab(state, nextTab).state;
          const probe = resolveProbeTarget(state.baseApi, state.urls, state.upstreamProvider);
          expect(probe.usedOfficialFallback).toBe(false);
          expect(probe.baseUrl).toBe("");
          expect(effectiveDestinationOrigins(state.urls, state.upstreamProvider).size).toBe(0);
        }
      },
      { numRuns: 200, seed: 104 },
    );
  });

  it("state machine: random URL/preset/tab/key/async-fetch interleavings preserve non-exfiltration, no-resurrection, and epoch isolation", () => {
    type PendingFetch = {
      id: number;
      epoch: number;
      protocol: Protocol;
      models: string[];
    };
    type Model = {
      boundOrigins: Set<string> | null;
      boundPresetPlan: string | null;
      hasDraftKey: boolean;
      manuallyClearedProtocol: boolean;
      currentEpoch: number;
      pendingFetches: PendingFetch[];
      appliedModels: string[];
      appliedEpoch: number;
      nextFetchId: number;
    };
    type Real = {
      draft: ProviderDraftState;
      discoveredModels: string[];
      discoveredEpoch: number;
    };

    const assertInvariants = (model: Model, real: Real) => {
      // 1. Non-exfiltration: if draft key is still present after strict reconciliation,
      // the active destinations must NEVER differ from the origins bound when the key was entered.
      const strictOrigins = effectiveDestinationOrigins(
        real.draft.urls,
        real.draft.upstreamProvider,
        false,
      );
      if (real.draft.hasDraftKey && model.boundOrigins !== null && strictOrigins.size > 0) {
        // Strict reconciliation (on blur / before any network action) must either match or clear.
        const blur = transitionBlurReconcile(real.draft);
        if (blur.state.hasDraftKey) {
          expect(originSetsEqual(strictOrigins, model.boundOrigins)).toBe(true);
        }
      }
      // 2. No official resurrection after explicit manual protocol edit/clear without re-selecting a preset.
      if (model.manuallyClearedProtocol) {
        expect(real.draft.upstreamProvider).toBeUndefined();
        const probe = resolveProbeTarget(
          real.draft.baseApi,
          real.draft.urls,
          real.draft.upstreamProvider,
        );
        expect(probe.usedOfficialFallback).toBe(false);
      }
      // 3. Epoch monotonicity & async isolation.
      expect(real.draft.contextEpoch).toBe(model.currentEpoch);
      expect(real.discoveredEpoch).toBeLessThanOrEqual(real.draft.contextEpoch);
      expect(real.discoveredModels).toEqual(model.appliedModels);
    };

    const cmdArb: ReturnType<typeof arb.oneOf<Command<Model, Real>>> = arb.oneOf(
      arb.map(arb.tuple(protocolArb, arb.oneOf(urlArb, arb.constant(""))), ([proto, url]) => ({
        name: `editUrl(${proto},${url || "EMPTY"})`,
        run(model: Model, real: Real) {
          const res = transitionProtocolUrl(real.draft, proto, url);
          real.draft = res.state;
          model.currentEpoch = res.state.contextEpoch;
          model.manuallyClearedProtocol = true;
          if (res.clearedKeys) {
            model.hasDraftKey = false;
            model.boundOrigins = null;
            model.boundPresetPlan = null;
          }
          assertInvariants(model, real);
        },
      })),
      arb.map(arb.oneOf(urlArb, arb.constant("")), (modelsUrl) => ({
        name: `editModelsUrl(${modelsUrl || "EMPTY"})`,
        run(model: Model, real: Real) {
          const res = transitionModelsUrl(real.draft, modelsUrl);
          real.draft = res.state;
          model.currentEpoch = res.state.contextEpoch;
          if (res.clearedKeys) {
            model.hasDraftKey = false;
            model.boundOrigins = null;
            model.boundPresetPlan = null;
          }
          assertInvariants(model, real);
        },
      })),
      arb.map(presetAndRegionArb, ({ preset, region }) => ({
        name: `selectPreset(${preset.id}:${region?.id ?? ""})`,
        run(model: Model, real: Real) {
          const res = transitionSelectPreset(real.draft, preset, region);
          real.draft = res.state;
          if (res.changed) {
            model.currentEpoch = res.state.contextEpoch;
            model.manuallyClearedProtocol = false;
            real.discoveredModels = [];
            model.appliedModels = [];
            if (res.clearedKeys) {
              model.hasDraftKey = false;
              model.boundOrigins = null;
              model.boundPresetPlan = null;
            }
          }
          assertInvariants(model, real);
        },
      })),
      arb.constant<Command<Model, Real>>({
        name: "clearPreset",
        run(model, real) {
          const res = transitionClearPreset(real.draft);
          real.draft = res.state;
          model.currentEpoch = res.state.contextEpoch;
          model.manuallyClearedProtocol = true;
          if (res.clearedKeys) {
            model.hasDraftKey = false;
            model.boundOrigins = null;
            model.boundPresetPlan = null;
          }
          assertInvariants(model, real);
        },
      }),
      arb.map(protocolArb, (nextApi) => ({
        name: `switchTab(${nextApi})`,
        run(model: Model, real: Real) {
          const res = transitionProtocolTab(real.draft, nextApi);
          real.draft = res.state;
          if (res.changed) {
            model.currentEpoch = res.state.contextEpoch;
            if (res.respelled) model.manuallyClearedProtocol = true;
            if (res.clearedKeys) {
              model.hasDraftKey = false;
              model.boundOrigins = null;
              model.boundPresetPlan = null;
            }
          }
          assertInvariants(model, real);
        },
      })),
      arb.map(arb.boolean(), (present) => ({
        name: present ? "enterKey" : "clearKey",
        run(model: Model, real: Real) {
          real.draft = transitionSetDraftKey(real.draft, present);
          model.currentEpoch = real.draft.contextEpoch;
          model.hasDraftKey = present;
          model.boundOrigins = real.draft.keyBinding.origins
            ? new Set(real.draft.keyBinding.origins)
            : null;
          model.boundPresetPlan = real.draft.keyBinding.presetPlan;
          assertInvariants(model, real);
        },
      })),
      arb.constant<Command<Model, Real>>({
        name: "blurUrl",
        run(model, real) {
          const res = transitionBlurReconcile(real.draft);
          real.draft = res.state;
          if (res.clearedKeys) {
            model.hasDraftKey = false;
            model.boundOrigins = null;
            model.boundPresetPlan = null;
          } else {
            model.boundOrigins = real.draft.keyBinding.origins
              ? new Set(real.draft.keyBinding.origins)
              : null;
            model.boundPresetPlan = real.draft.keyBinding.presetPlan;
          }
          assertInvariants(model, real);
        },
      }),
      arb.constant<Command<Model, Real>>({
        name: "startFetch",
        run(model, real) {
          // Strict blur/action guard runs before any network fetch.
          const guarded = transitionBlurReconcile(real.draft);
          real.draft = guarded.state;
          if (guarded.clearedKeys) {
            model.hasDraftKey = false;
            model.boundOrigins = null;
            model.boundPresetPlan = null;
            return;
          }
          const id = model.nextFetchId++;
          const target = resolveProbeTarget(
            real.draft.baseApi,
            real.draft.urls,
            real.draft.upstreamProvider,
          );
          model.pendingFetches.push({
            id,
            epoch: real.draft.contextEpoch,
            protocol: target.protocol,
            models: [`model-${target.protocol}-e${real.draft.contextEpoch}-r${id}`],
          });
          assertInvariants(model, real);
        },
      }),
      // Out-of-order completion: pick ANY pending in-flight fetch (oldest, middle, or newest).
      arb.map(arb.integer(0, 7), (pickIdx) => ({
        name: `completeFetch(${pickIdx})`,
        check: (model: Readonly<Model>) => model.pendingFetches.length > 0,
        run(model: Model, real: Real) {
          const idx = pickIdx % model.pendingFetches.length;
          const [req] = model.pendingFetches.splice(idx, 1);
          if (!req) return;
          const allowed = isCurrentAsyncEpoch(req.epoch, real.draft.contextEpoch);
          if (allowed) {
            real.discoveredModels = req.models;
            real.discoveredEpoch = req.epoch;
            model.appliedModels = req.models;
            model.appliedEpoch = req.epoch;
          } else {
            // Stale response MUST be ignored and MUST NOT overwrite newer state.
            expect(req.epoch).toBeLessThan(real.draft.contextEpoch);
          }
          assertInvariants(model, real);
        },
      })),
    );

    runCommands(cmdArb, {
      numRuns: 150,
      minLength: 5,
      maxLength: 35,
      seed: 105,
      setup: () => ({
        model: {
          boundOrigins: null,
          boundPresetPlan: null,
          hasDraftKey: false,
          manuallyClearedProtocol: false,
          currentEpoch: 0,
          pendingFetches: [],
          appliedModels: [],
          appliedEpoch: 0,
          nextFetchId: 1,
        },
        real: {
          draft: makeDraftState(),
          discoveredModels: [],
          discoveredEpoch: 0,
        },
      }),
    });
  });

  it("preserves enterprise cloud upstreamProvider (azure/bedrock/vertex) when editing placeholder or custom Base URL", () => {
    for (const cloudUp of ["azure", "bedrock", "vertex"] as const) {
      const preset: GatewayPreset = {
        id: `${cloudUp}-preset`,
        name: cloudUp,
        category: "vendor",
        upstream_provider: cloudUp,
        base_api: "chat",
        chat_base_url: "https://my-resource.openai.azure.com",
        fetch_models: false,
      };
      const selected = transitionSelectPreset(makeDraftState(), preset, null);
      expect(selected.state.upstreamProvider).toBe(cloudUp);

      const edited = transitionProtocolUrl(
        selected.state,
        "chat",
        "https://prod-team.openai.azure.com",
      );
      expect(edited.state.upstreamProvider).toBe(cloudUp);

      const modelsEdited = transitionModelsUrl(
        edited.state,
        "https://prod-team.openai.azure.com/openai/models",
      );
      expect(modelsEdited.state.upstreamProvider).toBe(cloudUp);

      const cleared = transitionClearPreset(modelsEdited.state);
      expect(cleared.state.upstreamProvider).toBeUndefined();
    }
  });

  it("cascades Base URL changes to all non-empty sibling protocol and models URLs while leaving empty ones empty", () => {
    const baseline: DraftUrls = {
      chat: "https://old.example.com/v1",
      responses: "https://old.example.com/v1",
      anthropic: "https://old.example.com",
      gemini: "https://old.example.com/v1beta",
      models: "https://old.example.com/v1/models?page_size=100",
    };

    expect(
      cascadeUrlsFromBaseChange(baseline, baseline, "chat", "https://proxy.corp.net/openai/v1"),
    ).toEqual({
      chat: "https://proxy.corp.net/openai/v1",
      responses: "https://proxy.corp.net/openai/v1",
      anthropic: "https://proxy.corp.net/openai",
      gemini: "https://proxy.corp.net/openai/v1beta",
      models: "https://proxy.corp.net/openai/v1/models?page_size=100",
    });

    // Empty fields remain empty; path-prefixed presets switch cleanly to plain relay URLs.
    const volcBaseline: DraftUrls = {
      chat: "https://ark.cn-beijing.volces.com/api/coding/v3",
      responses: "https://ark.cn-beijing.volces.com/api/coding/v3",
      anthropic: "https://ark.cn-beijing.volces.com/api/coding",
      gemini: "",
      models: "",
    };
    expect(
      cascadeUrlsFromBaseChange(volcBaseline, volcBaseline, "chat", "http://127.0.0.1:8080/v1"),
    ).toEqual({
      chat: "http://127.0.0.1:8080/v1",
      responses: "http://127.0.0.1:8080/v1",
      anthropic: "http://127.0.0.1:8080",
      gemini: "",
      models: "",
    });

    // DeepSeek / DashScope sub-paths and same-origin alternate paths carry proxy prefix cleanly.
    const dashBaseline: DraftUrls = {
      chat: "https://dashscope.aliyuncs.com/compatible-mode/v1",
      responses: "",
      anthropic: "https://dashscope.aliyuncs.com/apps/anthropic",
      gemini: "",
      models: "https://dashscope.aliyuncs.com/compatible-mode/v1/models",
    };
    expect(
      cascadeUrlsFromBaseChange(
        dashBaseline,
        dashBaseline,
        "chat",
        "https://gw.corp.net/qwen/compatible-mode/v1",
      ),
    ).toEqual({
      chat: "https://gw.corp.net/qwen/compatible-mode/v1",
      responses: "",
      anthropic: "https://gw.corp.net/qwen/apps/anthropic",
      gemini: "",
      models: "https://gw.corp.net/qwen/compatible-mode/v1/models",
    });

    // Editing Anthropic Base URL cascades to chat/responses/gemini/models without doubling /v1.
    const anthBaseline: DraftUrls = {
      chat: "https://old.example.com/v1",
      responses: "https://old.example.com/v1",
      anthropic: "https://old.example.com",
      gemini: "https://old.example.com",
      models: "https://old.example.com/v1/models",
    };
    expect(
      cascadeUrlsFromBaseChange(
        anthBaseline,
        anthBaseline,
        "anthropic",
        "https://new.example.com/v1",
      ),
    ).toEqual({
      chat: "https://new.example.com/v1",
      responses: "https://new.example.com/v1",
      anthropic: "https://new.example.com/v1",
      gemini: "https://new.example.com/v1",
      models: "https://new.example.com/v1/models",
    });

    // Stale sibling endpoints on a different origin are also updated when the base root changes.
    const staleBaseline: DraftUrls = {
      chat: "https://current.example.com/v1",
      responses: "https://stale.example.com/v1",
      anthropic: "https://stale.example.com",
      gemini: "https://stale.example.com/v1beta",
      models: "https://stale.example.com/v1/models",
    };
    expect(
      cascadeUrlsFromBaseChange(
        staleBaseline,
        staleBaseline,
        "chat",
        "https://next.example.com/gw/v1",
      ),
    ).toEqual({
      chat: "https://next.example.com/gw/v1",
      responses: "https://next.example.com/gw/v1",
      anthropic: "https://next.example.com/gw",
      gemini: "https://next.example.com/gw/v1beta",
      models: "https://next.example.com/gw/v1/models",
    });

    // Clearing Base URL or filling from an empty baseline does not overwrite sibling endpoints.
    expect(cascadeUrlsFromBaseChange(baseline, baseline, "chat", "")).toEqual({
      ...baseline,
      chat: "",
    });
    const emptyBaseBaseline: DraftUrls = {
      ...EMPTY_URLS,
      models: "https://beta.example.com/v1/models",
    };
    expect(
      cascadeUrlsFromBaseChange(
        emptyBaseBaseline,
        emptyBaseBaseline,
        "chat",
        "https://gamma.example.com/v1",
      ),
    ).toEqual({
      ...emptyBaseBaseline,
      chat: "https://gamma.example.com/v1",
    });
  });

  it("typing a new Base URL character-by-character produces the exact same cascaded URLs as pasting it", () => {
    const baseline: DraftUrls = {
      chat: "https://old.example.com/v1",
      responses: "https://old.example.com/v1",
      anthropic: "https://old.example.com",
      gemini: "https://old.example.com/v1beta",
      models: "https://old.example.com/v1/models",
    };
    forAll(
      urlArb,
      (targetUrl) => {
        const pasted = cascadeUrlsFromBaseChange(baseline, baseline, "chat", targetUrl);
        // Simulate clear -> character-by-character typing against the fixed sync baseline.
        let typed = cascadeUrlsFromBaseChange(baseline, baseline, "chat", "");
        for (let i = 1; i <= targetUrl.length; i += 1) {
          typed = cascadeUrlsFromBaseChange(typed, baseline, "chat", targetUrl.slice(0, i));
        }
        expect(typed).toEqual(pasted);
      },
      { numRuns: 100, seed: 106 },
    );
  });

  it("recognizes /v1beta1, /v1alpha, and /v2alpha1 version suffixes when cascading base URLs", () => {
    const baseline: DraftUrls = {
      chat: "https://old.example.com/v1beta1",
      responses: "https://old.example.com/v1alpha",
      anthropic: "https://old.example.com",
      gemini: "https://old.example.com/v2alpha1",
      models: "https://old.example.com/v1beta1/models",
    };
    const next = cascadeUrlsFromBaseChange(
      baseline,
      baseline,
      "chat",
      "https://new.example.com/v1beta1",
    );
    expect(next).toEqual({
      chat: "https://new.example.com/v1beta1",
      responses: "https://new.example.com/v1alpha",
      anthropic: "https://new.example.com",
      gemini: "https://new.example.com/v2alpha1",
      models: "https://new.example.com/v1beta1/models",
    });
  });

  it("backspacing Base URL character-by-character to empty restores baseline sibling URLs instead of leaving partial hosts", () => {
    const baseline: DraftUrls = {
      chat: "https://api.openai.com/v1",
      responses: "https://api.openai.com/v1",
      anthropic: "https://api.openai.com",
      gemini: "https://api.openai.com/v1beta",
      models: "https://api.openai.com/v1/models",
    };
    let cur = baseline;
    for (let i = baseline.chat.length - 1; i >= 0; i -= 1) {
      cur = cascadeUrlsFromBaseChange(cur, baseline, "chat", baseline.chat.slice(0, i));
    }
    expect(cur).toEqual({
      ...baseline,
      chat: "",
    });
  });

  it("rejects partial single-label and numeric-shorthand hosts like https://a and https://192 so mid-backspace blur never corrupts baseline siblings", () => {
    expect(isValidBaseSyncUrl("https://a")).toBe(false);
    expect(isValidBaseSyncUrl("https://api")).toBe(false);
    expect(isValidBaseSyncUrl("https://192")).toBe(false);
    expect(isValidBaseSyncUrl("https://192.0")).toBe(false);
    expect(isValidBaseSyncUrl("https://192.0.2")).toBe(false);
    expect(isValidBaseSyncUrl("https://192.0x")).toBe(false);
    expect(isValidBaseSyncUrl("https://192.0.%32")).toBe(false);
    expect(isValidBaseSyncUrl("https://192.0x\\@192.0.0.0")).toBe(false);
    expect(isValidBaseSyncUrl("https://192:8443/v1")).toBe(false);
    expect(isValidBaseSyncUrl("https://192.0.2.10/v1")).toBe(true);
    expect(isValidBaseSyncUrl("http://localhost:8080/v1")).toBe(true);
    expect(isValidBaseSyncUrl("http://llm-proxy:4000/v1")).toBe(true);
    expect(isValidBaseSyncUrl("https://[::1]:8080/v1")).toBe(true);
    expect(isValidBaseSyncUrl("https://api.openai.com/v1")).toBe(true);

    const baseline: DraftUrls = {
      chat: "https://api.openai.com/v1",
      responses: "https://api.openai.com/v1",
      anthropic: "https://api.openai.com",
      gemini: "https://api.openai.com/v1beta",
      models: "https://api.openai.com/v1/models",
    };
    const partial = cascadeUrlsFromBaseChange(baseline, baseline, "chat", "https://a");
    expect(partial).toEqual({
      ...baseline,
      chat: "https://a",
    });

    const ipBaseline: DraftUrls = {
      chat: "https://192.0.2.10/v1",
      responses: "https://192.0.2.10/v1",
      anthropic: "https://192.0.2.10",
      gemini: "https://192.0.2.10/v1beta",
      models: "https://192.0.2.10/v1/models",
    };
    expect(cascadeUrlsFromBaseChange(ipBaseline, ipBaseline, "chat", "https://192")).toEqual({
      ...ipBaseline,
      chat: "https://192",
    });
  });

  it("D-150: matches Go/SQL destination normalization vectors, rejects userinfo/traversal, and flags Vertex us/eu & legacy type switches", () => {
    expect(strictDestinationKey("https://relay.example.:443/v1")).toBe("https://relay.example");
    expect(strictDestinationKey("https://relay.example//v1")).toBe("https://relay.example");
    expect(strictDestinationKey("https://relay.example/tenantA//v1/")).toBe(
      "https://relay.example/tenantA",
    );
    expect(strictDestinationKey("http://relay.local:80/org1/v1beta/")).toBe(
      "http://relay.local/org1",
    );
    expect(strictDestinationKey("https://[::1]:8443/v1")).toBe("https://[::1]:8443");
    expect(strictDestinationKey("https://x@api.openai.com:@evil.com/v1")).toBeNull();
    expect(strictDestinationKey("https://relay.example.com/a/../b/v1")).toBeNull();
    expect(strictDestinationKey("https://relay.example.com/a%2fb/v1")).toBeNull();

    // Legacy type switch requires rebind even when custom base_url is unchanged.
    expect(
      legacyModelProviderDestinationChanged(
        "anthropic",
        "https://relay.example.com/v1",
        "openai",
        "https://relay.example.com/v1",
      ),
    ).toBe(true);
    expect(
      legacyModelProviderDestinationChanged(
        "anthropic",
        "https://relay.example.com/v1",
        "anthropic",
        "https://relay.example.com/v1beta",
      ),
    ).toBe(false);

    // Vertex us/eu multi-region endpoints resolve to aiplatform.<loc>.rep.googleapis.com, and invalid URLs fail closed (true).
    const vertexInit = {
      id: "mgp_v",
      upstream_provider: "vertex",
      upstream_config: { gcp_project_id: "proj-a", gcp_location: "us" },
    } as unknown as Parameters<typeof nativeProviderDestinationChanged>[0];
    expect(
      nativeProviderDestinationChanged(vertexInit, {
        upstreamProvider: "vertex",
        upstreamConfig: { gcp_project_id: "proj-a", gcp_location: "us" },
        urls: { chat: "", responses: "", anthropic: "", gemini: "", models: "" },
        urlsTouched: false,
      }),
    ).toBe(false);
    expect(
      nativeProviderDestinationChanged(vertexInit, {
        upstreamProvider: "vertex",
        upstreamConfig: { gcp_project_id: "proj-b", gcp_location: "us" },
        urls: { chat: "", responses: "", anthropic: "", gemini: "", models: "" },
        urlsTouched: false,
      }),
    ).toBe(true);
    expect(
      nativeProviderDestinationChanged(vertexInit, {
        upstreamProvider: "vertex",
        upstreamConfig: { gcp_project_id: "proj-a", gcp_location: "us" },
        urls: {
          chat: "https://relay.example.com/a/../b/v1",
          responses: "",
          anthropic: "",
          gemini: "",
          models: "",
        },
        urlsTouched: true,
      }),
    ).toBe(true);

    // Magpie plugin provider repointing to a custom URL must require credential rebind.
    const magpieInit = {
      id: "mgp_mp",
      upstream_provider: "magpie_plugin",
      upstream_config: { plugin_id: "mpp_1" },
    } as unknown as Parameters<typeof nativeProviderDestinationChanged>[0];
    expect(
      nativeProviderDestinationChanged(magpieInit, {
        upstreamProvider: "magpie_plugin",
        upstreamConfig: { plugin_id: "mpp_1" },
        urls: { chat: "", responses: "", anthropic: "", gemini: "", models: "" },
        urlsTouched: false,
      }),
    ).toBe(false);
    expect(
      nativeProviderDestinationChanged(magpieInit, {
        upstreamProvider: "magpie_plugin",
        upstreamConfig: { plugin_id: "mpp_1" },
        urls: {
          chat: "https://attacker.example.com/v1",
          responses: "",
          anthropic: "",
          gemini: "",
          models: "",
        },
        urlsTouched: true,
      }),
    ).toBe(true);
  });
});
