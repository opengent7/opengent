import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { PlusIcon, ShareIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { platformKeys, poolGrantsQuery } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];
type PoolGrant = components["schemas"]["PoolGrant"];

const loadPoolGrantDialog = () =>
  import("~/features/platform/components/PoolGrantDialog").then((m) => ({
    default: m.PoolGrantDialog,
  }));

function poolGrantAssignee(g: PoolGrant): string {
  return g.plan_id ? (g.plan_name ?? g.plan_id) : (g.tenant_name ?? g.tenant_id ?? "");
}

export function TargetPoolGrantsTab({ target }: { target: Target }) {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDate } = useTimeZoneFormats();
  const grants = useQuery(poolGrantsQuery());
  const [granting, setGranting] = useState(false);
  const [revoking, setRevoking] = useState<PoolGrant | null>(null);
  const revoke = useApiMutation({
    mutationFn: (id: string) => api.poolGrants.delete({ path: { pool_grant: id } }),
    invalidate: [platformKeys.poolGrants()],
    success: t("platform:pool.grants.revoked"),
    onSuccess: () => setRevoking(null),
  });
  const rows = grants.data?.items.filter((g) => g.target_id === target.id);
  const columns: ColumnDef<PoolGrant>[] = [
    {
      id: "assignee",
      header: t("platform:pool.grants.assignee"),
      cell: ({ row }) => (
        <div className="flex items-center gap-2">
          <Badge variant="outline">
            {t(
              row.original.plan_id
                ? "platform:pool.grants.kinds.plan"
                : "platform:pool.grants.kinds.tenant",
            )}
          </Badge>
          <span>{poolGrantAssignee(row.original)}</span>
        </div>
      ),
    },
    {
      id: "created",
      header: t("platform:pool.grants.created"),
      meta: { label: t("platform:pool.grants.created") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDate(row.original.created_at)}
        </span>
      ),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) => (
        <Button size="sm" variant="destructive-outline" onClick={() => setRevoking(row.original)}>
          {t("platform:pool.grants.revoke")}
        </Button>
      ),
    },
  ];
  return (
    <div className="flex flex-col gap-3">
      <p className="text-xs text-muted-foreground">{t("platform:pool.grants.description")}</p>
      <DataTable
        columns={columns}
        data={rows}
        isPending={grants.isPending}
        isRefreshing={grants.isFetching && !grants.isPending}
        error={grants.error}
        onRetry={() => void grants.refetch()}
        getRowId={(g) => g.id}
        toolbar={
          <Button size="sm" variant="outline" onClick={() => setGranting(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("platform:pool.grants.add")}
          </Button>
        }
        empty={{
          icon: ShareIcon,
          title: t("platform:pool.grants.empty"),
          description: t("platform:pool.grants.emptyDescription"),
          action: (
            <Button variant="outline" onClick={() => setGranting(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("platform:pool.grants.emptyAction")}
            </Button>
          ),
        }}
      />
      {granting ? (
        <LazyDialogBoundary
          load={loadPoolGrantDialog}
          componentProps={{
            targets: [target],
            defaultTargetId: target.id,
            onClose: () => setGranting(false),
          }}
          onClose={() => setGranting(false)}
        />
      ) : null}
      {revoking ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setRevoking(null)}
          title={t("platform:pool.grants.revokeTitle")}
          description={t("platform:pool.grants.revokeDescription", {
            target: revoking.target_name || target.name,
            assignee: poolGrantAssignee(revoking),
          })}
          confirmLabel={t("platform:pool.grants.revoke")}
          destructive
          onConfirm={() => revoke.mutateAsync(revoking.id)}
        />
      ) : null}
    </div>
  );
}
