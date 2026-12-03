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
import { formatBytes, formatNumber } from "~/lib/format";

type ClusterInfo = components["schemas"]["ClusterInfo"];

type ClusterCardProps = { cluster: ClusterInfo };

/**
 * K8s / K3s 机器的集群信息（M2 K5）：Operator 上报的版本、节点、StorageClass 与 RuntimeClass。集群作为一个节点接入，
 * 总容量为就绪节点可分配资源之和；成员节点快照完整时调度器同时校验同架构就绪成员的单节点剩余容量。
 */
export function ClusterCard({ cluster }: ClusterCardProps) {
  const { t } = useTranslation("machines");
  const nodes = cluster.nodes ?? [];
  const shown = nodes.length;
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
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t("cluster.node")}</TableHead>
                <TableHead>{t("fields.status")}</TableHead>
                <TableHead>{t("node.platform")}</TableHead>
                <TableHead>{t("cluster.runtime")}</TableHead>
                <TableHead className="text-right">{t("cluster.allocatable")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {nodes.map((n) => (
                <TableRow key={n.name}>
                  <TableCell className="font-medium">{n.name}</TableCell>
                  <TableCell>
                    <Badge variant={n.ready ? "secondary" : "outline"}>
                      {n.ready ? t("cluster.ready") : t("cluster.notReady")}
                    </Badge>
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {[n.os_image, n.arch, n.kernel].filter(Boolean).join(" · ")}
                  </TableCell>
                  <TableCell className="text-muted-foreground">{n.container_runtime}</TableCell>
                  <TableCell className="text-right tabular-nums">
                    {formatNumber(n.allocatable.cpu_millis / 1000)} vCPU ·{" "}
                    {formatBytes(n.allocatable.memory_bytes)}
                  </TableCell>
                </TableRow>
              ))}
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
                  {sc.is_default ? ` · ${t("cluster.default")}` : ""}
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
