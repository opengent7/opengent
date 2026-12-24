import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  SandboxDriverSettingsCard,
  SandboxDriverSettingsForm,
} from "~/features/platform/components/SandboxDriverSettingsCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

it("dynamically renders every registered driver from the API including custom drivers and saves hidden ones", async () => {
  const update = vi.spyOn(api.platform, "updateSandboxDriverSettings").mockResolvedValue({
    hidden_drivers: ["daytona"],
  } as components["schemas"]["SandboxDriverSettings"]);
  const user = userEvent.setup();
  renderWithQueryClient(
    <SandboxDriverSettingsForm
      settings={{
        hidden_drivers: [],
        registered_drivers: ["cubesandbox", "daytona", "e2b", "space", "custom-sandbox"],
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
  expect(screen.getByRole("switch", { name: "custom-sandbox" })).toHaveAttribute("data-disabled");
  expect(screen.getAllByRole("switch")).toHaveLength(5);

  expect(screen.getByRole("button", { name: i18n.t("common:actions.save") })).toBeDisabled();
  await user.click(daytona);
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({ body: { hidden_drivers: ["daytona"] } }),
  );
});

it("shows empty notice when no sandbox drivers are registered", () => {
  renderWithQueryClient(
    <SandboxDriverSettingsForm
      settings={{
        hidden_drivers: [],
        registered_drivers: [],
      }}
    />,
  );
  expect(screen.getByText(i18n.t("platform:sandboxDrivers.empty"))).toBeVisible();
  expect(screen.queryAllByRole("switch")).toHaveLength(0);
});

it("loads registered drivers from API and persists toggled switches", async () => {
  let currentHidden: components["schemas"]["SandboxDriverSettings"]["hidden_drivers"] = [];
  vi.spyOn(api.platform, "getSandboxDriverSettings").mockImplementation(async () => ({
    hidden_drivers: currentHidden,
    registered_drivers: ["e2b", "daytona", "vercel"],
  }));
  const update = vi
    .spyOn(api.platform, "updateSandboxDriverSettings")
    .mockImplementation(async ({ body }) => {
      currentHidden = [...body.hidden_drivers];
      return {
        hidden_drivers: currentHidden,
        registered_drivers: ["e2b", "daytona", "vercel"],
      };
    });
  const user = userEvent.setup();
  renderWithQueryClient(<SandboxDriverSettingsCard />);

  const vercel = await screen.findByRole("switch", { name: "Vercel Sandbox" });
  const daytona = screen.getByRole("switch", { name: "Daytona" });
  expect(vercel).toBeChecked();
  expect(daytona).toBeChecked();

  await user.click(vercel);
  await user.click(daytona);
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({ body: { hidden_drivers: ["vercel", "daytona"] } }),
  );
  await waitFor(() =>
    expect(screen.getByRole("button", { name: i18n.t("common:actions.save") })).toBeDisabled(),
  );
  expect(screen.getByRole("switch", { name: "Vercel Sandbox" })).not.toBeChecked();
  expect(screen.getByRole("switch", { name: "Daytona" })).not.toBeChecked();
});
