import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { RuntimeRegistrationSettingsForm } from "~/features/platform/components/RuntimeRegistrationSettingsCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

it("renders auto-promote switch, warns when auto-verify is off while auto-promote is on, and saves", async () => {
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
  const autoPromote = screen.getByRole("switch", {
    name: i18n.t("platform:runtimes.registrationSettings.autoPromoteSwitch"),
  });
  expect(autoVerify).toBeChecked();
  expect(autoPromote).not.toBeChecked();
  const save = screen.getByRole("button", { name: i18n.t("common:actions.save") });
  expect(save).toBeDisabled();

  await user.click(autoVerify);
  await user.click(autoPromote);
  expect(screen.getByTestId("runtime-auto-promote-without-verify-warning")).toBeVisible();
  expect(save).toBeEnabled();
  await user.click(save);

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      body: { auto_verify_on_register: false, auto_promote: "on_verified" },
    }),
  );
});

it("tucks Gate B inside advanced section and confirms disabling without typeToConfirm", async () => {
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

  expect(
    screen.queryByRole("switch", {
      name: i18n.t("platform:runtimes.registrationSettings.requireGateB"),
    }),
  ).toBeNull();

  await user.click(
    screen.getByRole("button", {
      name: i18n.t("platform:runtimes.registrationSettings.advancedVerificationTitle"),
    }),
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
  expect(within(dialog).queryByRole("textbox")).toBeNull();
  const confirmBtn = within(dialog).getByRole("button", {
    name: i18n.t("platform:runtimes.registrationSettings.confirmDisableGateB"),
  });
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
