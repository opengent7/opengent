import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  RefreshCwIcon,
  RotateCcwIcon,
  SearchIcon,
  ShieldCheckIcon,
  XIcon,
} from "~/components/icons";
import { memo, useState } from "react";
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

type McpServerSummary = { id: string; name: string };
type McpServerIndex = {
  byId: Map<string, McpServerSummary>;
  optionBase: readonly SearchPickerOption[];
};

const EMPTY_SERVER_INDEX: McpServerIndex = {
  byId: new Map(),
  optionBase: [],
};
const serverIndexCache = new WeakMap<readonly McpServerSummary[], McpServerIndex>();

function getMcpServerIndex(items: readonly McpServerSummary[] | undefined): McpServerIndex {
  if (!items || items.length === 0) return EMPTY_SERVER_INDEX;
  let cached = serverIndexCache.get(items);
  if (cached) return cached;
  const byId = new Map<string, McpServerSummary>();
  const optionBase = new Array<SearchPickerOption>(items.length);
  for (let i = 0; i < items.length; i++) {
    const s = items[i]!;
    byId.set(s.id, s);
    optionBase[i] = { value: s.id, label: `${s.name} (${s.id})` };
  }
  cached = { byId, optionBase };
  serverIndexCache.set(items, cached);
  return cached;
}

const McpServerFilterPicker = memo(function McpServerFilterPicker({
  label,
  allServersLabel,
  searchPlaceholder,
  emptyText,
  selectedOption,
  optionBase,
  loading,
  error,
  onRetry,
  onOpen,
  onSelect,
}: {
  label: string;
  allServersLabel: string;
  searchPlaceholder: string;
  emptyText: string;
  selectedOption: SearchPickerOption | null;
  optionBase: readonly SearchPickerOption[];
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  onOpen: () => void;
  onSelect: (serverId: string | undefined) => void;
}) {
  const [serverSearch, setServerSearch] = useState("");
  const serverOptions = buildFilterOptions(optionBase, serverSearch, allServersLabel);
  return (
    <div className="w-56">
      <SearchPicker
        label={label}
        placeholder={allServersLabel}
        searchPlaceholder={searchPlaceholder}
        value={selectedOption}
        options={serverOptions}
        search={serverSearch}
        onSearchChange={setServerSearch}
        onChange={(o) => {
          setServerSearch("");
          onSelect(o.value === ALL_STATUS ? undefined : o.value);
        }}
        loading={loading}
        error={error}
        onRetry={onRetry}
        emptyText={emptyText}
        onOpenChange={(open) => {
          if (open) onOpen();
        }}
      />
    </div>
  );
});

type McpProxyAuditPanelProps = {
  tenant: string;
  search: AuditSearch;
  onSearch: (search: AuditSearch) => void;
};

export function McpProxyAuditPanel({ tenant, search, onSearch }: McpProxyAuditPanelProps) {
  const { t } = useTranslation(["audit", "common"]);
  const canViewInstances = useCan("instances.view");
  const canViewCapabilities = useCan("capabilities.view");
  const status = search.mcp_status;
  const trimmedServerId = search.mcp_server_id?.trim() || undefined;
  const setMcp = (patch: Partial<AuditSearch>) =>
    onSearch({ ...search, tab: "mcp_proxy", mcp_cursor: undefined, ...patch });
  const serverFilter = useSyncedDebouncedFilter(search.mcp_server_id, (v) =>
    setMcp({ mcp_server_id: v }),
  );
  const [serverPickerOpenedFor, setServerPickerOpenedFor] = useState<string | null>(null);
  const serverPickerOpened = serverPickerOpenedFor === tenant;
  const mcpServers = useQuery({
    ...mcpQuery(tenant),
    enabled:
      Boolean(tenant) && canViewCapabilities && (serverPickerOpened || Boolean(trimmedServerId)),
  });
  const serverIndex = getMcpServerIndex(mcpServers.data?.items);
  const matchedServer = trimmedServerId ? serverIndex.byId.get(trimmedServerId) : undefined;
  const selectedServerOption: SearchPickerOption | null = trimmedServerId
    ? {
        value: trimmedServerId,
        label: matchedServer ? `${matchedServer.name} (${trimmedServerId})` : trimmedServerId,
      }
    : null;
  const hasFilters = Boolean(status || serverFilter.text.trim() || trimmedServerId);
  const resetFilters = () => {
    serverFilter.clear();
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
        <span>{t("audit:mcpProxy.description")}</span>
      </p>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <FilterSelect
            label={t("audit:mcpProxy.statusFilter")}
            allLabel={t("audit:mcpProxy.allStatuses")}
            value={status}
            options={MCP_PROXY_STATUSES.map((s) => ({
              value: s,
              label: t(`audit:mcpProxy.statuses.${s}`),
            }))}
            onChange={(v) => setMcp({ mcp_status: v as McpProxyStatusFilter | undefined })}
          />
          {canViewCapabilities ? (
            <McpServerFilterPicker
              label={t("audit:mcpProxy.serverColumn")}
              allServersLabel={t("audit:mcpProxy.allServers")}
              searchPlaceholder={t("audit:mcpProxy.mcpServerPlaceholder")}
              emptyText={t("audit:mcpProxy.serverEmpty")}
              selectedOption={selectedServerOption}
              optionBase={serverIndex.optionBase}
              loading={mcpServers.isFetching}
              error={mcpServers.error}
              onRetry={() => void mcpServers.refetch()}
              onOpen={() => {
                setServerPickerOpenedFor(tenant);
                if (mcpServers.isError && !mcpServers.isFetching) {
                  void mcpServers.refetch({ cancelRefetch: false });
                }
              }}
              onSelect={(mcp_server_id) => setMcp({ mcp_server_id })}
            />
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
          {t("audit:mcpProxy.refresh")}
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
