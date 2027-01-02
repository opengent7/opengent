import { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  type GatewayProvider,
  gatewayProviderQuery,
  gatewayProvidersPageQuery,
} from "~/features/model-gateway/api";
import {
  getProviderTabs,
  type ProviderTab,
  resolveEffectiveProviderTab,
  shouldPrefetchProviderModelSync,
  tabMayResolveToModels,
} from "~/features/model-gateway/search";
import { Route as ProviderRoute } from "~/routes/_app/t/$tenantSlug/config/model-gateway/$providerId";

type LoaderFn = (args: {
  context: { queryClient: QueryClient };
  params: { tenantSlug: string; providerId: string };
  deps: { tab?: ProviderTab };
  abortController?: AbortController;
  preload?: boolean;
}) => unknown;

const runLoader = ProviderRoute.options.loader as LoaderFn;

function makeProvider(
  kind: GatewayProvider["provider_kind"],
  id = "prv_1",
  overrides: Partial<GatewayProvider> = {},
): GatewayProvider {
  return {
    id,
    name: kind === "native" ? "Anthropic" : "LiteLLM Connector",
    provider_kind: kind,
    plugin_key: kind === "native" ? "opengent" : "litellm",
    status: "active",
    conversion: kind === "native" ? "opengent" : "backend",
    fetch_models: true,
    allowed_project_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
    ...overrides,
  } as unknown as GatewayProvider;
}

function mockCommonSpies(provider: GatewayProvider) {
  const getProvider = vi.spyOn(api.modelGateway, "getProvider").mockResolvedValue(provider);
  const getSync = vi.spyOn(api.modelGateway, "getProviderModelSync").mockResolvedValue({} as never);
  const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  const listAccounts = vi
    .spyOn(api.modelGateway, "listAccounts")
    .mockResolvedValue({ items: [] } as never);
  const listCatalog = vi
    .spyOn(api.modelGateway, "listModelCatalogEntries")
    .mockResolvedValue({ items: [] } as never);
  const listHealth = vi
    .spyOn(api.modelRouteGroups, "listHealth")
    .mockResolvedValue({ items: [] } as never);
  return { getProvider, getSync, listProjects, listAccounts, listCatalog, listHealth };
}

async function flushMicrotasks() {
  await Promise.resolve();
  await Promise.resolve();
  await new Promise((resolve) => setTimeout(resolve, 0));
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("$providerId route loader", () => {
  it("makes 0 globalRouteHealthQuery calls for non-native external_connector providers on cold load", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { getProvider, listAccounts, listHealth } = mockCommonSpies(
      makeProvider("external_connector", "prv_ext"),
    );

    await runLoader({
      context: { queryClient: qc },
      params: { tenantSlug: "acme", providerId: "prv_ext" },
      deps: { tab: undefined },
      abortController: new AbortController(),
    });
    await flushMicrotasks();

    expect(getProvider).toHaveBeenCalledTimes(1);
    expect(listAccounts).toHaveBeenCalledTimes(1);
    expect(listHealth).toHaveBeenCalledTimes(0);
    qc.clear();
  });

  it("makes 0 globalRouteHealthQuery calls for cached non-native providers", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const provider = makeProvider("external_connector", "prv_ext");
    qc.setQueryData(gatewayProviderQuery("acme", "prv_ext").queryKey, provider);
    const { listHealth } = mockCommonSpies(provider);

    await runLoader({
      context: { queryClient: qc },
      params: { tenantSlug: "acme", providerId: "prv_ext" },
      deps: { tab: "accounts" },
      abortController: new AbortController(),
    });
    await flushMicrotasks();

    expect(listHealth).toHaveBeenCalledTimes(0);
    qc.clear();
  });

  it("prefetches globalRouteHealthQuery on cold load once provider resolves as native", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const provider = makeProvider("native", "prv_nat");
    let resolveProvider!: (value: GatewayProvider) => void;
    const { getProvider, listHealth } = mockCommonSpies(provider);
    getProvider.mockImplementationOnce(
      () =>
        new Promise<GatewayProvider>((resolve) => {
          resolveProvider = resolve;
        }),
    );

    await runLoader({
      context: { queryClient: qc },
      params: { tenantSlug: "acme", providerId: "prv_nat" },
      deps: { tab: undefined },
      abortController: new AbortController(),
    });
    await flushMicrotasks();
    expect(listHealth).toHaveBeenCalledTimes(0);

    resolveProvider(provider);
    await flushMicrotasks();
    expect(listHealth).toHaveBeenCalledTimes(1);
    qc.clear();
  });

  it("prefetches globalRouteHealthQuery immediately without waterfall when native provider is cached in list page", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const provider = makeProvider("native", "prv_nat");
    qc.setQueryData(gatewayProvidersPageQuery("acme").queryKey, { items: [provider] });
    const { getProvider, listHealth } = mockCommonSpies(provider);
    getProvider.mockImplementationOnce(() => new Promise<GatewayProvider>(() => undefined));

    await runLoader({
      context: { queryClient: qc },
      params: { tenantSlug: "acme", providerId: "prv_nat" },
      deps: { tab: "accounts" },
      abortController: new AbortController(),
    });
    await flushMicrotasks();

    expect(listHealth).toHaveBeenCalledTimes(1);
    qc.clear();
  });

  it("skips globalRouteHealthQuery on models tab even for native providers", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const provider = makeProvider("native", "prv_nat");
    qc.setQueryData(gatewayProviderQuery("acme", "prv_nat").queryKey, provider);
    const { listCatalog, listHealth } = mockCommonSpies(provider);

    await runLoader({
      context: { queryClient: qc },
      params: { tenantSlug: "acme", providerId: "prv_nat" },
      deps: { tab: "models" },
      abortController: new AbortController(),
    });
    await flushMicrotasks();

    expect(listCatalog).toHaveBeenCalledTimes(1);
    expect(listHealth).toHaveBeenCalledTimes(0);
    qc.clear();
  });

  it("does not prefetch globalRouteHealthQuery if navigation aborts before cold provider load finishes", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const provider = makeProvider("native", "prv_nat");
    let resolveProvider!: (value: GatewayProvider) => void;
    const { getProvider, listHealth } = mockCommonSpies(provider);
    getProvider.mockImplementationOnce(
      () =>
        new Promise<GatewayProvider>((resolve) => {
          resolveProvider = resolve;
        }),
    );
    const abortController = new AbortController();

    await runLoader({
      context: { queryClient: qc },
      params: { tenantSlug: "acme", providerId: "prv_nat" },
      deps: { tab: undefined },
      abortController,
    });
    abortController.abort();
    resolveProvider(provider);
    await flushMicrotasks();

    expect(listHealth).toHaveBeenCalledTimes(0);
    qc.clear();
  });

<<<<<<< HEAD
  describe("provider tab resolution helpers", () => {
    it("returns native and external tab lists matching ProviderDetailPage", () => {
      expect(getProviderTabs("native")).toEqual(["accounts", "models"]);
      expect(getProviderTabs("external_connector")).toEqual([
        "models",
        "externalAccounts",
        "externalUsage",
        "reconciliation",
      ]);
    });

    it.each<{
      kind: GatewayProvider["provider_kind"];
      tab: ProviderTab | undefined;
      expected: ProviderTab;
    }>([
      { kind: "native", tab: undefined, expected: "accounts" },
      { kind: "native", tab: "accounts", expected: "accounts" },
      { kind: "native", tab: "models", expected: "models" },
      { kind: "native", tab: "externalAccounts", expected: "accounts" },
      { kind: "native", tab: "externalUsage", expected: "accounts" },
      { kind: "native", tab: "reconciliation", expected: "accounts" },
      { kind: "external_connector", tab: undefined, expected: "models" },
      { kind: "external_connector", tab: "accounts", expected: "models" },
      { kind: "external_connector", tab: "models", expected: "models" },
      { kind: "external_connector", tab: "externalAccounts", expected: "externalAccounts" },
      { kind: "external_connector", tab: "externalUsage", expected: "externalUsage" },
      { kind: "external_connector", tab: "reconciliation", expected: "reconciliation" },
    ])("resolves $kind + tab=$tab to $expected", ({ kind, tab, expected }) => {
      expect(resolveEffectiveProviderTab({ provider_kind: kind }, tab)).toBe(expected);
    });

    it("identifies tabs that may resolve to models and respects fetch_models !== false", () => {
      expect(tabMayResolveToModels(undefined)).toBe(true);
      expect(tabMayResolveToModels("accounts")).toBe(true);
      expect(tabMayResolveToModels("models")).toBe(true);
      expect(tabMayResolveToModels("externalAccounts")).toBe(false);
      expect(tabMayResolveToModels("externalUsage")).toBe(false);
      expect(tabMayResolveToModels("reconciliation")).toBe(false);

      expect(
        shouldPrefetchProviderModelSync(
          { provider_kind: "native", fetch_models: undefined },
          "models",
        ),
      ).toBe(true);
      expect(
        shouldPrefetchProviderModelSync({ provider_kind: "native", fetch_models: false }, "models"),
      ).toBe(false);
      expect(
        shouldPrefetchProviderModelSync(
          { provider_kind: "external_connector", fetch_models: true },
          "accounts",
        ),
      ).toBe(true);
      expect(
        shouldPrefetchProviderModelSync(
          { provider_kind: "external_connector", fetch_models: false },
          undefined,
        ),
      ).toBe(false);
    });
  });

  describe("modelSyncQuery prefetch gating", () => {
    const matrix: {
      label: string;
      kind: GatewayProvider["provider_kind"];
      fetchModels: boolean;
      tab: ProviderTab | undefined;
      expectedCalls: number;
    }[] = [
      {
        label: "native + default tab + fetch_models=true",
        kind: "native",
        fetchModels: true,
        tab: undefined,
        expectedCalls: 0,
      },
      {
        label: "native + accounts tab + fetch_models=true",
        kind: "native",
        fetchModels: true,
        tab: "accounts",
        expectedCalls: 0,
      },
      {
        label: "native + reconciliation tab + fetch_models=true",
        kind: "native",
        fetchModels: true,
        tab: "reconciliation",
        expectedCalls: 0,
      },
      {
        label: "native + models tab + fetch_models=true",
        kind: "native",
        fetchModels: true,
        tab: "models",
        expectedCalls: 1,
      },
      {
        label: "native + models tab + fetch_models=false",
        kind: "native",
        fetchModels: false,
        tab: "models",
        expectedCalls: 0,
      },
      {
        label: "external + default tab + fetch_models=true",
        kind: "external_connector",
        fetchModels: true,
        tab: undefined,
        expectedCalls: 1,
      },
      {
        label: "external + accounts tab + fetch_models=true",
        kind: "external_connector",
        fetchModels: true,
        tab: "accounts",
        expectedCalls: 1,
      },
      {
        label: "external + models tab + fetch_models=true",
        kind: "external_connector",
        fetchModels: true,
        tab: "models",
        expectedCalls: 1,
      },
      {
        label: "external + default tab + fetch_models=false",
        kind: "external_connector",
        fetchModels: false,
        tab: undefined,
        expectedCalls: 0,
      },
      {
        label: "external + accounts tab + fetch_models=false",
        kind: "external_connector",
        fetchModels: false,
        tab: "accounts",
        expectedCalls: 0,
      },
      {
        label: "external + models tab + fetch_models=false",
        kind: "external_connector",
        fetchModels: false,
        tab: "models",
        expectedCalls: 0,
      },
      {
        label: "external + externalAccounts tab + fetch_models=true",
        kind: "external_connector",
        fetchModels: true,
        tab: "externalAccounts",
        expectedCalls: 0,
      },
      {
        label: "external + externalUsage tab + fetch_models=true",
        kind: "external_connector",
        fetchModels: true,
        tab: "externalUsage",
        expectedCalls: 0,
      },
      {
        label: "external + reconciliation tab + fetch_models=true",
        kind: "external_connector",
        fetchModels: true,
        tab: "reconciliation",
        expectedCalls: 0,
      },
    ];

    it.each(matrix)(
      "warm direct cache: $label -> $expectedCalls modelSyncQuery call(s)",
      async ({ kind, fetchModels, tab, expectedCalls }) => {
        const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
        const provider = makeProvider(kind, "prv_warm", { fetch_models: fetchModels });
        qc.setQueryData(gatewayProviderQuery("acme", "prv_warm").queryKey, provider);
        const { getSync } = mockCommonSpies(provider);

        await runLoader({
          context: { queryClient: qc },
          params: { tenantSlug: "acme", providerId: "prv_warm" },
          deps: { tab },
          abortController: new AbortController(),
        });
        await flushMicrotasks();

        expect(getSync).toHaveBeenCalledTimes(expectedCalls);
        qc.clear();
      },
    );

    it.each(matrix)(
      "cold cache: $label -> $expectedCalls modelSyncQuery call(s)",
      async ({ kind, fetchModels, tab, expectedCalls }) => {
        const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
        const provider = makeProvider(kind, "prv_cold", { fetch_models: fetchModels });
        const { getSync } = mockCommonSpies(provider);

        await runLoader({
          context: { queryClient: qc },
          params: { tenantSlug: "acme", providerId: "prv_cold" },
          deps: { tab },
          abortController: new AbortController(),
        });
        await flushMicrotasks();

        expect(getSync).toHaveBeenCalledTimes(expectedCalls);
        qc.clear();
      },
    );

    it.each<{
      label: string;
      kind: GatewayProvider["provider_kind"];
      tab: ProviderTab | undefined;
    }>([
      { label: "native + models tab", kind: "native", tab: "models" },
      { label: "external + default tab", kind: "external_connector", tab: undefined },
      { label: "external + accounts tab", kind: "external_connector", tab: "accounts" },
    ])(
      "prefetches modelSyncQuery immediately in parallel when $label is cached in list page",
      async ({ kind, tab }) => {
        const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
        const provider = makeProvider(kind, "prv_list", { fetch_models: true });
        qc.setQueryData(gatewayProvidersPageQuery("acme").queryKey, { items: [provider] });
        const { getProvider, getSync } = mockCommonSpies(provider);
        getProvider.mockImplementationOnce(() => new Promise<GatewayProvider>(() => undefined));

        await runLoader({
          context: { queryClient: qc },
          params: { tenantSlug: "acme", providerId: "prv_list" },
          deps: { tab },
          abortController: new AbortController(),
        });
        await flushMicrotasks();

        expect(getSync).toHaveBeenCalledTimes(1);
        qc.clear();
      },
    );

    it("waits for cold provider load before prefetching modelSyncQuery on models tab and skips if aborted", async () => {
      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const provider = makeProvider("native", "prv_cold_wait", { fetch_models: true });
      let resolveProvider!: (value: GatewayProvider) => void;
      const { getProvider, getSync } = mockCommonSpies(provider);
      getProvider.mockImplementationOnce(
        () =>
          new Promise<GatewayProvider>((resolve) => {
            resolveProvider = resolve;
          }),
      );

      await runLoader({
        context: { queryClient: qc },
        params: { tenantSlug: "acme", providerId: "prv_cold_wait" },
        deps: { tab: "models" },
        abortController: new AbortController(),
      });
      await flushMicrotasks();
      expect(getSync).toHaveBeenCalledTimes(0);

      resolveProvider(provider);
      await flushMicrotasks();
      expect(getSync).toHaveBeenCalledTimes(1);

      const abortedQc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      let resolveAborted!: (value: GatewayProvider) => void;
      getProvider.mockImplementationOnce(
        () =>
          new Promise<GatewayProvider>((resolve) => {
            resolveAborted = resolve;
          }),
      );
      const abortController = new AbortController();

      await runLoader({
        context: { queryClient: abortedQc },
        params: { tenantSlug: "acme", providerId: "prv_cold_abort" },
        deps: { tab: "models" },
        abortController,
      });
      abortController.abort();
      resolveAborted(makeProvider("native", "prv_cold_abort", { fetch_models: true }));
      await flushMicrotasks();

      expect(getSync).toHaveBeenCalledTimes(1);
      qc.clear();
      abortedQc.clear();
    });

    it("prefetches modelSyncQuery when stale list cache had fetch_models=false but fresh provider has fetch_models=true", async () => {
      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const stale = makeProvider("native", "prv_flip", { fetch_models: false });
      const fresh = makeProvider("native", "prv_flip", { fetch_models: true });
      qc.setQueryData(gatewayProvidersPageQuery("acme").queryKey, { items: [stale] });
      const { getSync } = mockCommonSpies(fresh);

      await runLoader({
        context: { queryClient: qc },
        params: { tenantSlug: "acme", providerId: "prv_flip" },
        deps: { tab: "models" },
        abortController: new AbortController(),
      });
      await flushMicrotasks();

      expect(getSync).toHaveBeenCalledTimes(1);
      qc.clear();
    });

    it("does not prefetch modelSyncQuery when preload is true or cold provider fetch rejects", async () => {
      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const provider = makeProvider("external_connector", "prv_preload", { fetch_models: true });
      qc.setQueryData(gatewayProviderQuery("acme", "prv_preload").queryKey, provider);
      const { getProvider, getSync } = mockCommonSpies(provider);

      await runLoader({
        context: { queryClient: qc },
        params: { tenantSlug: "acme", providerId: "prv_preload" },
        deps: { tab: "models" },
        abortController: new AbortController(),
        preload: true,
      });
      await flushMicrotasks();
      expect(getSync).toHaveBeenCalledTimes(0);

      const errQc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      getProvider.mockRejectedValueOnce(new Error("boom"));
      await runLoader({
        context: { queryClient: errQc },
        params: { tenantSlug: "acme", providerId: "prv_err" },
        deps: { tab: "models" },
        abortController: new AbortController(),
      });
      await flushMicrotasks();
      expect(getSync).toHaveBeenCalledTimes(0);

      qc.clear();
      errQc.clear();
    });
  });

  it("skips gatewayAccountsQuery for cached external_connector on default and models tabs", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const extProvider = makeProvider("external_connector", "prv_ext", { fetch_models: false });
    qc.setQueryData(gatewayProviderQuery("acme", "prv_ext").queryKey, extProvider);
    const { listAccounts, listCatalog } = mockCommonSpies(extProvider);

    await runLoader({
      context: { queryClient: qc },
      params: { tenantSlug: "acme", providerId: "prv_ext" },
      deps: { tab: undefined },
      abortController: new AbortController(),
    });
    await flushMicrotasks();

    expect(listAccounts).toHaveBeenCalledTimes(0);
    expect(listCatalog).toHaveBeenCalledTimes(0);

    await runLoader({
      context: { queryClient: qc },
      params: { tenantSlug: "acme", providerId: "prv_ext" },
      deps: { tab: "models" },
      abortController: new AbortController(),
    });
    await flushMicrotasks();

    expect(listCatalog).toHaveBeenCalledTimes(1);
    expect(listAccounts).toHaveBeenCalledTimes(0);
    qc.clear();
  });
});
