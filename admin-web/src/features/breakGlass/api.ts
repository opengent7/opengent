import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { api } from "~/api/client";
import { getSessionEpoch } from "~/features/auth/session";
import { tenantKeys } from "~/features/tenants/api";

export type BreakGlassGrant = components["schemas"]["BreakGlassGrant"];
export type BreakGlassRequest = components["schemas"]["CreateBreakGlassGrantRequest"];

/** Build the User Web (outside /admin) read-only session URL for an active grant. */
export function breakGlassSessionUrl(
  tenantId: string,
  grantId: string,
  origin = window.location.origin,
): string {
  const url = new URL(`/break-glass/${encodeURIComponent(grantId)}`, origin);
  url.searchParams.set("tenant", tenantId);
  return url.href;
}

/** Open the User Web read-only session in a new tab without consuming the one-time pairing credential here. */
export function openBreakGlassSession(tenantId: string, grantId: string): void {
  window.open(breakGlassSessionUrl(tenantId, grantId), "_blank", "noopener,noreferrer");
}

/** Use the tenant ID in both cache keys and headers, including outside the tenant shell. */
export const breakGlassKeys = {
  list: (tenantId: string, instanceId: string) =>
    [...tenantKeys.all(tenantId), "breakGlass", "list", instanceId] as const,
  detail: (tenantId: string, grantId: string) =>
    [...tenantKeys.all(tenantId), "breakGlass", "detail", grantId] as const,
};

export function useBreakGlassGrants(tenantId: string, instanceId: string, cursor?: string) {
  return useQuery({
    queryKey: [...breakGlassKeys.list(tenantId, instanceId), cursor],
    queryFn: () =>
      api.breakGlass.listGrants({
        headers: { "X-OpenGent-Tenant": tenantId },
        query: { instance_id: instanceId, kind: "break_glass", page_size: 20, page_token: cursor },
      }),
    refetchInterval: (query) =>
      query.state.data?.items.some((grant) => ["pending", "active"].includes(grant.status))
        ? 15_000
        : false,
  });
}

export function useBreakGlassGrant(tenantId: string, grantId: string) {
  return useQuery({
    queryKey: breakGlassKeys.detail(tenantId, grantId),
    queryFn: () =>
      api.breakGlass.getGrant({
        path: { grant: grantId },
        headers: { "X-OpenGent-Tenant": tenantId },
      }),
    enabled: Boolean(tenantId && grantId),
    refetchInterval: (query) =>
      query.state.data && ["pending", "active"].includes(query.state.data.status) ? 15_000 : false,
  });
}

export function useCreateBreakGlassGrant(tenantId: string, instanceId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (body: BreakGlassRequest) =>
      api.breakGlass.createGrant({
        path: { instance: instanceId },
        headers: { "X-OpenGent-Tenant": tenantId },
        body,
      }),
    onMutate: () => getSessionEpoch(),
    onSuccess: async (grant, _vars, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      client.setQueryData(breakGlassKeys.detail(tenantId, grant.id), grant);
      await client.invalidateQueries({ queryKey: breakGlassKeys.list(tenantId, instanceId) });
    },
  });
}

type GrantAction = { grant: BreakGlassGrant; action: "approve" | "deny" | "revoke" };

export function useBreakGlassAction(tenantId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: ({ grant, action }: GrantAction) => {
      const methods = {
        approve: api.breakGlass.approveGrant,
        deny: api.breakGlass.denyGrant,
        revoke: api.breakGlass.revokeGrant,
      };
      return methods[action]({
        path: { grant: grant.id },
        headers: { "X-OpenGent-Tenant": tenantId },
      });
    },
    onMutate: () => getSessionEpoch(),
    onSuccess: (grant, _vars, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      client.setQueryData(breakGlassKeys.detail(tenantId, grant.id), grant);
    },
    // Refresh conflicts too: the grant may have expired or been decided in another tab.
    onSettled: async (_data, _error, { grant }, epoch) => {
      if (getSessionEpoch() !== epoch) return;
      await Promise.all([
        client.invalidateQueries({
          queryKey: breakGlassKeys.detail(tenantId, grant.id),
          exact: true,
        }),
        client.invalidateQueries({ queryKey: breakGlassKeys.list(tenantId, grant.instance_id) }),
      ]);
    },
  });
}
