import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { ActivityIcon, RotateCcwIcon, SearchIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { useCan } from "~/features/access/useCan";
import { operationsListQuery } from "~/features/operations/api";
import {
  OPERATION_ACTOR_TYPES,
  OPERATION_STATUSES,
  type OperationActorTypeFilter,
  type OperationSearch,
  type OperationStatusFilter,
} from "~/features/operations/search";
import { useMemberNames } from "~/features/projects/api";
import { useCurrentAccess } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Operation = components["schemas"]["Operation"];

type OperationsPageProps = {
  tenant: string;
  search: OperationSearch;
  onSearchChange: (search: OperationSearch) => void;
};

export function OperationsPage({ tenant, search, onSearchChange }: OperationsPageProps) {
  const { t, i18n } = useTranslation(["instances", "status", "common"]);
  const navigate = useNavigate();
  const { formatDateTime } = useTimeZoneFormats();
  const access = useCurrentAccess();
  const canAllInstances = useCan("instances.view");
  const projects = useQuery(tenantProjectsQuery(tenant));
  const managedProjectIds = canAllInstances ? null : new Set(access?.managedProjectIds ?? []);
  const visibleProjects = canAllInstances
    ? (projects.data ?? [])
    : (projects.data ?? []).filter((p) => managedProjectIds!.has(p.id));
  const filters = {
    status: search.status,
    project: search.project,
    actor_type: search.actor_type,
  };
  const query = useQuery(operationsListQuery(tenant, filters, search.cursor));
  const items = query.data?.items;
  const members = useMemberNames(
    tenant,
    (items ?? [])
      .filter((op) => op.actor_type !== "system" && op.requested_by)
      .map((op) => op.requested_by!),
  );
  const set = (patch: Partial<OperationSearch>) =>
    onSearchChange({ ...search, ...patch, cursor: undefined });
  const pagination = useCursorPage(
    search.cursor,
    (cursor) => onSearchChange({ ...search, cursor }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "operations", tenant, ...filters },
  );
  const projectNames = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const hasFilters = Boolean(search.status || search.project || search.actor_type);
  const resetFilters = () => onSearchChange({});
  const opTypeLabel = (type: string) => {
    const key = `instances:operation.types.${type}`;
    return i18n.exists(key) ? t(key as never) : type;
  };

  const columns: ColumnDef<Operation>[] = [
    {
      id: "id",
      header: t("instances:operation.id"),
      cell: ({ row }) => (
        <Link
          to="/t/$tenantSlug/operations/$operationId"
          params={{ tenantSlug: tenant, operationId: row.original.id }}
          className="font-mono text-xs font-medium hover:underline"
        >
          {row.original.id}
        </Link>
      ),
    },
    {
      id: "type",
      header: t("instances:operation.type"),
      cell: ({ row }) => <span>{opTypeLabel(row.original.type)}</span>,
    },
    {
      id: "instance",
      header: t("instances:operation.instance"),
      cell: ({ row }) => {
        const label = row.original.instance_name || row.original.instance_id;
        if (row.original.instance_purged) {
          return (
            <span className="inline-flex items-center gap-1.5 text-muted-foreground">
              <span>{label}</span>
              <Badge variant="outline" className="text-xs">
                {t("instances:operation.instancePurged")}
              </Badge>
            </span>
          );
        }
        return (
          <Link
            to="/t/$tenantSlug/instances/$instanceId"
            params={{ tenantSlug: tenant, instanceId: row.original.instance_id }}
            className="font-medium hover:underline"
          >
            {label}
          </Link>
        );
      },
    },
    {
      id: "project",
      header: t("instances:fields.project"),
      cell: ({ row }) =>
        row.original.project_id ? (
          <span>{projectNames.get(row.original.project_id) ?? row.original.project_id}</span>
        ) : (
          <span className="text-muted-foreground">—</span>
        ),
    },
    {
      id: "actor",
      header: t("instances:operation.actor"),
      cell: ({ row }) => {
        const op = row.original;
        if (op.actor_type === "system") return <span>{t("instances:activity.system")}</span>;
        if (op.requested_by) return <span>{members.name(op.requested_by)}</span>;
        return <span>{t("instances:operation.actorUser")}</span>;
      },
    },
    {
      id: "status",
      header: t("instances:activity.columns.status"),
      cell: ({ row }) => <StatusBadge kind="operation" status={row.original.status} />,
    },
    {
      id: "created",
      header: t("instances:operation.created"),
      cell: ({ row }) => (
        <span className="whitespace-nowrap text-muted-foreground tabular-nums">
          {formatDateTime(row.original.created_at)}
        </span>
      ),
    },
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("instances:operation.listTitle")} />
      <DataTable
        columns={columns}
        data={items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(op) => op.id}
        onRowClick={(row) =>
          void navigate({
            to: "/t/$tenantSlug/operations/$operationId",
            params: { tenantSlug: tenant, operationId: row.id },
          })
        }
        pagination={pagination}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <FilterSelect
              label={t("instances:activity.columns.status")}
              allLabel={t("instances:operation.allStatuses")}
              value={search.status}
              options={OPERATION_STATUSES.map((s) => ({
                value: s,
                label: t(`status:operation.${s}`),
              }))}
              onChange={(v) => set({ status: v as OperationStatusFilter | undefined })}
            />
            {visibleProjects.length > 0 ? (
              <FilterSelect
                label={t("instances:fields.project")}
                allLabel={t("instances:filters.allProjects")}
                value={search.project}
                options={visibleProjects.map((p) => ({ value: p.id, label: p.name }))}
                onChange={(v) => set({ project: v })}
              />
            ) : null}
            <FilterSelect
              label={t("instances:operation.actor")}
              allLabel={t("instances:operation.allActors")}
              value={search.actor_type}
              options={OPERATION_ACTOR_TYPES.map((a) => ({
                value: a,
                label:
                  a === "system"
                    ? t("instances:activity.system")
                    : t("instances:operation.actorUser"),
              }))}
              onChange={(v) => set({ actor_type: v as OperationActorTypeFilter | undefined })}
            />
            {hasFilters ? (
              <Button variant="ghost" size="sm" onClick={resetFilters}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
        }
        empty={
          hasFilters
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={resetFilters}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: ActivityIcon,
                title: t("instances:activity.operationsEmpty"),
              }
        }
      />
    </div>
  );
}
