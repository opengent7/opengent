import { describe, expect, it } from "vite-plus/test";

import {
  canRun,
  capabilityUnavailableReason,
  isHibernateColdStart,
  type InstanceAction,
  type InstanceState,
} from "~/features/instances/actions";

const ACTIONS: InstanceAction[] = [
  "start",
  "stop",
  "hibernate",
  "wake",
  "restart",
  "upgrade",
  "keepAwake",
  "snapshot",
  "rebuild",
  "restore",
  "archive",
  "transfer",
  "retry",
  "delete",
  "forceDelete",
  "undelete",
  "pin",
  "unpin",
];

const cases: [InstanceState, InstanceAction[]][] = [
  [
    "running",
    [
      "stop",
      "hibernate",
      "restart",
      "upgrade",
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
    [
      "stop",
      "wake",
      "upgrade",
      "keepAwake",
      "snapshot",
      "rebuild",
      "archive",
      "transfer",
      "delete",
      "forceDelete",
      "pin",
      "unpin",
    ],
  ],
  [
    "stopped",
    [
      "start",
      "upgrade",
      "snapshot",
      "rebuild",
      "archive",
      "transfer",
      "delete",
      "forceDelete",
      "pin",
      "unpin",
    ],
  ],
  ["failed", ["snapshot", "rebuild", "transfer", "retry", "delete", "forceDelete", "pin", "unpin"]],
  ["archived", ["restore", "transfer", "delete", "forceDelete", "pin", "unpin"]],
  ["unavailable", ["rebuild", "delete", "forceDelete", "pin", "unpin"]],
  ["snapshotting", ["pin", "unpin"]],
  ["delete_pending", ["forceDelete", "undelete"]],
  ["starting", ["pin", "unpin"]],
  ["deleting", []],
  ["purged", []],
];

describe("canRun", () => {
  it.each(cases)("%s", (state, allowed) => {
    expect(ACTIONS.filter((a) => canRun(state, a, true, true))).toEqual(allowed);
  });

  it("keeps admin-only actions from members", () => {
    expect(canRun("unavailable", "delete", false)).toBe(false);
    expect(canRun("running", "forceDelete", false)).toBe(false);
    expect(canRun("unavailable", "rebuild", false)).toBe(false);
    expect(canRun("hibernated", "archive", false)).toBe(false);
    expect(canRun("hibernated", "archive", true, false)).toBe(true);
  });

  it("keeps transfers exclusive to tenant and super administrators", () => {
    expect(canRun("stopped", "transfer")).toBe(false);
    expect(canRun("stopped", "transfer", true, false)).toBe(false);
    expect(canRun("hibernated", "transfer", true, false)).toBe(false);
    expect(canRun("failed", "transfer", true, false)).toBe(false);
    expect(canRun("archived", "transfer", true, false)).toBe(false);
    expect(canRun("stopped", "transfer", true, true)).toBe(true);
  });

  it("respects target capabilities for hibernate, snapshot, fork, and portPreview", () => {
    expect(canRun("running", "hibernate", true, true, { hibernate: "none" })).toBe(false);
    expect(capabilityUnavailableReason("hibernate", { hibernate: "none" })).toBe(
      "hibernate_unsupported",
    );
    expect(canRun("running", "hibernate", true, true, { hibernate: "stop" })).toBe(true);
    expect(isHibernateColdStart({ hibernate: "stop" })).toBe(true);
    expect(isHibernateColdStart({ hibernate: "pause" })).toBe(false);
    expect(isHibernateColdStart(undefined, { wake: "cold", upgrade_apply: "on_rebuild" })).toBe(
      true,
    );

    expect(canRun("running", "snapshot", true, true, { snapshot: false })).toBe(false);
    expect(canRun("running", "snapshot", true, true, { persistence: "pause", exec: false })).toBe(
      false,
    );
    expect(capabilityUnavailableReason("snapshot", { snapshot: false })).toBe(
      "snapshot_unsupported",
    );
    expect(canRun("running", "snapshot", true, true, { persistence: "disk", exec: true })).toBe(
      true,
    );

    expect(canRun("running", "fork", true, true, { fork: false })).toBe(false);
    expect(capabilityUnavailableReason("fork", { fork: false })).toBe("fork_unsupported");
    expect(canRun("stopped", "fork", true, true, { fork: true })).toBe(true);
    expect(canRun("failed", "fork", true, true, { fork: true })).toBe(false);

    expect(canRun("running", "portPreview", true, true, { port_preview: false })).toBe(false);
    expect(capabilityUnavailableReason("portPreview", { port_preview: false })).toBe(
      "port_preview_unsupported",
    );
    expect(canRun("running", "portPreview", true, true, { port_preview: true })).toBe(true);
    expect(canRun("stopped", "portPreview", true, true, { port_preview: true })).toBe(false);
  });
});
