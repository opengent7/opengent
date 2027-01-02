import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { MultiCloudRolloutCard } from "~/features/platform/components/MultiCloudRolloutCard";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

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
  return status;
}

describe("MultiCloudRolloutCard", () => {
  it("renders a compact single-row card when disabled with zero blockers", async () => {
    mockRollout({ rollout: "disabled", blockers: ZERO_BLOCKERS });
    renderWithQueryClient(<MultiCloudRolloutCard />);

    expect(
      await screen.findByRole("button", {
        name: i18n.t("platform:multiCloud.transitions.upgrading.action"),
      }),
    ).toBeVisible();
    expect(screen.queryByText(i18n.t("platform:multiCloud.blockersTitle"))).toBeNull();
    expect(screen.queryByTestId("multi-cloud-maintenance-section")).toBeNull();
  });

  it("shows only non-zero blockers by default, allows expanding all 9 counters, and transitions state with reason", async () => {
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
      await screen.findByText(i18n.t("platform:multiCloud.blockers.unreconciled_transitions")),
    ).toBeVisible();
    expect(screen.queryByText(i18n.t("platform:multiCloud.blockers.open_intents"))).toBeNull();

    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:multiCloud.showAllBlockers") }),
    );
    expect(screen.getByText(i18n.t("platform:multiCloud.blockers.open_intents"))).toBeVisible();

    expect(
      screen.getByRole("button", {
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
    await fillInput(
      user,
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

  it("deeply collapses emergency maintenance tools with reclaimable-resources hint and submits reconciliation", async () => {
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

    expect(
      screen.queryByRole("button", {
        name: i18n.t("platform:multiCloud.resolveTransition.trigger"),
      }),
    ).toBeNull();

    await user.click(
      await screen.findByRole("button", { name: i18n.t("platform:multiCloud.maintenance.title") }),
    );
    expect(
      screen.getByText(i18n.t("platform:multiCloud.maintenance.preferMachineHint")),
    ).toBeVisible();

    await user.click(
      screen.getByRole("button", {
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
    await fillInput(
      user,
      within(dialog).getByLabelText(
        i18n.t("platform:multiCloud.resolveTransition.transitionIdLabel"),
      ),
      "trp_01abc",
    );
    const revInput = within(dialog).getByLabelText(
      i18n.t("platform:multiCloud.resolveTransition.dispatchRevisionLabel"),
    );
    await user.clear(revInput);
    await fillInput(user, revInput, "3");
    await fillInput(
      user,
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
    await fillInput(
      user,
      within(dialog).getByLabelText(i18n.t("platform:multiCloud.clearGrant.instanceIdLabel")),
      "ins_01xyz",
    );
    const genInput = within(dialog).getByLabelText(
      i18n.t("platform:multiCloud.clearGrant.generationLabel"),
    );
    await user.clear(genInput);
    await fillInput(user, genInput, "4");
    await fillInput(
      user,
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
});
