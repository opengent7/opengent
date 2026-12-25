import type { components } from "@opengent/sdk";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import type { McpProxyStatusFilter } from "~/features/capabilities/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes } from "~/lib/format";

type McpProxyRequest = components["schemas"]["McpProxyRequest"];

export const MCP_PROXY_STATUSES: readonly McpProxyStatusFilter[] = [
  "ok",
  "denied",
  "upstream_error",
  "failed",
  "aborted",
];

type McpProxyRequestsTableProps = {
  items: readonly McpProxyRequest[];
  isFetching: boolean;
  hasPrev: boolean;
  hasNext: boolean;
  onPrev: () => void;
  onNext: () => void;
  showServerColumn?: boolean;
  renderInstanceId?: (instanceId: string) => ReactNode;
};

export function McpProxyRequestsTable({
  items,
  isFetching,
  hasPrev,
  hasNext,
  onPrev,
  onNext,
  showServerColumn = false,
  renderInstanceId,
}: McpProxyRequestsTableProps) {
  const { t } = useTranslation(["capabilities", "audit"]);
  const { formatDateTime } = useTimeZoneFormats();

  return (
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
                {showServerColumn ? (
                  <TableHead>{t("audit:mcpProxy.serverColumn")}</TableHead>
                ) : null}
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
                  {showServerColumn ? (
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
                  ) : null}
                  <TableCell className="font-mono text-xs">
                    {renderInstanceId ? renderInstanceId(row.instance_id) : row.instance_id || "—"}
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
                      <StatusBadge kind="mcpProxyCall" status={row.status} />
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
      {hasPrev || hasNext ? (
        <div className="flex items-center justify-end gap-2">
          <Button size="sm" variant="outline" disabled={!hasPrev || isFetching} onClick={onPrev}>
            {t("capabilities:proxyAudit.prevPage")}
          </Button>
          <Button size="sm" variant="outline" disabled={!hasNext || isFetching} onClick={onNext}>
            {t("capabilities:proxyAudit.nextPage")}
          </Button>
        </div>
      ) : null}
    </>
  );
}
