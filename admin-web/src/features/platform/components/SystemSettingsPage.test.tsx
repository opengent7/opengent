import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SystemSettingsPage } from "~/features/platform/components/SystemSettingsPage";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

describe("SystemSettingsPage", () => {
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
        screen.getByRole("switch", {
          name: i18n.t("gatewaySwitches:platformSettings.personalTokens"),
        }),
      ).toBeChecked(),
    );
    expect(scrollSpy).toHaveBeenCalledTimes(1);
  });

  it("auto-expands sandbox advanced env settings with a count badge when env vars are allowed", async () => {
    vi.spyOn(api.platform, "getRelaySettings").mockResolvedValue({
      mode: "direct",
      public_url: "",
      secret_configured: false,
    } as never);
    vi.spyOn(api.platform, "getMultiCloudRollout").mockResolvedValue({
      rollout: "disabled",
      quarantined_drivers: [],
      transition_ledger_installed_at: "2026-12-27T12:00:00Z",
      blockers: {
        open_intents: 0,
        open_placements: 0,
        open_orphan_cleanups: 0,
        open_migrations: 0,
        open_node_leases: 0,
        unreconciled_transitions: 0,
        pending_snapshot_cleanups: 0,
        open_unbound_n1_tokens: 0,
        open_bound_or_revoked_n_tokens: 0,
      },
    });
    vi.spyOn(api.platform, "getSandboxDriverSettings").mockResolvedValue({
      hidden_drivers: [],
      registered_drivers: [],
    } as never);
    vi.spyOn(api.platform, "getSandboxInstanceSettings").mockResolvedValue({
      session_restart_notify_tenant_admins: false,
      session_restart_warning_minutes: 5,
      egress_reapply_on_startup: true,
    } as never);
    vi.spyOn(api.platform, "getSecretEnvSettings").mockResolvedValue({
      candidates: ["T3CODE_CODEX_LAUNCH_ARGS"],
      bindable_t3code_env_names: ["T3CODE_CODEX_LAUNCH_ARGS"],
    });

    renderWithQueryClient(<SystemSettingsPage tab="sandbox" onTabChange={() => {}} />);

    expect(
      await screen.findByText(i18n.t("platform:system.sandboxAdvancedAllowedBadge", { count: 1 })),
    ).toBeVisible();
    const advanced = screen.getByTestId("platform-sandbox-advanced");
    expect(advanced.querySelector("button")).toHaveAttribute("aria-expanded", "true");
    expect(await screen.findByRole("switch", { name: "T3CODE_CODEX_LAUNCH_ARGS" })).toBeChecked();
  });
});
