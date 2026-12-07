import { type Action, can } from "~/features/access/permissions";
import { useCurrentAccess } from "~/features/shell/context";

export function useCan(action: Action, resource?: { projectId?: string }): boolean {
  const access = useCurrentAccess();
  return access !== null && can(access, action, resource);
}
