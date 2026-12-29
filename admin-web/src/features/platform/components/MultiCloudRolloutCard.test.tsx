import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { MultiCloudRolloutCard } from "~/features/platform/components/MultiCloudRolloutCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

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

function mockRollout(overrides: Partial<components["schemas"]["MultiCloudRolloutStatus"]> = {}) {
  const status: components["schemas"]["MultiCloudRolloutStatus"] = {
    rollout: "disabled",
    quarantined_drivers: [],
    transition_ledger_installed_at: "2026-12-27T12:00:00Z",
    blockers: ZERO_BLOCKERS,
    ...overrides,
  };
  vi.spyOn(api.platform, "getMultiCloudRollout").mockResolvedValue(status);
  vi.spyOn(api.platform, "getSandboxDriverSettings").mockResolvedValue({
    hidden_drivers: [],
    registered_drivers: ["e2b", "daytona"],
  });
  return status;
}

describe("MultiCloudRolloutCard", () => {
  it("transitions rollout state with a required reason and blocks enable when blockers exist", async () => {
    const user = userEvent.setup();
    mockRollout({
      rollout: "upgrading",
      blockers: { ...ZERO_BLOCKERS, unreconciled_transitions: 2 },
    });
    const updateSpy = vi.spyOn(api.platform, "updateMultiCloudRollout").mockResolvedValue({
      rollout: "draining",
      quarantined_drivers: [],
      transition_ledger_installed_at: "2026-12-27T12:00:00Z",
      blockers: { ...ZERO_BLOCKERS, unreconciled_transitions: 2 },
    });

    renderWithQueryClient(<MultiCloudRolloutCard />);

    expect(
      await screen.findByRole("button", {
        name: i18n.t("platform:multiCloud.transitions.enabled.action"),
      }),
    ).toBeDisabled();

    const drainBtn = screen.getByRole("button", {
      name: i18n.t("platform:multiCloud.transitions.draining.action"),
    });
    expect(drainBtn).toBeEnabled();
    await user.click(drainBtn);

    const dialog = await screen.findByRole("dialog");
    const confirmBtn = within(dialog).getByRole("button", {
      name: i18n.t("platform:multiCloud.transitions.draining.confirm"),
    });
    expect(confirmBtn).toBeDisabled();
    await user.type(
      within(dialog).getByLabelText(i18n.t("platform:multiCloud.reasonLabel")),
      "Pause rollout for inspection",
    );
    await user.click(confirmBtn);

    await waitFor(() =>
      expect(updateSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: { rollout: "draining", reason: "Pause rollout for inspection" },
        }),
      ),
    );
  });

  it("updates quarantined drivers including custom keys with audit reason", async () => {
    const user = userEvent.setup();
    mockRollout({ rollout: "enabled", quarantined_drivers: [] });
    const updateSpy = vi.spyOn(api.platform, "updateMultiCloudRollout").mockResolvedValue({
      rollout: "enabled",
      quarantined_drivers: ["custom-cloud", "daytona"],
      transition_ledger_installed_at: "2026-12-27T12:00:00Z",
      blockers: ZERO_BLOCKERS,
    });

    renderWithQueryClient(<MultiCloudRolloutCard />);

    const daytonaSwitch = await screen.findByRole("switch", { name: "Daytona" });
    await user.click(daytonaSwitch);

    const customInput = screen.getByLabelText(i18n.t("platform:multiCloud.quarantine.customLabel"));
    await user.type(customInput, "custom-cloud");
    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:multiCloud.quarantine.addCustom") }),
    );
    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:multiCloud.quarantine.apply") }),
    );

    const dialog = await screen.findByRole("dialog");
    await user.type(
      within(dialog).getByLabelText(i18n.t("platform:multiCloud.reasonLabel")),
      "Upstream outage INC-42",
    );
    await user.click(
      within(dialog).getByRole("button", {
        name: i18n.t("platform:multiCloud.quarantine.confirmAction"),
      }),
    );

    await waitFor(() =>
      expect(updateSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: {
            quarantined_drivers: ["custom-cloud", "daytona"],
            reason: "Upstream outage INC-42",
          },
        }),
      ),
    );
  });

  it("submits resolve-transition and clear-fresh-create-grant maintenance operations", async () => {
    const user = userEvent.setup();
    mockRollout({
      rollout: "upgrading",
      blockers: { ...ZERO_BLOCKERS, unreconciled_transitions: 1 },
    });
    vi.spyOn(api.tenants, "list").mockResolvedValue({
      items: [{ id: "tnt_acme", slug: "acme", name: "Acme", status: "active" }],
    } as never);
    const resolveSpy = vi
      .spyOn(api.platform, "resolveMultiCloudTransition")
      .mockResolvedValue(undefined as never);
    const clearSpy = vi
      .spyOn(api.platform, "clearMultiCloudFreshCreateGrant")
      .mockResolvedValue(undefined as never);

    renderWithQueryClient(<MultiCloudRolloutCard />);

    await user.click(
      await screen.findByRole("button", {
        name: i18n.t("platform:multiCloud.resolveTransition.trigger"),
      }),
    );
    let dialog = await screen.findByRole("dialog");
    await user.click(
      within(dialog).getByRole("combobox", {
        name: i18n.t("platform:multiCloud.resolveTransition.tenantLabel"),
      }),
    );
    await user.click(await screen.findByRole("option", { name: "Acme" }));
    await user.type(
      within(dialog).getByLabelText(
        i18n.t("platform:multiCloud.resolveTransition.transitionIdLabel"),
      ),
      "trp_01abc",
    );
    const revInput = within(dialog).getByLabelText(
      i18n.t("platform:multiCloud.resolveTransition.dispatchRevisionLabel"),
    );
    await user.clear(revInput);
    await user.type(revInput, "3");
    await user.type(
      within(dialog).getByLabelText(i18n.t("platform:multiCloud.resolveTransition.noteLabel")),
      "Confirmed empty in console",
    );
    await user.click(
      within(dialog).getByRole("button", {
        name: i18n.t("platform:multiCloud.resolveTransition.confirm"),
      }),
    );

    await waitFor(() =>
      expect(resolveSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: {
            tenant_id: "tnt_acme",
            transition_id: "trp_01abc",
            expected_dispatch_revision: 3,
            verification_conclusion: "all_resources_absent",
            verification_note: "Confirmed empty in console",
          },
        }),
      ),
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:multiCloud.clearGrant.trigger") }),
    );
    dialog = await screen.findByRole("dialog");
    await user.click(
      within(dialog).getByRole("combobox", {
        name: i18n.t("platform:multiCloud.clearGrant.tenantLabel"),
      }),
    );
    await user.click(await screen.findByRole("option", { name: "Acme" }));
    await user.type(
      within(dialog).getByLabelText(i18n.t("platform:multiCloud.clearGrant.instanceIdLabel")),
      "ins_01xyz",
    );
    const genInput = within(dialog).getByLabelText(
      i18n.t("platform:multiCloud.clearGrant.generationLabel"),
    );
    await user.clear(genInput);
    await user.type(genInput, "4");
    await user.type(
      within(dialog).getByLabelText(i18n.t("platform:multiCloud.reasonLabel")),
      "Revoking before recovery",
    );
    await user.click(
      within(dialog).getByRole("button", {
        name: i18n.t("platform:multiCloud.clearGrant.confirm"),
      }),
    );

    await waitFor(() =>
      expect(clearSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: {
            tenant_id: "tnt_acme",
            instance_id: "ins_01xyz",
            expected_generation: 4,
            reason: "Revoking before recovery",
          },
        }),
      ),
    );
  });

  it("aborts quarantine submit on concurrent server drift, preserves external additions, and requires re-confirmation", async () => {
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
    const getSpy = vi
      .spyOn(api.platform, "getMultiCloudRollout")
      .mockResolvedValueOnce(initialStatus)
      .mockResolvedValueOnce(concurrentStatus)
      .mockResolvedValue(concurrentStatus);
    vi.spyOn(api.platform, "getSandboxDriverSettings").mockResolvedValue({
      hidden_drivers: [],
      registered_drivers: ["e2b", "daytona", "vercel"],
    });
    const updateSpy = vi.spyOn(api.platform, "updateMultiCloudRollout").mockResolvedValue({
      ...concurrentStatus,
      quarantined_drivers: ["daytona", "e2b", "vercel"],
    });

    renderWithQueryClient(<MultiCloudRolloutCard />);

    await user.click(await screen.findByRole("switch", { name: "Daytona" }));
    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:multiCloud.quarantine.apply") }),
    );

    const dialog = await screen.findByRole("dialog");
    await user.type(
      within(dialog).getByLabelText(i18n.t("platform:multiCloud.reasonLabel")),
      "Isolate daytona incident",
    );
    await user.click(
      within(dialog).getByRole("button", {
        name: i18n.t("platform:multiCloud.quarantine.confirmAction"),
      }),
    );

    expect(
      await within(dialog).findByText(i18n.t("platform:multiCloud.quarantine.conflictTitle")),
    ).toBeVisible();
    expect(within(dialog).getByText(/e2b, vercel/)).toBeVisible();
    expect(updateSpy).not.toHaveBeenCalled();

    await user.click(
      within(dialog).getByRole("button", {
        name: i18n.t("platform:multiCloud.quarantine.confirmAction"),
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

  it("stops redundant quarantine submit when concurrent update already applied the requested drivers", async () => {
    const user = userEvent.setup();
    const initialStatus: components["schemas"]["MultiCloudRolloutStatus"] = {
      rollout: "enabled",
      quarantined_drivers: ["e2b"],
      transition_ledger_installed_at: "2026-12-27T12:00:00Z",
      blockers: ZERO_BLOCKERS,
    };
    const alreadyAppliedStatus: components["schemas"]["MultiCloudRolloutStatus"] = {
      ...initialStatus,
      quarantined_drivers: ["daytona", "e2b"],
    };
    vi.spyOn(api.platform, "getMultiCloudRollout")
      .mockResolvedValueOnce(initialStatus)
      .mockResolvedValue(alreadyAppliedStatus);
    vi.spyOn(api.platform, "getSandboxDriverSettings").mockResolvedValue({
      hidden_drivers: [],
      registered_drivers: ["e2b", "daytona"],
    });
    const updateSpy = vi.spyOn(api.platform, "updateMultiCloudRollout");

    renderWithQueryClient(<MultiCloudRolloutCard />);

    await user.click(await screen.findByRole("switch", { name: "Daytona" }));
    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:multiCloud.quarantine.apply") }),
    );
    const dialog = await screen.findByRole("dialog");
    await user.type(
      within(dialog).getByLabelText(i18n.t("platform:multiCloud.reasonLabel")),
      "Duplicate quarantine",
    );
    const confirmBtn = within(dialog).getByRole("button", {
      name: i18n.t("platform:multiCloud.quarantine.confirmAction"),
    });
    await user.click(confirmBtn);

    expect(
      await within(dialog).findByText(i18n.t("platform:multiCloud.quarantine.unchanged")),
    ).toBeVisible();
    expect(confirmBtn).toBeDisabled();
    expect(updateSpy).not.toHaveBeenCalled();
  });
});
