import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { PlusIcon, ServerIcon, ShareIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { POOL_TENANT, targetsQuery } from "~/features/machines/api";
import { ConnectTargetWizard } from "~/features/machines/components/ConnectTargetWizard";
import { platformKeys, poolGrantsQuery } from "~/features/platform/api";
import { PoolGrantDialog } from "~/features/platform/components/PoolGrantDialog";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];
type PoolGrant = components["schemas"]["PoolGrant"];

/**
 * 平台资源池（需求文档 §6.8.7、§10.2.17）：超级管理员在保留系统租户 platform-pool 中接入 Docker / K8s 机器，
 * 再把机器分配给租户或套餐。租户只能看到分配给自己的资源池机器（只读）。
 */
export function PoolPage() {
  const { t } = useTranslation(["platform", "machines", "nav", "common"]);
  const { formatDate } = useTimeZoneFormats();
  const targets = useQuery(targetsQuery(POOL_TENANT));
  const grants = useQuery(poolGrantsQuery());
  const [wizard, setWizard] = useState(false);
  const [granting, setGranting] = useState<{ targetId?: string } | null>(null);
  const [revoking, setRevoking] = useState<PoolGrant | null>(null);
  const revoke = useApiMutation({
    mutationFn: (id: string) => api.poolGrants.delete({ path: { pool_grant: id } }),
    invalidate: [platformKeys.poolGrants()],
    success: t("platform:pool.grants.revoked"),
  });
  const machines = targets.data?.items;
  const canGrant = (machines?.length ?? 0) > 0;

  const targetColumns: ColumnDef<Target>[] = [
    {
      id: "name",
      header: t("machines:fields.name"),
      cell: ({ row }) => (
        <Link
          to="/platform/pool/$targetId"
          params={{ targetId: row.original.id }}
          className="font-medium hover:underline"
        >
          {row.original.name}
        </Link>
      ),
    },
    {
      id: "type",
      header: t("machines:fields.type"),
      cell: ({ row }) => t(`machines:types.${row.original.type}`),
    },
    {
      id: "status",
      header: t("machines:fields.status"),
      cell: ({ row }) => <StatusBadge kind="target" status={row.original.status} />,
    },
    {
      id: "nodes",
      header: t("machines:fields.nodes"),
      meta: { label: t("machines:fields.nodes") },
      cell: ({ row }) => (
        <span className="tabular-nums">
          {t("machines:nodesReady", {
            ready: row.original.nodes_ready,
            total: row.original.nodes_total,
          })}
        </span>
      ),
    },
    {
      id: "sandbox",
      header: t("machines:fields.minSandbox"),
      meta: { label: t("machines:fields.minSandbox") },
      cell: ({ row }) => <span className="font-mono">{row.original.min_sandbox_level}</span>,
    },
    {
      id: "grants",
      header: t("platform:pool.grants.count"),
      meta: { label: t("platform:pool.grants.count") },
      cell: ({ row }) => (
        <span className="tabular-nums">
          {grants.data?.items.filter((g) => g.target_id === row.original.id).length ?? "—"}
        </span>
      ),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) => (
        <Button
          size="sm"
          variant="outline"
          onClick={() => setGranting({ targetId: row.original.id })}
        >
          {t("platform:pool.grants.add")}
        </Button>
      ),
    },
  ];

  const grantColumns: ColumnDef<PoolGrant>[] = [
    {
      id: "target",
      header: t("platform:pool.grants.target"),
      cell: ({ row }) => <span className="font-medium">{row.original.target_name}</span>,
    },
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
          <span>{grantAssignee(row.original)}</span>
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
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.pool")}
        description={t("nav:descriptions.pool")}
        actions={
          <Button onClick={() => setWizard(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("platform:pool.connect")}
          </Button>
        }
      />
      <section className="flex flex-col gap-3" aria-labelledby="pool-machines">
        <div className="flex flex-col gap-1">
          <h2 id="pool-machines" className="text-base font-semibold">
            {t("platform:pool.machines.title")}
          </h2>
          <p className="text-sm text-muted-foreground">{t("platform:pool.machines.description")}</p>
        </div>
        <DataTable
          columns={targetColumns}
          data={machines}
          isPending={targets.isPending}
          error={targets.error}
          onRetry={() => void targets.refetch()}
          getRowId={(x) => x.id}
          empty={{
            icon: ServerIcon,
            title: t("platform:pool.machines.empty"),
            description: t("platform:pool.machines.emptyDescription"),
            action: <Button onClick={() => setWizard(true)}>{t("platform:pool.connect")}</Button>,
          }}
        />
      </section>
      <section className="flex flex-col gap-3" aria-labelledby="pool-grants">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="flex flex-col gap-1">
            <h2 id="pool-grants" className="text-base font-semibold">
              {t("platform:pool.grants.title")}
            </h2>
            <p className="text-sm text-muted-foreground">{t("platform:pool.grants.description")}</p>
          </div>
          <Button variant="outline" disabled={!canGrant} onClick={() => setGranting({})}>
            <PlusIcon data-icon="inline-start" />
            {t("platform:pool.grants.add")}
          </Button>
        </div>
        <DataTable
          columns={grantColumns}
          data={grants.data?.items}
          isPending={grants.isPending}
          error={grants.error}
          onRetry={() => void grants.refetch()}
          getRowId={(x) => x.id}
          empty={{
            icon: ShareIcon,
            title: t("platform:pool.grants.empty"),
            description: t("platform:pool.grants.emptyDescription"),
          }}
        />
      </section>
      <ConnectTargetWizard tenant={POOL_TENANT} pool open={wizard} onOpenChange={setWizard} />
      {granting && machines ? (
        <PoolGrantDialog
          targets={machines}
          defaultTargetId={granting.targetId}
          onClose={() => setGranting(null)}
        />
      ) : null}
      {revoking ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setRevoking(null)}
          title={t("platform:pool.grants.revokeTitle")}
          description={t("platform:pool.grants.revokeDescription", {
            target: revoking.target_name,
            assignee: grantAssignee(revoking),
          })}
          confirmLabel={t("platform:pool.grants.revoke")}
          destructive
          onConfirm={() => revoke.mutateAsync(revoking.id)}
        />
      ) : null}
    </div>
  );
}

/** 分配对象的显示名：租户或套餐名称，缺失时退回 ID。 */
export function grantAssignee(g: PoolGrant): string {
  return g.plan_id ? (g.plan_name ?? g.plan_id) : (g.tenant_name ?? g.tenant_id ?? "");
}
