import { describe, expect, it } from "vite-plus/test";

import { canRun, type InstanceAction, type InstanceState } from "~/features/instances/actions";

const ACTIONS: InstanceAction[] = [
  "start",
  "stop",
  "hibernate",
  "wake",
  "restart",
  "keepAwake",
  "snapshot",
  "rebuild",
  "retry",
  "delete",
  "forceDelete",
  "undelete",
  "pin",
  "unpin",
];

// 与 server/internal/domain/instance.go 的 actionRules 对照（管理员视角）。
const cases: [InstanceState, InstanceAction[]][] = [
  [
    "running",
    [
      "stop",
      "hibernate",
      "restart",
      "keepAwake",
      "snapshot",
      "rebuild",
      "delete",
      "forceDelete",
      "pin",
      "unpin",
    ],
  ],
  [
    "hibernated",
    ["stop", "wake", "keepAwake", "snapshot", "rebuild", "delete", "forceDelete", "pin", "unpin"],
  ],
  ["stopped", ["start", "snapshot", "rebuild", "delete", "forceDelete", "pin", "unpin"]],
  ["failed", ["snapshot", "rebuild", "retry", "delete", "forceDelete", "pin", "unpin"]],
  ["unavailable", ["rebuild", "delete", "forceDelete", "pin", "unpin"]],
  ["snapshotting", ["pin", "unpin"]],
  ["delete_pending", ["forceDelete", "undelete"]],
  ["starting", ["pin", "unpin"]],
  ["deleting", []],
  ["purged", []],
];

describe("canRun", () => {
  it.each(cases)("%s", (state, allowed) => {
    expect(ACTIONS.filter((a) => canRun(state, a))).toEqual(allowed);
  });

  it("keeps admin-only actions from members", () => {
    expect(canRun("unavailable", "delete", false)).toBe(false);
    expect(canRun("running", "forceDelete", false)).toBe(false);
    expect(canRun("unavailable", "rebuild", false)).toBe(false);
  });
});
