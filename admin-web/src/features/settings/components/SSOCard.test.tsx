import "~/i18n";
import { fillInput } from "~/test/render";

import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { SSOCard } from "~/features/settings/components/SSOCard";
import { i18n } from "~/i18n";

type Tenant = components["schemas"]["Tenant"];

const TENANT: Tenant = {
  id: "tnt_acme",
  slug: "acme",
  name: "Acme",
  status: "active",
  plan_id: "pln_free",
  quota_overrides: {},
  quotas: {},
  default_locale: "zh-CN",
  default_timezone: "Asia/Shanghai",
  branding: {},
  security_policy: { min_sandbox_level: "standard", allow_member_capabilities: false },
  created_at: "2026-12-01T00:00:00Z",
};

function wrap(ui: React.ReactElement) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={qc}>{ui}</QueryClientProvider>);
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("SSOCard", () => {
  it("shows precomputed callback URL and allows testing OIDC draft before first save", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getSSO").mockRejectedValue(new ApiError(404, "NOT_FOUND", "not found"));
    const testDraft = vi.spyOn(api.tenants, "testSSODraft").mockResolvedValue({
      ok: true,
      authorization_endpoint: "https://idp.example.com/authorize",
    });

    wrap(<SSOCard tenant={TENANT} />);

    expect(await screen.findByText(/\/api\/v1\/auth\/oidc\/acme\/callback/)).toBeVisible();
    const testBtn = screen.getByRole("button", { name: /测试连接|Test connection/ });
    expect(testBtn).toBeDisabled();

    const issuer = screen.getByLabelText("Issuer");
    await fillInput(user, issuer, "http://invalid-http");
    expect(screen.getByText(i18n.t("settings:sso.issuerInvalid"))).toBeVisible();
    expect(testBtn).toBeDisabled();

    await user.clear(issuer);
    await fillInput(user, issuer, "https://idp.example.com");
    expect(testBtn).toBeEnabled();
    await user.click(testBtn);

    await waitFor(() =>
      expect(testDraft).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: { protocol: "oidc", issuer: "https://idp.example.com" },
        signal: expect.any(AbortSignal),
      }),
    );
    expect(await screen.findByText("https://idp.example.com/authorize")).toBeVisible();
  });

  it("tests saved config via testSSO when clean and switches to testSSODraft when dirty", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue({
      protocol: "oidc",
      issuer: "https://idp.example.com",
      client_id: "client-1",
      client_secret_last4: "abcd",
      groups_claim: "groups",
      role_mappings: [],
      default_role: "member",
      enabled: true,
      callback_url: "https://app.example.com/api/v1/auth/oidc/acme/callback",
      login_url: "https://app.example.com/api/v1/auth/oidc/acme/authorize",
    });
    const testSaved = vi.spyOn(api.tenants, "testSSO").mockResolvedValue({
      ok: true,
      authorization_endpoint: "https://idp.example.com/authorize",
    });
    const testDraft = vi.spyOn(api.tenants, "testSSODraft").mockResolvedValue({
      ok: true,
      authorization_endpoint: "https://idp.example.com/v2/authorize",
    });

    wrap(<SSOCard tenant={TENANT} />);

    const testBtn = await screen.findByRole("button", { name: /测试连接|Test connection/ });
    const saveBtn = screen.getByRole("button", { name: /保存|Save/ });
    expect(testBtn).toBeEnabled();
    expect(saveBtn).toBeDisabled();

    await user.click(testBtn);
    await waitFor(() => expect(testSaved).toHaveBeenCalledTimes(1));

    const issuer = screen.getByLabelText("Issuer");
    await fillInput(user, issuer, "/v2");

    expect(testBtn).toBeEnabled();
    await user.click(testBtn);
    await waitFor(() =>
      expect(testDraft).toHaveBeenCalledWith({
        path: { tenant: "acme" },
        body: {
          protocol: "oidc",
          issuer: "https://idp.example.com/v2",
          client_id: "client-1",
        },
        signal: expect.any(AbortSignal),
      }),
    );
  });

  it("requires re-entering client_secret when changing OIDC issuer and validates WeCom agent_id", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue({
      protocol: "oidc",
      issuer: "https://idp.example.com",
      client_id: "client-1",
      client_secret_last4: "abcd",
      groups_claim: "groups",
      role_mappings: [],
      default_role: "member",
      enabled: true,
      callback_url: "https://app.example.com/api/v1/auth/oidc/acme/callback",
      login_url: "https://app.example.com/api/v1/auth/oidc/acme/authorize",
    });

    wrap(<SSOCard tenant={TENANT} />);

    const issuer = await screen.findByLabelText("Issuer");
    const saveBtn = screen.getByRole("button", { name: /保存|Save/ });
    expect(saveBtn).toBeDisabled();

    await fillInput(user, issuer, "/v2");
    expect(saveBtn).toBeDisabled();

    const secretInput = screen.getByLabelText(/Client Secret|应用密钥/);
    await fillInput(user, secretInput, "new-secret-value");
    expect(saveBtn).toBeEnabled();

    await user.click(screen.getByRole("combobox", { name: i18n.t("settings:sso.protocol") }));
    await user.click(
      await screen.findByRole("option", { name: i18n.t("settings:sso.protocols.wecom") }),
    );
    const agentInput = screen.getByLabelText(i18n.t("settings:sso.agentId"));
    await fillInput(user, agentInput, "abc");
    expect(screen.getByText(i18n.t("settings:sso.agentIdInvalid"))).toBeVisible();
    expect(saveBtn).toBeDisabled();
  });

  it("collapses empty role mappings into AdvancedSection with group placeholder and clears secret on save", async () => {
    const user = userEvent.setup();
    const config = {
      protocol: "oidc" as const,
      issuer: "https://idp.example.com",
      client_id: "client-1",
      client_secret_last4: "abcd",
      groups_claim: "groups",
      role_mappings: [],
      default_role: "member" as const,
      enabled: true,
      callback_url: "https://app.example.com/api/v1/auth/oidc/acme/callback",
      login_url: "https://app.example.com/api/v1/auth/oidc/acme/authorize",
    };
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue(config);
    const put = vi.spyOn(api.tenants, "putSSO").mockResolvedValue(config);

    wrap(<SSOCard tenant={TENANT} />);

    const mappingsSection = await screen.findByTestId("sso-role-mappings-section");
    expect(screen.queryByLabelText(i18n.t("settings:sso.groupsClaim"))).toBeNull();
    await user.click(mappingsSection.querySelector("button")!);
    await user.click(screen.getByRole("button", { name: i18n.t("settings:sso.addMapping") }));
    expect(screen.getByPlaceholderText(i18n.t("settings:sso.groupPlaceholder"))).toBeVisible();

    const secretInput = screen.getByLabelText(/Client Secret|应用密钥/);
    await fillInput(user, secretInput, "rotated-secret-abcd");
    await user.click(screen.getByRole("button", { name: /保存|Save/ }));

    await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    await vi.waitFor(() => expect(screen.getByLabelText(/Client Secret|应用密钥/)).toHaveValue(""));
  });

  it("clears entered secret and incompatible identity fields when switching protocols so draft test never leaks credentials", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getSSO").mockRejectedValue(new ApiError(404, "NOT_FOUND", "not found"));
    const testDraft = vi.spyOn(api.tenants, "testSSODraft").mockResolvedValue({ ok: true });

    wrap(<SSOCard tenant={TENANT} />);

    const protocolSelect = await screen.findByRole("combobox", {
      name: i18n.t("settings:sso.protocol"),
    });
    await user.click(protocolSelect);
    await user.click(
      await screen.findByRole("option", { name: i18n.t("settings:sso.protocols.feishu") }),
    );

    await fillInput(
      user,
      screen.getByLabelText(i18n.t("settings:sso.clientIdLabel.feishu")),
      "cli_fs",
    );
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("settings:sso.clientSecretLabel.feishu")),
      "feishu-secret-123",
    );
    const testBtn = screen.getByRole("button", { name: /测试连接|Test connection/ });
    expect(testBtn).toBeEnabled();

    await user.click(protocolSelect);
    await user.click(
      await screen.findByRole("option", { name: i18n.t("settings:sso.protocols.dingtalk") }),
    );

    expect(screen.getByLabelText(i18n.t("settings:sso.clientIdLabel.dingtalk"))).toHaveValue("");
    expect(screen.getByLabelText(i18n.t("settings:sso.clientSecretLabel.dingtalk"))).toHaveValue(
      "",
    );
    expect(testBtn).toBeDisabled();
    expect(testDraft).not.toHaveBeenCalled();
  });

  it("invalidates previous test results on draft edits and ignores stale in-flight test responses", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getSSO").mockRejectedValue(new ApiError(404, "NOT_FOUND", "not found"));
    let resolveFirst!: (val: components["schemas"]["SSOTestResult"]) => void;
    const testDraft = vi
      .spyOn(api.tenants, "testSSODraft")
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveFirst = resolve;
          }),
      )
      .mockResolvedValueOnce({
        ok: true,
        authorization_endpoint: "https://idp-b.example.com/authorize",
      });

    wrap(<SSOCard tenant={TENANT} />);

    const issuer = await screen.findByLabelText("Issuer");
    const testBtn = screen.getByRole("button", { name: /测试连接|Test connection/ });

    await fillInput(user, issuer, "https://idp-a.example.com");
    await user.click(testBtn);
    await waitFor(() => expect(testDraft).toHaveBeenCalledTimes(1));

    await user.clear(issuer);
    await fillInput(user, issuer, "https://idp-b.example.com");

    resolveFirst({ ok: true, authorization_endpoint: "https://idp-a.example.com/authorize" });
    await Promise.resolve();
    expect(screen.queryByText("https://idp-a.example.com/authorize")).toBeNull();

    await user.click(testBtn);
    expect(await screen.findByText("https://idp-b.example.com/authorize")).toBeVisible();

    await fillInput(user, issuer, "/changed");
    expect(screen.queryByText("https://idp-b.example.com/authorize")).toBeNull();
  });

  it("restores empty OIDC default_role across OIDC -> Feishu -> OIDC round-trip without widening login access", async () => {
    const user = userEvent.setup();
    const savedConfig = {
      protocol: "oidc" as const,
      issuer: "https://idp.example.com",
      client_id: "client-1",
      client_secret_last4: "abcd",
      groups_claim: "groups",
      role_mappings: [{ group: "admins", role: "tenant_admin" as const }],
      default_role: "" as const,
      enabled: true,
      callback_url: "https://app.example.com/api/v1/auth/oidc/acme/callback",
      login_url: "https://app.example.com/api/v1/auth/oidc/acme/authorize",
    };
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue(savedConfig);
    const put = vi.spyOn(api.tenants, "putSSO").mockResolvedValue(savedConfig);

    wrap(<SSOCard tenant={TENANT} />);

    const protocolSelect = await screen.findByRole("combobox", {
      name: i18n.t("settings:sso.protocol"),
    });
    const saveBtn = screen.getByRole("button", { name: /保存|Save/ });
    expect(saveBtn).toBeDisabled();

    await user.click(protocolSelect);
    await user.click(
      await screen.findByRole("option", { name: i18n.t("settings:sso.protocols.feishu") }),
    );
    await user.click(protocolSelect);
    await user.click(
      await screen.findByRole("option", { name: i18n.t("settings:sso.protocols.oidc") }),
    );
    expect(saveBtn).toBeDisabled();

    await user.click(screen.getByRole("switch", { name: i18n.t("settings:sso.enabled") }));
    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);

    await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(put.mock.calls[0]![0].body.default_role).toBe("");
  });

  it("clears previous test success on re-test error and ignores stale in-flight rejections after edits", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "getSSO").mockRejectedValue(new ApiError(404, "NOT_FOUND", "not found"));
    let rejectStale!: (err: unknown) => void;
    const testDraft = vi
      .spyOn(api.tenants, "testSSODraft")
      .mockResolvedValueOnce({
        ok: true,
        authorization_endpoint: "https://idp-ok.example.com/authorize",
      })
      .mockRejectedValueOnce(new ApiError(500, "INTERNAL", "retest network error"))
      .mockImplementationOnce(
        () =>
          new Promise((_, reject) => {
            rejectStale = reject;
          }),
      );

    wrap(<SSOCard tenant={TENANT} />);

    const issuer = await screen.findByLabelText("Issuer");
    const testBtn = screen.getByRole("button", { name: /测试连接|Test connection/ });
    await fillInput(user, issuer, "https://idp-ok.example.com");

    await user.click(testBtn);
    expect(await screen.findByText("https://idp-ok.example.com/authorize")).toBeVisible();

    await user.click(testBtn);
    await waitFor(() => expect(testDraft).toHaveBeenCalledTimes(2));
    expect(screen.queryByText("https://idp-ok.example.com/authorize")).toBeNull();
    expect(await screen.findByRole("alert")).toBeVisible();

    await user.click(testBtn);
    await waitFor(() => expect(testDraft).toHaveBeenCalledTimes(3));

    await fillInput(user, issuer, "/edited");
    rejectStale(new ApiError(500, "INTERNAL", "stale failure"));
    await Promise.resolve();
    await Promise.resolve();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("aborts in-flight SSO probes on draft edit, re-test, and unmount and virtualizes large role_mappings", async () => {
    const user = userEvent.setup();
    const signals: AbortSignal[] = [];
    vi.spyOn(api.tenants, "getSSO").mockResolvedValue({
      protocol: "oidc",
      issuer: "https://idp.example.com",
      client_id: "client-1",
      client_secret_last4: "abcd",
      groups_claim: "groups",
      role_mappings: Array.from({ length: 500 }, (_, i) => ({
        group: `team-${i}`,
        role: "member" as const,
      })),
      default_role: "member",
      enabled: true,
      callback_url: "https://app.example.com/api/v1/auth/oidc/acme/callback",
      login_url: "https://app.example.com/api/v1/auth/oidc/acme/authorize",
    });
    vi.spyOn(api.tenants, "testSSO").mockImplementation(
      (args) =>
        new Promise(() => {
          if (args?.signal) signals.push(args.signal);
        }),
    );
    vi.spyOn(api.tenants, "testSSODraft").mockImplementation(
      (args) =>
        new Promise(() => {
          if (args?.signal) signals.push(args.signal);
        }),
    );

    const view = wrap(<SSOCard tenant={TENANT} />);
    const testBtn = await screen.findByRole("button", { name: /测试连接|Test connection/ });
    expect(view.container.querySelectorAll('[role="combobox"]').length).toBeLessThan(30);

    await user.click(testBtn);
    await waitFor(() => expect(signals).toHaveLength(1));
    expect(signals[0]!.aborted).toBe(false);

    const issuer = screen.getByLabelText("Issuer");
    await fillInput(user, issuer, "/v2");
    expect(signals[0]!.aborted).toBe(true);

    await user.click(testBtn);
    await waitFor(() => expect(signals).toHaveLength(2));
    expect(signals[1]!.aborted).toBe(false);

    view.unmount();
    expect(signals[1]!.aborted).toBe(true);
  });

  it("aborts and invalidates in-flight probes when saving starts and when groups_claim or role mappings change", async () => {
    const user = userEvent.setup();
    const signals: AbortSignal[] = [];
    const resolvers: Array<(res: { ok: boolean; authorization_endpoint: string }) => void> = [];
    let resolveSave!: (res: Awaited<ReturnType<typeof api.tenants.putSSO>>) => void;

    const baseConfig = {
      protocol: "oidc" as const,
      issuer: "https://idp.example.com",
      client_id: "client-1",
      client_secret_last4: "abcd",
      groups_claim: "groups",
      role_mappings: [{ group: "admins", role: "tenant_admin" as const }],
      default_role: "member" as const,
      enabled: true,
      callback_url: "https://app.example.com/api/v1/auth/oidc/acme/callback",
      login_url: "https://app.example.com/api/v1/auth/oidc/acme/authorize",
    };

    let currentConfig = baseConfig;
    vi.spyOn(api.tenants, "getSSO").mockImplementation(async () => currentConfig);
    vi.spyOn(api.tenants, "putSSO").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveSave = (saved) => {
            currentConfig = saved as typeof baseConfig;
            resolve(saved);
          };
        }),
    );
    vi.spyOn(api.tenants, "testSSODraft").mockImplementation(
      (args) =>
        new Promise((resolve) => {
          if (args?.signal) signals.push(args.signal);
          resolvers.push(resolve);
        }),
    );

    wrap(<SSOCard tenant={TENANT} />);
    const testBtn = await screen.findByRole("button", { name: /测试连接|Test connection/ });

    const groupsClaim = screen.getByLabelText(i18n.t("settings:sso.groupsClaim"));
    await fillInput(user, groupsClaim, "_custom");

    await user.click(testBtn);
    await waitFor(() => expect(signals).toHaveLength(1));
    expect(signals[0]!.aborted).toBe(false);

    await fillInput(user, groupsClaim, "2");
    expect(signals[0]!.aborted).toBe(true);
    resolvers[0]!({ ok: true, authorization_endpoint: "https://stale-claim.example.com/auth" });
    await Promise.resolve();
    expect(screen.queryByText("https://stale-claim.example.com/auth")).toBeNull();

    await user.click(testBtn);
    await waitFor(() => expect(signals).toHaveLength(2));
    expect(signals[1]!.aborted).toBe(false);

    const groupInput = screen.getByDisplayValue("admins");
    await fillInput(user, groupInput, "-v2");
    expect(signals[1]!.aborted).toBe(true);

    await user.click(testBtn);
    await waitFor(() => expect(signals).toHaveLength(3));
    expect(signals[2]!.aborted).toBe(false);

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    expect(signals[2]!.aborted).toBe(true);
    resolvers[2]!({ ok: true, authorization_endpoint: "https://stale-presave.example.com/auth" });
    await Promise.resolve();
    expect(screen.queryByText("https://stale-presave.example.com/auth")).toBeNull();

    resolveSave({
      ...baseConfig,
      groups_claim: "groups_custom2",
      role_mappings: [{ group: "admins-v2", role: "tenant_admin" }],
    });
    await waitFor(() =>
      expect(screen.getByRole("button", { name: i18n.t("common:actions.save") })).toBeDisabled(),
    );
  });
});
