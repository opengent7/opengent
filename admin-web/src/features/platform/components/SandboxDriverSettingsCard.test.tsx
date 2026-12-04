import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SandboxDriverSettingsForm } from "~/features/platform/components/SandboxDriverSettingsCard";
import { i18n } from "~/i18n";

afterEach(() => vi.restoreAllMocks());

it("offers every registered driver by default and saves the hidden ones", async () => {
  const update = vi.spyOn(api.platform, "updateSandboxDriverSettings").mockResolvedValue({
    hidden_drivers: ["daytona"],
  } as components["schemas"]["SandboxDriverSettings"]);
  const user = userEvent.setup();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <SandboxDriverSettingsForm
        settings={{ hidden_drivers: [], registered_drivers: ["daytona", "e2b", "unknown"] }}
      />
    </QueryClientProvider>,
  );
  const daytona = screen.getByRole("switch", { name: "Daytona" });
  expect(daytona).toBeChecked();
  expect(
    screen.getByRole("switch", { name: i18n.t("machines:sandbox.drivers.e2b") }),
  ).toBeChecked();
  expect(screen.getAllByRole("switch")).toHaveLength(2);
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
