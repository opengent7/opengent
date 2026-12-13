import type { components } from "@opengent/sdk";
import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it, vi } from "vite-plus/test";

import { NoAccessPage } from "~/features/auth/components/NoAccessPage";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
  Link: ({ children }: { children?: ReactNode }) => <a href="#tenant">{children}</a>,
}));

vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({ clear: vi.fn() }),
}));

vi.mock("~/features/auth/components/AuthLayout", () => ({
  AuthLayout: ({ children }: { children: (product: string) => ReactNode }) => children("OpenGent"),
}));

vi.mock("~/features/auth/session", () => ({
  signOut: vi.fn(),
  signOutAndRedirect: vi.fn(),
}));

type Me = components["schemas"]["Me"];

function me(name: string, tenants: Me["tenants"]): Me {
  return {
    user: {
      id: "usr_1",
      email: "alice@example.com",
      name,
      is_super_admin: false,
      must_change_password: false,
    },
    tenants,
  };
}

const acme = { id: "tnt_1", slug: "acme", name: "Acme", role: "member", status: "active" } as const;

describe("NoAccessPage", () => {
  it("shows the signed-in account and the role in the tenant", () => {
    render(<NoAccessPage me={me("Alice", [acme])} tenantSlug="acme" />);

    expect(screen.getByText("没有管理权限")).toBeVisible();
    expect(screen.getByText(/你在 Acme 中没有可以使用的管理功能/)).toBeVisible();
    expect(screen.getByText("当前账号")).toBeVisible();
    expect(screen.getByTestId("no-access-account")).toHaveTextContent("Alice alice@example.com");
    expect(screen.getByText("角色")).toBeVisible();
    expect(screen.getByText("成员")).toBeVisible();
  });

  it("shows the email once when the name is the email", () => {
    render(<NoAccessPage me={me("alice@example.com", [acme])} tenantSlug="acme" />);

    expect(screen.getByTestId("no-access-account")).toHaveTextContent(/^alice@example\.com$/);
  });

  it("omits the role when the user does not belong to the tenant", () => {
    const other = { ...acme, id: "tnt_2", slug: "other", name: "Other" };
    render(<NoAccessPage me={me("Alice", [other])} tenantSlug="acme" />);

    expect(screen.getByTestId("no-access-account")).toHaveTextContent("Alice alice@example.com");
    expect(screen.queryByText("角色")).toBeNull();
    expect(screen.getByText("切换到其他租户")).toBeVisible();
    expect(screen.getByText("Other")).toBeVisible();
  });
});
