import type { components } from "@opengent/sdk";

export type MultiCloudRolloutState = components["schemas"]["MultiCloudRolloutStatus"]["rollout"];
export type MultiCloudRolloutBlockers = components["schemas"]["MultiCloudRolloutBlockers"];
export type MultiCloudBlockerKey = keyof MultiCloudRolloutBlockers;

export const MULTI_CLOUD_BLOCKER_KEYS: readonly MultiCloudBlockerKey[] = [
  "open_intents",
  "open_placements",
  "open_orphan_cleanups",
  "open_migrations",
  "open_node_leases",
  "unreconciled_transitions",
  "pending_snapshot_cleanups",
  "open_unbound_n1_tokens",
  "open_bound_or_revoked_n_tokens",
] as const;

export const ROLLOUT_TRANSITIONS: Record<
  MultiCloudRolloutState,
  readonly MultiCloudRolloutState[]
> = {
  disabled: ["upgrading"],
  upgrading: ["enabled", "draining"],
  enabled: ["draining"],
  draining: ["disabled", "enabled"],
};

export const TRANSITION_VERIFICATION_CONCLUSIONS = [
  "all_resources_absent",
  "retained_volumes_present",
  "other_accounts_verified_clean",
] as const;

export type TransitionVerificationConclusion = (typeof TRANSITION_VERIFICATION_CONCLUSIONS)[number];

const DRIVER_KEY_RE = /^[a-z][a-z0-9-]{0,31}$/;

export function isValidSandboxDriverKey(key: string): boolean {
  return DRIVER_KEY_RE.test(key.trim());
}

export function canTransitionRollout(
  from: MultiCloudRolloutState,
  to: MultiCloudRolloutState,
): boolean {
  return ROLLOUT_TRANSITIONS[from].includes(to);
}

export function blockingKeysForTransition(
  to: MultiCloudRolloutState,
  blockers: MultiCloudRolloutBlockers,
): MultiCloudBlockerKey[] {
  if (to === "enabled") {
    const keys: MultiCloudBlockerKey[] = [];
    if (blockers.unreconciled_transitions > 0) keys.push("unreconciled_transitions");
    if (blockers.open_unbound_n1_tokens > 0) keys.push("open_unbound_n1_tokens");
    return keys;
  }
  if (to === "disabled") {
    const keys: MultiCloudBlockerKey[] = [];
    if (blockers.open_intents > 0) keys.push("open_intents");
    if (blockers.open_placements > 0) keys.push("open_placements");
    if (blockers.open_orphan_cleanups > 0) keys.push("open_orphan_cleanups");
    if (blockers.open_migrations > 0) keys.push("open_migrations");
    if (blockers.open_node_leases > 0) keys.push("open_node_leases");
    if (blockers.unreconciled_transitions > 0) keys.push("unreconciled_transitions");
    if (blockers.pending_snapshot_cleanups > 0) keys.push("pending_snapshot_cleanups");
    if (blockers.open_bound_or_revoked_n_tokens > 0) keys.push("open_bound_or_revoked_n_tokens");
    return keys;
  }
  return [];
}

export function totalBlockers(blockers: MultiCloudRolloutBlockers): number {
  let sum = 0;
  for (const key of MULTI_CLOUD_BLOCKER_KEYS) {
    sum += blockers[key];
  }
  return sum;
}

export function normalizeDriverList(drivers: readonly string[]): string[] {
  const unique = new Set<string>();
  for (const item of drivers) {
    const trimmed = item.trim();
    if (trimmed) unique.add(trimmed);
  }
  return [...unique].sort();
}

export function sameDriverList(a: readonly string[], b: readonly string[]): boolean {
  const left = normalizeDriverList(a);
  const right = normalizeDriverList(b);
  return left.length === right.length && left.every((val, idx) => val === right[idx]);
}

export function applyQuarantineEdits(
  serverDrivers: readonly string[],
  edits: Readonly<Record<string, boolean>>,
): string[] {
  const next = new Set(normalizeDriverList(serverDrivers));
  for (const [driver, wantQuarantined] of Object.entries(edits)) {
    const trimmed = driver.trim();
    if (!trimmed) continue;
    if (wantQuarantined) {
      next.add(trimmed);
    } else {
      next.delete(trimmed);
    }
  }
  return [...next].sort();
}
