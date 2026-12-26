import { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  type GatewayProvider,
  gatewayProviderQuery,
  gatewayProvidersPageQuery,
} from "~/features/model-gateway/api";
import { Route as ProviderRoute } from "~/routes/_app/t/$tenantSlug/config/model-gateway/$providerId";

type LoaderFn = (args: {
  context: { queryClient: QueryClient };
  params: { tenantSlug: string; providerId: string };
  deps: { tab?: "accounts" | "models" | "externalAccounts" | "externalUsage" | "reconciliation" };
  abortController?: AbortController;
}) => unknown;

const runLoader = ProviderRoute.options.loader as LoaderFn;

function makeProvider(kind: GatewayProvider["provider_kind"], id = "prv_1"): GatewayProvider {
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
});
