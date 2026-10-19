import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { StrictMode, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { SignupVerifyPage } from "~/features/auth/components/SignupVerifyPage";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  verifySignup: vi.fn(),
  removeQueries: vi.fn(),
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({ removeQueries: mocks.removeQueries }),
}));
vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mocks.navigate,
  Link: ({ children }: { children?: ReactNode }) => <a href="/admin/login">{children}</a>,
}));
vi.mock("~/features/auth/components/AuthLayout", () => ({
  AuthLayout: ({ children }: { children: (name: string) => ReactNode }) => children("OpenGent"),
}));
vi.mock("~/features/auth/session", () => ({ verifySignup: mocks.verifySignup }));

describe("signup email confirmation", () => {
  beforeEach(() => {
    mocks.navigate.mockResolvedValue(undefined);
    window.history.replaceState(null, "", "/admin/signup/verify#token=ogs_test");
  });
  afterEach(() => {
    vi.clearAllMocks();
    window.history.replaceState(null, "", "/");
  });
  it("clears the fragment in StrictMode and only consumes on click, disabling duplicate requests", async () => {
    let finish: ((value: { status: string; tenant_slug: string }) => void) | undefined;
    mocks.verifySignup.mockReturnValue(
      new Promise((resolve) => {
        finish = resolve;
      }),
    );
    const user = userEvent.setup();
    render(
      <StrictMode>
        <SignupVerifyPage />
      </StrictMode>,
    );
    expect(window.location.hash).toBe("");
    expect(mocks.verifySignup).not.toHaveBeenCalled();
    const button = screen.getByRole("button", { name: "确认邮箱并继续" });
    await user.click(button);
    expect(mocks.verifySignup).toHaveBeenCalledWith("ogs_test");
    expect(button).toBeDisabled();
    fireEvent.click(button);
    expect(mocks.verifySignup).toHaveBeenCalledTimes(1);
    finish?.({ status: "approved", tenant_slug: "new-tenant" });
    await waitFor(() =>
      expect(mocks.navigate).toHaveBeenCalledWith({
        to: "/t/$tenantSlug",
        params: { tenantSlug: "new-tenant" },
      }),
    );
    expect(mocks.removeQueries).toHaveBeenCalledWith({ queryKey: ["me"] });
  });
  it("shows pending approval without navigating or offering another confirmation", async () => {
    mocks.verifySignup.mockResolvedValue({ status: "pending_approval", tenant_slug: "new" });
    render(<SignupVerifyPage />);
    await userEvent.click(screen.getByRole("button", { name: "确认邮箱并继续" }));
    expect(await screen.findByText(/正在等待平台审批/)).toBeVisible();
    expect(mocks.navigate).not.toHaveBeenCalled();
    expect(mocks.removeQueries).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: "确认邮箱并继续" })).not.toBeInTheDocument();
  });
  it("disables confirmation without a fragment token", () => {
    window.history.replaceState(null, "", "/admin/signup/verify?token=ogs_query");
    render(<SignupVerifyPage />);
    expect(screen.getByRole("button", { name: "确认邮箱并继续" })).toBeDisabled();
    expect(mocks.verifySignup).not.toHaveBeenCalled();
  });
  it("retains the in-memory token for a retry after a transient failure", async () => {
    mocks.verifySignup
      .mockRejectedValueOnce(new Error("temporary"))
      .mockResolvedValueOnce({ status: "pending_approval", tenant_slug: "new" });
    render(<SignupVerifyPage />);
    await userEvent.click(screen.getByRole("button", { name: "确认邮箱并继续" }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "确认邮箱并继续" })).toBeEnabled(),
    );
    await userEvent.click(screen.getByRole("button", { name: "确认邮箱并继续" }));
    expect(await screen.findByText(/正在等待平台审批/)).toBeVisible();
    expect(mocks.verifySignup).toHaveBeenNthCalledWith(2, "ogs_test");
  });
});
