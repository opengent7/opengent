import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { tenantKeys } from "~/features/tenants/api";

export const configKeys = {
  classes: (tenant: string) => [...tenantKeys.all(tenant), "instance-classes"] as const,
  lifecycle: (tenant: string) => [...tenantKeys.all(tenant), "lifecycle"] as const,
  effective: (tenant: string, scope: Record<string, string | undefined>) =>
    [...configKeys.lifecycle(tenant), "effective", scope] as const,
  quotas: (tenant: string) => [...tenantKeys.all(tenant), "quotas"] as const,
  providers: (tenant: string) => [...tenantKeys.all(tenant), "model-providers"] as const,
  providerSettings: (tenant: string) =>
    [...tenantKeys.all(tenant), "model-provider-settings"] as const,
  secrets: (tenant: string) => [...tenantKeys.all(tenant), "secrets"] as const,
  egress: (tenant: string) => [...tenantKeys.all(tenant), "egress"] as const,
};

const tenantHeaders = (tenant: string) => ({ "X-OpenGent-Tenant": tenant });

export const instanceClassesQuery = (tenant: string, projectId?: string) =>
  queryOptions({
    queryKey: projectId
      ? ([...configKeys.classes(tenant), projectId] as const)
      : configKeys.classes(tenant),
    queryFn: () =>
      api.instanceClasses.list({
        query: projectId ? { project_id: projectId } : undefined,
        headers: tenantHeaders(tenant),
      }),
  });

export const lifecyclePoliciesQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.lifecycle(tenant), "list"],
    queryFn: () => api.lifecyclePolicies.list({ headers: tenantHeaders(tenant) }),
  });

export const effectivePolicyQuery = (
  tenant: string,
  scope: { project_id?: string; target_id?: string; instance_class?: string; instance_id?: string },
) =>
  queryOptions({
    queryKey: configKeys.effective(tenant, scope),
    queryFn: () =>
      api.lifecyclePolicies.getEffective({ query: scope, headers: tenantHeaders(tenant) }),
  });

export const tenantQuotaQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.quotas(tenant), "tenant"],
    queryFn: () => api.quotas.getTenant({ headers: tenantHeaders(tenant) }),
  });

export const projectQuotaQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: [...configKeys.quotas(tenant), "project", project],
    queryFn: () => api.quotas.getProject({ path: { project }, headers: tenantHeaders(tenant) }),
  });

export const memberQuotaQuery = (tenant: string, user: string) =>
  queryOptions({
    queryKey: [...configKeys.quotas(tenant), "member", user],
    queryFn: () => api.quotas.getMember({ path: { tenant, user }, headers: tenantHeaders(tenant) }),
  });

export const providersQuery = (tenant: string) =>
  queryOptions({
    queryKey: configKeys.providers(tenant),
    queryFn: () => api.modelProviders.list({ headers: tenantHeaders(tenant) }),
  });

export const providerSettingsQuery = (tenant: string) =>
  queryOptions({
    queryKey: configKeys.providerSettings(tenant),
    queryFn: () => api.modelProviders.getSettings({ headers: tenantHeaders(tenant) }),
  });

export const secretsQuery = (
  tenant: string,
  filter: { scope?: "tenant" | "project" | "user"; project_id?: string } = {},
) =>
  queryOptions({
    queryKey: [...configKeys.secrets(tenant), filter],
    queryFn: () => api.secrets.list({ query: filter, headers: tenantHeaders(tenant) }),
  });

export const egressRulesQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "rules", project ?? ""],
    queryFn: () =>
      api.egress.listRules({ query: { project_id: project }, headers: tenantHeaders(tenant) }),
  });

export const egressPresetsQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "presets"],
    queryFn: () => api.egress.listPresets({ headers: tenantHeaders(tenant) }),
  });

export const egressRequestsQuery = (
  tenant: string,
  filter: { project_id?: string; status?: "pending" | "approved" | "rejected" },
  cursor?: string,
) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "requests", filter, cursor],
    queryFn: () =>
      api.egress.listRuleRequests({
        query: { ...filter, page_size: 50, page_token: cursor },
        headers: tenantHeaders(tenant),
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const egressPendingCountQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "requests", "pending-count"],
    queryFn: () =>
      api.egress.listRuleRequests({
        query: { status: "pending", page_size: 1, include_total: true },
        headers: tenantHeaders(tenant),
      }),
    select: (data) => data.total ?? data.items.length,
  });

export const egressBlocksQuery = (
  tenant: string,
  filter: {
    instance_id?: string;
    host?: string;
    since?: string;
    until?: string;
    cursor?: string;
  },
) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "blocks", filter],
    queryFn: () =>
      api.egress.listBlocks({
        query: {
          instance_id: filter.instance_id,
          host: filter.host || undefined,
          since: filter.since,
          until: filter.until,
          page_size: 50,
          page_token: filter.cursor,
        },
        headers: tenantHeaders(tenant),
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });
