import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { LlmBackendCostsView } from "~/features/usage/components/LlmBackendCostsView";
import { type UsageSearch, usageSearch } from "~/features/usage/search";

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

afterEach(() => vi.restoreAllMocks());

const ADMIN: TenantAccess = {
  tenant: { id: "tnt_1", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const today = new Date().toISOString().slice(0, 10);
const BASE_SEARCH: UsageSearch = usageSearch.parse({
  view: "llm",
  llm_view: "backend_costs",
  from: today,
  to: today,
  tz: "UTC",
});

function setup(search: UsageSearch = BASE_SEARCH) {
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_1",
    slug: "acme",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      record_backend_cost: true,
    },
  } as never);
  const listCosts = vi.spyOn(api.llmUsage, "listBackendCosts").mockResolvedValue({
    from: today,
    to: today,
    totals: [],
    items: [],
  } as never);
  const listProviders = vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
    items: [
      { id: "mgw_1", name: "sub2api" },
      { id: "mgw_2", name: "new-api" },
    ],
  } as never);
  const onSearch = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <LlmBackendCostsView
        access={ADMIN}
        from={today}
        to={today}
        search={search}
        onSearch={onSearch}
      />
    </QueryClientProvider>,
  );
  return { listCosts, listProviders, onSearch };
}

describe("LlmBackendCostsView deferred provider filter", () => {
  it("defers allGatewayProvidersQuery on mount until the provider filter opens", async () => {
    const user = userEvent.setup();
    const { listCosts, listProviders, onSearch } = setup();

    await waitFor(() => expect(listCosts).toHaveBeenCalledTimes(1));
    expect(listProviders).not.toHaveBeenCalled();

    const combo = await screen.findByRole("combobox", { name: "连接" });
    await user.click(combo);
    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(1));
    await user.click(await screen.findByRole("option", { name: "new-api" }));
    expect(onSearch).toHaveBeenLastCalledWith(
      expect.objectContaining({
        view: "llm",
        llm_view: "backend_costs",
        bc_provider: "mgw_2",
        bc_cursor: undefined,
      }),
    );
  });

  it("fetches providers on mount when bc_provider is already present in URL to resolve its friendly name", async () => {
    const { listProviders } = setup({ ...BASE_SEARCH, bc_provider: "mgw_2" });

    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(1));
    const combo = await screen.findByRole("combobox", { name: "连接" });
    await waitFor(() => expect(combo).toHaveTextContent("new-api"));
  });

  it("keeps the provider filter visible after a failed open and recovers via refetch on reopen", async () => {
    const user = userEvent.setup();
    const { listCosts, listProviders } = setup();
    listProviders
      .mockRejectedValueOnce(new Error("transient error"))
      .mockResolvedValueOnce({ items: [{ id: "mgw_2", name: "new-api" }] } as never);

    await waitFor(() => expect(listCosts).toHaveBeenCalledTimes(1));
    const combo = await screen.findByRole("combobox", { name: "连接" });

    await user.click(combo);
    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(1));
    await user.keyboard("{Escape}");
    expect(screen.getByRole("combobox", { name: "连接" })).toBeVisible();

    await user.click(screen.getByRole("combobox", { name: "连接" }));
    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole("option", { name: "new-api" })).toBeVisible();
  });
});
