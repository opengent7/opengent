import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { z } from "zod";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { ProjectDetailPage } from "~/features/projects/components/ProjectDetailPage";
import { PROJECT_TABS } from "~/features/projects/search";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const PROJECT: components["schemas"]["Project"] = {
  id: "prj_1",
  slug: "core",
  name: "Core",
  description: "Main project",
  status: "active",
  member_count: 1,
  instance_count: 0,
  model_key_issuers: "inherit",
  created_at: "2026-10-01T00:00:00Z",
};

beforeEach(() => {
  mocks.access.mockReturnValue(ACCESS);
  vi.spyOn(api.projects, "get").mockResolvedValue(PROJECT);
  vi.spyOn(api.projects, "listMembers").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    security_policy: { model_gateway_default_models: {} },
  } as never);
  vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] } as never);
});

afterEach(() => vi.restoreAllMocks());

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const list = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/projects",
    component: () => <div>project-list</div>,
  });
  const detail = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/projects/$projectId",
    validateSearch: z.object({ tab: z.enum(PROJECT_TABS).catch("overview").default("overview") }),
    component: function Detail() {
      const { tenantSlug, projectId } = detail.useParams();
      const { tab } = detail.useSearch();
      return (
        <ProjectDetailPage
          tenant={tenantSlug}
          projectId={projectId}
          tab={tab}
          instanceFilters={{}}
        />
      );
    },
  });
  const router = createRouter({
    routeTree: root.addChildren([list, detail]),
    history: createMemoryHistory({ initialEntries: ["/t/acme/projects/prj_1"] }),
  });
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}

describe("ProjectDetailPage unsaved changes guard", () => {
  it("blocks tab switch and route exit while dirty, cancels cleanly, and allows discard", async () => {
    const user = userEvent.setup();
    const router = renderPage();
    const nameInput = await screen.findByLabelText("名称");
    expect(nameInput).toHaveValue("Core");

    await user.clear(nameInput);
    await user.type(nameInput, "Core Renamed");

    // Attempt switching to Members tab -> blocked
    await user.click(screen.getByRole("tab", { name: "成员" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();

    // Cancel keeps edit intact on overview tab
    await user.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(screen.getByLabelText("名称")).toHaveValue("Core Renamed");
    expect(router.state.location.search.tab).not.toBe("members");

    // Confirm discard proceeds to Members tab
    await user.click(screen.getByRole("tab", { name: "成员" }));
    await user.click(await screen.findByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(router.state.location.search.tab).toBe("members"));
  });

  it("clears dirty state after saving so switching tabs does not prompt", async () => {
    const user = userEvent.setup();
    const updated = { ...PROJECT, name: "Core Saved" };
    vi.spyOn(api.projects, "update").mockResolvedValue(updated);
    const getSpy = vi.spyOn(api.projects, "get").mockResolvedValue(PROJECT);

    const router = renderPage();
    const nameInput = await screen.findByLabelText("名称");
    await user.clear(nameInput);
    await user.type(nameInput, "Core Saved");

    getSpy.mockResolvedValue(updated);
    const overviewForm = nameInput.closest("form")!;
    const saveBtn = within(overviewForm).getByRole("button", { name: "保存" });
    await user.click(saveBtn);
    await waitFor(() => expect(saveBtn).toBeDisabled());

    await user.click(screen.getByRole("tab", { name: "成员" }));
    await waitFor(() => expect(router.state.location.search.tab).toBe("members"));
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });
});
