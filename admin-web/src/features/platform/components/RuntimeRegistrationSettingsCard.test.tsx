import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { RuntimeRegistrationSettingsForm } from "~/features/platform/components/RuntimeRegistrationSettingsCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

it("renders defaults and saves updated auto-verify and auto-promote settings", async () => {
  const update = vi.spyOn(api.platform, "updateRuntimeRegistrationSettings").mockResolvedValue({
    auto_verify_on_register: false,
    auto_promote: "on_verified",
  });
  const user = userEvent.setup();
  renderWithQueryClient(
    <RuntimeRegistrationSettingsForm
      settings={{ auto_verify_on_register: true, auto_promote: "manual" }}
    />,
  );

  const autoVerify = screen.getByRole("switch", {
    name: i18n.t("platform:runtimes.registrationSettings.autoVerify"),
  });
  expect(autoVerify).toBeChecked();
  const save = screen.getByRole("button", { name: i18n.t("common:actions.save") });
  expect(save).toBeDisabled();

  await user.click(autoVerify);
  await user.click(
    screen.getByRole("combobox", {
      name: i18n.t("platform:runtimes.registrationSettings.autoPromote"),
    }),
  );
  await user.click(
    await screen.findByRole("option", {
      name: i18n.t("platform:runtimes.registrationSettings.promoteModes.on_verified"),
    }),
  );
  expect(save).toBeEnabled();
  await user.click(save);

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      body: { auto_verify_on_register: false, auto_promote: "on_verified" },
    }),
  );
});

it("toggles Gate B promotion requirement and submits promotion_requires", async () => {
  const update = vi.spyOn(api.platform, "updateRuntimeRegistrationSettings").mockResolvedValue({
    auto_verify_on_register: true,
    auto_promote: "manual",
    promotion_requires: ["selfcheck"],
  });
  const user = userEvent.setup();
  renderWithQueryClient(
    <RuntimeRegistrationSettingsForm
      settings={{
        auto_verify_on_register: true,
        auto_promote: "manual",
        promotion_requires: ["selfcheck", "gate_b"],
      }}
    />,
  );

  const gateB = screen.getByRole("switch", {
    name: i18n.t("platform:runtimes.registrationSettings.requireGateB"),
  });
  expect(gateB).toBeChecked();
  expect(screen.queryByTestId("runtime-gate-b-downgrade-warning")).toBeNull();
  await user.click(gateB);
  expect(screen.getByTestId("runtime-gate-b-downgrade-warning")).toBeVisible();
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

  expect(update).not.toHaveBeenCalled();
  const dialog = await screen.findByRole("alertdialog");
  const confirmBtn = screen.getByRole("button", {
    name: i18n.t("platform:runtimes.registrationSettings.confirmDisableGateB"),
  });
  expect(confirmBtn).toBeDisabled();
  await user.type(dialog.querySelector("input") as HTMLInputElement, "gate_b");
  expect(confirmBtn).toBeEnabled();
  await user.click(confirmBtn);

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      body: {
        auto_verify_on_register: true,
        auto_promote: "manual",
        promotion_requires: ["selfcheck"],
      },
    }),
  );
});
