import { useSuspenseQuery } from "@tanstack/react-query";
import { useMatch } from "@tanstack/react-router";

import { meQuery } from "~/features/auth/api";
import type { TenantAccess } from "~/features/access/permissions";

/** 当前用户（已由 /_app 的 beforeLoad 加载到缓存）。 */
export function useMe() {
  return useSuspenseQuery(meQuery()).data;
}

/** 当前租户的访问上下文；不在租户区时为 null。 */
export function useCurrentAccess(): TenantAccess | null {
  const match = useMatch({ from: "/_app/t/$tenantSlug", shouldThrow: false });
  return match?.context.access ?? null;
}

/** 当前租户（不在租户区时为 null）。 */
export function useCurrentTenant() {
  const match = useMatch({ from: "/_app/t/$tenantSlug", shouldThrow: false });
  return match?.context.tenant ?? null;
}

export function useIsPlatformArea(): boolean {
  return useMatch({ from: "/_app/platform", shouldThrow: false }) !== undefined;
}
