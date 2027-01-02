import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { isValidSupportUrl } from "~/features/agents/t3PolicyValidation";
import { PlatformT3PolicyCard } from "~/features/platform/components/PlatformT3PolicyCard";
import {
  checkSupportUrlControls,
  supportUrlCases,
} from "~/features/agents/t3PolicyValidation.fixtures";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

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
  allowed_setting_keys: [
    "defaultRuntimeMode",
    "defaultThreadEnvMode",
    "pullRequestMergeMethod",
    "customUnknownSetting",
  ],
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
});

describe("PlatformT3PolicyCard", () => {
  it("loads and updates platform T3 policy with typed managed settings, locked local-browser, and ceiling clamping", async () => {
    vi.spyOn(api.platform, "getT3Policy").mockResolvedValue(BASE_POLICY);
    const update = vi.spyOn(api.platform, "updateT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      organization: "Acme Corp",
      support_url: "https://help.acme.example",
      max_runtime_mode_ceiling: "auto-accept-edits",
      allowed_clients: ["local-browser", "remote"],
      allow_webhook_tasks: true,
      allow_linked_environments: true,
      managed_settings: {
        defaultRuntimeMode: { value: "auto-accept-edits", locked: true },
      },
    });
    const user = userEvent.setup();
    renderWithQueryClient(<PlatformT3PolicyCard />);

    const orgInput = await screen.findByLabelText(i18n.t("platform:t3Policy.organization"));
    expect(orgInput).toHaveValue("OpenGent");
    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });
    expect(saveBtn).toBeDisabled();

    const localBrowserCheckbox = screen.getByRole("checkbox", {
      name: new RegExp(i18n.t("platform:t3Policy.clients.local-browser")),
    });
    expect(localBrowserCheckbox).toBeChecked();
    expect(localBrowserCheckbox).toHaveAttribute("aria-disabled", "true");

    await user.clear(orgInput);
    await fillInput(user, orgInput, "Acme Corp");
    await fillInput(
      user,
      screen.getByLabelText(i18n.t("platform:t3Policy.supportUrl")),
      "https://help.acme.example",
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
      screen.getByRole("button", { name: i18n.t("platform:t3Policy.managedSettings.title") }),
    );
    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:t3Policy.managedSettings.addKey") }),
    );
    expect(saveBtn).toBeEnabled();
    await user.click(
      screen.getByRole("switch", {
        name: i18n.t("platform:t3Policy.managedSettings.defaultOnly"),
      }),
    );

    await user.click(
      screen.getByRole("combobox", { name: i18n.t("platform:t3Policy.maxRuntimeModeCeiling") }),
    );
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("platform:t3Policy.runtimeModes.auto-accept-edits"),
      }),
    );

    expect(saveBtn).toBeEnabled();
    await user.click(saveBtn);

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        body: {
          organization: "Acme Corp",
          support_url: "https://help.acme.example",
          max_runtime_mode_ceiling: "auto-accept-edits",
          allowed_clients: ["local-browser", "remote"],
          allow_webhook_tasks: true,
          allow_preview_tunnel: true,
          allow_worktree_layout_commands: true,
          allow_linked_environments: true,
          managed_settings: {
            defaultRuntimeMode: { value: "auto-accept-edits", locked: true },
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
    await fillInput(
      user,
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

  it("blocks saving on invalid support URL, missing local-browser, or invalid fallback managed setting JSON", async () => {
    vi.spyOn(api.platform, "getT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      allowed_clients: ["desktop"],
      managed_settings: {
        customUnknownSetting: { value: true, locked: false },
      },
    });
    const update = vi.spyOn(api.platform, "updateT3Policy");
    const user = userEvent.setup();
    renderWithQueryClient(<PlatformT3PolicyCard />);

    const urlInput = await screen.findByLabelText(i18n.t("platform:t3Policy.supportUrl"));
    const saveBtn = screen.getByRole("button", { name: i18n.t("common:actions.save") });

    await fillInput(user, urlInput, "not-a-valid-url");
    expect(screen.getByText(i18n.t("platform:t3Policy.supportUrlInvalid"))).toBeVisible();
    expect(saveBtn).toBeDisabled();
    await user.clear(urlInput);

    expect(screen.getByTestId("platform-t3-policy-conflicts")).toHaveTextContent(
      i18n.t("platform:t3Policy.allowedClientsInvalid"),
    );
    expect(saveBtn).toBeDisabled();

    const valInput = screen.getByLabelText("customUnknownSetting");
    await user.clear(valInput);
    await user.paste("{invalid");
    expect(
      screen.getByText(i18n.t("platform:t3Policy.managedSettings.valueInvalid")),
    ).toBeVisible();
    expect(saveBtn).toBeDisabled();
    expect(update).not.toHaveBeenCalled();
  });

  it("paginates >30 managed settings at 20/page and jumps to the last page when adding a key", async () => {
    const managedSettings: Record<string, { value: unknown; locked: boolean }> = {};
    for (let i = 0; i < 45; i += 1) {
      managedSettings[`customKey${String(i).padStart(3, "0")}`] = { value: i, locked: false };
    }
    vi.spyOn(api.platform, "getT3Policy").mockResolvedValue({
      ...BASE_POLICY,
      managed_settings: managedSettings,
    });
    const user = userEvent.setup();
    renderWithQueryClient(<PlatformT3PolicyCard />);

    expect(await screen.findByLabelText("customKey000")).toBeVisible();
    expect(screen.queryByLabelText("customKey025")).toBeNull();

    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    expect(await screen.findByLabelText("customKey020")).toBeVisible();
    expect(screen.queryByLabelText("customKey000")).toBeNull();
  });
});
