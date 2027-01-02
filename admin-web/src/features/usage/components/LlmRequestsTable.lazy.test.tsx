import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { LlmRequestsTable } from "~/features/usage/components/LlmRequestsTable";
import { type UsageSearch, usageSearch } from "~/features/usage/search";
import { i18n } from "~/i18n";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => (
    <a href={to ?? "/"}>{children}</a>
  ),
}));

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

afterEach(() => vi.restoreAllMocks());

const TENANT_ACME = { id: "tnt_1", slug: "acme", name: "Acme", status: "active" as const };
const TENANT_GLOBEX = { id: "tnt_2", slug: "globex", name: "Globex", status: "active" as const };

const ADMIN_ACME: TenantAccess = {
  tenant: TENANT_ACME,
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const ADMIN_GLOBEX: TenantAccess = {
  ...ADMIN_ACME,
  tenant: TENANT_GLOBEX,
};

const REQUEST_ROW: components["schemas"]["LlmUsageRequest"] = {
  request_id: "lrq_lazy_1",
  occurred_at: "2026-10-23T02:15:04Z",
  project_id: "prj_1",
  project_label: "Alpha",
  user_id: "usr_1",
  member_label: "Alice <alice@example.com>",
  app: "claude_code",
  client_protocol: "anthropic",
  protocol_path: "model_gateway",
  requested_model: "claude-slug",
  served_model: "claude-sonnet-4-5",
  input_tokens: 100,
  output_tokens: 50,
  cache_read_tokens: 0,
  usage_status: "complete",
  cost_usd: "0.01",
  latency_ms: 400,
  status: "succeeded",
  error_class: "none",
  status_code: 200,
};

const BASE_SEARCH: UsageSearch = usageSearch.parse({
  view: "llm",
  llm_view: "requests",
  from: "2026-10-22",
  to: "2026-10-23",
  tz: "UTC",
});

function setup(search: UsageSearch = BASE_SEARCH, access: TenantAccess = ADMIN_ACME) {
  const listProviders = vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
    items: [
      { id: "mgw_1", name: "Anthropic Primary" },
      { id: "mgw_2", name: "OpenAI Backup" },
    ],
  } as never);
  const listRouteGroups = vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
    items: [
      { id: "mrg_1", name: "Claude Sonnet" },
      { id: "mrg_2", name: "GPT-5" },
    ],
  } as never);
  const listRequests = vi.spyOn(api.llmUsage, "listRequests").mockResolvedValue({
    from: "2026-10-22",
    to: "2026-10-23",
    tz: "UTC",
    items: [REQUEST_ROW],
  } as never);
  const listAttempts = vi.spyOn(api.llmUsage, "listRequestAttempts").mockResolvedValue({
    items: [],
  } as never);
  const onSearch = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const utils = render(
    <QueryClientProvider client={client}>
      <LlmRequestsTable
        access={access}
        filters={{ from: "2026-10-22", to: "2026-10-23", tz: "UTC" }}
        search={search}
        onSearch={onSearch}
      />
    </QueryClientProvider>,
  );
  return { ...utils, client, listProviders, listRouteGroups, listRequests, listAttempts, onSearch };
}

describe("LlmRequestsTable deferred pickers and lazy diagnostics drawer", () => {
  it("does not fetch providers or route groups while dropdowns remain closed, then fetches on open", async () => {
    const user = userEvent.setup();
    const { listProviders, listRouteGroups, listRequests, onSearch } = setup();

    await waitFor(() => expect(listRequests).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("Alice")).toBeVisible();
    expect(listProviders).not.toHaveBeenCalled();
    expect(listRouteGroups).not.toHaveBeenCalled();

    const providerCombo = screen.getByRole("combobox", { name: "供应商筛选" });
    await user.click(providerCombo);
    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(1));
    expect(listRouteGroups).not.toHaveBeenCalled();
    await user.click(await screen.findByRole("option", { name: "Anthropic Primary" }));
    expect(onSearch).toHaveBeenLastCalledWith(
      expect.objectContaining({ llm_provider: "mgw_1", req_cursor: undefined }),
    );

    const routeGroupCombo = screen.getByRole("combobox", { name: "路由组筛选" });
    await user.click(routeGroupCombo);
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(1));
    await user.click(await screen.findByRole("option", { name: "Claude Sonnet" }));
    expect(onSearch).toHaveBeenLastCalledWith(
      expect.objectContaining({ llm_route_group: "mrg_1", req_cursor: undefined }),
    );
  });

  it("enables only the active URL filter query to resolve friendly labels on deep links", async () => {
    const { listProviders, listRouteGroups } = setup({
      ...BASE_SEARCH,
      llm_provider: "mgw_1",
    });

    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(1));
    expect(listRouteGroups).not.toHaveBeenCalled();
    const providerCombo = screen.getByRole("combobox", { name: "供应商筛选" });
    await waitFor(() => expect(providerCombo).toHaveTextContent("Anthropic Primary"));
  });

  it("resets picker opened state when switching tenants", async () => {
    const user = userEvent.setup();
    const { rerender, client, listProviders, onSearch } = setup();

    await user.click(screen.getByRole("combobox", { name: "供应商筛选" }));
    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(1));
    listProviders.mockClear();

    rerender(
      <QueryClientProvider client={client}>
        <LlmRequestsTable
          access={ADMIN_GLOBEX}
          filters={{ from: "2026-10-22", to: "2026-10-23", tz: "UTC" }}
          search={BASE_SEARCH}
          onSearch={onSearch}
        />
      </QueryClientProvider>,
    );

    await screen.findByText("Alice");
    expect(listProviders).not.toHaveBeenCalled();
  });

  it("lazily loads RequestDiagnosticsDrawer only when inspecting a gateway request", async () => {
    const user = userEvent.setup();
    const { listAttempts } = setup();

    expect(await screen.findByText("Alice")).toBeVisible();
    expect(listAttempts).not.toHaveBeenCalled();
    expect(screen.queryByRole("dialog")).toBeNull();

    await user.click(screen.getByRole("button", { name: "详情" }));
    const drawer = await screen.findByRole("dialog", {
      name: i18n.t("llmUsage:requests.diagnostics.title"),
    });
    expect(drawer).toBeVisible();
    await waitFor(() => expect(listAttempts).toHaveBeenCalledTimes(1));
  });

  it("keeps provider and route-group selectors usable after a failed open and recovers via refetch on reopen", async () => {
    const user = userEvent.setup();
    const { listProviders, listRouteGroups } = setup();
    listProviders
      .mockRejectedValueOnce(new Error("transient providers error"))
      .mockResolvedValueOnce({ items: [{ id: "mgw_1", name: "Anthropic Primary" }] } as never);
    listRouteGroups
      .mockRejectedValueOnce(new Error("transient route groups error"))
      .mockResolvedValueOnce({ items: [{ id: "mrg_1", name: "Claude Sonnet" }] } as never);

    expect(await screen.findByText("Alice")).toBeVisible();

    const providerCombo = screen.getByRole("combobox", { name: "供应商筛选" });
    await user.click(providerCombo);
    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(1));
    await user.keyboard("{Escape}");
    expect(screen.getByRole("combobox", { name: "供应商筛选" })).toBeVisible();

    await user.click(screen.getByRole("combobox", { name: "供应商筛选" }));
    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole("option", { name: "Anthropic Primary" })).toBeVisible();
    await user.keyboard("{Escape}");

    const routeGroupCombo = screen.getByRole("combobox", { name: "路由组筛选" });
    await user.click(routeGroupCombo);
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(1));
    await user.keyboard("{Escape}");
    expect(screen.getByRole("combobox", { name: "路由组筛选" })).toBeVisible();

    await user.click(screen.getByRole("combobox", { name: "路由组筛选" }));
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole("option", { name: "Claude Sonnet" })).toBeVisible();
  });

  it("keeps deep-linked provider and route-group selectors visible after initial fetch failure and resolves labels on open", async () => {
    const user = userEvent.setup();
    const listProviders = vi
      .spyOn(api.modelGateway, "listProviders")
      .mockRejectedValueOnce(new Error("provider lookup failed"))
      .mockResolvedValueOnce({ items: [{ id: "mgw_1", name: "Anthropic Primary" }] } as never);
    const listRouteGroups = vi
      .spyOn(api.modelRouteGroups, "list")
      .mockRejectedValueOnce(new Error("route group lookup failed"))
      .mockResolvedValueOnce({ items: [{ id: "mrg_1", name: "Claude Sonnet" }] } as never);
    vi.spyOn(api.llmUsage, "listRequests").mockResolvedValue({
      from: "2026-10-22",
      to: "2026-10-23",
      tz: "UTC",
      items: [REQUEST_ROW],
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <LlmRequestsTable
          access={ADMIN_ACME}
          filters={{ from: "2026-10-22", to: "2026-10-23", tz: "UTC" }}
          search={{ ...BASE_SEARCH, llm_provider: "mgw_1", llm_route_group: "mrg_1" }}
          onSearch={vi.fn()}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(1));

    const providerCombo = screen.getByRole("combobox", { name: "供应商筛选" });
    const routeGroupCombo = screen.getByRole("combobox", { name: "路由组筛选" });
    expect(providerCombo).toBeVisible();
    expect(providerCombo).toHaveTextContent("mgw_1");
    expect(routeGroupCombo).toBeVisible();
    expect(routeGroupCombo).toHaveTextContent("mrg_1");

    await user.click(providerCombo);
    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(providerCombo).toHaveTextContent("Anthropic Primary"));
    await user.keyboard("{Escape}");

    await user.click(routeGroupCombo);
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(routeGroupCombo).toHaveTextContent("Claude Sonnet"));
  });

  it("keeps provider and route-group dropdowns open when async queries resolve >60 options mid-open", async () => {
    const user = userEvent.setup();
    let resolveProviders!: (val: unknown) => void;
    let resolveRouteGroups!: (val: unknown) => void;
    const listProviders = vi.spyOn(api.modelGateway, "listProviders").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveProviders = resolve;
        }) as never,
    );
    const listRouteGroups = vi.spyOn(api.modelRouteGroups, "list").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveRouteGroups = resolve;
        }) as never,
    );
    vi.spyOn(api.llmUsage, "listRequests").mockResolvedValue({
      from: "2026-10-22",
      to: "2026-10-23",
      tz: "UTC",
      items: [REQUEST_ROW],
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <LlmRequestsTable
          access={ADMIN_ACME}
          filters={{ from: "2026-10-22", to: "2026-10-23", tz: "UTC" }}
          search={BASE_SEARCH}
          onSearch={vi.fn()}
        />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Alice")).toBeVisible();

    await user.click(screen.getByRole("combobox", { name: "供应商筛选" }));
    await waitFor(() => expect(listProviders).toHaveBeenCalledTimes(1));
    resolveProviders({
      items: Array.from({ length: 80 }, (_, i) => ({
        id: `mgw_${i}`,
        name: `Provider ${String(i).padStart(2, "0")}`,
      })),
    });
    expect(await screen.findByRole("option", { name: "Provider 00" })).toBeVisible();
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("combobox", { name: "路由组筛选" }));
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(1));
    resolveRouteGroups({
      items: Array.from({ length: 80 }, (_, i) => ({
        id: `mrg_${i}`,
        name: `Route Group ${String(i).padStart(2, "0")}`,
      })),
    });
    expect(await screen.findByRole("option", { name: "Route Group 00" })).toBeVisible();
  });
});
