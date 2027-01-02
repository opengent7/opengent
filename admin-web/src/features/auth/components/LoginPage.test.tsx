import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { LoginPage } from "~/features/auth/components/LoginPage";
import * as session from "~/features/auth/session";
import { i18n, setLocale } from "~/i18n";
import { useThemeStore } from "~/stores/theme";
import { renderWithQueryClient } from "~/test/render";

const mocks = vi.hoisted(() => ({ navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => (
    <a href={to ?? "/"}>{children}</a>
  ),
  useNavigate: () => mocks.navigate,
}));

afterEach(async () => {
  vi.restoreAllMocks();
  mocks.navigate.mockReset();
  useThemeStore.setState({ mode: "system", color: "zinc" });
  await setLocale("zh-CN", false);
});

function mockAuthPublicEndpoints() {
  vi.spyOn(api.branding, "getPublic").mockResolvedValue({
    branding: { display_name: "OpenGent" },
  } as never);
  vi.spyOn(api.auth, "getSignupOptions").mockResolvedValue({ mode: "disabled" } as never);
}

describe("LoginPage", () => {
  it("validates email and password without Zod and submits valid credentials", async () => {
    mockAuthPublicEndpoints();
    const signInSpy = vi.spyOn(session, "signIn").mockResolvedValue({ mustChangePassword: false });
    const user = userEvent.setup();

    renderWithQueryClient(<LoginPage redirectTo="/t/acme" />);

    await user.click(screen.getByRole("button", { name: i18n.t("auth:login.submit") }));
    expect(screen.getByText(i18n.t("auth:validation.email"))).toBeVisible();
    expect(screen.getByText(i18n.t("auth:validation.required"))).toBeVisible();
    expect(signInSpy).not.toHaveBeenCalled();

    await user.type(screen.getByLabelText(i18n.t("auth:login.email")), "alice@example.com");
    await user.type(screen.getByLabelText(i18n.t("auth:login.password")), "secret-pass");
    await user.click(screen.getByRole("button", { name: i18n.t("auth:login.submit") }));

    await waitFor(() => expect(signInSpy).toHaveBeenCalledWith("alice@example.com", "secret-pass"));
    expect(mocks.navigate).toHaveBeenCalledWith({ to: "/t/acme" });
  });

  it("supports keyboard and click tab switching and validates SSO input", async () => {
    mockAuthPublicEndpoints();
    vi.spyOn(api.auth, "getSSORoute").mockRejectedValue(
      new ApiError(404, "NOT_FOUND", "not found", {}, "req_404"),
    );
    const user = userEvent.setup();

    renderWithQueryClient(<LoginPage redirectTo="/" />);

    const passwordTab = screen.getByRole("tab", { name: i18n.t("auth:login.password_tab") });
    const ssoTab = screen.getByRole("tab", { name: i18n.t("auth:login.sso_tab") });
    expect(passwordTab).toHaveAttribute("aria-selected", "true");
    expect(ssoTab).toHaveAttribute("aria-selected", "false");

    passwordTab.focus();
    await user.keyboard("{ArrowRight}");
    expect(ssoTab).toHaveAttribute("aria-selected", "true");
    expect(ssoTab).toHaveFocus();

    await user.click(screen.getByRole("button", { name: i18n.t("auth:login.sso_submit") }));
    expect(screen.getByText(i18n.t("auth:validation.slugOrEmail"))).toBeVisible();

    await user.type(
      screen.getByLabelText(i18n.t("auth:login.tenant_or_email")),
      "nobody@example.com",
    );
    await user.click(screen.getByRole("button", { name: i18n.t("auth:login.sso_submit") }));
    expect(await screen.findByText(i18n.t("auth:login.sso_email_not_found"))).toBeVisible();

    ssoTab.focus();
    await user.keyboard("{Home}");
    expect(passwordTab).toHaveAttribute("aria-selected", "true");
    expect(passwordTab).toHaveFocus();
  });

  it("switches theme mode, color, and locale via lightweight accessible menus in AuthLayout", async () => {
    mockAuthPublicEndpoints();
    const user = userEvent.setup();

    renderWithQueryClient(<LoginPage redirectTo="/" />);

    await user.click(screen.getByRole("button", { name: i18n.t("common:appearance.mode") }));
    await user.click(
      screen.getByRole("menuitemradio", { name: i18n.t("common:appearance.modes.dark") }),
    );
    expect(useThemeStore.getState().mode).toBe("dark");

    await user.click(screen.getByRole("button", { name: i18n.t("common:appearance.mode") }));
    await user.click(
      screen.getByRole("menuitemradio", { name: i18n.t("common:appearance.colors.blue") }),
    );
    expect(useThemeStore.getState().color).toBe("blue");

    await user.click(screen.getByRole("button", { name: i18n.t("common:appearance.language") }));
    await user.click(screen.getByRole("menuitemradio", { name: i18n.t("common:locales.en-US") }));
    await waitFor(() => expect(i18n.language).toBe("en-US"));

    await user.click(screen.getByRole("button", { name: i18n.t("common:appearance.language") }));
    expect(screen.getByRole("menu")).toBeVisible();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("menu")).toBeNull();
  });
});
