import { collect, type components } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api, ApiError } from "~/api/client";
import { isApiError } from "~/api/errors";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { meKeys } from "~/features/auth/api";
import { configKeys } from "~/features/config/api";
import { platformKeys } from "~/features/platform/api";
import { tenantKeys } from "~/features/tenants/api";
import { downloadFilename } from "~/features/usage/download";
import { useApiMutation } from "~/hooks/useApiMutation";

type Tenant = components["schemas"]["Tenant"];
type Domain = components["schemas"]["TenantDomain"];

export const settingsKeys = {
  availablePlans: (tenantId: string) =>
    [...tenantKeys.all(tenantId), "settings", "available-plans"] as const,
  domains: (tenantId: string) => [...tenantKeys.all(tenantId), "settings", "domains"] as const,
  domainsPage: (tenantId: string, cursor?: string) =>
    [...settingsKeys.domains(tenantId), "page", cursor ?? ""] as const,
  sso: (tenantSlug: string) => [...tenantKeys.all(tenantSlug), "sso"] as const,
  alertChannels: (tenant: string) =>
    [...tenantKeys.all(tenant), "settings", "alert-channels"] as const,
  alertDeliveriesAll: (tenant: string) =>
    [...tenantKeys.all(tenant), "settings", "alert-deliveries"] as const,
  alertDeliveries: (tenant: string, channelId?: string) =>
    [...settingsKeys.alertDeliveriesAll(tenant), channelId ?? ""] as const,
  otlpExporters: (tenant: string) =>
    [...tenantKeys.all(tenant), "settings", "otlp-exporters"] as const,
};

export const ssoQuery = (tenantSlug: string) =>
  queryOptions({
    queryKey: settingsKeys.sso(tenantSlug),
    queryFn: async ({ signal }) => {
      try {
        return await api.tenants.getSSO({ path: { tenant: tenantSlug }, signal });
      } catch (err) {
        if (isApiError(err) && err.status === 404) return null;
        throw err;
      }
    },
  });

export const availablePlansQuery = (tenantId: string) =>
  queryOptions({
    queryKey: settingsKeys.availablePlans(tenantId),
    queryFn: ({ signal }) => api.tenants.listAvailablePlans({ path: { tenant: tenantId }, signal }),
  });

export const alertChannelsQuery = (tenant: string) =>
  queryOptions({
    queryKey: settingsKeys.alertChannels(tenant),
    queryFn: ({ signal }) =>
      api.tenants.listAlertChannels({ headers: { "X-OpenGent-Tenant": tenant }, signal }),
  });

export const alertDeliveriesQuery = (tenant: string, channelId?: string) =>
  queryOptions({
    queryKey: settingsKeys.alertDeliveries(tenant, channelId),
    queryFn: ({ signal }) =>
      api.tenants.listAlertDeliveries({
        headers: { "X-OpenGent-Tenant": tenant },
        query: { channel_id: channelId || undefined, limit: 30 },
        signal,
      }),
  });

export const otlpExportersQuery = (tenant: string) =>
  queryOptions({
    queryKey: settingsKeys.otlpExporters(tenant),
    queryFn: ({ signal }) =>
      api.tenants.listOtlpExporters({ headers: { "X-OpenGent-Tenant": tenant }, signal }),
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
    queryFn: async ({ signal }) => ({
      items: await collect((page_token) =>
        api.domains.listTenant({
          headers: { "X-OpenGent-Tenant": tenantId },
          query: { page_size: 200, page_token },
          signal,
        }),
      ),
    }),
  });

export const domainsPageQuery = (tenantId: string, cursor?: string) =>
  queryOptions({
    queryKey: settingsKeys.domainsPage(tenantId, cursor),
    queryFn: ({ signal }) =>
      api.domains.listTenant({
        headers: { "X-OpenGent-Tenant": tenantId },
        query: { page_size: 25, page_token: cursor },
        signal,
      }),
    placeholderData: keepPreviousPage(settingsKeys.domains(tenantId)),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export function useSaveMaintenanceWindow(tenant: Tenant, success: string) {
  return useApiMutation({
    mutationFn: (maintenance_window: components["schemas"]["MaintenanceWindow"] | null) =>
      api.tenants.update({ path: { tenant: tenant.slug }, body: { maintenance_window } }),
    invalidate: [tenantKeys.detail(tenant.slug)],
    success,
    toastError: false,
  });
}

export function useDeleteTenant(tenant: Tenant, onSuccess: (deleted: Tenant) => Promise<void>) {
  return useApiMutation({
    mutationFn: (body: components["schemas"]["DeleteTenantRequest"]) =>
      api.tenants.delete({ path: { tenant: tenant.slug }, body }),
    toastError: false,
    onSuccess,
  });
}

export function useCancelTenantDeletion(tenant: Tenant, success: string) {
  return useApiMutation({
    mutationFn: () => api.tenants.restore({ path: { tenant: tenant.slug } }),
    invalidate: [
      tenantKeys.detail(tenant.slug),
      tenantKeys.projects(tenant.slug),
      platformKeys.tenants(),
      platformKeys.overviewAll(),
      meKeys.me(),
    ],
    success,
    toastError: false,
  });
}

export function useDomainMutations(tenantId: string) {
  const headers = { "X-OpenGent-Tenant": tenantId };
  const invalidate = [settingsKeys.domains(tenantId)];
  const add = useApiMutation({
    mutationFn: (domain: string) => api.domains.createTenant({ headers, body: { domain } }),
    invalidate,
    toastError: false,
  });
  const verify = useApiMutation({
    mutationFn: (domain: Domain) => api.domains.verifyTenant({ headers, path: { id: domain.id } }),
    invalidate,
    toastError: false,
  });
  const update = useApiMutation({
    mutationFn: (v: { domain: Domain; body: { auto_join?: boolean; require_sso?: boolean } }) =>
      api.domains.updateTenant({ headers, path: { id: v.domain.id }, body: v.body }),
    invalidate,
    toastError: false,
  });
  const remove = useApiMutation({
    mutationFn: (domain: Domain) => api.domains.deleteTenant({ headers, path: { id: domain.id } }),
    invalidate,
  });
  return { add, verify, update, remove };
}

export type TenantExportResult = {
  blob: Blob;
  filename: string;
};

export async function exportTenantData(
  tenant: string,
  range: { from: string; to: string },
  signal?: AbortSignal,
): Promise<TenantExportResult> {
  const DAY_MS = 86_400_000;
  const query =
    range.from && range.to
      ? {
          from: new Date(range.from).toISOString(),
          to: new Date(Date.parse(range.to) + DAY_MS).toISOString(),
        }
      : {};
  const { data, error, response } = await api.raw.GET("/tenants/{tenant}/export", {
    params: { path: { tenant }, query },
    parseAs: "blob",
    ...(signal ? { signal } : {}),
  });
  if (!response.ok || error !== undefined) throw await ApiError.fromResponse(response, error);
  if (!data) throw await ApiError.fromResponse(response);
  return {
    blob: data,
    filename: downloadFilename(
      response.headers.get("Content-Disposition"),
      `opengent-${tenant}.zip`,
    ),
  };
}
