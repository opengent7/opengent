import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { i18n } from "~/i18n";
import { api } from "~/api/client";
import { RouteGroupsPage } from "~/features/model-gateway/components/RouteGroupsPage";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));

vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: () => ({
    tenant: { id: "tnt_1", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  }),
  useCurrentTenant: () => ({ id: "tnt_1", slug: "acme", name: "Acme", status: "active" }),
}));

vi.mock("~/features/access/permissions", async (orig) => {
  const mod = await orig<typeof import("~/features/access/permissions")>();
  return {
    ...mod,
    useCan: () => true,
  };
});

afterEach(() => vi.restoreAllMocks());

describe("RouteGroupsPage", () => {
  it("gates tenantProjectsQuery until the simulator project picker opens", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelRouteGroups, "listHealth").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      security_policy: {},
      model_gateway_auto_group: { enabled: false },
    } as never);
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Alpha", slug: "alpha" }],
    } as never);

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={qc}>
        <RouteGroupsPage tenant="acme" />
      </QueryClientProvider>,
    );

    const simBtn = await screen.findByRole("button", { name: "模拟路由" });
    await waitFor(() => expect(api.modelRouteGroups.list).toHaveBeenCalled());
    expect(listProjects).not.toHaveBeenCalled();

    await user.click(simBtn);
    const projectCombo = await screen.findByRole("combobox", {
      name: i18n.t("modelGateway:policies.simulator.projectId"),
    });
    expect(listProjects).not.toHaveBeenCalled();

    await user.click(projectCombo);
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
  });

  it("lazy-loads RouteGroupEditorSheet on create and GatewayHealthOverviewBody on health tab", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelRouteGroups, "listHealth").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      security_policy: {},
      model_gateway_auto_group: { enabled: false },
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={qc}>
        <RouteGroupsPage tenant="acme" />
      </QueryClientProvider>,
    );

    const createButtons = await screen.findAllByRole("button", { name: "新建路由组" });
    await user.click(createButtons[0]!);
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    await user.click(screen.getByRole("tab", { name: "实时健康与冷却" }));
    expect(await screen.findByRole("link", { name: "请求明细" })).toBeVisible();
  });

  it("caps visible member chips per card at 8 with show-more expansion and skips listProviders when health already provides names", async () => {
    const user = userEvent.setup();
    const members = Array.from({ length: 24 }, (_, i) => ({
      id: `mrm_${i}`,
      provider_id: `mgw_${i % 2}`,
      backend_model: `model-${String(i).padStart(2, "0")}`,
      backend_route_ref: "",
      protocol: "anthropic" as const,
      priority: i,
      weight: 1,
      enabled: true,
    }));
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [
        {
          id: "mrg_big",
          name: "Large Group",
          model_slug: "large-slug",
          description: "",
          strategy: "order",
          status: "published",
          draft_version: 1,
          published_revision_id: "mrr_1",
          members,
          allowed_project_ids: [],
          created_at: "2026-12-05T08:00:00Z",
          updated_at: "2026-12-05T08:00:00Z",
        },
      ],
    } as never);
    const listProviders = vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
      items: [],
    });
    vi.spyOn(api.modelRouteGroups, "listHealth").mockResolvedValue({
      items: [
        {
          route_group_id: "mrg_big",
          health: {
            route_group_id: "mrg_big",
            published: true,
            route_group_status: "published",
            strategy: "order",
            gateway_reachable: true,
            checked_at: "2026-12-05T10:00:00Z",
            members: [
              {
                member_index: 0,
                provider_id: "mgw_0",
                provider_name: "Alpha Provider",
                provider_kind: "native",
                provider_status: "active",
                backend_model: "model-00",
                protocol: "anthropic",
                priority: 0,
                weight: 1,
                enabled: true,
                status: "healthy",
                accounts: [],
              },
              {
                member_index: 1,
                provider_id: "mgw_1",
                provider_name: "Beta Provider",
                provider_kind: "native",
                provider_status: "active",
                backend_model: "model-01",
                protocol: "anthropic",
                priority: 1,
                weight: 1,
                enabled: true,
                status: "healthy",
                accounts: [],
              },
            ],
          },
        },
      ],
    } as never);
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      security_policy: {},
      model_gateway_auto_group: { enabled: false },
    } as never);

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={qc}>
        <RouteGroupsPage tenant="acme" />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("model-00")).toBeVisible();
    expect(screen.getByText("model-07")).toBeVisible();
    expect(screen.queryByText("model-08")).toBeNull();
    expect(listProviders).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "显示其余 16 个" }));
    expect(screen.getByText("model-23")).toBeVisible();
    expect(screen.getByRole("button", { name: "收起" })).toBeVisible();
  });
});
