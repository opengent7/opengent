import { useSuspenseQuery } from "@tanstack/react-query";
import { useMatch } from "@tanstack/react-router";

import { meQuery } from "~/features/auth/api";
import type { TenantAccess } from "~/features/access/permissions";

export function useMe() {
  return useSuspenseQuery(meQuery()).data;
}

export function useCurrentAccess(): TenantAccess | null {
  const match = useMatch({ from: "/_app/t/$tenantSlug", shouldThrow: false });
  return match?.context.access ?? null;
}

export function useCurrentTenant() {
  const match = useMatch({ from: "/_app/t/$tenantSlug", shouldThrow: false });
  return match?.context.tenant ?? null;
}

export function useIsPlatformArea(): boolean {
  return useMatch({ from: "/_app/platform", shouldThrow: false }) !== undefined;
}
