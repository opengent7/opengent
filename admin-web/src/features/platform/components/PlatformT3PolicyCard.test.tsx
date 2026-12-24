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
import {
  checkSupportUrlControls,
  supportUrlCases,
} from "~/features/agents/t3PolicyValidation.fixtures";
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

it("applies the shared support URL contract to platform save", async () => {
  vi.spyOn(api.platform, "getT3Policy").mockResolvedValue({
    ...BASE_POLICY,
    support_url: "https://old.example/",
  });
  renderWithQueryClient(<PlatformT3PolicyCard />);
  const field = await screen.findByLabelText<HTMLInputElement>(
    i18n.t("platform:t3Policy.supportUrl"),
  );
  const save = screen.getByRole<HTMLButtonElement>("button", {
    name: i18n.t("common:actions.save"),
  });
  await checkSupportUrlControls(field, save);
}, 15000);

describe("PlatformT3PolicyCard helpers", () => {
  it.each(supportUrlCases)("$name", ({ raw, valid }) => {
    expect(isValidSupportUrl(raw)).toBe(valid);
  });

  it.each([
    ["", true],
    ["   ", true],
    ["https://support.example.com", true],
    ["http://internal.example.local/help", false],
    ["ftp://example.com", false],
    [" HTTPS://支持.example:8443/帮助%20页 ", true],
    ["https://example.com/%f", false],
    ["https://user:pw@example.com", false],
    ["https://@example.com", false],
    ["https://example.com/\n", false],
    ["https://exa mple.com/", false],
    ["https:///example.com", false],
    ["https://x/" + "中".repeat(167) + "a", true],
    ["https://x/" + "中".repeat(167) + "ab", false],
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
      allowed_clients: ["local-browser", "remote"],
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
      screen.getByRole("checkbox", { name: i18n.t("platform:t3Policy.clients.desktop") }),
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
          allowed_clients: ["local-browser", "remote"],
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

  it("requires local-browser even in a non-empty legacy policy and preserves remote on repair", async () => {
    vi.spyOn(api.platform, "getT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      allowed_clients: ["remote"],
    });
    const update = vi.spyOn(api.platform, "updateT3Policy").mockResolvedValue(BASE_POLICY);
    const user = userEvent.setup();
    renderWithQueryClient(<PlatformT3PolicyCard />);
    await user.type(
      await screen.findByLabelText(i18n.t("platform:t3Policy.organization")),
      " Test",
    );
    const save = screen.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(save).toBeDisabled();
    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:t3Policy.conflicts.repair") }),
    );
    expect(update).not.toHaveBeenCalled();
    await user.click(save);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        body: expect.objectContaining({ allowed_clients: ["local-browser", "remote"] }),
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
    expect(screen.getByTestId("platform-t3-policy-conflicts")).toHaveTextContent(
      i18n.t("platform:t3Policy.allowedClientsInvalid"),
    );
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
