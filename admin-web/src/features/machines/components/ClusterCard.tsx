import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { useRowWindow } from "~/hooks/useRowWindow";
import { formatBytes, formatNumber } from "~/lib/format";

type ClusterInfo = components["schemas"]["ClusterInfo"];

const NODE_ROW_HEIGHT = 48;
const NODE_VIEWPORT_HEIGHT = 512;
const NODE_VIRTUAL_THRESHOLD = 80;

type ClusterCardProps = { cluster: ClusterInfo };

export function ClusterCard({ cluster }: ClusterCardProps) {
  const { t } = useTranslation("machines");
  const nodes = cluster.nodes ?? [];
  const shown = nodes.length;
  const {
    range: rowWindow,
    ref: scrollerRef,
    enabled: isVirtualized,
  } = useRowWindow<HTMLDivElement>(
    shown,
    NODE_ROW_HEIGHT,
    NODE_VIEWPORT_HEIGHT,
    NODE_VIRTUAL_THRESHOLD,
  );
  const visibleNodes = isVirtualized
    ? nodes.slice(rowWindow.startIndex, rowWindow.endIndex)
    : nodes;
  const truncated =
    cluster.nodes_truncated === true || (cluster.nodes_truncated === undefined && shown >= 500);
  const readyShown = nodes.filter((n) => n.ready).length;
  const ready = cluster.ready_node_count ?? readyShown;
  const total = cluster.node_count;
  const hasNodes = shown > 0 || (total !== undefined && total > 0) || truncated;
  const summaryText = !hasNodes
    ? t("cluster.summaryNoNodes", { version: cluster.version ?? "—" })
    : truncated
      ? total !== undefined
        ? t("cluster.summaryTruncated", {
            version: cluster.version ?? "—",
            ready,
            total,
            shown,
          })
        : t("cluster.summaryTruncatedUnknown", {
            version: cluster.version ?? "—",
            ready: readyShown,
            shown,
          })
      : t("cluster.summary", {
          version: cluster.version ?? "—",
          ready,
          total: total ?? shown,
        });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("cluster.title")}</CardTitle>
        <CardDescription>{summaryText}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {shown > 0 ? (
          <Table
            containerRef={scrollerRef}
            containerClassName={isVirtualized ? "max-h-[32rem] overflow-y-auto" : undefined}
            aria-rowcount={isVirtualized ? shown + 1 : undefined}
          >
            <TableHeader
              className={
                isVirtualized ? "sticky top-0 z-10 bg-muted in-surface:bg-card" : undefined
              }
            >
              <TableRow aria-rowindex={isVirtualized ? 1 : undefined}>
                <TableHead>{t("cluster.node")}</TableHead>
                <TableHead>{t("fields.status")}</TableHead>
                <TableHead>{t("node.platform")}</TableHead>
                <TableHead>{t("cluster.runtime")}</TableHead>
                <TableHead className="text-right">{t("cluster.allocatable")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {isVirtualized && rowWindow.topSpacer > 0 ? (
                <tr aria-hidden="true" data-slot="table-spacer">
                  <td colSpan={5} style={{ height: rowWindow.topSpacer, padding: 0, border: 0 }} />
                </tr>
              ) : null}
              {visibleNodes.map((n, index) => (
                <TableRow
                  key={n.name}
                  aria-rowindex={isVirtualized ? rowWindow.startIndex + index + 2 : undefined}
                  style={isVirtualized ? { height: NODE_ROW_HEIGHT } : undefined}
                >
                  <TableCell className="font-medium">{n.name}</TableCell>
                  <TableCell>
                    <Badge variant={n.ready ? "secondary" : "outline"}>
                      {n.ready ? t("cluster.ready") : t("cluster.notReady")}
                    </Badge>
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {[n.os_image, n.arch, n.kernel].filter(Boolean).join(", ")}
                  </TableCell>
                  <TableCell className="text-muted-foreground">{n.container_runtime}</TableCell>
                  <TableCell className="text-right tabular-nums">
                    {formatNumber(n.allocatable.cpu_millis / 1000)} vCPU /{" "}
                    {formatBytes(n.allocatable.memory_bytes)}
                  </TableCell>
                </TableRow>
              ))}
              {isVirtualized && rowWindow.bottomSpacer > 0 ? (
                <tr aria-hidden="true" data-slot="table-spacer">
                  <td
                    colSpan={5}
                    style={{ height: rowWindow.bottomSpacer, padding: 0, border: 0 }}
                  />
                </tr>
              ) : null}
            </TableBody>
          </Table>
        ) : null}
        <dl className="grid gap-3 text-xs sm:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <dt className="text-muted-foreground">{t("cluster.storageClasses")}</dt>
            <dd className="flex flex-wrap gap-1.5">
              {(cluster.storage_classes ?? []).length === 0 ? <span>—</span> : null}
              {(cluster.storage_classes ?? []).map((sc) => (
                <Badge key={sc.name} variant="outline" title={sc.provisioner}>
                  {sc.name}
                  {sc.is_default ? `, ${t("cluster.default")}` : ""}
                </Badge>
              ))}
            </dd>
          </div>
          <div className="flex flex-col gap-1.5">
            <dt className="text-muted-foreground">{t("cluster.runtimeClasses")}</dt>
            <dd className="flex flex-wrap gap-1.5">
              {(cluster.runtime_classes ?? []).length === 0 ? <span>—</span> : null}
              {(cluster.runtime_classes ?? []).map((rc) => (
                <Badge key={rc.name} variant="outline">
                  {rc.name} ({rc.handler})
                </Badge>
              ))}
            </dd>
          </div>
        </dl>
      </CardContent>
    </Card>
  );
}
