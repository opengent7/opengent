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

/**
 * 按钮可用性：与后端 domain.CheckAction 的状态 × 操作矩阵一致（需求文档 §5.2.1）。只用于界面上启用按钮，
 * 以服务端结果为准；admin 表示调用者是该实例项目的项目管理员或租户管理员，tenantAdmin 还包含超级管理员。
 */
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

/** 不能执行变更类操作的过渡状态（:pin / :unpin 除外）。 */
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
