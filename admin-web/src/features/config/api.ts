import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { tenantKeys } from "~/features/tenants/api";

export const configKeys = {
  classes: (tenant: string) => [...tenantKeys.all(tenant), "instance-classes"] as const,
  lifecycle: (tenant: string) => [...tenantKeys.all(tenant), "lifecycle"] as const,
  effective: (tenant: string, scope: Record<string, string | undefined>) =>
    [...configKeys.lifecycle(tenant), "effective", scope] as const,
  quotas: (tenant: string) => [...tenantKeys.all(tenant), "quotas"] as const,
  tenantQuota: (tenant: string) => [...configKeys.quotas(tenant), "tenant"] as const,
  projectQuota: (tenant: string, project: string) =>
    [...configKeys.quotas(tenant), "project", project] as const,
  memberQuotas: (tenant: string) => [...configKeys.quotas(tenant), "member"] as const,
  memberQuota: (tenant: string, user: string) =>
    [...configKeys.memberQuotas(tenant), user] as const,
  providers: (tenant: string) => [...tenantKeys.all(tenant), "model-providers"] as const,
  providerSettings: (tenant: string) =>
    [...tenantKeys.all(tenant), "model-provider-settings"] as const,
  secrets: (tenant: string) => [...tenantKeys.all(tenant), "secrets"] as const,
  egress: (tenant: string) => [...tenantKeys.all(tenant), "egress"] as const,
};

const tenantHeaders = (tenant: string) => ({ "X-OpenGent-Tenant": tenant });

export const firstTenantProjectQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...tenantKeys.projects(tenant), "first"] as const,
    queryFn: async ({ signal }) => {
      const page = await api.projects.list({
        query: { page_size: 1 },
        headers: tenantHeaders(tenant),
        signal,
      });
      return page.items[0] ?? null;
    },
    staleTime: 60_000,
  });

export const instanceClassesQuery = (tenant: string, projectId?: string) =>
  queryOptions({
    queryKey: projectId
      ? ([...configKeys.classes(tenant), projectId] as const)
      : configKeys.classes(tenant),
    queryFn: ({ signal }) =>
      api.instanceClasses.list({
        query: projectId ? { project_id: projectId } : undefined,
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const lifecyclePoliciesQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.lifecycle(tenant), "list"],
    queryFn: ({ signal }) => api.lifecyclePolicies.list({ headers: tenantHeaders(tenant), signal }),
  });

export const effectivePolicyQuery = (
  tenant: string,
  scope: { project_id?: string; target_id?: string; instance_class?: string; instance_id?: string },
) =>
  queryOptions({
    queryKey: configKeys.effective(tenant, scope),
    queryFn: ({ signal }) =>
      api.lifecyclePolicies.getEffective({
        query: scope,
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const tenantQuotaQuery = (tenant: string) =>
  queryOptions({
    queryKey: configKeys.tenantQuota(tenant),
    queryFn: ({ signal }) => api.quotas.getTenant({ headers: tenantHeaders(tenant), signal }),
  });

export const projectQuotaQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: configKeys.projectQuota(tenant, project),
    queryFn: ({ signal }) =>
      api.quotas.getProject({ path: { project }, headers: tenantHeaders(tenant), signal }),
  });

export const memberQuotaQuery = (tenant: string, user: string) =>
  queryOptions({
    queryKey: configKeys.memberQuota(tenant, user),
    queryFn: ({ signal }) =>
      api.quotas.getMember({ path: { tenant, user }, headers: tenantHeaders(tenant), signal }),
  });

export const providersQuery = (tenant: string) =>
  queryOptions({
    queryKey: configKeys.providers(tenant),
    queryFn: ({ signal }) => api.modelProviders.list({ headers: tenantHeaders(tenant), signal }),
  });

export const providerSettingsQuery = (tenant: string) =>
  queryOptions({
    queryKey: configKeys.providerSettings(tenant),
    queryFn: ({ signal }) =>
      api.modelProviders.getSettings({ headers: tenantHeaders(tenant), signal }),
  });

export const secretsQuery = (
  tenant: string,
  filter: { scope?: "tenant" | "project" | "user"; project_id?: string } = {},
) =>
  queryOptions({
    queryKey: [...configKeys.secrets(tenant), filter],
    queryFn: ({ signal }) =>
      api.secrets.list({ query: filter, headers: tenantHeaders(tenant), signal }),
  });

export const egressRulesQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "rules", project ?? ""],
    queryFn: ({ signal }) =>
      api.egress.listRules({
        query: { project_id: project },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const egressPresetsQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "presets"],
    queryFn: ({ signal }) => api.egress.listPresets({ headers: tenantHeaders(tenant), signal }),
  });

export const egressRequestsQuery = (
  tenant: string,
  filter: { project_id?: string; status?: "pending" | "approved" | "rejected" },
  cursor?: string,
) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "requests", filter, cursor],
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
    queryFn: ({ signal }) =>
      api.egress.listRuleRequests({
        query: { ...filter, page_size: 50, page_token: cursor },
        headers: tenantHeaders(tenant),
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const egressPendingCountQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "requests", "pending-count"],
    queryFn: ({ signal }) =>
      api.egress.listRuleRequests({
        query: { status: "pending", page_size: 1, include_total: true },
        headers: tenantHeaders(tenant),
        signal,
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
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
    queryFn: ({ signal }) =>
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
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });
