import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export const serviceAccountKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "serviceAccounts"] as const,
  list: (tenant: string) => [...serviceAccountKeys.all(tenant), "list"] as const,
  detail: (tenant: string, id: string) => [...serviceAccountKeys.all(tenant), id] as const,
  keys: (tenant: string, id: string) => [...serviceAccountKeys.detail(tenant, id), "keys"] as const,
};

export const serviceAccountsQuery = (tenant: string) =>
  queryOptions({
    queryKey: serviceAccountKeys.list(tenant),
    queryFn: ({ signal }) =>
      api.serviceAccounts.list({ headers: { "X-OpenGent-Tenant": tenant }, signal }),
  });

export const serviceAccountQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: serviceAccountKeys.detail(tenant, id),
    queryFn: ({ signal }) =>
      api.serviceAccounts.get({
        path: { service_account: id },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
  });

export const serviceAccountKeysQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: serviceAccountKeys.keys(tenant, id),
    queryFn: ({ signal }) =>
      api.serviceAccounts.listKeys({
        path: { service_account: id },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
  });
