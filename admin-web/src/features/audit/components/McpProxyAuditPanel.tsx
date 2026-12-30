import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  RefreshCwIcon,
  RotateCcwIcon,
  SearchIcon,
  ShieldCheckIcon,
  XIcon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { type AuditSearch, mcpProxyAuditQuery } from "~/features/audit/api";
import { ALL_FILTER_VALUE, buildFilterOptions } from "~/features/audit/filterOptions";
import { mcpQuery, type McpProxyStatusFilter } from "~/features/capabilities/api";
import {
  MCP_PROXY_STATUSES,
  McpProxyRequestsTable,
} from "~/features/capabilities/components/McpProxyRequestsTable";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";

const ALL_STATUS = ALL_FILTER_VALUE;

type McpProxyAuditPanelProps = {
  tenant: string;
  search: AuditSearch;
  onSearch: (search: AuditSearch) => void;
};

export function McpProxyAuditPanel({ tenant, search, onSearch }: McpProxyAuditPanelProps) {
  const { t } = useTranslation(["audit", "capabilities", "common"]);
  const canViewInstances = useCan("instances.view");
  const canViewCapabilities = useCan("capabilities.view");
  const status = search.mcp_status;
  const trimmedServerId = search.mcp_server_id?.trim() || undefined;
  const setMcp = (patch: Partial<AuditSearch>) =>
    onSearch({ ...search, tab: "mcp_proxy", mcp_cursor: undefined, ...patch });
  const serverFilter = useSyncedDebouncedFilter(search.mcp_server_id, (v) =>
    setMcp({ mcp_server_id: v }),
  );
  const [serverSearch, setServerSearch] = useState("");
  const [serverPickerOpenedFor, setServerPickerOpenedFor] = useState<string | null>(null);
  const serverPickerOpened = serverPickerOpenedFor === tenant;
  const mcpServers = useQuery({
    ...mcpQuery(tenant),
    enabled:
      Boolean(tenant) && canViewCapabilities && (serverPickerOpened || Boolean(trimmedServerId)),
  });
  const serverItems = mcpServers.data?.items ?? [];
  const serverById = new Map(serverItems.map((s) => [s.id, s]));
  const serverOptions = buildFilterOptions(
    serverItems.map((s) => ({ value: s.id, label: `${s.name} (${s.id})` })),
    serverSearch,
    t("audit:mcpProxy.allServers"),
  );
  const selectedServerOption: SearchPickerOption | null = trimmedServerId
    ? {
        value: trimmedServerId,
        label: serverById.get(trimmedServerId)
          ? `${serverById.get(trimmedServerId)!.name} (${trimmedServerId})`
          : trimmedServerId,
      }
    : null;
  const hasFilters = Boolean(status || serverFilter.text.trim() || trimmedServerId);
  const resetFilters = () => {
    serverFilter.clear();
    setServerSearch("");
    setMcp({ mcp_status: undefined, mcp_server_id: undefined });
  };

  const query = useQuery(
    mcpProxyAuditQuery(tenant, {
      status,
      mcpServerId: trimmedServerId,
      pageToken: search.mcp_cursor,
    }),
  );
  const pagination = useCursorPage(
    search.mcp_cursor,
    (mcp_cursor) => onSearch({ ...search, tab: "mcp_proxy", mcp_cursor }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    {
      list: "mcp-proxy-audit",
      tenant,
      status: status ?? "",
      mcp_server_id: trimmedServerId ?? "",
    },
  );
  const items = query.data?.items ?? [];

  return (
    <div className="flex flex-col gap-3">
      <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
        <ShieldCheckIcon className="size-3.5 shrink-0" />
        <span>{t("capabilities:proxyAudit.description")}</span>
      </p>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <FilterSelect
            label={t("capabilities:proxyAudit.statusFilter")}
            allLabel={t("capabilities:proxyAudit.allStatuses")}
            value={status}
            options={MCP_PROXY_STATUSES.map((s) => ({
              value: s,
              label: t(`capabilities:proxyAudit.statuses.${s}`),
            }))}
            onChange={(v) => setMcp({ mcp_status: v as McpProxyStatusFilter | undefined })}
          />
          {canViewCapabilities ? (
            <div className="w-56">
              <SearchPicker
                label={t("audit:mcpProxy.serverColumn")}
                placeholder={t("audit:mcpProxy.allServers")}
                searchPlaceholder={t("audit:mcpProxy.mcpServerPlaceholder")}
                value={selectedServerOption}
                options={serverOptions}
                search={serverSearch}
                onSearchChange={setServerSearch}
                onChange={(o) => {
                  setServerSearch("");
                  setMcp({ mcp_server_id: o.value === ALL_STATUS ? undefined : o.value });
                }}
                loading={mcpServers.isFetching}
                error={mcpServers.error}
                onRetry={() => void mcpServers.refetch()}
                emptyText={t("audit:mcpProxy.serverEmpty")}
                onOpenChange={(open) => {
                  if (!open) return;
                  setServerPickerOpenedFor(tenant);
                  if (mcpServers.isError && !mcpServers.isFetching) {
                    void mcpServers.refetch({ cancelRefetch: false });
                  }
                }}
              />
            </div>
          ) : (
            <InputGroup className="w-56">
              <InputGroupInput
                placeholder={t("audit:mcpProxy.mcpServerPlaceholder")}
                aria-label={t("audit:mcpProxy.serverColumn")}
                value={serverFilter.text}
                onChange={(e) => serverFilter.onChange(e.target.value)}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
              {serverFilter.text ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton
                    size="icon-xs"
                    aria-label={t("common:actions.clear")}
                    onClick={serverFilter.clear}
                  >
                    <XIcon />
                  </InputGroupButton>
                </InputGroupAddon>
              ) : null}
            </InputGroup>
          )}
          {hasFilters ? (
            <Button variant="ghost" size="sm" onClick={resetFilters}>
              <RotateCcwIcon data-icon="inline-start" />
              {t("common:actions.resetFilters")}
            </Button>
          ) : null}
        </div>
        <Button
          size="sm"
          variant="outline"
          disabled={query.isFetching}
          onClick={() => void query.refetch()}
        >
          {query.isFetching ? (
            <Spinner data-icon="inline-start" />
          ) : (
            <RefreshCwIcon data-icon="inline-start" />
          )}
          {t("capabilities:proxyAudit.refresh")}
        </Button>
      </div>
      {query.isPending ? (
        <Skeleton className="h-48" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <McpProxyRequestsTable
          items={items}
          isFetching={query.isFetching}
          hasPrev={pagination.hasPrev}
          hasNext={pagination.hasNext}
          onPrev={() => pagination.onPrev()}
          onNext={() => pagination.onNext()}
          showServerColumn
          renderInstanceId={(instanceId) =>
            instanceId ? (
              canViewInstances ? (
                <Link
                  to="/t/$tenantSlug/instances/$instanceId"
                  params={{ tenantSlug: tenant, instanceId }}
                  className="text-primary underline-offset-4 hover:underline"
                >
                  {instanceId}
                </Link>
              ) : (
                instanceId
              )
            ) : (
              "—"
            )
          }
        />
      )}
    </div>
  );
}
