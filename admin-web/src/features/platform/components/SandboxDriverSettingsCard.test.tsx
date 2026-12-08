import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SandboxDriverSettingsForm } from "~/features/platform/components/SandboxDriverSettingsCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

it("offers every registered driver by default and saves the hidden ones", async () => {
  const update = vi.spyOn(api.platform, "updateSandboxDriverSettings").mockResolvedValue({
    hidden_drivers: ["daytona"],
  } as components["schemas"]["SandboxDriverSettings"]);
  const user = userEvent.setup();
  renderWithQueryClient(
    <SandboxDriverSettingsForm
      settings={{
        hidden_drivers: [],
        registered_drivers: ["cubesandbox", "daytona", "e2b", "space", "unknown"],
      }}
    />,
  );
  const daytona = screen.getByRole("switch", { name: "Daytona" });
  expect(daytona).toBeChecked();
  expect(
    screen.getByRole("switch", { name: i18n.t("machines:sandbox.drivers.e2b") }),
  ).toBeChecked();
  expect(
    screen.getByRole("switch", { name: i18n.t("machines:sandbox.drivers.cubesandbox") }),
  ).toBeChecked();
  expect(
    screen.getByRole("switch", { name: i18n.t("machines:sandbox.drivers.space") }),
  ).toBeChecked();
  expect(screen.getAllByRole("switch")).toHaveLength(4);
  const daytonaField = daytona.closest('[data-slot="field"]') as HTMLElement;
  await user.click(
    within(daytonaField).getByRole("button", { name: i18n.t("common:actions.helpTip") }),
  );
  expect(await screen.findByText(i18n.t("platform:sandboxDrivers.unverifiedHelp"))).toBeVisible();
  expect(screen.getByRole("button", { name: i18n.t("common:actions.save") })).toBeDisabled();
  await user.click(daytona);
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({ body: { hidden_drivers: ["daytona"] } }),
  );
});

it("collapses experimental drivers by default when they are all hidden", async () => {
  const user = userEvent.setup();
  renderWithQueryClient(
    <SandboxDriverSettingsForm
      settings={{
        hidden_drivers: ["daytona", "vercel"],
        registered_drivers: ["e2b", "daytona", "vercel"],
      }}
    />,
  );
  expect(
    screen.getByRole("switch", { name: i18n.t("machines:sandbox.drivers.e2b") }),
  ).toBeVisible();
  expect(screen.queryByRole("switch", { name: "Daytona" })).toBeNull();
  await user.click(
    screen.getByRole("button", { name: i18n.t("platform:sandboxDrivers.experimentalTitle") }),
  );
  expect(screen.getByRole("switch", { name: "Daytona" })).not.toBeChecked();
  expect(screen.getByRole("switch", { name: "Vercel Sandbox" })).not.toBeChecked();
});
