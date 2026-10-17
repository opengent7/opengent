import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { MoreHorizontalIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { Skeleton } from "~/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import { toast } from "~/components/ui/toast";
import { canRun } from "~/features/instances/actions";
import { instanceSnapshotsQuery } from "~/features/instances/api";
import { invalidateInstanceViews } from "~/features/instances/useInstanceAction";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes } from "~/lib/format";

type Instance = components["schemas"]["Instance"];
type Snapshot = components["schemas"]["Snapshot"];

type InstanceSnapshotsCardProps = {
  tenant: string;
  instance: Instance;
  /** 从指定快照重建（交给实例操作的确认流程）。 */
  onRebuildFrom: (snapshot: Snapshot) => void;
};

/**
 * 实例的快照列表（需求文档 §5.3.7、§10.2.3）：类型、状态、大小，可以从可用快照重建或删除快照。格式 v2 的快照在同一实例的
 * 快照之间去重：大小是本次新增的字节，另显示引用总量（D-058）。
 */
export function InstanceSnapshotsCard({
  tenant,
  instance,
  onRebuildFrom,
}: InstanceSnapshotsCardProps) {
  const { t } = useTranslation(["instances", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const queryClient = useQueryClient();
  const query = useQuery(instanceSnapshotsQuery(tenant, instance.id));
  const [deleting, setDeleting] = useState<Snapshot | null>(null);

  const remove = async (snap: Snapshot) => {
    try {
      await api.snapshots.deleteInstance({ path: { instance: instance.id, snapshot: snap.id } });
      toast.add({ type: "success", title: t("instances:snapshots.delete.done") });
    } catch (err) {
      toast.add({ type: "error", title: errorMessage(err) });
      throw err;
    } finally {
      void invalidateInstanceViews(queryClient, tenant);
    }
  };

  let body;
  if (query.isPending) {
    body = (
      <div className="flex flex-col gap-2">
        <Skeleton className="h-8" />
        <Skeleton className="h-8" />
      </div>
    );
  } else if (query.isError) {
    body = <ErrorAlert error={query.error} />;
  } else if (query.data.items.length === 0) {
    body = (
      <p className="py-6 text-center text-xs text-muted-foreground">
        {t("instances:snapshots.empty")}
      </p>
    );
  } else {
    const rebuildable = canRun(instance.state, "rebuild");
    body = (
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{t("instances:snapshots.columns.created")}</TableHead>
            <TableHead>{t("instances:snapshots.columns.type")}</TableHead>
            <TableHead>{t("instances:snapshots.columns.status")}</TableHead>
            <TableHead className="text-right">{t("instances:snapshots.columns.size")}</TableHead>
            <TableHead className="w-10" />
          </TableRow>
        </TableHeader>
        <TableBody>
          {query.data.items.map((snap) => {
            const canRebuild = rebuildable && snap.status === "available";
            const canDelete = !["pending", "uploading"].includes(snap.status);
            return (
              <TableRow key={snap.id}>
                <TableCell className="tabular-nums">{formatDateTime(snap.created_at)}</TableCell>
                <TableCell>{t(`instances:snapshots.types.${snap.type}`)}</TableCell>
                <TableCell>
                  <StatusBadge kind="snapshot" status={snap.status} />
                  {snap.status === "failed" && snap.error ? (
                    <span className="ml-2 text-xs text-muted-foreground">{snap.error}</span>
                  ) : null}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {snap.status === "available" ? formatBytes(snap.size_bytes) : "—"}
                  {snap.status === "available" && snap.format_version === 2 ? (
                    <div className="text-xs text-muted-foreground">
                      {t("instances:snapshots.referenced", {
                        size: formatBytes(snap.referenced_bytes),
                      })}
                    </div>
                  ) : null}
                </TableCell>
                <TableCell>
                  {canRebuild || canDelete ? (
                    <DropdownMenu>
                      <DropdownMenuTrigger
                        render={
                          <Button
                            variant="ghost"
                            size="icon-sm"
                            aria-label={t("instances:snapshots.actionsFor", { id: snap.id })}
                          />
                        }
                      >
                        <MoreHorizontalIcon />
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end" className="w-44">
                        <DropdownMenuGroup>
                          {canRebuild ? (
                            <DropdownMenuItem onClick={() => onRebuildFrom(snap)}>
                              {t("instances:snapshots.rebuildFrom")}
                            </DropdownMenuItem>
                          ) : null}
                          {canDelete ? (
                            <DropdownMenuItem
                              variant="destructive"
                              onClick={() => setDeleting(snap)}
                            >
                              {t("instances:snapshots.delete.label")}
                            </DropdownMenuItem>
                          ) : null}
                        </DropdownMenuGroup>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  ) : null}
                </TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
    );
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("instances:snapshots.title")}</CardTitle>
        <CardDescription>{t("instances:snapshots.description")}</CardDescription>
      </CardHeader>
      <CardContent className="pt-4">{body}</CardContent>
      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setDeleting(null)}
          title={t("instances:snapshots.delete.title")}
          description={t("instances:snapshots.delete.description")}
          confirmLabel={t("instances:snapshots.delete.label")}
          destructive
          onConfirm={() => remove(deleting)}
        />
      ) : null}
    </Card>
  );
}
