import type { components } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api, ApiError } from "~/api/client";
import { isApiError } from "~/api/errors";
import { tenantKeys } from "~/features/tenants/api";
import { downloadFilename, saveDownload } from "~/features/usage/download";
import { useApiMutation } from "~/hooks/useApiMutation";
import { configKeys } from "~/features/config/api";

type Tenant = components["schemas"]["Tenant"];
type Domain = components["schemas"]["TenantDomain"];

export const settingsKeys = {
  availablePlans: (tenantId: string) =>
    [...tenantKeys.all(tenantId), "settings", "available-plans"] as const,
  domains: (tenantId: string) => [...tenantKeys.all(tenantId), "settings", "domains"] as const,
  sso: (tenantSlug: string) => [...tenantKeys.all(tenantSlug), "sso"] as const,
  alertChannels: (tenant: string) =>
    [...tenantKeys.all(tenant), "settings", "alert-channels"] as const,
  alertDeliveries: (tenant: string, channelId?: string) =>
    [...tenantKeys.all(tenant), "settings", "alert-deliveries", channelId ?? ""] as const,
  otlpExporters: (tenant: string) =>
    [...tenantKeys.all(tenant), "settings", "otlp-exporters"] as const,
};

export const ssoQuery = (tenantSlug: string) =>
  queryOptions({
    queryKey: settingsKeys.sso(tenantSlug),
    queryFn: async () => {
      try {
        return await api.tenants.getSSO({ path: { tenant: tenantSlug } });
      } catch (err) {
        if (isApiError(err) && err.status === 404) return null;
        throw err;
      }
    },
  });

export const availablePlansQuery = (tenantId: string) =>
  queryOptions({
    queryKey: settingsKeys.availablePlans(tenantId),
    queryFn: () => api.tenants.listAvailablePlans({ path: { tenant: tenantId } }),
  });

export const alertChannelsQuery = (tenant: string) =>
  queryOptions({
    queryKey: settingsKeys.alertChannels(tenant),
    queryFn: () => api.tenants.listAlertChannels({}),
  });

export const alertDeliveriesQuery = (tenant: string, channelId?: string) =>
  queryOptions({
    queryKey: settingsKeys.alertDeliveries(tenant, channelId),
    queryFn: () =>
      api.tenants.listAlertDeliveries({
        query: { channel_id: channelId || undefined, limit: 30 },
      }),
  });

export const otlpExportersQuery = (tenant: string) =>
  queryOptions({
    queryKey: settingsKeys.otlpExporters(tenant),
    queryFn: () => api.tenants.listOtlpExporters({}),
  });

export function useChangeTenantPlan(tenant: Tenant, success: string) {
  return useApiMutation({
    mutationFn: (plan_id: string) =>
      api.tenants.changePlan({ path: { tenant: tenant.id }, body: { plan_id } }),
    invalidate: [
      tenantKeys.detail(tenant.slug),
      settingsKeys.availablePlans(tenant.id),
      configKeys.quotas(tenant.slug),
      configKeys.quotas(tenant.id),
    ],
    success,
  });
}

export const domainsQuery = (tenantId: string) =>
  queryOptions({
    queryKey: settingsKeys.domains(tenantId),
    queryFn: ({ signal }) =>
      api.domains.listTenant({
        headers: { "X-OpenGent-Tenant": tenantId },
        signal,
      }),
  });

export function useSaveMaintenanceWindow(tenant: Tenant, success: string) {
  return useApiMutation({
    mutationFn: (maintenance_window: components["schemas"]["MaintenanceWindow"] | null) =>
      api.tenants.update({ path: { tenant: tenant.slug }, body: { maintenance_window } }),
    invalidate: [tenantKeys.detail(tenant.slug)],
    success,
  });
}

export function useDeleteTenant(tenant: Tenant, onSuccess: () => Promise<void>) {
  return useApiMutation({
    mutationFn: (body: components["schemas"]["DeleteTenantRequest"]) =>
      api.tenants.delete({ path: { tenant: tenant.slug }, body }),
    onSuccess,
  });
}

export function useCancelTenantDeletion(tenant: Tenant, success: string) {
  return useApiMutation({
    mutationFn: () => api.tenants.restore({ path: { tenant: tenant.slug } }),
    invalidate: [tenantKeys.detail(tenant.slug)],
    success,
  });
}

export function useDomainMutations(tenantId: string) {
  const headers = { "X-OpenGent-Tenant": tenantId };
  const invalidate = [settingsKeys.domains(tenantId)];
  const add = useApiMutation({
    mutationFn: (domain: string) => api.domains.createTenant({ headers, body: { domain } }),
    invalidate,
  });
  const verify = useApiMutation({
    mutationFn: (domain: Domain) => api.domains.verifyTenant({ headers, path: { id: domain.id } }),
    invalidate,
  });
  const update = useApiMutation({
    mutationFn: (v: { domain: Domain; body: { auto_join?: boolean; require_sso?: boolean } }) =>
      api.domains.updateTenant({ headers, path: { id: v.domain.id }, body: v.body }),
    invalidate,
  });
  const remove = useApiMutation({
    mutationFn: (domain: Domain) => api.domains.deleteTenant({ headers, path: { id: domain.id } }),
    invalidate,
  });
  return { add, verify, update, remove };
}

export async function exportTenantData(tenant: string, range: { from: string; to: string }) {
  const query =
    range.from && range.to
      ? {
          from: new Date(range.from).toISOString(),
          to: new Date(range.to).toISOString(),
        }
      : {};
  const { data, error, response } = await api.raw.GET("/tenants/{tenant}/export", {
    params: { path: { tenant }, query },
    parseAs: "blob",
  });
  if (!response.ok || error !== undefined) throw await ApiError.fromResponse(response, error);
  if (!data) throw await ApiError.fromResponse(response);
  saveDownload(
    data,
    downloadFilename(response.headers.get("Content-Disposition"), `opengent-${tenant}.zip`),
  );
}
