import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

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
  it("gates tenantProjectsQuery until PolicySimulatorSheet opens", async () => {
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
});
