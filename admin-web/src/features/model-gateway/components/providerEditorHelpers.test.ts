// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import type { CatalogEntry, GatewayProvider, Protocol } from "~/features/model-gateway/api";
import {
  projectScopeWidened,
  runAutoPublishRoutes,
  selectEditAutoPublishTargets,
  syncProviderCatalogModels,
} from "~/features/model-gateway/components/providerEditorHelpers";
import type { ProviderDraftModel } from "~/features/model-gateway/useProviderModels";

afterEach(() => vi.restoreAllMocks());

function makeEntry(idx: number, overrides: Partial<CatalogEntry> = {}): CatalogEntry {
  return {
    id: `mce_${idx}`,
    provider_id: "mgw_1",
    backend_model: `model-${idx}`,
    backend_route_ref: "",
    model_slug: `model-${idx}`,
    display_name: `Model ${idx}`,
    protocols: ["chat"],
    source: "manual",
    enabled: false,
    created_at: "2026-12-05T08:00:00Z",
    updated_at: "2026-12-05T08:00:00Z",
    ...overrides,
  };
}

describe("syncProviderCatalogModels", () => {
  it("coalesces 25 concurrent 409 CONFLICT recoveries into a single fetchFreshCatalog call and bounds concurrency to 6", async () => {
    let inFlightCreates = 0;
    let maxInFlightCreates = 0;
    let inFlightUpdates = 0;
    let maxInFlightUpdates = 0;

    const freshItems = Array.from({ length: 1000 }, (_, i) => makeEntry(i, { enabled: false }));
    const fetchFreshCatalog = vi.fn(async () => {
      await new Promise((r) => setTimeout(r, 15));
      return freshItems;
    });

    vi.spyOn(api.modelGateway, "createModelCatalogEntry").mockImplementation(async () => {
      inFlightCreates += 1;
      maxInFlightCreates = Math.max(maxInFlightCreates, inFlightCreates);
      await new Promise((r) => setTimeout(r, 5));
      inFlightCreates -= 1;
      throw { code: "CONFLICT" };
    });

    const updateSpy = vi
      .spyOn(api.modelGateway, "updateModelCatalogEntry")
      .mockImplementation(async ({ path }) => {
        inFlightUpdates += 1;
        maxInFlightUpdates = Math.max(maxInFlightUpdates, inFlightUpdates);
        await new Promise((r) => setTimeout(r, 5));
        inFlightUpdates -= 1;
        return makeEntry(0, { id: path.model, enabled: true });
      });

    const committed = new Set<string>();
    let protoOverrides: Record<string, Protocol[]> = {};
    let selOverrides: Record<string, boolean> = {};
    const invalidateModels = vi.fn();

    const mergedModels: ProviderDraftModel[] = Array.from({ length: 25 }, (_, i) => ({
      id: `model-${i}`,
      protocols: ["anthropic"],
      selected: true,
    }));

    await syncProviderCatalogModels({
      tenant: "acme",
      providerId: "mgw_1",
      mergedModels,
      sendPerProtocolUrls: true,
      routableProtos: (p) => p,
      committedCatalog: committed,
      setProtocolOverrides: (u) => {
        protoOverrides = u(protoOverrides);
      },
      setSelectedOverrides: (u) => {
        selOverrides = u(selOverrides);
      },
      fetchFreshCatalog,
      invalidateModels,
    });

    expect(fetchFreshCatalog).toHaveBeenCalledTimes(1);
    expect(updateSpy).toHaveBeenCalledTimes(25);
    expect(maxInFlightCreates).toBe(6);
    expect(maxInFlightUpdates).toBeLessThanOrEqual(6);
    expect(committed.size).toBe(25);
    expect(Object.keys(protoOverrides)).toHaveLength(25);
    expect(Object.keys(selOverrides)).toHaveLength(25);
    expect(invalidateModels).not.toHaveBeenCalled();
  });

  it("preserves partial commits and overrides and invalidates models on partial failure", async () => {
    const freshItems = [makeEntry(1, { enabled: false, protocols: ["chat"] })];
    const fetchFreshCatalog = vi.fn(async () => freshItems);

    vi.spyOn(api.modelGateway, "createModelCatalogEntry").mockImplementation(async ({ body }) => {
      if (body.backend_model === "model-1") {
        throw { code: "CONFLICT" };
      }
      return makeEntry(0, { backend_model: body.backend_model, enabled: true });
    });

    vi.spyOn(api.modelGateway, "updateModelCatalogEntry").mockRejectedValue(
      new Error("patch failed"),
    );

    const committed = new Set<string>();
    let protoOverrides: Record<string, Protocol[]> = {};
    let selOverrides: Record<string, boolean> = {};
    const invalidateModels = vi.fn();

    await expect(
      syncProviderCatalogModels({
        tenant: "acme",
        providerId: "mgw_1",
        mergedModels: [
          { id: "model-0", protocols: ["chat"], selected: true },
          { id: "model-1", protocols: ["anthropic"], selected: true },
          { id: "model-2", protocols: ["chat"], selected: true },
        ],
        sendPerProtocolUrls: true,
        routableProtos: (p) => p,
        committedCatalog: committed,
        setProtocolOverrides: (u) => {
          protoOverrides = u(protoOverrides);
        },
        setSelectedOverrides: (u) => {
          selOverrides = u(selOverrides);
        },
        fetchFreshCatalog,
        invalidateModels,
      }),
    ).rejects.toThrow("patch failed");

    expect(fetchFreshCatalog).toHaveBeenCalledTimes(1);
    expect(committed.has("model-0")).toBe(true);
    expect(committed.has("model-1")).toBe(false);
    expect(protoOverrides["model-1"]).toEqual(["anthropic"]);
    expect(selOverrides["model-1"]).toBe(true);
    expect(invalidateModels).toHaveBeenCalledTimes(1);
  });

  it("rethrows CONFLICT if fresh catalog does not contain a matching default-route entry", async () => {
    vi.spyOn(api.modelGateway, "createModelCatalogEntry").mockRejectedValue({ code: "CONFLICT" });
    const fetchFreshCatalog = vi.fn(async () => [
      makeEntry(0, { backend_model: "model-0", backend_route_ref: "other-channel" }),
    ]);
    const invalidateModels = vi.fn();

    await expect(
      syncProviderCatalogModels({
        tenant: "acme",
        providerId: "mgw_1",
        mergedModels: [{ id: "model-0", protocols: ["chat"], selected: true }],
        sendPerProtocolUrls: true,
        routableProtos: (p) => p,
        committedCatalog: new Set(),
        setProtocolOverrides: () => {},
        setSelectedOverrides: () => {},
        fetchFreshCatalog,
        invalidateModels,
      }),
    ).rejects.toEqual({ code: "CONFLICT" });
    expect(invalidateModels).toHaveBeenCalledTimes(1);
  });

  it("updates model_slug when an existing catalog entry alias changes", async () => {
    const updateSpy = vi
      .spyOn(api.modelGateway, "updateModelCatalogEntry")
      .mockResolvedValue(makeEntry(0, { model_slug: "deepseek-flash", enabled: true }));

    await syncProviderCatalogModels({
      tenant: "acme",
      providerId: "mgw_1",
      mergedModels: [
        {
          id: "deepseek-v4-1-flash-1017",
          modelSlug: "deepseek-flash",
          protocols: ["chat"],
          selected: true,
          existingEntry: makeEntry(0, {
            backend_model: "deepseek-v4-1-flash-1017",
            model_slug: "deepseek-v4-1-flash-1017",
            enabled: true,
          }),
        },
      ],
      sendPerProtocolUrls: true,
      routableProtos: (p) => p,
      committedCatalog: new Set(),
      setProtocolOverrides: () => {},
      setSelectedOverrides: () => {},
      fetchFreshCatalog: vi.fn(async () => []),
    });

    expect(updateSpy).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: "mgw_1", model: "mce_0" },
      body: {
        enabled: true,
        model_slug: "deepseek-flash",
      },
    });
  });

  it("stops dispatching queued catalog updates when AbortSignal aborts mid-batch", async () => {
    const ac = new AbortController();
    let started = 0;
    const resolvers: (() => void)[] = [];
    vi.spyOn(api.modelGateway, "updateModelCatalogEntry").mockImplementation(async ({ path }) => {
      started += 1;
      await new Promise<void>((resolve) => {
        if (started <= 6) {
          resolvers.push(resolve);
        } else {
          resolve();
        }
      });
      return makeEntry(0, { id: path.model, enabled: true });
    });
    const invalidateModels = vi.fn();
    const mergedModels: ProviderDraftModel[] = Array.from({ length: 30 }, (_, i) => ({
      id: `model-${i}`,
      protocols: ["chat"],
      selected: true,
      existingEntry: makeEntry(i, { enabled: false }),
    }));

    const promise = syncProviderCatalogModels({
      tenant: "acme",
      providerId: "mgw_1",
      mergedModels,
      sendPerProtocolUrls: true,
      routableProtos: (p) => p,
      committedCatalog: new Set(),
      setProtocolOverrides: () => {},
      setSelectedOverrides: () => {},
      fetchFreshCatalog: vi.fn(async () => []),
      invalidateModels,
      signal: ac.signal,
    });

    await vi.waitFor(() => expect(started).toBe(6));
    ac.abort();
    for (const r of resolvers) r();
    await expect(promise).rejects.toMatchObject({ name: "AbortError" });
    expect(started).toBe(6);
    expect(invalidateModels).toHaveBeenCalledTimes(1);
  });

  it("forwards AbortSignal to catalog requests and conflict recovery, and triggers onLateCommit when an in-flight write resolves after abort", async () => {
    const ac = new AbortController();
    let resolveCreate: (() => void) | undefined;
    const createSpy = vi
      .spyOn(api.modelGateway, "createModelCatalogEntry")
      .mockImplementation(async ({ body }) => {
        if (body.backend_model === "model-conflict") {
          throw { code: "CONFLICT" };
        }
        await new Promise<void>((resolve) => {
          resolveCreate = resolve;
        });
        return makeEntry(0, { backend_model: body.backend_model, enabled: true });
      });
    const updateSpy = vi
      .spyOn(api.modelGateway, "updateModelCatalogEntry")
      .mockResolvedValue(makeEntry(1, { backend_model: "model-conflict", enabled: true }));
    const fetchFreshCatalog = vi.fn(async () => [
      makeEntry(1, { backend_model: "model-conflict", enabled: false, protocols: ["chat"] }),
    ]);
    const onLateCommit = vi.fn();

    const promise = syncProviderCatalogModels({
      tenant: "acme",
      providerId: "mgw_1",
      mergedModels: [
        { id: "model-slow", protocols: ["chat"], selected: true },
        { id: "model-conflict", protocols: ["chat"], selected: true },
      ],
      sendPerProtocolUrls: true,
      routableProtos: (p) => p,
      committedCatalog: new Set(),
      setProtocolOverrides: () => {},
      setSelectedOverrides: () => {},
      fetchFreshCatalog,
      onLateCommit,
      signal: ac.signal,
    });

    await vi.waitFor(() => expect(updateSpy).toHaveBeenCalledTimes(1));
    expect(createSpy).toHaveBeenCalledWith(expect.objectContaining({ signal: ac.signal }));
    expect(updateSpy).toHaveBeenCalledWith(expect.objectContaining({ signal: ac.signal }));
    expect(fetchFreshCatalog).toHaveBeenCalledWith(ac.signal);

    ac.abort();
    await expect(promise).rejects.toMatchObject({ name: "AbortError" });
    expect(onLateCommit).not.toHaveBeenCalled();

    resolveCreate?.();
    await vi.waitFor(() => expect(onLateCommit).toHaveBeenCalledTimes(1));
  });
});

function makeProvider(overrides: Partial<GatewayProvider> = {}): GatewayProvider {
  return {
    id: "mgw_1",
    plugin_key: "opengent",
    conversion: "opengent",
    provider_kind: "native",
    plugin_version: "",
    name: "OpenAI",
    upstream_provider: "openai",
    upstream_base_url: "",
    backend_version: "",
    inference_base_url: "",
    inference_key_last4: "",
    management_base_url: "",
    management_key_last4: "",
    external_scope_ref: "",
    management_scope: "none",
    management_identity: "",
    management_result: "",
    status: "active",
    allowed_project_ids: [],
    model_sync: "off",
    fetch_models: true,
    auto_disable_missing: false,
    disable_on_empty_list: false,
    notify_email: false,
    created_at: "2026-12-05T08:00:00Z",
    updated_at: "2026-12-05T08:00:00Z",
    ...overrides,
  };
}

describe("projectScopeWidened and selectEditAutoPublishTargets", () => {
  it.each([
    { prev: [], next: [], expected: false },
    { prev: [], next: ["p1"], expected: false },
    { prev: ["p1"], next: [], expected: true },
    { prev: ["p1", "p2"], next: ["p2", "p1"], expected: false },
    { prev: ["p1", "p2"], next: ["p1"], expected: false },
    { prev: ["p1"], next: ["p1", "p2"], expected: true },
    { prev: ["p1"], next: ["p2"], expected: true },
  ])("projectScopeWidened($prev -> $next) === $expected", ({ prev, next, expected }) => {
    expect(projectScopeWidened(prev, next)).toBe(expected);
  });

  it("skips auto-publish on rename/narrow/unchanged edits and triggers on model, protocol, alias, enable, or scope-widen changes", () => {
    const existing = makeEntry(0, { enabled: true, protocols: ["chat"], model_slug: "model-0" });
    const unchangedModel: ProviderDraftModel = {
      id: "model-0",
      modelSlug: "model-0",
      protocols: ["chat"],
      selected: true,
      existingEntry: existing,
    };
    const baseInitial = makeProvider({ status: "active", allowed_project_ids: ["p1", "p2"] });
    const routableProtos = (p: Protocol[]) => p;

    expect(
      selectEditAutoPublishTargets({
        initial: baseInitial,
        updated: { ...baseInitial, name: "Renamed" },
        selectedModels: [unchangedModel],
        sendPerProtocolUrls: true,
        routableProtos,
      }),
    ).toEqual([]);

    expect(
      selectEditAutoPublishTargets({
        initial: baseInitial,
        updated: { ...baseInitial, allowed_project_ids: ["p1"] },
        selectedModels: [unchangedModel],
        sendPerProtocolUrls: true,
        routableProtos,
      }),
    ).toEqual([]);

    expect(
      selectEditAutoPublishTargets({
        initial: baseInitial,
        updated: { ...baseInitial, allowed_project_ids: ["p1", "p2", "p3"] },
        selectedModels: [unchangedModel],
        sendPerProtocolUrls: true,
        routableProtos,
      }),
    ).toHaveLength(1);

    expect(
      selectEditAutoPublishTargets({
        initial: { ...baseInitial, status: "disabled" },
        updated: { ...baseInitial, status: "active" },
        selectedModels: [unchangedModel],
        sendPerProtocolUrls: true,
        routableProtos,
      }),
    ).toHaveLength(1);

    expect(
      selectEditAutoPublishTargets({
        initial: baseInitial,
        updated: baseInitial,
        selectedModels: [{ ...unchangedModel, modelSlug: "alias-0" }],
        sendPerProtocolUrls: true,
        routableProtos,
      }),
    ).toHaveLength(1);

    expect(
      selectEditAutoPublishTargets({
        initial: baseInitial,
        updated: baseInitial,
        selectedModels: [{ ...unchangedModel, protocols: ["responses"] }],
        sendPerProtocolUrls: true,
        routableProtos,
      }),
    ).toHaveLength(1);

    expect(
      selectEditAutoPublishTargets({
        initial: baseInitial,
        updated: baseInitial,
        selectedModels: [{ ...unchangedModel, existingEntry: { ...existing, enabled: false } }],
        sendPerProtocolUrls: true,
        routableProtos,
      }),
    ).toHaveLength(1);

    expect(
      selectEditAutoPublishTargets({
        initial: baseInitial,
        updated: baseInitial,
        selectedModels: [unchangedModel, { id: "model-new", protocols: ["chat"], selected: true }],
        sendPerProtocolUrls: true,
        routableProtos,
      }),
    ).toHaveLength(2);

    expect(
      selectEditAutoPublishTargets({
        initial: baseInitial,
        updated: baseInitial,
        selectedModels: [unchangedModel],
        sendPerProtocolUrls: true,
        routableProtos,
        explicitlyEnabledAutoPublish: true,
      }),
    ).toHaveLength(1);
  });

  it("suppresses failure toast when runAutoPublishRoutes is aborted", async () => {
    const ac = new AbortController();
    ac.abort();
    vi.spyOn(api.modelRouteGroups, "list").mockRejectedValue(
      new DOMException("Aborted", "AbortError"),
    );
    const toastAdd = vi.spyOn(toast, "add");

    await runAutoPublishRoutes({
      tenant: "acme",
      created: makeProvider(),
      targets: [{ backendModel: "model-0", modelSlug: "model-0", protocol: "chat" }],
      signal: ac.signal,
      t: ((k: string) => k) as never,
    });

    expect(toastAdd).not.toHaveBeenCalled();
  });
});
