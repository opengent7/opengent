import { keepPreviousData, queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { type AuditRange, sinceOf } from "~/features/audit/range";
import { platformKeys } from "~/features/platform/api";
import { tenantKeys } from "~/features/tenants/api";

export type AuditSearch = {
  range: AuditRange;
  tenant?: string;
  actor?: string;
  action?: string;
  resource_type?: string;
  result?: "success" | "failure";
  cursor?: string;
};

export const auditKeys = {
  list: (tenant: string | undefined, search: AuditSearch, since: string | undefined) => [
    ...(tenant ? tenantKeys.all(tenant) : platformKeys.all),
    "audit",
    { ...search, since },
  ],
};

export const auditQuery = (tenant: string | undefined, search: AuditSearch) => {
  const since = sinceOf(search.range);
  return queryOptions({
    queryKey: auditKeys.list(tenant, search, since?.slice(0, 16)),
    queryFn: () => {
      const filter = {
        page_size: 50,
        page_token: search.cursor,
        since,
        actor_id: search.actor,
        action: search.action || undefined,
        resource_type: search.resource_type || undefined,
        result: search.result,
      };
      return tenant
        ? api.auditLogs.list({ query: filter })
        : api.auditLogs.listPlatform({ query: { ...filter, tenant_id: search.tenant } });
    },
    placeholderData: keepPreviousData,
  });
};
