import "~/i18n";

import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { type ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { PlatformUsersPage } from "~/features/platform/components/PlatformUsersPage";
import { i18n } from "~/i18n";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => (
    <a href={to ?? "/"}>{children}</a>
  ),
  useNavigate: () => vi.fn(),
}));

type PlatformUser = components["schemas"]["PlatformUser"];

function makeUser(id: string, tenantCount: number): PlatformUser {
  return {
    id,
    email: `${id}@example.com`,
    name: `User ${id}`,
    status: "active",
    is_super_admin: false,
    tenants: Array.from({ length: tenantCount }, (_, i) => ({
      id: `tnt_${i}`,
      slug: `org-${i}`,
      name: `Org ${i}`,
      role: i === 0 ? "tenant_admin" : "member",
    })),
    last_login_at: "2026-10-23T08:00:00Z",
    created_at: "2026-10-23T08:00:00Z",
  };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("PlatformUsersPage tenant badge capping", () => {
  it("handles 0, 1, 3, 4, and 23 tenant memberships at exact overflow boundaries", async () => {
    const users = [
      makeUser("u0", 0),
      makeUser("u1", 1),
      makeUser("u3", 3),
      makeUser("u4", 4),
      makeUser("u23", 23),
      makeUser("u24", 24),
    ];
    vi.spyOn(api.platform, "listUsers").mockResolvedValue({ items: users } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <PlatformUsersPage search={{}} />
      </QueryClientProvider>,
    );

    const row0 = await screen.findByRole("row", { name: /u0@example\.com/ });
    expect(within(row0).getByText("—")).toBeVisible();
    expect(within(row0).queryAllByRole("link")).toHaveLength(0);

    const row1 = screen.getByRole("row", { name: /u1@example\.com/ });
    expect(within(row1).getAllByRole("link")).toHaveLength(1);
    expect(within(row1).queryByText(/^\+\d+$/)).toBeNull();

    const row3 = screen.getByRole("row", { name: /u3@example\.com/ });
    expect(within(row3).getAllByRole("link")).toHaveLength(3);
    expect(within(row3).queryByText(/^\+\d+$/)).toBeNull();

    const row4 = screen.getByRole("row", { name: /u4@example\.com/ });
    expect(within(row4).getAllByRole("link")).toHaveLength(3);
    const overflow4 = within(row4).getByText("+1");
    expect(overflow4).toHaveAttribute("title", `org-3 / ${i18n.t("users:roles.member")}`);

    const row23 = screen.getByRole("row", { name: /u23@example\.com/ });
    expect(within(row23).getAllByRole("link")).toHaveLength(3);
    const overflow23 = within(row23).getByText("+20");
    const title23 = overflow23.getAttribute("title") ?? "";
    expect(title23).toContain("org-22");
    expect(title23).not.toContain("(+");

    const row24 = screen.getByRole("row", { name: /u24@example\.com/ });
    const overflow24 = within(row24).getByText("+21");
    const title24 = overflow24.getAttribute("title") ?? "";
    expect(title24).toContain("org-22");
    expect(title24).not.toContain("org-23");
    expect(title24).toContain("(+1)");
  });

  it("caps 50 users x 200 tenants to 150 rendered links with +197 overflow badges", async () => {
    const users = Array.from({ length: 50 }, (_, i) => makeUser(`bulk_${i}`, 200));
    vi.spyOn(api.platform, "listUsers").mockResolvedValue({ items: users } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={client}>
        <PlatformUsersPage search={{}} />
      </QueryClientProvider>,
    );

    await screen.findByText("bulk_0@example.com");
    expect(container.querySelectorAll("a")).toHaveLength(150);
    const overflowBadges = screen.getAllByText("+197");
    expect(overflowBadges).toHaveLength(50);
    expect(overflowBadges[0]).toHaveAttribute("title", expect.stringContaining("(+177)"));
  });
});
