import { fillInput } from "~/test/render";
import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { NoAccessPage } from "~/features/auth/components/NoAccessPage";
import "~/i18n";

type Me = components["schemas"]["Me"];
type Membership = components["schemas"]["TenantMembership"];

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeMe(tenants: Membership[]): Me {
  return {
    user: {
      id: "usr_1",
      email: "alice@example.com",
      name: "Alice",
      is_super_admin: false,
      must_change_password: false,
    },
    tenants,
  };
}

function renderNoAccess(me: Me, tenantSlug?: string) {
  vi.spyOn(api.branding, "getPublic").mockResolvedValue({ branding: {} } as never);
  const root = createRootRoute();
  const noAccess = createRoute({
    getParentRoute: () => root,
    path: "/no-access",
    component: () => <NoAccessPage me={me} tenantSlug={tenantSlug} />,
  });
  const tenantHome = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug",
    component: () => <div>tenant</div>,
  });
  const tenantSettings = createRoute({
    getParentRoute: () => root,
    path: "/t/$tenantSlug/settings",
    component: () => <div>settings</div>,
  });
  const router = createRouter({
    routeTree: root.addChildren([noAccess, tenantHome, tenantSettings]),
    history: createMemoryHistory({ initialEntries: ["/no-access"] }),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

describe("NoAccessPage", () => {
  it("renders all other accessible tenants without a search box when count is at or below threshold", async () => {
    const me = makeMe([
      {
        id: "tnt_cur",
        slug: "current",
        name: "Current Tenant",
        status: "active",
        role: "member",
        manages_projects: false,
      },
      {
        id: "tnt_a",
        slug: "alpha",
        name: "Alpha Org",
        status: "active",
        role: "tenant_admin",
      },
      {
        id: "tnt_del",
        slug: "deleting-org",
        name: "Deleting Org",
        status: "deleting",
        role: "tenant_admin",
      },
      {
        id: "tnt_no_admin",
        slug: "plain-member",
        name: "Plain Member",
        status: "active",
        role: "member",
        manages_projects: false,
      },
    ]);

    renderNoAccess(me, "current");

    const alphaLink = await screen.findByRole("link", { name: "Alpha Org" });
    expect(alphaLink).toHaveAttribute("href", "/t/alpha");
    const deletingLink = screen.getByRole("link", { name: "Deleting Org" });
    expect(deletingLink).toHaveAttribute("href", "/t/deleting-org/settings");
    expect(screen.queryByRole("link", { name: "Current Tenant" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Plain Member" })).toBeNull();
    expect(screen.queryByRole("textbox")).toBeNull();
  });

  it("windows large tenant lists and supports search, no-match empty state, and clearing", async () => {
    const user = userEvent.setup();
    const tenants: Membership[] = [
      {
        id: "tnt_cur",
        slug: "blocked",
        name: "Blocked Tenant",
        status: "active",
        role: "member",
        manages_projects: false,
      },
      ...Array.from({ length: 200 }, (_, i) => ({
        id: `tnt_${i}`,
        slug: `org-${String(i).padStart(3, "0")}`,
        name: `Organization ${String(i).padStart(3, "0")}`,
        status: "active" as const,
        role: "tenant_admin" as const,
      })),
    ];

    const { container } = renderNoAccess(makeMe(tenants), "blocked");

    await screen.findByTestId("no-access-account");
    const initialTenantLinks = container.querySelectorAll('a[href^="/t/"]');
    expect(initialTenantLinks.length).toBeGreaterThan(0);
    expect(initialTenantLinks.length).toBeLessThan(25);
    expect(screen.getByRole("link", { name: "Organization 000" })).toBeVisible();
    expect(screen.queryByRole("link", { name: "Organization 199" })).toBeNull();

    const search = screen.getByRole("textbox", { name: "输入关键词搜索…" });
    await fillInput(user, search, "org-199");
    expect(screen.getByRole("link", { name: "Organization 199" })).toHaveAttribute(
      "href",
      "/t/org-199",
    );
    expect(container.querySelectorAll('a[href^="/t/"]')).toHaveLength(1);

    await user.clear(search);
    await fillInput(user, search, "does-not-exist");
    expect(screen.getByText("没有匹配的结果")).toBeVisible();
    expect(container.querySelectorAll('a[href^="/t/"]')).toHaveLength(0);

    await user.click(screen.getByRole("button", { name: "清空" }));
    expect(search).toHaveValue("");
    expect(screen.getByRole("link", { name: "Organization 000" })).toBeVisible();
    expect(container.querySelectorAll('a[href^="/t/"]').length).toBeLessThan(25);

    const scroller = container.querySelector(".overflow-y-auto") as HTMLDivElement;
    expect(scroller).not.toBeNull();
    vi.spyOn(window, "requestAnimationFrame").mockImplementation((cb) => {
      cb(0);
      return 1;
    });
    scroller.scrollTop = 44 * 100;
    fireEvent.scroll(scroller);
    expect(await screen.findByRole("link", { name: "Organization 100" })).toBeVisible();
    expect(screen.queryByRole("link", { name: "Organization 000" })).toBeNull();
  });
});
