import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { StrictMode, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { toast } from "~/components/ui/toast";
import { SSOVerifyPage } from "~/features/auth/components/SSOVerifyPage";
import { setUnconfirmedPreviousLogoutNotice } from "~/features/auth/crossTab";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  getOIDCVerificationInfo: vi.fn(),
  verifyOIDCEmail: vi.fn(),
}));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => <a href={to}>{children}</a>,
  useNavigate: () => mocks.navigate,
}));

vi.mock("~/features/auth/components/AuthLayout", () => ({
  AuthLayout: ({ children }: { children: (product: string) => ReactNode }) => children("OpenGent"),
}));

vi.mock("~/features/auth/session", () => ({
  getOIDCVerificationInfo: mocks.getOIDCVerificationInfo,
  verifyOIDCEmail: mocks.verifyOIDCEmail,
}));

function setToken(token?: string) {
  window.history.replaceState(
    null,
    "",
    token ? `/admin/sso/verify#token=${token}` : "/admin/sso/verify",
  );
}

describe("SSOVerifyPage", () => {
  beforeEach(() => {
    mocks.navigate.mockResolvedValue(undefined);
    mocks.getOIDCVerificationInfo.mockResolvedValue({ tenantName: "Acme" });
  });

  afterEach(() => {
    vi.clearAllMocks();
    setToken();
  });

  it("waits for an explicit click and disables duplicate submission while verifying", async () => {
    setToken("ogv_test");
    let finish: ((value: { mustChangePassword: boolean; returnTo: string }) => void) | undefined;
    mocks.verifyOIDCEmail.mockReturnValue(
      new Promise((resolve) => {
        finish = resolve;
      }),
    );
    const user = userEvent.setup();
    render(<SSOVerifyPage />);

    expect(window.location.hash).toBe("");
    expect(await screen.findByText(/租户:\s*Acme/)).toBeVisible();
    const submit = screen.getByRole("button", { name: "确认并登录" });
    expect(mocks.verifyOIDCEmail).not.toHaveBeenCalled();
    await user.click(submit);
    expect(mocks.verifyOIDCEmail).toHaveBeenCalledTimes(1);
    expect(mocks.verifyOIDCEmail).toHaveBeenCalledWith("ogv_test");
    expect(submit).toBeDisabled();

    fireEvent.click(submit);
    expect(mocks.verifyOIDCEmail).toHaveBeenCalledTimes(1);
    finish?.({ mustChangePassword: false, returnTo: "/admin/t/acme/projects?view=mine" });
    await waitFor(() =>
      expect(mocks.navigate).toHaveBeenCalledWith({ to: "/t/acme/projects?view=mine" }),
    );
  });

  it("disables confirmation when the fragment has no token", async () => {
    setToken();
    const user = userEvent.setup();
    render(<SSOVerifyPage />);

    const submit = screen.getByRole("button", { name: "确认并登录" });
    expect(screen.getByText("验证链接无效或缺少令牌，请重新发起单点登录。")).toBeVisible();
    expect(screen.getByRole("link", { name: "返回登录" })).toHaveAttribute("href", "/login");
    expect(submit).toBeDisabled();
    await user.click(submit);
    expect(mocks.verifyOIDCEmail).not.toHaveBeenCalled();
    expect(mocks.getOIDCVerificationInfo).not.toHaveBeenCalled();
  });

  it("shows a failed verification and keeps the action available for retry", async () => {
    setToken("ogv_retry");
    mocks.verifyOIDCEmail
      .mockRejectedValueOnce(new Error("verification failed"))
      .mockResolvedValueOnce({ mustChangePassword: false, returnTo: "/admin" });
    const user = userEvent.setup();
    render(<SSOVerifyPage />);

    const submit = await screen.findByRole("button", { name: "确认并登录" });
    await user.click(submit);
    await waitFor(() => expect(document.querySelector("[data-api-error]")).toBeVisible());
    expect(submit).toBeEnabled();

    await user.click(submit);
    await waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith({ to: "/" }));
    expect(mocks.verifyOIDCEmail).toHaveBeenCalledTimes(2);
  });

  it("keeps the token in memory and retries verification-info after clearing the hash", async () => {
    setToken("ogv_info_retry");
    mocks.getOIDCVerificationInfo
      .mockRejectedValueOnce(new Error("temporary failure"))
      .mockResolvedValueOnce({ tenantName: "Acme" });
    const user = userEvent.setup();
    render(<SSOVerifyPage />);

    expect(window.location.hash).toBe("");
    const retry = await screen.findByRole("button", { name: "重试加载" });
    await user.click(retry);

    expect(await screen.findByText(/租户:\s*Acme/)).toBeVisible();
    expect(mocks.getOIDCVerificationInfo).toHaveBeenNthCalledWith(
      2,
      "ogv_info_retry",
      expect.any(AbortSignal),
    );
  });

  it("retains the in-memory token when StrictMode clears the fragment and aborts on unmount", async () => {
    setToken("ogv_strict");
    const signals: Array<AbortSignal | undefined> = [];
    mocks.getOIDCVerificationInfo.mockImplementation(
      async (_token: string, signal?: AbortSignal) => {
        signals.push(signal);
        return { tenantName: "Acme" };
      },
    );
    const view = render(
      <StrictMode>
        <SSOVerifyPage />
      </StrictMode>,
    );

    expect(window.location.hash).toBe("");
    expect(await screen.findByText(/租户:\s*Acme/)).toBeVisible();
    expect(mocks.getOIDCVerificationInfo).toHaveBeenCalledWith(
      "ogv_strict",
      expect.any(AbortSignal),
    );
    expect(signals[0]?.aborted).toBe(true);
    expect(signals[1]?.aborted).toBe(false);
    view.unmount();
    expect(signals[1]?.aborted).toBe(true);
  });

  it("strips _og_sso_nonce from returnTo and surfaces unconfirmed previous logout notice", async () => {
    setToken("ogv_nonce");
    setUnconfirmedPreviousLogoutNotice(true);
    const toastSpy = vi.spyOn(toast, "add");
    mocks.verifyOIDCEmail.mockResolvedValue({
      mustChangePassword: false,
      returnTo: "/admin/t/acme/projects?view=mine&_og_sso_nonce=nonce-123",
    });
    const user = userEvent.setup();
    render(<SSOVerifyPage />);

    const submit = await screen.findByRole("button", { name: "确认并登录" });
    await user.click(submit);

    await waitFor(() =>
      expect(mocks.navigate).toHaveBeenCalledWith({ to: "/t/acme/projects?view=mine" }),
    );
    expect(toastSpy).toHaveBeenCalledWith(expect.objectContaining({ type: "warning" }));
    toastSpy.mockRestore();
  });
});
