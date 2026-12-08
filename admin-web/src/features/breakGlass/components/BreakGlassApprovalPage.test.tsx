import { OpenGentApiError } from "@opengent/sdk";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";

import type { BreakGlassGrant } from "~/features/breakGlass/api";
import { BreakGlassApprovalPage } from "~/features/breakGlass/components/BreakGlassApprovalPage";

const mocks = vi.hoisted(() => ({
  grantQuery: vi.fn(),
  action: vi.fn(),
  mutateAsync: vi.fn(),
  refetch: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("~/features/breakGlass/api", () => ({
  useBreakGlassGrant: mocks.grantQuery,
  useBreakGlassAction: mocks.action,
}));

vi.mock("~/features/auth/components/AuthLayout", () => ({
  AuthLayout: ({ children }: { children: (product: string) => ReactNode }) => children("OpenGent"),
}));

vi.mock("~/components/ui/toast", () => ({ toast: { add: mocks.toast } }));

const pendingGrant: BreakGlassGrant = {
  id: "bgg_pending",
  kind: "break_glass",
  instance_id: "ins_example",
  project_id: "prj_example",
  owner_id: "usr_owner",
  requester_id: "usr_requester",
  reason: "Investigate the stalled coding session",
  duration_minutes: 60,
  include_filesystem: true,
  approval_mode: "owner_approval",
  status: "pending",
  approval_deadline: "2099-10-19T12:30:00Z",
  created_at: "2099-10-19T12:00:00Z",
};

function renderPage(userId = "usr_owner", tenantId = "tnt_example") {
  return render(
    <BreakGlassApprovalPage
      tenantId={tenantId}
      grantId="bgg_pending"
      currentUser={{ id: userId, name: "Current user" }}
    />,
  );
}

describe("BreakGlassApprovalPage", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.grantQuery.mockReturnValue({
      data: pendingGrant,
      isPending: false,
      isError: false,
      isSuccess: true,
      refetch: mocks.refetch,
    });
    mocks.action.mockReturnValue({
      mutateAsync: mocks.mutateAsync,
      isPending: false,
      error: null,
    });
    mocks.mutateAsync.mockResolvedValue({ ...pendingGrant, status: "active" });
  });

  it.each([
    ["owner", "pending", true, true],
    ["owner", "active", false, true],
    ["owner", "denied", false, false],
    ["owner", "expired", false, false],
    ["owner", "revoked", false, false],
    ["requester", "pending", false, true],
    ["requester", "active", false, true],
    ["requester", "denied", false, false],
    ["requester", "expired", false, false],
    ["requester", "revoked", false, false],
    ["unrelated", "pending", false, false],
    ["unrelated", "active", false, false],
  ] as const)(
    "shows appropriate actions for %s viewing a %s grant",
    (role, status, canDecide, canRevoke) => {
      mocks.grantQuery.mockReturnValue({
        data: { ...pendingGrant, status },
        isPending: false,
        isError: false,
        isSuccess: true,
        refetch: mocks.refetch,
      });
      renderPage(`usr_${role}`);

      expect(Boolean(screen.queryByRole("button", { name: "批准" }))).toBe(canDecide);
      expect(Boolean(screen.queryByRole("button", { name: "拒绝" }))).toBe(canDecide);
      expect(Boolean(screen.queryByRole("button", { name: "撤销" }))).toBe(canRevoke);
    },
  );

  it.each([
    ["批准", "approve"],
    ["拒绝", "deny"],
  ])("lets the owner %s the grant", async (label, action) => {
    const user = userEvent.setup();
    renderPage();

    await user.click(screen.getByRole("button", { name: label }));

    expect(mocks.mutateAsync).toHaveBeenCalledWith({ grant: pendingGrant, action });
    await waitFor(() => expect(mocks.toast).toHaveBeenCalled());
    expect(mocks.grantQuery).toHaveBeenCalledWith("tnt_example", "bgg_pending");
    expect(mocks.action).toHaveBeenCalledWith("tnt_example");
  });

  it("requires confirmation before revoking", async () => {
    const user = userEvent.setup();
    renderPage("usr_requester");

    await user.click(screen.getByRole("button", { name: "撤销" }));
    expect(mocks.mutateAsync).not.toHaveBeenCalled();
    const confirmation = await screen.findByRole("alertdialog");
    await user.click(within(confirmation).getByRole("button", { name: "撤销" }));

    expect(mocks.mutateAsync).toHaveBeenCalledWith({ grant: pendingGrant, action: "revoke" });
  });

  it("disables all actions while a decision is being submitted", () => {
    mocks.action.mockReturnValue({
      mutateAsync: mocks.mutateAsync,
      isPending: true,
      error: null,
    });
    renderPage();

    for (const name of ["批准", "拒绝", "撤销"]) {
      expect(screen.getByRole("button", { name })).toBeDisabled();
    }
  });

  it("shows grant metadata and the requester ID without requiring admin member access", () => {
    renderPage();

    expect(screen.getByText(pendingGrant.instance_id)).toBeVisible();
    expect(screen.getByText(pendingGrant.requester_id)).toBeVisible();
    expect(screen.getByText(pendingGrant.reason)).toBeVisible();
    expect(screen.getByText("60 分钟")).toBeVisible();
    expect(screen.getByText("允许只读查看文件")).toBeVisible();
  });

  it("displays readable instance, project, requester name/email, and expiry when provided by the API", () => {
    mocks.grantQuery.mockReturnValue({
      data: {
        ...pendingGrant,
        instance_name: "dev-box",
        project_name: "Payments",
        requester_name: "Alice Admin",
        requester_email: "alice@example.com",
        expires_at: "2099-10-19T13:00:00Z",
      },
      isPending: false,
      isError: false,
      isSuccess: true,
      refetch: mocks.refetch,
    });
    renderPage();

    expect(screen.getByText("dev-box")).toBeVisible();
    expect(screen.getByText("Payments")).toBeVisible();
    expect(screen.getByText("Alice Admin")).toBeVisible();
    expect(screen.getByText("alice@example.com")).toBeVisible();
    expect(screen.getByText("到期时间")).toBeVisible();
  });

  it("shows an invalid-link message when the tenant search parameter is missing", () => {
    mocks.grantQuery.mockReturnValue({ isPending: true, isError: false });
    renderPage("usr_owner", "");

    expect(screen.getByText("链接无效或你无权访问该申请。")).toBeVisible();
    expect(screen.queryByRole("button", { name: "批准" })).not.toBeInTheDocument();
  });

  it("shows an invalid-link message for NOT_FOUND without exposing the API message", () => {
    mocks.grantQuery.mockReturnValue({
      isPending: false,
      isError: true,
      error: new OpenGentApiError(404, "NOT_FOUND", "Private server detail"),
      refetch: mocks.refetch,
    });
    renderPage();

    expect(screen.getByText("链接无效或你无权访问该申请。")).toBeVisible();
    expect(screen.queryByText("Private server detail")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "批准" })).not.toBeInTheDocument();
  });

  it("hides cached grant actions when access is no longer available", () => {
    mocks.grantQuery.mockReturnValue({
      data: pendingGrant,
      isPending: false,
      isSuccess: false,
      isError: true,
      error: new OpenGentApiError(404, "NOT_FOUND", "Private server detail"),
      refetch: mocks.refetch,
    });
    renderPage();

    for (const name of ["批准", "拒绝", "撤销"]) {
      expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();
    }
  });

  it("keeps revoke errors visible in the dialog without nesting an alert in its description", async () => {
    const user = userEvent.setup();
    const error = new OpenGentApiError(409, "INVALID_STATE", "Private server detail");
    mocks.action.mockReturnValue({
      mutateAsync: mocks.mutateAsync,
      isPending: false,
      error,
    });
    mocks.mutateAsync.mockRejectedValue(error);
    renderPage();

    await user.click(screen.getByRole("button", { name: "撤销" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "撤销" }));

    expect(dialog).toBeVisible();
    expect(within(dialog).getByText("此授权已过期或状态已变更，请刷新后重试。")).toBeVisible();
    expect(
      dialog.querySelector("[data-slot='alert-dialog-description'] [data-api-error]"),
    ).toBeNull();
  });

  it("shows the localized invalid-state error after a stale decision", () => {
    mocks.action.mockReturnValue({
      mutateAsync: mocks.mutateAsync,
      isPending: false,
      error: new OpenGentApiError(409, "INVALID_STATE", "Private server detail"),
    });
    renderPage();

    expect(screen.getByText("此授权已过期或状态已变更，请刷新后重试。")).toBeVisible();
    expect(screen.queryByText("Private server detail")).not.toBeInTheDocument();
  });
});
