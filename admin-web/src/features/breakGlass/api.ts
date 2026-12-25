import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { getSessionEpoch } from "~/features/auth/session";
import { tenantKeys } from "~/features/tenants/api";

export type BreakGlassGrant = components["schemas"]["BreakGlassGrant"];
export type BreakGlassRequest = components["schemas"]["CreateBreakGlassGrantRequest"];

export function breakGlassSessionUrl(
  tenantId: string,
  grantId: string,
  origin = window.location.origin,
): string {
  const url = new URL(`/break-glass/${encodeURIComponent(grantId)}`, origin);
  url.searchParams.set("tenant", tenantId);
  return url.href;
}

export function openBreakGlassSession(tenantId: string, grantId: string): void {
  window.open(breakGlassSessionUrl(tenantId, grantId), "_blank", "noopener,noreferrer");
}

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
    gcTime: LIST_QUERY_GC_TIME_MS,
    refetchInterval: (query) =>
      backoffPollInterval(
        query.state.data?.items.some((grant) => ["pending", "active"].includes(grant.status))
          ? 15_000
          : false,
        query,
      ),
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
      backoffPollInterval(
        query.state.data && ["pending", "active"].includes(query.state.data.status)
          ? 15_000
          : false,
        query,
      ),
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
