import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { RefreshCwIcon, RotateCcwIcon, SearchIcon, ShieldCheckIcon, XIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { useCan } from "~/features/access/useCan";
import { type AuditSearch, mcpProxyAuditQuery } from "~/features/audit/api";
import type { McpProxyStatusFilter } from "~/features/capabilities/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes } from "~/lib/format";

type ProxyReq = components["schemas"]["McpProxyRequest"];

const ALL_STATUS = "__all__";

const PROXY_STATUS_VARIANT: Record<ProxyReq["status"], "secondary" | "outline" | "destructive"> = {
  ok: "secondary",
  denied: "destructive",
  upstream_error: "outline",
  failed: "destructive",
  aborted: "outline",
};

type McpProxyAuditPanelProps = {
  tenant: string;
  search: AuditSearch;
  onSearch: (search: AuditSearch) => void;
};

export function McpProxyAuditPanel({ tenant, search, onSearch }: McpProxyAuditPanelProps) {
  const { t } = useTranslation(["audit", "capabilities", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const canViewInstances = useCan("instances.view");
  const status = search.mcp_status;
  const trimmedServerId = search.mcp_server_id?.trim() || undefined;
  const setMcp = (patch: Partial<AuditSearch>) =>
    onSearch({ ...search, tab: "mcp_proxy", mcp_cursor: undefined, ...patch });
  const serverFilter = useSyncedDebouncedFilter(search.mcp_server_id, (v) =>
    setMcp({ mcp_server_id: v }),
  );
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
        <span>{t("capabilities:proxyAudit.description")}</span>
      </p>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <OptionSelect
            className="w-40"
            label={t("capabilities:proxyAudit.statusFilter")}
            value={status ?? ALL_STATUS}
            options={[
              { value: ALL_STATUS, label: t("capabilities:proxyAudit.allStatuses") },
              { value: "ok", label: t("capabilities:proxyAudit.statuses.ok") },
              { value: "denied", label: t("capabilities:proxyAudit.statuses.denied") },
              {
                value: "upstream_error",
                label: t("capabilities:proxyAudit.statuses.upstream_error"),
              },
              { value: "failed", label: t("capabilities:proxyAudit.statuses.failed") },
              { value: "aborted", label: t("capabilities:proxyAudit.statuses.aborted") },
            ]}
            onChange={(v) =>
              setMcp({ mcp_status: v === ALL_STATUS ? undefined : (v as McpProxyStatusFilter) })
            }
          />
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
        <>
          {items.length === 0 ? (
            <p className="py-8 text-center text-xs text-muted-foreground">
              {t("capabilities:proxyAudit.empty")}
            </p>
          ) : (
            <div className="rounded-md border">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{t("capabilities:proxyAudit.columns.time")}</TableHead>
                    <TableHead>{t("audit:mcpProxy.serverColumn")}</TableHead>
                    <TableHead>{t("capabilities:proxyAudit.columns.instance")}</TableHead>
                    <TableHead>{t("capabilities:proxyAudit.columns.method")}</TableHead>
                    <TableHead>{t("capabilities:proxyAudit.columns.status")}</TableHead>
                    <TableHead className="text-right">
                      {t("capabilities:proxyAudit.columns.latency")}
                    </TableHead>
                    <TableHead className="text-right">
                      {t("capabilities:proxyAudit.columns.traffic")}
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {items.map((row) => (
                    <TableRow key={row.id}>
                      <TableCell className="whitespace-nowrap text-xs tabular-nums">
                        {formatDateTime(row.occurred_at)}
                      </TableCell>
                      <TableCell className="text-xs">
                        <div className="flex flex-col">
                          <span className="font-mono font-medium">
                            {row.mcp_server_name || row.mcp_server_id}
                          </span>
                          {row.mcp_server_name ? (
                            <span className="font-mono text-muted-foreground">
                              {row.mcp_server_id}
                            </span>
                          ) : null}
                        </div>
                      </TableCell>
                      <TableCell className="font-mono text-xs">
                        {row.instance_id ? (
                          canViewInstances ? (
                            <Link
                              to="/t/$tenantSlug/instances/$instanceId"
                              params={{ tenantSlug: tenant, instanceId: row.instance_id }}
                              className="text-primary underline-offset-4 hover:underline"
                            >
                              {row.instance_id}
                            </Link>
                          ) : (
                            row.instance_id
                          )
                        ) : (
                          "—"
                        )}
                      </TableCell>
                      <TableCell className="whitespace-nowrap text-xs">
                        <span className="font-mono font-medium">{row.method}</span>
                        <span className="ml-1.5 text-muted-foreground">
                          {row.transport === "sse"
                            ? "SSE"
                            : row.transport === "streamable_http"
                              ? "HTTP"
                              : "—"}
                        </span>
                      </TableCell>
                      <TableCell className="whitespace-nowrap text-xs">
                        <div className="flex items-center gap-1.5">
                          <Badge variant={PROXY_STATUS_VARIANT[row.status]}>
                            {t(`capabilities:proxyAudit.statuses.${row.status}`)}
                          </Badge>
                          {row.status_code > 0 ? (
                            <span className="font-mono text-muted-foreground tabular-nums">
                              {row.status_code}
                            </span>
                          ) : null}
                          {row.error_class ? (
                            <span className="text-muted-foreground">
                              {t(`capabilities:mcp.errorClasses.${row.error_class}`, {
                                defaultValue: row.error_class,
                              })}
                            </span>
                          ) : null}
                        </div>
                      </TableCell>
                      <TableCell className="text-right font-mono text-xs tabular-nums">
                        {row.latency_ms} ms
                      </TableCell>
                      <TableCell className="whitespace-nowrap text-right font-mono text-xs text-muted-foreground tabular-nums">
                        {formatBytes(row.bytes_in)} / {formatBytes(row.bytes_out)}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
          {pagination.hasPrev || pagination.hasNext ? (
            <div className="flex items-center justify-end gap-2">
              <Button
                size="sm"
                variant="outline"
                disabled={!pagination.hasPrev || query.isFetching}
                onClick={() => pagination.onPrev()}
              >
                {t("capabilities:proxyAudit.prevPage")}
              </Button>
              <Button
                size="sm"
                variant="outline"
                disabled={!pagination.hasNext || query.isFetching}
                onClick={() => pagination.onNext()}
              >
                {t("capabilities:proxyAudit.nextPage")}
              </Button>
            </div>
          ) : null}
        </>
      )}
    </div>
  );
}
