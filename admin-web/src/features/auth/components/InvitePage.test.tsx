import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { StrictMode, type ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { InvitePage } from "~/features/auth/components/InvitePage";
import { i18n } from "~/i18n";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => <a href={to}>{children}</a>,
}));

vi.mock("~/features/auth/components/AuthLayout", () => ({
  AuthLayout: ({ children }: { children: (product: string) => ReactNode }) => children("OpenGent"),
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  window.history.replaceState(null, "", "/invite");
});

describe("InvitePage", () => {
  it("resolves preview once and leaves the loading state under React StrictMode", async () => {
    window.history.replaceState(null, "", "/invite#token=inv_strict");
    let resolvePreview!: (value: {
      email: string;
      role: "member";
      tenant_name: string;
      tenant_slug: string;
      expires_at: string;
    }) => void;
    const previewSpy = vi.spyOn(api.invitations, "preview").mockReturnValue(
      new Promise((resolve) => {
        resolvePreview = resolve;
      }),
    );

    render(
      <StrictMode>
        <InvitePage />
      </StrictMode>,
    );

    expect(window.location.hash).toBe("");
    await waitFor(() => expect(previewSpy).toHaveBeenCalledTimes(1));
    expect(previewSpy).toHaveBeenCalledWith({ body: { token: "inv_strict" } });

    resolvePreview({
      email: "alice@example.com",
      role: "member",
      tenant_name: "Acme",
      tenant_slug: "acme",
      expires_at: "2099-01-01T00:00:00Z",
    });

    expect(await screen.findByText("alice@example.com")).toBeVisible();
    expect(screen.getByRole("button", { name: i18n.t("auth:invite.submit") })).toBeVisible();
  });

  it("shows the error and retries when preview fails under React StrictMode", async () => {
    window.history.replaceState(null, "", "/invite#token=inv_retry");
    const previewSpy = vi
      .spyOn(api.invitations, "preview")
      .mockRejectedValueOnce(new Error("boom"))
      .mockResolvedValueOnce({
        email: "bob@example.com",
        role: "member",
        tenant_name: "Acme",
        tenant_slug: "acme",
        expires_at: "2099-01-01T00:00:00Z",
      });
    const user = userEvent.setup();

    render(
      <StrictMode>
        <InvitePage />
      </StrictMode>,
    );

    const retry = await screen.findByRole("button", { name: i18n.t("auth:invite.retry") });
    await user.click(retry);

    expect(await screen.findByText("bob@example.com")).toBeVisible();
    expect(previewSpy).toHaveBeenCalledTimes(2);
  });
});
