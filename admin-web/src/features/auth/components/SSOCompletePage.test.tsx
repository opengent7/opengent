import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { StrictMode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

const mocks = vi.hoisted(() => ({
  navigate: vi.fn(),
  completeOIDCLogin: vi.fn(),
}));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children: React.ReactNode; to: string }) => (
    <a href={to}>{children}</a>
  ),
  useNavigate: () => mocks.navigate,
}));

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key: string) => key }),
}));

vi.mock("~/features/auth/components/AuthLayout", () => ({
  AuthLayout: ({ children }: { children: () => React.ReactNode }) => <div>{children()}</div>,
}));

vi.mock("~/features/auth/session", () => ({
  completeOIDCLogin: mocks.completeOIDCLogin,
}));

import { SSOCompletePage } from "~/features/auth/components/SSOCompletePage";
import { clearSSOInitiatorNonce, createSSOInitiatorNonce } from "~/features/auth/crossTab";

describe("SSOCompletePage", () => {
  beforeEach(() => {
    mocks.navigate.mockReset();
    mocks.completeOIDCLogin.mockReset();
    clearSSOInitiatorNonce();
    window.history.replaceState(null, "", "/admin/auth/sso-complete");
  });

  afterEach(() => {
    cleanup();
    clearSSOInitiatorNonce();
    window.history.replaceState(null, "", "/admin/auth/sso-complete");
  });

  it("blocks completion when fragment omits initiator_nonce (D-151 §9.19)", () => {
    createSSOInitiatorNonce();
    window.history.replaceState(null, "", "/admin/auth/sso-complete#code=acme.secret123");

    render(<SSOCompletePage />);

    expect(screen.getByText("ssoComplete.wrongTab")).toBeTruthy();
    expect(mocks.completeOIDCLogin).not.toHaveBeenCalled();
  });

  it("completes once and navigates cleanly under React StrictMode remounts", async () => {
    const nonce = createSSOInitiatorNonce();
    window.history.replaceState(
      null,
      "",
      `/admin/auth/sso-complete#code=acme.strict1&nonce=${encodeURIComponent(nonce)}`,
    );

    let resolveLogin!: (v: { mustChangePassword: boolean; returnTo: string }) => void;
    mocks.completeOIDCLogin.mockReturnValue(
      new Promise<{ mustChangePassword: boolean; returnTo: string }>((resolve) => {
        resolveLogin = resolve;
      }),
    );

    render(
      <StrictMode>
        <SSOCompletePage />
      </StrictMode>,
    );

    expect(mocks.completeOIDCLogin).toHaveBeenCalledTimes(1);
    expect(window.location.hash).toBe("");

    resolveLogin({
      mustChangePassword: false,
      returnTo: `/admin/t/acme/instances?_og_sso_nonce=${nonce}`,
    });

    await waitFor(() => {
      expect(mocks.navigate).toHaveBeenCalledWith({ to: "/t/acme/instances" });
    });
  });
});
