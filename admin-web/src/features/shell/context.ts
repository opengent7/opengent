import { useSuspenseQuery } from "@tanstack/react-query";
import { useMatch } from "@tanstack/react-router";

import { meQuery } from "~/features/auth/api";
import type { TenantAccess } from "~/features/access/permissions";

export function useMe() {
  return useSuspenseQuery(meQuery()).data;
}

export function useCurrentAccess(): TenantAccess | null {
  return (
    useMatch({
      from: "/_app/t/$tenantSlug",
      shouldThrow: false,
      select: (match) => match.context.access,
      structuralSharing: true,
    }) ?? null
  );
}

export function useCurrentTenant() {
  return (
    useMatch({
      from: "/_app/t/$tenantSlug",
      shouldThrow: false,
      select: (match) => match.context.tenant,
      structuralSharing: true,
    }) ?? null
  );
}

export function useIsPlatformArea(): boolean {
  return useMatch({ from: "/_app/platform", shouldThrow: false, select: () => true }) === true;
}
