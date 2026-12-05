import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { RefreshCwIcon, SearchIcon, ShieldCheckIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { InputGroup, InputGroupAddon, InputGroupInput } from "~/components/ui/input-group";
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
import { mcpProxyAuditQuery } from "~/features/audit/api";
import type { McpProxyStatusFilter } from "~/features/capabilities/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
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
};

/**
 * 租户级远程 MCP Gateway 代理请求元数据审计视图（D-126）：
 * 租户管理员与纯审计员均可在「审计日志 → MCP 代理审计」只读访问；仅展示归属、方法、状态码、耗时与字节数，绝不包含正文或密钥。
 */
export function McpProxyAuditPanel({ tenant }: McpProxyAuditPanelProps) {
  const { t } = useTranslation(["audit", "capabilities", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [status, setStatus] = useState<McpProxyStatusFilter | undefined>(undefined);
  const [mcpServerId, setMcpServerId] = useState("");
  const [pageStack, setPageStack] = useState<(string | undefined)[]>([undefined]);
  const currentToken = pageStack[pageStack.length - 1];
  const trimmedServerId = mcpServerId.trim() || undefined;

  const query = useQuery(
    mcpProxyAuditQuery(tenant, {
      status,
      mcpServerId: trimmedServerId,
      pageToken: currentToken,
    }),
  );
  const items = query.data?.items ?? [];
  const nextToken = query.data?.next_page_token;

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
            onChange={(v) => {
              setStatus(v === ALL_STATUS ? undefined : (v as McpProxyStatusFilter));
              setPageStack([undefined]);
            }}
          />
          <InputGroup className="w-56">
            <InputGroupInput
              placeholder={t("audit:mcpProxy.mcpServerPlaceholder")}
              aria-label={t("audit:mcpProxy.serverColumn")}
              value={mcpServerId}
              onChange={(e) => {
                setMcpServerId(e.target.value);
                setPageStack([undefined]);
              }}
            />
            <InputGroupAddon>
              <SearchIcon />
            </InputGroupAddon>
          </InputGroup>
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
        <div className="flex flex-col gap-3">
          <ErrorAlert error={query.error} />
          <div>
            <Button size="sm" variant="outline" onClick={() => void query.refetch()}>
              {t("common:actions.retry")}
            </Button>
          </div>
        </div>
      ) : items.length === 0 ? (
        <p className="py-8 text-center text-xs text-muted-foreground">
          {t("capabilities:proxyAudit.empty")}
        </p>
      ) : (
        <>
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
                        <span className="font-mono text-muted-foreground">{row.mcp_server_id}</span>
                      </div>
                    </TableCell>
                    <TableCell className="font-mono text-xs">{row.instance_id}</TableCell>
                    <TableCell className="whitespace-nowrap text-xs">
                      <span className="font-mono font-medium">{row.method}</span>
                      <span className="ml-1.5 text-muted-foreground">
                        {row.transport === "sse" ? "SSE" : "HTTP"}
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
          {pageStack.length > 1 || nextToken ? (
            <div className="flex items-center justify-end gap-2">
              <Button
                size="sm"
                variant="outline"
                disabled={pageStack.length <= 1 || query.isFetching}
                onClick={() => setPageStack((s) => (s.length > 1 ? s.slice(0, -1) : s))}
              >
                {t("capabilities:proxyAudit.prevPage")}
              </Button>
              <Button
                size="sm"
                variant="outline"
                disabled={!nextToken || query.isFetching}
                onClick={() => nextToken && setPageStack((s) => [...s, nextToken])}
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
