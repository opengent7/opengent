import type { components } from "@opengent/sdk";

export type ReclaimablePlacementItem = components["schemas"]["ReclaimablePlacementItem"];
export type ReclaimResourceKind = ReclaimablePlacementItem["resource_kind"];
export type ReclaimKind = ReclaimablePlacementItem["reclaim_kind"];
export type DestroyReclaimableRequest =
  components["schemas"]["DestroyTargetReclaimablePlacementRequest"];

export const PHYSICAL_DESTROY_CONCLUSION = "__physical_destroy__";

export type ReclaimConclusionOption = {
  value: string;
  apiValue?: string;
  isPhysicalDestroy: boolean;
  labelKey:
    | "physical_destroy"
    | "d079_data_exported_or_disposal_authorized"
    | "d079_oob_exported_and_destroyed"
    | "byoc_oob_drifted_resources_absent"
    | "byoc_oob_purged_destroyed_manually"
    | "quarantined_retired_storage_resolved"
    | "quarantined_candidate_storage_resolved"
    | "quarantined_source_abort_to_failed"
    | "quarantined_source_restored_offline"
    | "purged_residual_destroyed_manually"
    | "all_resources_absent"
    | "retained_volumes_present"
    | "other_accounts_verified_clean";
};

const MANUAL_RECOVERY_OPTIONS: readonly ReclaimConclusionOption[] = [
  {
    value: "d079_data_exported_or_disposal_authorized",
    apiValue: "d079_data_exported_or_disposal_authorized",
    isPhysicalDestroy: true,
    labelKey: "d079_data_exported_or_disposal_authorized",
  },
  {
    value: "d079_oob_exported_and_destroyed",
    apiValue: "d079_oob_exported_and_destroyed",
    isPhysicalDestroy: false,
    labelKey: "d079_oob_exported_and_destroyed",
  },
];

const BYOC_OPTIONS: readonly ReclaimConclusionOption[] = [
  {
    value: PHYSICAL_DESTROY_CONCLUSION,
    apiValue: undefined,
    isPhysicalDestroy: true,
    labelKey: "physical_destroy",
  },
  {
    value: "byoc_oob_drifted_resources_absent",
    apiValue: "byoc_oob_drifted_resources_absent",
    isPhysicalDestroy: false,
    labelKey: "byoc_oob_drifted_resources_absent",
  },
  {
    value: "byoc_oob_purged_destroyed_manually",
    apiValue: "byoc_oob_purged_destroyed_manually",
    isPhysicalDestroy: false,
    labelKey: "byoc_oob_purged_destroyed_manually",
  },
];

const QUARANTINED_LEASE_OPTIONS: readonly ReclaimConclusionOption[] = [
  {
    value: "quarantined_retired_storage_resolved",
    apiValue: "quarantined_retired_storage_resolved",
    isPhysicalDestroy: false,
    labelKey: "quarantined_retired_storage_resolved",
  },
  {
    value: "quarantined_candidate_storage_resolved",
    apiValue: "quarantined_candidate_storage_resolved",
    isPhysicalDestroy: false,
    labelKey: "quarantined_candidate_storage_resolved",
  },
  {
    value: "quarantined_source_abort_to_failed",
    apiValue: "quarantined_source_abort_to_failed",
    isPhysicalDestroy: false,
    labelKey: "quarantined_source_abort_to_failed",
  },
  {
    value: "quarantined_source_restored_offline",
    apiValue: "quarantined_source_restored_offline",
    isPhysicalDestroy: false,
    labelKey: "quarantined_source_restored_offline",
  },
];

const PURGED_RESIDUAL_OPTIONS: readonly ReclaimConclusionOption[] = [
  {
    value: "purged_residual_destroyed_manually",
    apiValue: "purged_residual_destroyed_manually",
    isPhysicalDestroy: false,
    labelKey: "purged_residual_destroyed_manually",
  },
];

const RETAINED_SANDBOX_OPTIONS: readonly ReclaimConclusionOption[] = [
  {
    value: PHYSICAL_DESTROY_CONCLUSION,
    apiValue: undefined,
    isPhysicalDestroy: true,
    labelKey: "physical_destroy",
  },
  {
    value: "all_resources_absent",
    apiValue: "all_resources_absent",
    isPhysicalDestroy: false,
    labelKey: "all_resources_absent",
  },
];

const GENERAL_OOB_OPTIONS: readonly ReclaimConclusionOption[] = [
  {
    value: "all_resources_absent",
    apiValue: "all_resources_absent",
    isPhysicalDestroy: false,
    labelKey: "all_resources_absent",
  },
  {
    value: "retained_volumes_present",
    apiValue: "retained_volumes_present",
    isPhysicalDestroy: false,
    labelKey: "retained_volumes_present",
  },
  {
    value: "other_accounts_verified_clean",
    apiValue: "other_accounts_verified_clean",
    isPhysicalDestroy: false,
    labelKey: "other_accounts_verified_clean",
  },
];

export function reclaimConclusionOptions(
  reclaimKind: ReclaimKind,
): readonly ReclaimConclusionOption[] {
  switch (reclaimKind) {
    case "d079_manual_recovery_volumes":
    case "historical_mismatched_residual":
      return MANUAL_RECOVERY_OPTIONS;
    case "byoc_vm":
      return BYOC_OPTIONS;
    case "quarantined_node_lease":
      return QUARANTINED_LEASE_OPTIONS;
    case "purged_residual_resource":
      return PURGED_RESIDUAL_OPTIONS;
    case "retained_sandbox_volumes":
      return RETAINED_SANDBOX_OPTIONS;
    case "active_placement_storage_lost":
    case "orphan_transition":
    case "orphan_cleanup":
    case "destination_drifted_resource":
    case "credential_scope_drifted_resource":
      return GENERAL_OOB_OPTIONS;
  }
}

export function requiresDispatchRevision(resourceKind: ReclaimResourceKind): boolean {
  return resourceKind === "transition";
}

export function buildDestroyReclaimableRequest(input: {
  item: Pick<ReclaimablePlacementItem, "resource_kind" | "reclaim_kind">;
  selectedConclusion: string;
  verificationNote: string;
  expectedDispatchRevision?: number;
}): DestroyReclaimableRequest {
  const option = reclaimConclusionOptions(input.item.reclaim_kind).find(
    (opt) => opt.value === input.selectedConclusion,
  );
  const body: DestroyReclaimableRequest = {
    resource_kind: input.item.resource_kind,
    reclaim_kind: input.item.reclaim_kind,
    verification_note: input.verificationNote.trim(),
  };
  if (option?.apiValue !== undefined) {
    body.verification_conclusion = option.apiValue;
  }
  if (requiresDispatchRevision(input.item.resource_kind) && input.expectedDispatchRevision) {
    body.expected_dispatch_revision = input.expectedDispatchRevision;
  }
  return body;
}
