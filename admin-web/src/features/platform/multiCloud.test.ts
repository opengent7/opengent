import { describe, expect, it } from "vite-plus/test";

import {
  applyQuarantineEdits,
  blockingKeysForTransition,
  canTransitionRollout,
  isValidSandboxDriverKey,
  MULTI_CLOUD_BLOCKER_KEYS,
  normalizeDriverList,
  ROLLOUT_TRANSITIONS,
  sameDriverList,
  totalBlockers,
  type MultiCloudRolloutBlockers,
  type MultiCloudRolloutState,
} from "~/features/platform/multiCloud";

const ZERO_BLOCKERS: MultiCloudRolloutBlockers = {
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

describe("multiCloud rollout state machine", () => {
  const allStates: MultiCloudRolloutState[] = ["disabled", "upgrading", "enabled", "draining"];

  it.each<[MultiCloudRolloutState, MultiCloudRolloutState[]]>([
    ["disabled", ["upgrading"]],
    ["upgrading", ["enabled", "draining"]],
    ["enabled", ["draining"]],
    ["draining", ["disabled", "enabled"]],
  ])("allows only legal next states from %s", (from, expected) => {
    expect(ROLLOUT_TRANSITIONS[from]).toEqual(expected);
    for (const to of allStates) {
      expect(canTransitionRollout(from, to)).toBe(expected.includes(to));
    }
  });

  it("blocks transition to enabled only on unreconciled_transitions or open_unbound_n1_tokens", () => {
    expect(blockingKeysForTransition("enabled", ZERO_BLOCKERS)).toEqual([]);
    for (const key of MULTI_CLOUD_BLOCKER_KEYS) {
      const blockers = { ...ZERO_BLOCKERS, [key]: 1 };
      const expected =
        key === "unreconciled_transitions" || key === "open_unbound_n1_tokens" ? [key] : [];
      expect(blockingKeysForTransition("enabled", blockers)).toEqual(expected);
    }
    expect(
      blockingKeysForTransition("enabled", {
        ...ZERO_BLOCKERS,
        unreconciled_transitions: 2,
        open_unbound_n1_tokens: 3,
      }),
    ).toEqual(["unreconciled_transitions", "open_unbound_n1_tokens"]);
  });

  it("blocks transition to disabled on all resource/drain blockers except open_unbound_n1_tokens", () => {
    expect(blockingKeysForTransition("disabled", ZERO_BLOCKERS)).toEqual([]);
    for (const key of MULTI_CLOUD_BLOCKER_KEYS) {
      const blockers = { ...ZERO_BLOCKERS, [key]: 1 };
      const expected = key === "open_unbound_n1_tokens" ? [] : [key];
      expect(blockingKeysForTransition("disabled", blockers)).toEqual(expected);
    }
  });

  it("never blocks transitions to upgrading or draining", () => {
    const allNonZero: MultiCloudRolloutBlockers = {
      open_intents: 1,
      open_placements: 2,
      open_orphan_cleanups: 3,
      open_migrations: 4,
      open_node_leases: 5,
      unreconciled_transitions: 6,
      pending_snapshot_cleanups: 7,
      open_unbound_n1_tokens: 8,
      open_bound_or_revoked_n_tokens: 9,
    };
    expect(totalBlockers(allNonZero)).toBe(45);
    expect(blockingKeysForTransition("upgrading", allNonZero)).toEqual([]);
    expect(blockingKeysForTransition("draining", allNonZero)).toEqual([]);
  });
});

describe("driver key helpers", () => {
  it.each([
    ["e2b", true],
    ["cloudvm", true],
    ["a-b-123", true],
    ["a".repeat(32), true],
    ["", false],
    ["1abc", false],
    ["A_bad", false],
    ["bad_underscore", false],
    ["a".repeat(33), false],
  ])("validates sandbox driver key %s -> %s", (input, want) => {
    expect(isValidSandboxDriverKey(input)).toBe(want);
  });

  it("normalizes and compares driver lists independent of order or duplicates", () => {
    expect(normalizeDriverList([" vercel ", "e2b", "vercel", ""])).toEqual(["e2b", "vercel"]);
    expect(sameDriverList(["vercel", "e2b"], ["e2b", "vercel"])).toBe(true);
    expect(sameDriverList(["vercel"], ["e2b"])).toBe(false);
  });

  it("merges explicit quarantine edits onto concurrent server lists without dropping external changes", () => {
    expect(applyQuarantineEdits(["e2b", "vercel"], { daytona: true })).toEqual([
      "daytona",
      "e2b",
      "vercel",
    ]);
    expect(applyQuarantineEdits(["e2b", "vercel"], { e2b: false })).toEqual(["vercel"]);
    expect(applyQuarantineEdits(["vercel"], { e2b: false, daytona: true })).toEqual([
      "daytona",
      "vercel",
    ]);
    expect(applyQuarantineEdits(["e2b", "daytona"], { daytona: true })).toEqual(["daytona", "e2b"]);
  });
});
