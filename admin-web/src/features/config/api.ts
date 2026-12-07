import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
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

export const instanceClassesQuery = (tenant: string) =>
  queryOptions({
    queryKey: configKeys.classes(tenant),
    queryFn: () => api.instanceClasses.list({}),
  });

export const lifecyclePoliciesQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.lifecycle(tenant), "list"],
    queryFn: () => api.lifecyclePolicies.list({}),
  });

export const effectivePolicyQuery = (
  tenant: string,
  scope: { project_id: string; target_id?: string; instance_class?: string },
) =>
  queryOptions({
    queryKey: configKeys.effective(tenant, scope),
    queryFn: () => api.lifecyclePolicies.getEffective({ query: scope }),
  });

export const tenantQuotaQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.quotas(tenant), "tenant"],
    queryFn: () => api.quotas.getTenant({}),
  });

export const projectQuotaQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: [...configKeys.quotas(tenant), "project", project],
    queryFn: () => api.quotas.getProject({ path: { project } }),
  });

export const memberQuotaQuery = (tenant: string, user: string) =>
  queryOptions({
    queryKey: [...configKeys.quotas(tenant), "member", user],
    queryFn: () => api.quotas.getMember({ path: { tenant, user } }),
  });

export const providersQuery = (tenant: string) =>
  queryOptions({
    queryKey: configKeys.providers(tenant),
    queryFn: () => api.modelProviders.list({}),
  });

export const providerSettingsQuery = (tenant: string) =>
  queryOptions({
    queryKey: configKeys.providerSettings(tenant),
    queryFn: () => api.modelProviders.getSettings({}),
  });

export const secretsQuery = (
  tenant: string,
  filter: { scope?: "tenant" | "project" | "user"; project_id?: string } = {},
) =>
  queryOptions({
    queryKey: [...configKeys.secrets(tenant), filter],
    queryFn: () => api.secrets.list({ query: filter }),
  });

export const egressRulesQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "rules", project ?? ""],
    queryFn: () => api.egress.listRules({ query: { project_id: project } }),
  });

export const egressPresetsQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "presets"],
    queryFn: () => api.egress.listPresets({}),
  });

export const egressRequestsQuery = (
  tenant: string,
  filter: { project_id?: string; status?: "pending" | "approved" | "rejected" },
  cursor?: string,
) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "requests", filter, cursor],
    queryFn: () =>
      api.egress.listRuleRequests({ query: { ...filter, page_size: 50, page_token: cursor } }),
  });

export const egressPendingCountQuery = (tenant: string) =>
  queryOptions({
    queryKey: [...configKeys.egress(tenant), "requests", "pending-count"],
    queryFn: () =>
      api.egress.listRuleRequests({
        query: { status: "pending", page_size: 1, include_total: true },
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
      }),
  });
