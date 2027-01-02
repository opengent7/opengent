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
  it("aborts superseded StrictMode preview request and resolves cleanly on the active request", async () => {
    window.history.replaceState(null, "", "/invite#token=inv_strict");
    const signals: Array<AbortSignal | undefined> = [];
    let resolveActive!: (value: {
      email: string;
      role: "member";
      tenant_name: string;
      tenant_slug: string;
      expires_at: string;
    }) => void;
    const previewSpy = vi.spyOn(api.invitations, "preview").mockImplementation((opts) => {
      signals.push(opts?.signal);
      return new Promise((resolve) => {
        resolveActive = resolve;
      });
    });

    const view = render(
      <StrictMode>
        <InvitePage />
      </StrictMode>,
    );

    expect(window.location.hash).toBe("");
    await waitFor(() => expect(previewSpy).toHaveBeenCalledTimes(2));
    expect(previewSpy).toHaveBeenLastCalledWith({
      body: { token: "inv_strict" },
      signal: expect.any(AbortSignal),
    });
    expect(signals[0]?.aborted).toBe(true);
    expect(signals[1]?.aborted).toBe(false);

    resolveActive({
      email: "alice@example.com",
      role: "member",
      tenant_name: "Acme",
      tenant_slug: "acme",
      expires_at: "2099-01-01T00:00:00Z",
    });

    expect(await screen.findByText("alice@example.com")).toBeVisible();
    expect(screen.getByRole("button", { name: i18n.t("auth:invite.submit") })).toBeVisible();

    view.unmount();
    expect(signals[1]?.aborted).toBe(true);
  });

  it("shows the error and retries when preview fails under React StrictMode", async () => {
    window.history.replaceState(null, "", "/invite#token=inv_retry");
    const previewSpy = vi.spyOn(api.invitations, "preview").mockImplementation((opts) => {
      if (opts?.signal?.aborted) {
        return Promise.reject(new DOMException("Aborted", "AbortError"));
      }
      if (previewSpy.mock.calls.length <= 2) {
        return Promise.reject(new Error("boom"));
      }
      return Promise.resolve({
        email: "bob@example.com",
        role: "member",
        tenant_name: "Acme",
        tenant_slug: "acme",
        expires_at: "2099-01-01T00:00:00Z",
      });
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
  });
});
