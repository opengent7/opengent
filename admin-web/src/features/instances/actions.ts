import type { components } from "@opengent/sdk";

export type InstanceState = components["schemas"]["Instance"]["state"];
export type InstanceAction =
  | "start"
  | "stop"
  | "hibernate"
  | "wake"
  | "upgrade"
  | "restart"
  | "keepAwake"
  | "snapshot"
  | "rebuild"
  | "restore"
  | "archive"
  | "transfer"
  | "retry"
  | "delete"
  | "forceDelete"
  | "undelete"
  | "pin"
  | "unpin";

export type InstanceCapabilityAction = InstanceAction | "fork" | "portPreview";

export type TargetCapabilityGates = Partial<
  Omit<components["schemas"]["SandboxCapabilities"], "hibernate">
> & {
  hibernate?: components["schemas"]["SandboxCapabilities"]["hibernate"] | "none";
  snapshot?: boolean;
};

export type ActionUnavailableReason =
  | "hibernate_unsupported"
  | "snapshot_unsupported"
  | "fork_unsupported"
  | "port_preview_unsupported";

const ALL_STABLE: InstanceState[] = [
  "running",
  "hibernated",
  "stopped",
  "failed",
  "archived",
  "unavailable",
];

const RULES: Record<
  InstanceAction,
  { allowed: InstanceState[]; adminOnly?: InstanceState[]; tenantAdminOnly?: InstanceState[] }
> = {
  start: { allowed: ["stopped"] },
  stop: { allowed: ["running", "hibernated"] },
  hibernate: { allowed: ["running"] },
  wake: { allowed: ["hibernated"] },
  upgrade: { allowed: [], adminOnly: ["running", "hibernated", "stopped"] },
  restart: { allowed: ["running"] },
  keepAwake: { allowed: ["running", "hibernated"] },
  snapshot: { allowed: ["running", "hibernated", "stopped", "failed"] },
  rebuild: { allowed: ["running", "hibernated", "stopped", "failed"], adminOnly: ["unavailable"] },
  restore: { allowed: ["archived"] },
  archive: { allowed: [], adminOnly: ["hibernated", "stopped"] },
  transfer: {
    allowed: [],
    tenantAdminOnly: ["stopped", "hibernated", "failed", "archived"],
  },
  retry: { allowed: ["failed"] },
  delete: {
    allowed: ["running", "hibernated", "stopped", "failed", "archived"],
    adminOnly: ["unavailable"],
  },
  forceDelete: { allowed: [], adminOnly: [...ALL_STABLE, "delete_pending"] },
  undelete: { allowed: ["delete_pending"] },
  pin: { allowed: ALL_STABLE },
  unpin: { allowed: ALL_STABLE },
};

const TRANSITIONAL = new Set<InstanceState>([
  "pending",
  "provisioning",
  "starting",
  "waking",
  "restarting",
  "hibernating",
  "stopping",
  "snapshotting",
  "rebuilding",
  "reclaiming",
  "deleting",
]);

export function isTransitional(state: InstanceState): boolean {
  return TRANSITIONAL.has(state);
}

export function canRenameInstanceState(state: InstanceState): boolean {
  return (
    state !== "deleting" && state !== "reclaiming" && state !== "archived" && state !== "purged"
  );
}

export function capabilityUnavailableReason(
  action: InstanceCapabilityAction,
  capabilities?: TargetCapabilityGates | null,
): ActionUnavailableReason | null {
  if (!capabilities) return null;
  if (action === "hibernate" && capabilities.hibernate === "none") {
    return "hibernate_unsupported";
  }
  if (action === "snapshot") {
    if (capabilities.snapshot === false) return "snapshot_unsupported";
    if (capabilities.persistence === "pause" && capabilities.exec === false) {
      return "snapshot_unsupported";
    }
  }
  if (action === "fork" && capabilities.fork === false) {
    return "fork_unsupported";
  }
  if (action === "portPreview" && capabilities.port_preview === false) {
    return "port_preview_unsupported";
  }
  return null;
}

export function isHibernateColdStart(
  capabilities?: TargetCapabilityGates | null,
  instanceSandbox?: components["schemas"]["InstanceSandbox"] | null,
): boolean {
  if (capabilities?.hibernate === "stop") return true;
  return instanceSandbox?.wake === "cold";
}

export function canRun(
  state: InstanceState,
  action: InstanceCapabilityAction,
  admin = true,
  tenantAdmin = false,
  capabilities?: TargetCapabilityGates | null,
): boolean {
  if (state === "purged") return false;
  if (capabilityUnavailableReason(action, capabilities) !== null) return false;
  if (action === "fork") {
    return (
      !TRANSITIONAL.has(state) &&
      (state === "running" || state === "hibernated" || state === "stopped")
    );
  }
  if (action === "portPreview") {
    return state === "running";
  }
  if (TRANSITIONAL.has(state)) {
    return (action === "pin" || action === "unpin") && state !== "deleting";
  }
  const rule = RULES[action];
  return (
    rule.allowed.includes(state) ||
    (admin && (rule.adminOnly ?? []).includes(state)) ||
    (tenantAdmin && (rule.tenantAdminOnly ?? []).includes(state))
  );
}
