import { useRowWindow } from "~/hooks/useRowWindow";
import type { components } from "@opengent/sdk";
import { type QueryClient, useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { MoreHorizontalIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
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
  onRebuildFrom: (snapshot: Snapshot) => void;
  isAdmin?: boolean;
  canManage?: boolean;
};

async function deleteInstanceSnapshot(
  queryClient: QueryClient,
  tenant: string,
  instanceId: string,
  snapshotId: string,
  successTitle: string,
): Promise<void> {
  try {
    await api.snapshots.deleteInstance({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { instance: instanceId, snapshot: snapshotId },
    });
    toast.add({ type: "success", title: successTitle });
  } catch (err) {
    toast.add({ type: "error", title: errorMessage(err) });
    throw err;
  } finally {
    void invalidateInstanceViews(queryClient, tenant, [instanceId]);
  }
}

export function InstanceSnapshotsCard({
  tenant,
  instance,
  onRebuildFrom,
  isAdmin = true,
  canManage = true,
}: InstanceSnapshotsCardProps) {
  const { t } = useTranslation(["instances", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const queryClient = useQueryClient();
  const query = useInfiniteQuery(instanceSnapshotsQuery(tenant, instance.id));
  const items = query.data?.pages.flatMap((page) => page.items) ?? [];
  const {
    range: rows,
    ref: scroller,
    enabled,
  } = useRowWindow<HTMLDivElement>(query.isError ? 0 : items.length, 64);
  const [deleting, setDeleting] = useState<Snapshot | null>(null);

  const remove = (snap: Snapshot) =>
    deleteInstanceSnapshot(
      queryClient,
      tenant,
      instance.id,
      snap.id,
      t("instances:snapshots.delete.done"),
    );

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
  } else if (items.length === 0) {
    body = (
      <p className="py-6 text-center text-xs text-muted-foreground">
        {t("instances:snapshots.empty")}
      </p>
    );
  } else {
    const rebuildable = canManage && canRun(instance.state, "rebuild", isAdmin);
    body = (
      <>
        <Table
          containerRef={scroller}
          containerClassName={enabled ? "max-h-[400px] overflow-y-auto" : undefined}
        >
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
            {rows.topSpacer > 0 ? (
              <tr aria-hidden="true">
                <td colSpan={5} style={{ height: rows.topSpacer, padding: 0 }} />
              </tr>
            ) : null}
            {items.slice(rows.startIndex, rows.endIndex).map((snap) => {
              const canRebuild = rebuildable && snap.status === "available";
              const canDelete = canManage && !["pending", "uploading"].includes(snap.status);
              return (
                <TableRow key={snap.id} style={enabled ? { height: 64 } : undefined}>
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
            {rows.bottomSpacer > 0 ? (
              <tr aria-hidden="true">
                <td colSpan={5} style={{ height: rows.bottomSpacer, padding: 0 }} />
              </tr>
            ) : null}
          </TableBody>
        </Table>
        {query.hasNextPage ? (
          <div className="flex justify-center pt-2">
            <Button
              variant="ghost"
              size="sm"
              disabled={query.isFetchingNextPage}
              onClick={() => void query.fetchNextPage()}
            >
              {t("instances:activity.more")}
            </Button>
          </div>
        ) : null}
      </>
    );
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("instances:snapshots.title")}</CardTitle>
      </CardHeader>
      <CardContent>{body}</CardContent>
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
