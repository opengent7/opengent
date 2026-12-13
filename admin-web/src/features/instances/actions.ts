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

/** 与后端 service/instance.go UpdateInstance 对齐：不可重命名状态一律禁用。 */
export function canRenameInstanceState(state: InstanceState): boolean {
  return (
    state !== "deleting" && state !== "reclaiming" && state !== "archived" && state !== "purged"
  );
}

export function canRun(
  state: InstanceState,
  action: InstanceAction,
  admin = true,
  tenantAdmin = false,
): boolean {
  if (state === "purged") return false;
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
