import { fillInput } from "~/test/render";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { CreateCustomImagePage } from "~/features/custom-images/components/CreateCustomImagePage";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

beforeEach(() => {
  mocks.access.mockReturnValue(ACCESS);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.customImages, "renderSpec").mockResolvedValue({
    valid: true,
    violations: [],
    dockerfile: "FROM base",
    profile_script: "",
    spec_hash: "abc123",
  });
});

afterEach(() => vi.restoreAllMocks());

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const root = createRootRoute();
  const create = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/custom-images/new",
    component: () => <CreateCustomImagePage tenant="acme" />,
  });
  const list = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/config/custom-images",
    component: () => <div>image-list</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([create, list]),
    history: createMemoryHistory({ initialEntries: ["/t/acme/config/custom-images/new"] }),
  });
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return router;
}

describe("CreateCustomImagePage unsaved draft guard", () => {
  it("leaves without prompting when nothing was changed", async () => {
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole("link", { name: "取消" }));
    expect(await screen.findByText("image-list")).toBeInTheDocument();
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });

  it("asks before leaving with edits, stays on back-out and leaves on confirm", async () => {
    const user = userEvent.setup();
    const router = renderPage();
    await fillInput(user, await screen.findByLabelText("名称"), "Java 21");
    await user.click(screen.getByRole("link", { name: "取消" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(router.state.location.pathname).toBe("/t/acme/config/custom-images/new");
    expect(screen.getByLabelText("名称")).toHaveValue("Java 21");

    await user.click(screen.getByRole("link", { name: "取消" }));
    await user.click(await screen.findByRole("button", { name: "放弃修改" }));
    expect(await screen.findByText("image-list")).toBeInTheDocument();
  });
});
