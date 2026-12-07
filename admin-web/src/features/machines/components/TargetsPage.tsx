import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { PencilIcon, PlusIcon, ServerIcon, Trash2Icon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { useCan } from "~/features/access/useCan";
import { instanceClassesQuery } from "~/features/config/api";
import { machineKeys, targetsQuery, tenantHeaders } from "~/features/machines/api";
import { ConnectTargetWizard } from "~/features/machines/components/ConnectTargetWizard";
import { PoolBadge } from "~/features/machines/components/PoolBadge";
import { TrustedHostBadge } from "~/features/machines/components/TrustedHostBadge";
import { isPoolTenant, isReadOnlyPool } from "~/features/machines/pool";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];
type TargetsPageProps = { tenant: string };

/** 执行目标列表（需求文档 §10.2.2）。 */
export function TargetsPage({ tenant }: TargetsPageProps) {
  const { t } = useTranslation(["machines", "nav", "common"]);
  const canConfig = useCan("config.view");
  const query = useQuery(targetsQuery(tenant));
  const classes = useQuery({ ...instanceClassesQuery(tenant), enabled: canConfig });
  const [wizard, setWizard] = useState(false);
  const [deleting, setDeleting] = useState<Target | null>(null);
  const remove = useApiMutation({
    mutationFn: (target: Target) =>
      api.targets.delete({ path: { target: target.id }, headers: tenantHeaders(tenant) }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:deleted"),
    onSuccess: () => setDeleting(null),
  });
  const baseColumns = useTargetColumns(tenant);
  const managePool = isPoolTenant(tenant);
  const columns: ColumnDef<Target>[] = [
    ...baseColumns,
    {
      id: "actions",
      header: t("common:table.actions"),
      meta: { className: "w-1 text-right" },
      cell: ({ row }) => {
        const target = row.original;
        const readOnly = isReadOnlyPool(target, tenant);
        const detailLink = managePool ? (
          <Link to="/platform/pool/$targetId" params={{ targetId: target.id }} />
        ) : (
          <Link
            to="/t/$tenantSlug/targets/$targetId"
            params={{ tenantSlug: tenant, targetId: target.id }}
          />
        );
        return (
          <div className="flex justify-end gap-1">
            <Button variant="outline" size="sm" nativeButton={false} render={detailLink}>
              {readOnly ? null : <PencilIcon data-icon="inline-start" />}
              {readOnly ? t("machines:actions.view") : t("common:actions.edit")}
            </Button>
            {readOnly ? null : (
              <Button
                variant="ghost"
                size="sm"
                disabled={target.nodes_total > 0}
                title={target.nodes_total > 0 ? t("machines:delete.hasNodes") : undefined}
                onClick={() => setDeleting(target)}
              >
                <Trash2Icon data-icon="inline-start" />
                {t("common:actions.delete")}
              </Button>
            )}
          </div>
        );
      },
    },
  ];
  const uncoveredTypes =
    query.data && classes.data
      ? Array.from(
          new Set(
            query.data.items
              .map((item) => item.type)
              .filter(
                (type) =>
                  !classes.data.items.some((cls) => cls.allowed_target_types.includes(type)),
              ),
          ),
        )
      : [];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.targets")}
        actions={
          <Button onClick={() => setWizard(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("machines:connect")}
          </Button>
        }
      />
      {uncoveredTypes.length > 0 ? (
        <Alert>
          <TriangleAlertIcon />
          <AlertTitle>{t("machines:classMismatch.title")}</AlertTitle>
          <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
            <span>
              {t("machines:classMismatch.description", {
                types: uncoveredTypes.map((type) => t(`machines:types.${type}`)).join("、"),
              })}
            </span>
            <Link
              to="/t/$tenantSlug/config/instance-classes"
              params={{ tenantSlug: tenant }}
              className="font-medium underline underline-offset-4"
            >
              {t("machines:classMismatch.action")}
            </Link>
          </AlertDescription>
        </Alert>
      ) : null}
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(x) => x.id}
        defaultHidden={["sandbox", "labels", "created"]}
        empty={{
          icon: ServerIcon,
          title: t("machines:empty.title"),
          description: t("machines:empty.description"),
          action: <Button onClick={() => setWizard(true)}>{t("machines:connect")}</Button>,
        }}
      />
      <ConnectTargetWizard tenant={tenant} open={wizard} onOpenChange={setWizard} />
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(open) => {
          if (!open) setDeleting(null);
        }}
        title={t("machines:delete.confirmTitle")}
        description={t("machines:delete.confirmDescription", { name: deleting?.name ?? "" })}
        confirmLabel={t("machines:delete.action")}
        destructive
        typeToConfirm={deleting?.name}
        onConfirm={() => (deleting ? remove.mutateAsync(deleting) : Promise.resolve())}
      />
    </div>
  );
}

/** 机器列表的列（机器页与项目详情的"可用机器"共用）。 */
export function useTargetColumns(tenant: string): ColumnDef<Target>[] {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation("machines");
  const projects = useQuery(tenantProjectsQuery(tenant));
  const projectName = (id: string) => projects.data?.find((p) => p.id === id)?.name ?? id;
  return [
    {
      id: "name",
      header: t("fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-2">
          <Link
            to="/t/$tenantSlug/targets/$targetId"
            params={{ tenantSlug: tenant, targetId: row.original.id }}
            className="font-medium hover:underline"
          >
            {row.original.name}
          </Link>
          {isReadOnlyPool(row.original, tenant) ? <PoolBadge /> : null}
        </div>
      ),
    },
    {
      id: "type",
      header: t("fields.type"),
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-2">
          {t(`types.${row.original.type}`)}
          {row.original.type === "ssh" ? <TrustedHostBadge /> : null}
        </div>
      ),
    },
    {
      id: "status",
      header: t("fields.status"),
      cell: ({ row }) => <StatusBadge kind="target" status={row.original.status} />,
    },
    {
      id: "nodes",
      header: t("fields.nodes"),
      meta: { label: t("fields.nodes") },
      cell: ({ row }) =>
        row.original.type === "sandbox" ? (
          <span className="text-muted-foreground">{t("managedNoNodes")}</span>
        ) : (
          <span className="tabular-nums">
            {t("nodesReady", { ready: row.original.nodes_ready, total: row.original.nodes_total })}
          </span>
        ),
    },
    {
      id: "visibility",
      header: t("fields.visibility"),
      meta: { label: t("fields.visibility") },
      cell: ({ row }) =>
        isReadOnlyPool(row.original, tenant) ? (
          <span className="text-muted-foreground">{t("pool.visibility")}</span>
        ) : row.original.visibility === "tenant" ? (
          <span className="text-muted-foreground">{t("visibility.tenant")}</span>
        ) : (
          <div className="flex flex-wrap gap-1">
            {row.original.project_ids.map((id) => (
              <Badge key={id} variant="outline">
                {projectName(id)}
              </Badge>
            ))}
          </div>
        ),
    },
    {
      id: "sandbox",
      header: t("fields.minSandbox"),
      meta: { label: t("fields.minSandbox") },
      cell: ({ row }) => (
        <span>
          {t(`sandboxLevels.${row.original.min_sandbox_level}`, {
            defaultValue: row.original.min_sandbox_level,
          })}
        </span>
      ),
    },
    {
      id: "labels",
      header: t("fields.labels"),
      meta: { label: t("fields.labels") },
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          {Object.entries(row.original.labels).map(([k, v]) => (
            <Badge key={k} variant="secondary" className="font-mono">
              {k}={String(v)}
            </Badge>
          ))}
        </div>
      ),
    },
    {
      id: "created",
      header: t("fields.created"),
      meta: { label: t("fields.created") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDate(row.original.created_at)}
        </span>
      ),
    },
  ];
}
