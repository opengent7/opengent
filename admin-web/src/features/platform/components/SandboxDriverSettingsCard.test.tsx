import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { advanceSessionEpoch } from "~/features/auth/session";
import { platformKeys } from "~/features/platform/api";
import {
  SandboxDriverSettingsCard,
  SandboxDriverSettingsForm,
} from "~/features/platform/components/SandboxDriverSettingsCard";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const ZERO_BLOCKERS: components["schemas"]["MultiCloudRolloutBlockers"] = {
  open_intents: 0,
  open_placements: 0,
  open_orphan_cleanups: 0,
  open_migrations: 0,
  open_node_leases: 0,
  unreconciled_transitions: 0,
  pending_snapshot_cleanups: 0,
  open_unbound_n1_tokens: 0,
  open_bound_or_revoked_n_tokens: 0,
};

function mockRollout(quarantined: string[] = []) {
  return vi.spyOn(api.platform, "getMultiCloudRollout").mockResolvedValue({
    rollout: "enabled",
    quarantined_drivers: quarantined,
    transition_ledger_installed_at: "2026-12-27T12:00:00Z",
    blockers: ZERO_BLOCKERS,
  });
}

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

it("loads registered drivers from API and persists toggled switches", async () => {
  let currentHidden: components["schemas"]["SandboxDriverSettings"]["hidden_drivers"] = [];
  vi.spyOn(api.platform, "getSandboxDriverSettings").mockImplementation(async () => ({
    hidden_drivers: currentHidden,
    registered_drivers: ["e2b", "daytona", "vercel"],
  }));
  mockRollout([]);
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

it("quarantines a driver and manual custom driver via explicit buttons with audit reason", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getSandboxDriverSettings").mockResolvedValue({
    hidden_drivers: [],
    registered_drivers: ["e2b", "daytona"],
  });
  let currentQuarantined: string[] = [];
  vi.spyOn(api.platform, "getMultiCloudRollout").mockImplementation(async () => ({
    rollout: "enabled",
    quarantined_drivers: currentQuarantined,
    transition_ledger_installed_at: "2026-12-27T12:00:00Z",
    blockers: ZERO_BLOCKERS,
  }));
  const updateSpy = vi
    .spyOn(api.platform, "updateMultiCloudRollout")
    .mockImplementation(async ({ body }) => {
      currentQuarantined = [...(body.quarantined_drivers ?? [])];
      return {
        rollout: "enabled",
        quarantined_drivers: currentQuarantined,
        transition_ledger_installed_at: "2026-12-27T12:00:00Z",
        blockers: ZERO_BLOCKERS,
      };
    });

  renderWithQueryClient(<SandboxDriverSettingsCard />);

  const daytonaRow = await screen.findByTestId("sandbox-driver-row-daytona");
  await user.click(
    within(daytonaRow).getByRole("button", {
      name: i18n.t("platform:sandboxDrivers.quarantineAction"),
    }),
  );

  let dialog = await screen.findByRole("dialog");
  await fillInput(
    user,
    within(dialog).getByLabelText(i18n.t("platform:multiCloud.reasonLabel")),
    "Upstream outage INC-42",
  );
  await user.click(
    within(dialog).getByRole("button", {
      name: i18n.t("platform:sandboxDrivers.quarantineAction"),
    }),
  );

  await waitFor(() =>
    expect(updateSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        body: { quarantined_drivers: ["daytona"], reason: "Upstream outage INC-42" },
      }),
    ),
  );

  await user.click(
    screen.getByRole("button", { name: i18n.t("platform:sandboxDrivers.manualQuarantineTitle") }),
  );
  await fillInput(
    user,
    screen.getByLabelText(i18n.t("platform:multiCloud.quarantine.customLabel")),
    "custom-cloud",
  );
  await user.click(
    within(screen.getByTestId("sandbox-manual-quarantine")).getByRole("button", {
      name: i18n.t("platform:sandboxDrivers.quarantineAction"),
    }),
  );

  dialog = await screen.findByRole("dialog");
  await fillInput(
    user,
    within(dialog).getByLabelText(i18n.t("platform:multiCloud.reasonLabel")),
    "Pre-block custom-cloud",
  );
  await user.click(
    within(dialog).getByRole("button", {
      name: i18n.t("platform:sandboxDrivers.quarantineAction"),
    }),
  );

  await waitFor(() =>
    expect(updateSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({
        body: {
          quarantined_drivers: ["custom-cloud", "daytona"],
          reason: "Pre-block custom-cloud",
        },
      }),
    ),
  );
});

it("aborts quarantine submit on concurrent server drift, preserves external additions, and stops when already applied", async () => {
  const user = userEvent.setup();
  const initialStatus: components["schemas"]["MultiCloudRolloutStatus"] = {
    rollout: "enabled",
    quarantined_drivers: ["e2b"],
    transition_ledger_installed_at: "2026-12-27T12:00:00Z",
    blockers: ZERO_BLOCKERS,
  };
  const concurrentStatus: components["schemas"]["MultiCloudRolloutStatus"] = {
    ...initialStatus,
    quarantined_drivers: ["e2b", "vercel"],
  };
  vi.spyOn(api.platform, "getSandboxDriverSettings").mockResolvedValue({
    hidden_drivers: [],
    registered_drivers: ["e2b", "daytona", "vercel"],
  });
  const getSpy = vi
    .spyOn(api.platform, "getMultiCloudRollout")
    .mockResolvedValueOnce(initialStatus)
    .mockResolvedValueOnce(concurrentStatus)
    .mockResolvedValue(concurrentStatus);
  const updateSpy = vi.spyOn(api.platform, "updateMultiCloudRollout").mockResolvedValue({
    ...concurrentStatus,
    quarantined_drivers: ["daytona", "e2b", "vercel"],
  });

  renderWithQueryClient(<SandboxDriverSettingsCard />);

  const daytonaRow = await screen.findByTestId("sandbox-driver-row-daytona");
  await user.click(
    within(daytonaRow).getByRole("button", {
      name: i18n.t("platform:sandboxDrivers.quarantineAction"),
    }),
  );
  const dialog = await screen.findByRole("dialog");
  await fillInput(
    user,
    within(dialog).getByLabelText(i18n.t("platform:multiCloud.reasonLabel")),
    "Isolate daytona incident",
  );
  await user.click(
    within(dialog).getByRole("button", {
      name: i18n.t("platform:sandboxDrivers.quarantineAction"),
    }),
  );

  expect(
    await within(dialog).findByText(i18n.t("platform:multiCloud.quarantine.conflictTitle")),
  ).toBeVisible();
  expect(within(dialog).getByText(/e2b, vercel/)).toBeVisible();
  expect(updateSpy).not.toHaveBeenCalled();

  await user.click(
    within(dialog).getByRole("button", {
      name: i18n.t("platform:sandboxDrivers.quarantineAction"),
    }),
  );

  await waitFor(() =>
    expect(updateSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        body: {
          quarantined_drivers: ["daytona", "e2b", "vercel"],
          reason: "Isolate daytona incident",
        },
      }),
    ),
  );
  expect(getSpy.mock.calls.length).toBeGreaterThanOrEqual(3);
});

it("aborts quarantine cache write and updateMultiCloudRollout if session epoch advances mid-flight", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getSandboxDriverSettings").mockResolvedValue({
    hidden_drivers: [],
    registered_drivers: ["daytona", "e2b"],
  });
  const initialStatus: components["schemas"]["MultiCloudRolloutStatus"] = {
    rollout: "enabled",
    quarantined_drivers: [],
    transition_ledger_installed_at: "2026-12-27T12:00:00Z",
    blockers: ZERO_BLOCKERS,
  };
  let resolveSecondGet!: (val: components["schemas"]["MultiCloudRolloutStatus"]) => void;
  vi.spyOn(api.platform, "getMultiCloudRollout")
    .mockResolvedValueOnce(initialStatus)
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveSecondGet = resolve;
        }),
    );
  const updateSpy = vi
    .spyOn(api.platform, "updateMultiCloudRollout")
    .mockResolvedValue(initialStatus);

  const { queryClient } = renderWithQueryClient(<SandboxDriverSettingsCard />);

  const daytonaRow = await screen.findByTestId("sandbox-driver-row-daytona");
  await user.click(
    within(daytonaRow).getByRole("button", {
      name: i18n.t("platform:sandboxDrivers.quarantineAction"),
    }),
  );
  const dialog = await screen.findByRole("dialog");
  await fillInput(
    user,
    within(dialog).getByLabelText(i18n.t("platform:multiCloud.reasonLabel")),
    "Isolate daytona",
  );
  await user.click(
    within(dialog).getByRole("button", {
      name: i18n.t("platform:sandboxDrivers.quarantineAction"),
    }),
  );

  advanceSessionEpoch();
  queryClient.clear();
  resolveSecondGet(initialStatus);
  await Promise.resolve();
  await Promise.resolve();

  expect(updateSpy).not.toHaveBeenCalled();
  expect(queryClient.getQueryData(platformKeys.multiCloudRollout())).toBeUndefined();
});

it("paginates >40 drivers at 20/page and filters across pages", async () => {
  const user = userEvent.setup();
  const drivers = Array.from({ length: 55 }, (_, i) => `drv-${String(i).padStart(3, "0")}`);
  vi.spyOn(api.platform, "getSandboxDriverSettings").mockResolvedValue({
    hidden_drivers: [],
    registered_drivers: drivers,
  });
  vi.spyOn(api.platform, "getMultiCloudRollout").mockResolvedValue({
    rollout: "enabled",
    quarantined_drivers: [],
    transition_ledger_installed_at: "2026-12-27T12:00:00Z",
    blockers: ZERO_BLOCKERS,
  });

  renderWithQueryClient(<SandboxDriverSettingsCard />);

  expect(await screen.findByTestId("sandbox-driver-row-drv-000")).toBeVisible();
  expect(screen.queryByTestId("sandbox-driver-row-drv-025")).toBeNull();

  await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
  expect(await screen.findByTestId("sandbox-driver-row-drv-020")).toBeVisible();
  expect(screen.queryByTestId("sandbox-driver-row-drv-000")).toBeNull();
});
