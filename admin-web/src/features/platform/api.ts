import { collect } from "@opengent/sdk";
import { keepPreviousData, queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";

/** 平台区（超级管理员）的 query key：不属于任何租户，以 platform 开头。 */
export const platformKeys = {
  all: ["platform"] as const,
  tenants: () => [...platformKeys.all, "tenants"] as const,
  tenantPage: (cursor?: string) => [...platformKeys.tenants(), "page", cursor ?? ""] as const,
  allTenants: () => [...platformKeys.tenants(), "all"] as const,
  plans: () => [...platformKeys.all, "plans"] as const,
  projects: (f: object) => [...platformKeys.all, "projects", f] as const,
  users: (f: object) => [...platformKeys.all, "users", f] as const,
  runtimes: () => [...platformKeys.all, "runtimes"] as const,
  settings: () => [...platformKeys.all, "settings"] as const,
};

export const catalogKeys = {
  agents: () => ["catalog", "agents"] as const,
  versions: (agent: string) => ["catalog", "agents", agent, "versions"] as const,
};

export const tenantPageQuery = (cursor?: string) =>
  queryOptions({
    queryKey: platformKeys.tenantPage(cursor),
    queryFn: () => api.tenants.list({ query: { page_size: 50, page_token: cursor } }),
    placeholderData: keepPreviousData,
  });

/** 全部租户（概览统计与筛选器）。 */
export const allTenantsQuery = () =>
  queryOptions({
    queryKey: platformKeys.allTenants(),
    queryFn: () =>
      collect((page_token) => api.tenants.list({ query: { page_size: 200, page_token } })),
    staleTime: 30_000,
  });

export const plansQuery = () =>
  queryOptions({ queryKey: platformKeys.plans(), queryFn: () => api.plans.list() });

export const runtimesQuery = () =>
  queryOptions({ queryKey: platformKeys.runtimes(), queryFn: () => api.runtimes.list() });

export const agentsQuery = () =>
  queryOptions({ queryKey: catalogKeys.agents(), queryFn: () => api.agents.list() });

export const agentVersionsQuery = (agent: string) =>
  queryOptions({
    queryKey: catalogKeys.versions(agent),
    queryFn: () => api.agents.listVersions({ path: { agent } }),
  });

export const systemSettingsQuery = () =>
  queryOptions({
    queryKey: platformKeys.settings(),
    queryFn: () => api.platform.getSystemSettings(),
  });
