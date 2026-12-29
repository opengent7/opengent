import { describe, expect, it } from "vite-plus/test";

import {
  buildDestroyReclaimableRequest,
  PHYSICAL_DESTROY_CONCLUSION,
  reclaimConclusionOptions,
  requiresDispatchRevision,
  type ReclaimKind,
} from "~/features/machines/reclaimable";

describe("reclaimable resource resolution rules", () => {
  it.each<[ReclaimKind, string[], boolean[]]>([
    [
      "d079_manual_recovery_volumes",
      ["d079_data_exported_or_disposal_authorized", "d079_oob_exported_and_destroyed"],
      [true, false],
    ],
    [
      "historical_mismatched_residual",
      ["d079_data_exported_or_disposal_authorized", "d079_oob_exported_and_destroyed"],
      [true, false],
    ],
    [
      "byoc_vm",
      [
        PHYSICAL_DESTROY_CONCLUSION,
        "byoc_oob_drifted_resources_absent",
        "byoc_oob_purged_destroyed_manually",
      ],
      [true, false, false],
    ],
    [
      "quarantined_node_lease",
      [
        "quarantined_retired_storage_resolved",
        "quarantined_candidate_storage_resolved",
        "quarantined_source_abort_to_failed",
        "quarantined_source_restored_offline",
      ],
      [false, false, false, false],
    ],
    ["purged_residual_resource", ["purged_residual_destroyed_manually"], [false]],
    [
      "retained_sandbox_volumes",
      [PHYSICAL_DESTROY_CONCLUSION, "all_resources_absent"],
      [true, false],
    ],
    [
      "active_placement_storage_lost",
      ["all_resources_absent", "retained_volumes_present", "other_accounts_verified_clean"],
      [false, false, false],
    ],
    [
      "orphan_transition",
      ["all_resources_absent", "retained_volumes_present", "other_accounts_verified_clean"],
      [false, false, false],
    ],
    [
      "orphan_cleanup",
      ["all_resources_absent", "retained_volumes_present", "other_accounts_verified_clean"],
      [false, false, false],
    ],
    [
      "destination_drifted_resource",
      ["all_resources_absent", "retained_volumes_present", "other_accounts_verified_clean"],
      [false, false, false],
    ],
    [
      "credential_scope_drifted_resource",
      ["all_resources_absent", "retained_volumes_present", "other_accounts_verified_clean"],
      [false, false, false],
    ],
  ])("exposes exact backend-valid conclusions for %s", (kind, values, physicalFlags) => {
    const opts = reclaimConclusionOptions(kind);
    expect(opts.map((o) => o.value)).toEqual(values);
    expect(opts.map((o) => o.isPhysicalDestroy)).toEqual(physicalFlags);
  });

  it("omits verification_conclusion for physical destroy on BYOC and includes dispatch revision only for transitions", () => {
    expect(requiresDispatchRevision("transition")).toBe(true);
    expect(requiresDispatchRevision("placement")).toBe(false);
    expect(requiresDispatchRevision("orphan_cleanup")).toBe(false);
    expect(requiresDispatchRevision("node_migration_lease")).toBe(false);

    expect(
      buildDestroyReclaimableRequest({
        item: { resource_kind: "placement", reclaim_kind: "byoc_vm" },
        selectedConclusion: PHYSICAL_DESTROY_CONCLUSION,
        verificationNote: "  Confirmed VM retired  ",
        expectedDispatchRevision: 5,
      }),
    ).toEqual({
      resource_kind: "placement",
      reclaim_kind: "byoc_vm",
      verification_note: "Confirmed VM retired",
    });

    expect(
      buildDestroyReclaimableRequest({
        item: { resource_kind: "transition", reclaim_kind: "orphan_transition" },
        selectedConclusion: "all_resources_absent",
        verificationNote: "Checked provider console",
        expectedDispatchRevision: 7,
      }),
    ).toEqual({
      resource_kind: "transition",
      reclaim_kind: "orphan_transition",
      verification_conclusion: "all_resources_absent",
      verification_note: "Checked provider console",
      expected_dispatch_revision: 7,
    });
  });
});
