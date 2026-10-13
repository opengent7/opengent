import { type Action, can } from "~/features/access/permissions";
import { useCurrentAccess } from "~/features/shell/context";

/** 当前租户中是否允许某个操作（只控制界面显隐，鉴权在后端，AGENTS.md §4.5）。不在租户区时一律为 false。 */
export function useCan(action: Action, resource?: { projectId?: string }): boolean {
  const access = useCurrentAccess();
  return access !== null && can(access, action, resource);
}
