import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { OperationsPage } from "~/features/operations/components/OperationsPage";
import type { OperationSearch } from "~/features/operations/search";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

const mocks = vi.hoisted(() => ({ access: vi.fn<() => TenantAccess>() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: () => mocks.access() }));

const ADMIN_ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const OP: components["schemas"]["Operation"] = {
  id: "op_1",
  instance_id: "ins_1",
  instance_name: "dev-box",
  project_id: "prj_a",
  type: "start",
  status: "succeeded",
  actor_type: "system",
  error_code: "",
  error_message: "",
  created_at: "2026-10-25T08:00:00Z",
};

beforeEach(() => {
  mocks.access.mockReturnValue(ADMIN_ACCESS);
  vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [
      { id: "prj_a", slug: "alpha", name: "Alpha", status: "active", created_at: OP.created_at },
      { id: "prj_b", slug: "beta", name: "Beta", status: "active", created_at: OP.created_at },
    ] as components["schemas"]["Project"][],
  });
});

afterEach(() => vi.restoreAllMocks());

describe("OperationsPage", () => {
  it("lists operations and resets cursor when changing filters", async () => {
    const listOps = vi.spyOn(api.operations, "list").mockResolvedValue({ items: [OP] });
    const onSearchChange = vi.fn();
    const user = userEvent.setup();

    renderWithQueryClient(
      <OperationsPage
        tenant="acme"
        search={{ cursor: "page_2" }}
        onSearchChange={onSearchChange}
      />,
    );

    expect(await screen.findByText("op_1")).toBeVisible();
    expect(screen.getByText("dev-box")).toBeVisible();
    expect(screen.getByText("Alpha")).toBeVisible();
    expect(listOps).toHaveBeenCalledWith(
      expect.objectContaining({
        headers: { "X-OpenGent-Tenant": "acme" },
        query: expect.objectContaining({ page_size: 50, page_token: "page_2" }),
      }),
    );

    await user.click(
      screen.getByRole("combobox", { name: i18n.t("instances:activity.columns.status") }),
    );
    await user.click(
      await screen.findByRole("option", { name: i18n.t("status:operation.failed") }),
    );
    expect(onSearchChange).toHaveBeenCalledWith({ status: "failed", cursor: undefined });
  });

  it("limits project filter options to managed projects for project admins", async () => {
    mocks.access.mockReturnValue({
      ...ADMIN_ACCESS,
      tenantRole: "member",
      managedProjectIds: ["prj_a"],
    });
    vi.spyOn(api.operations, "list").mockResolvedValue({ items: [OP] });
    const user = userEvent.setup();

    renderWithQueryClient(<OperationsPage tenant="acme" search={{}} onSearchChange={vi.fn()} />);

    expect(await screen.findByText("op_1")).toBeVisible();
    await user.click(screen.getByRole("combobox", { name: i18n.t("instances:fields.project") }));
    expect(await screen.findByRole("option", { name: "Alpha" })).toBeVisible();
    expect(screen.queryByRole("option", { name: "Beta" })).toBeNull();
  });

  it("shows filtered no-match empty state with reset action", async () => {
    vi.spyOn(api.operations, "list").mockResolvedValue({ items: [] });
    const onSearchChange = vi.fn<(next: OperationSearch) => void>();
    const user = userEvent.setup();

    renderWithQueryClient(
      <OperationsPage
        tenant="acme"
        search={{ status: "failed" }}
        onSearchChange={onSearchChange}
      />,
    );

    expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();
    const resetButtons = screen.getAllByRole("button", {
      name: i18n.t("common:actions.resetFilters"),
    });
    await user.click(resetButtons.at(-1)!);
    await waitFor(() => expect(onSearchChange).toHaveBeenCalledWith({}));
  });

  it("renders purged instance operations as plain text with a purged badge instead of a link", async () => {
    vi.spyOn(api.operations, "list").mockResolvedValue({
      items: [{ ...OP, id: "op_purged", instance_name: "old-box", instance_purged: true }],
    });
    renderWithQueryClient(<OperationsPage tenant="acme" search={{}} onSearchChange={vi.fn()} />);

    expect(await screen.findByText("old-box")).toBeVisible();
    expect(screen.getByText(i18n.t("instances:operation.instancePurged"))).toBeVisible();
    expect(screen.queryByRole("link", { name: "old-box" })).toBeNull();
  });
});
