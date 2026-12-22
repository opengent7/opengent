import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  isValidSupportUrl,
  parseManagedSettingValue,
  PlatformT3PolicyCard,
} from "~/features/platform/components/PlatformT3PolicyCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type PlatformT3Policy = components["schemas"]["PlatformT3Policy"];

const BASE_POLICY: PlatformT3Policy = {
  organization: "OpenGent",
  support_url: "",
  max_runtime_mode_ceiling: "full-access",
  allowed_clients: ["desktop", "local-browser", "remote"],
  allow_webhook_tasks: false,
  allow_preview_tunnel: true,
  allow_worktree_layout_commands: true,
  allow_linked_environments: false,
  managed_settings: {},
  allowed_setting_keys: ["defaultRuntimeMode", "defaultThreadEnvMode", "pullRequestMergeMethod"],
};

afterEach(() => vi.restoreAllMocks());

describe("PlatformT3PolicyCard helpers", () => {
  it.each([
    ["", true],
    ["   ", true],
    ["https://support.example.com", true],
    ["http://internal.example.local/help", true],
    ["ftp://example.com", false],
    ["javascript:alert(1)", false],
    ["not-a-url", false],
  ] as const)("isValidSupportUrl(%j) -> %s", (input, expected) => {
    expect(isValidSupportUrl(input)).toBe(expected);
  });

  it.each([
    ['"auto"', { ok: true, value: "auto" }],
    ["false", { ok: true, value: false }],
    ["120", { ok: true, value: 120 }],
    ['{"a":1}', { ok: true, value: { a: 1 } }],
    ["", { ok: false }],
    ["   ", { ok: false }],
    ["{bad", { ok: false }],
    ["auto", { ok: false }],
  ] as const)("parseManagedSettingValue(%j)", (input, expected) => {
    expect(parseManagedSettingValue(input)).toEqual(expected);
  });
});

describe("PlatformT3PolicyCard", () => {
  it("loads and updates platform T3 policy baseline including whitelisted managed settings", async () => {
    vi.spyOn(api.platform, "getT3Policy").mockResolvedValue(BASE_POLICY);
    const update = vi.spyOn(api.platform, "updateT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      organization: "Acme Corp",
      support_url: "https://help.acme.example",
      max_runtime_mode_ceiling: "auto",
      allowed_clients: ["desktop", "remote"],
      allow_webhook_tasks: true,
      allow_linked_environments: true,
      managed_settings: {
        defaultRuntimeMode: { value: "auto", locked: true },
      },
    });
    const user = userEvent.setup();
    renderWithQueryClient(<PlatformT3PolicyCard />);

    const orgInput = await screen.findByLabelText(i18n.t("platform:t3Policy.organization"));
    expect(orgInput).toHaveValue("OpenGent");
    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(saveBtn).toBeDisabled();

    await user.clear(orgInput);
    await user.type(orgInput, "Acme Corp");
    await user.type(
      screen.getByLabelText(i18n.t("platform:t3Policy.supportUrl")),
      "https://help.acme.example",
    );

    await user.click(
      screen.getByRole("combobox", { name: i18n.t("platform:t3Policy.maxRuntimeModeCeiling") }),
    );
    await user.click(
      await screen.findByRole("option", { name: i18n.t("platform:t3Policy.runtimeModes.auto") }),
    );

    await user.click(
      screen.getByRole("checkbox", { name: i18n.t("platform:t3Policy.clients.local-browser") }),
    );
    await user.click(
      screen.getByRole("switch", {
        name: i18n.t("platform:t3Policy.features.allowWebhookTasks"),
      }),
    );
    await user.click(
      screen.getByRole("switch", {
        name: i18n.t("platform:t3Policy.features.allowLinkedEnvironments"),
      }),
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:t3Policy.managedSettings.addKey") }),
    );
    const valInput = screen.getByLabelText(i18n.t("platform:t3Policy.managedSettings.valueLabel"));
    expect(saveBtn).toBeDisabled();
    await user.click(valInput);
    await user.paste('"auto"');
    await user.click(
      screen.getByRole("switch", {
        name: i18n.t("platform:t3Policy.managedSettings.defaultOnly"),
      }),
    );

    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        body: {
          organization: "Acme Corp",
          support_url: "https://help.acme.example",
          max_runtime_mode_ceiling: "auto",
          allowed_clients: ["desktop", "remote"],
          allow_webhook_tasks: true,
          allow_preview_tunnel: true,
          allow_worktree_layout_commands: true,
          allow_linked_environments: true,
          managed_settings: {
            defaultRuntimeMode: { value: "auto", locked: true },
          },
        },
      }),
    );
  });

  it("blocks saving on invalid support URL, empty clients, or invalid managed setting JSON", async () => {
    vi.spyOn(api.platform, "getT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      allowed_clients: ["desktop"],
      managed_settings: {
        defaultRuntimeMode: { value: "auto", locked: false },
      },
    });
    const update = vi.spyOn(api.platform, "updateT3Policy");
    const user = userEvent.setup();
    renderWithQueryClient(<PlatformT3PolicyCard />);

    const urlInput = await screen.findByLabelText(i18n.t("platform:t3Policy.supportUrl"));
    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });

    await user.type(urlInput, "not-a-valid-url");
    expect(screen.getByText(i18n.t("platform:t3Policy.supportUrlInvalid"))).toBeVisible();
    expect(saveBtn).toBeDisabled();
    await user.clear(urlInput);

    await user.click(
      screen.getByRole("checkbox", { name: i18n.t("platform:t3Policy.clients.desktop") }),
    );
    expect(screen.getByText(i18n.t("platform:t3Policy.allowedClientsInvalid"))).toBeVisible();
    expect(saveBtn).toBeDisabled();
    await user.click(
      screen.getByRole("checkbox", { name: i18n.t("platform:t3Policy.clients.desktop") }),
    );

    const valInput = screen.getByLabelText(i18n.t("platform:t3Policy.managedSettings.valueLabel"));
    await user.clear(valInput);
    await user.paste("{invalid");
    expect(
      screen.getByText(i18n.t("platform:t3Policy.managedSettings.valueInvalid")),
    ).toBeVisible();
    expect(saveBtn).toBeDisabled();
    expect(update).not.toHaveBeenCalled();
  });
});
