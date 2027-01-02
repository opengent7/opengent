import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { advanceSessionEpoch } from "~/features/auth/session";
import {
  instanceLogSettingsKey,
  PlatformSecurityOptionsCard,
} from "~/features/platform/components/InstanceLogSettingsCard";
import { SystemSettingsPage } from "~/features/platform/components/SystemSettingsPage";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

describe("SystemSettingsPage", () => {
  it("renders read-only domains strip with copy buttons and guards dirty tab switches", async () => {
    vi.spyOn(api.platform, "getSystemSettings").mockResolvedValue({
      public_url: "https://console.example.com",
      env_domain: "env.example.net",
      branding: { display_name: "OpenGent" },
      default_locale: "zh-CN",
      default_timezone: "Asia/Shanghai",
    } as components["schemas"]["SystemSettings"]);

    const onTabChange = vi.fn();
    const user = userEvent.setup();
    renderWithQueryClient(<SystemSettingsPage tab="general" onTabChange={onTabChange} />);

    expect(await screen.findByText("https://console.example.com")).toBeVisible();
    expect(screen.getByText("env.example.net")).toBeVisible();
    expect(screen.getByText(i18n.t("platform:system.branding"))).toBeVisible();
    expect(
      screen.getByRole("button", {
        name: `${i18n.t("common:actions.copy")} ${i18n.t("platform:system.publicUrl")}`,
      }),
    ).toBeVisible();

    const nameInput = screen.getByLabelText(i18n.t("settings:branding.displayName"));
    await fillInput(user, nameInput, " Cloud");

    await user.click(screen.getByRole("tab", { name: i18n.t("platform:system.tabs.security") }));
    expect(onTabChange).not.toHaveBeenCalled();

    const dialog = await screen.findByRole("alertdialog");
    await user.click(
      within(dialog).getByRole("button", { name: i18n.t("common:unsavedChanges.discard") }),
    );
    await waitFor(() => expect(onTabChange).toHaveBeenCalledWith("security"));
  });

  it("renders PlatformT3PolicyCard, PlatformProviderPolicyCard, and consolidated security/log options on security tab", async () => {
    vi.spyOn(api.platform, "getT3Policy").mockResolvedValue({
      organization: "OpenGent",
      support_url: "",
      max_runtime_mode_ceiling: "full-access",
      allowed_clients: ["desktop", "local-browser", "remote"],
      allow_webhook_tasks: false,
      allow_preview_tunnel: true,
      allow_worktree_layout_commands: true,
      allow_linked_environments: false,
      managed_settings: {},
      allowed_setting_keys: ["defaultRuntimeMode"],
    });
    vi.spyOn(api.platform, "getProviderPolicy").mockResolvedValue({
      allow_personal_provider_login: false,
      allowed_personal_login_drivers: [],
    });
    vi.spyOn(api.providers, "listDefinitions").mockResolvedValue({ items: [] });
    vi.spyOn(api.platform, "getInstanceLogSettings").mockResolvedValue({ redact_secrets: true });
    vi.spyOn(api.platform, "getSecretEnvSettings").mockResolvedValue({
      candidates: ["T3CODE_CODEX_LAUNCH_ARGS"],
      bindable_t3code_env_names: ["T3CODE_CODEX_LAUNCH_ARGS"],
    });

    renderWithQueryClient(<SystemSettingsPage tab="security" onTabChange={() => {}} />);

    expect(await screen.findByTestId("platform-t3-policy-card")).toBeVisible();
    expect(await screen.findByTestId("platform-provider-policy-card")).toBeVisible();
    const secCard = await screen.findByTestId("platform-security-options-card");
    expect(
      await within(secCard).findByRole("switch", {
        name: i18n.t("visibilitySwitches:instanceLogs.redactSecrets"),
      }),
    ).toBeChecked();
    expect(within(secCard).getByRole("switch", { name: "T3CODE_CODEX_LAUNCH_ARGS" })).toBeChecked();
  });

  it("scrolls to model-gateway-plugins once after gateway settings settle and not again after save", async () => {
    const settingsPayload: components["schemas"]["ModelGatewaySettings"] = {
      new_tenant_allow_model_virtual_keys: false,
      personal_tokens_manage_model_keys: false,
      audit_virtual_key_requests: false,
      effort_rounding: "up",
    };
    let resolveInitial!: (v: components["schemas"]["ModelGatewaySettings"]) => void;
    let resolveRefetch!: (v: components["schemas"]["ModelGatewaySettings"]) => void;
    const getSettings = vi
      .spyOn(api.platform, "getModelGatewaySettings")
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveInitial = resolve;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveRefetch = resolve;
          }),
      );
    vi.spyOn(api.platform, "updateModelGatewaySettings").mockResolvedValue({
      ...settingsPayload,
      audit_virtual_key_requests: true,
    });
    vi.spyOn(api.modelGatewayPlugins, "listPlatform").mockResolvedValue({ items: [] });

    const scrollSpy = vi.fn();
    Element.prototype.scrollIntoView = scrollSpy;
    const user = userEvent.setup();

    renderWithQueryClient(
      <SystemSettingsPage
        tab="gateway"
        hash="model-gateway-plugins"
        scrollKey="nav-1"
        onTabChange={() => {}}
      />,
    );

    expect(scrollSpy).not.toHaveBeenCalled();

    resolveInitial(settingsPayload);
    expect(await screen.findByTestId("model-gateway-settings")).toBeVisible();
    await waitFor(() => expect(scrollSpy).toHaveBeenCalledTimes(1));

    await user.click(
      screen.getByRole("button", {
        name: i18n.t("gatewaySwitches:platformSettings.baseDefaultsAdvanced"),
      }),
    );

    const auditSwitch = screen.getByRole("switch", {
      name: i18n.t("gatewaySwitches:platformSettings.auditRequests"),
    });
    const personalTokensSwitch = screen.getByRole("switch", {
      name: i18n.t("gatewaySwitches:platformSettings.personalTokens"),
    });
    expect(personalTokensSwitch).not.toBeChecked();
    await user.click(auditSwitch);
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    await waitFor(() => expect(api.platform.updateModelGatewaySettings).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(getSettings).toHaveBeenCalledTimes(2));

    resolveRefetch({
      ...settingsPayload,
      audit_virtual_key_requests: true,
      personal_tokens_manage_model_keys: true,
    });
    await waitFor(() =>
      expect(
        screen.getByText(
          i18n.t("gatewaySwitches:platformSettings.baseDefaultsModifiedBadge", { count: 2 }),
        ),
      ).toBeVisible(),
    );
    expect(scrollSpy).toHaveBeenCalledTimes(1);
  });

  it("preserves failed secret-env draft and inline error when log settings succeed in PlatformSecurityOptionsCard", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.platform, "getInstanceLogSettings").mockResolvedValue({ redact_secrets: true });
    vi.spyOn(api.platform, "getSecretEnvSettings").mockResolvedValue({
      candidates: ["T3CODE_CODEX_LAUNCH_ARGS"],
      bindable_t3code_env_names: [],
    });
    const updateLogs = vi
      .spyOn(api.platform, "updateInstanceLogSettings")
      .mockResolvedValue({ redact_secrets: false });
    const updateSecretEnv = vi
      .spyOn(api.platform, "updateSecretEnvSettings")
      .mockRejectedValueOnce(new ApiError(500, "INTERNAL", "secret env update failed"))
      .mockResolvedValueOnce({
        candidates: ["T3CODE_CODEX_LAUNCH_ARGS"],
        bindable_t3code_env_names: ["T3CODE_CODEX_LAUNCH_ARGS"],
      });

    renderWithQueryClient(<PlatformSecurityOptionsCard />);

    const logSwitch = await screen.findByRole("switch", {
      name: i18n.t("visibilitySwitches:instanceLogs.redactSecrets"),
    });
    const envSwitch = screen.getByRole("switch", { name: "T3CODE_CODEX_LAUNCH_ARGS" });
    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });

    await user.click(logSwitch);
    await user.click(envSwitch);
    await user.click(saveBtn);

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(updateLogs).toHaveBeenCalledTimes(1);
    expect(updateSecretEnv).toHaveBeenCalledTimes(1);
    expect(logSwitch).not.toBeChecked();
    expect(envSwitch).toBeChecked();
    expect(saveBtn).toBeEnabled();

    await user.click(saveBtn);
    await waitFor(() => expect(updateSecretEnv).toHaveBeenCalledTimes(2));
    expect(updateLogs).toHaveBeenCalledTimes(1);
    expect(saveBtn).toBeDisabled();
  });

  it("aborts cache update and second write in PlatformSecurityOptionsCard if session epoch advances mid-save", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.platform, "getInstanceLogSettings").mockResolvedValue({ redact_secrets: true });
    vi.spyOn(api.platform, "getSecretEnvSettings").mockResolvedValue({
      candidates: ["T3CODE_CODEX_LAUNCH_ARGS"],
      bindable_t3code_env_names: [],
    });
    let resolveLog!: (val: components["schemas"]["InstanceLogSettings"]) => void;
    const updateLogs = vi.spyOn(api.platform, "updateInstanceLogSettings").mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveLog = resolve;
        }),
    );
    const updateSecretEnv = vi.spyOn(api.platform, "updateSecretEnvSettings").mockResolvedValue({
      candidates: ["T3CODE_CODEX_LAUNCH_ARGS"],
      bindable_t3code_env_names: [],
    });

    const { queryClient } = renderWithQueryClient(<PlatformSecurityOptionsCard />);

    await user.click(
      await screen.findByRole("switch", {
        name: i18n.t("visibilitySwitches:instanceLogs.redactSecrets"),
      }),
    );
    await user.click(screen.getByRole("switch", { name: "T3CODE_CODEX_LAUNCH_ARGS" }));
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    await waitFor(() => expect(updateLogs).toHaveBeenCalledTimes(1));

    advanceSessionEpoch();
    queryClient.clear();
    resolveLog({ redact_secrets: false });
    await Promise.resolve();
    await Promise.resolve();

    expect(updateSecretEnv).not.toHaveBeenCalled();
    expect(queryClient.getQueryData(instanceLogSettingsKey())).toBeUndefined();
  });
});
