import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { MoreHorizontalIcon, PlusIcon, SlidersHorizontalIcon, StarIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { configKeys, instanceClassesQuery } from "~/features/config/api";
import { AllowedProjectsCell } from "~/features/config/components/AllowedProjectsCell";
import { useCurrentTenant } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatBytes, formatNumber } from "~/lib/format";

const loadInstanceClassDialog = () =>
  import("~/features/config/components/InstanceClassDialog").then((m) => ({
    default: m.InstanceClassDialog,
  }));

type InstanceClass = components["schemas"]["InstanceClass"];
type InstanceClassesPageProps = { tenant: string };

export function InstanceClassesPage({ tenant }: InstanceClassesPageProps) {
  const { t } = useTranslation(["config", "nav", "common", "machines"]);
  const currentTenant = useCurrentTenant();
  const query = useQuery(instanceClassesQuery(tenant));
  const hasProjectRestrictions = Boolean(
    query.data?.items.some((c) => c.allowed_project_ids.length > 0),
  );
  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: hasProjectRestrictions });
  const projectsById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const [editing, setEditing] = useState<InstanceClass | "new" | null>(null);
  const [confirmingDefault, setConfirmingDefault] = useState<InstanceClass | null>(null);
  const [deleting, setDeleting] = useState<InstanceClass | null>(null);
  const invalidate = [configKeys.classes(tenant)];
  const makeDefault = useApiMutation({
    mutationFn: (c: InstanceClass) =>
      api.instanceClasses.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { class: c.id },
        body: {
          key: c.key,
          name: c.name,
          cpu_millis: c.cpu_millis,
          memory_bytes: c.memory_bytes,
          disk_bytes: c.disk_bytes,
          sandbox_level: c.sandbox_level,
          allowed_target_types: c.allowed_target_types as (
            | "docker"
            | "kubernetes"
            | "ssh"
            | "sandbox"
          )[],
          allowed_project_ids: [],
          default: true,
        },
      }),
    invalidate,
    success: (_, c) => t("config:classes.defaultSet", { name: c.name }),
  });
  const remove = useApiMutation({
    mutationFn: (c: InstanceClass) =>
      api.instanceClasses.delete({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { class: c.id },
      }),
    invalidate,
    success: t("config:classes.deleted"),
  });

  const columns: ColumnDef<InstanceClass>[] = [
    {
      id: "name",
      header: t("config:classes.fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="flex items-center gap-1.5 font-medium">
            {row.original.name}
            {row.original.default ? <Badge>{t("config:classes.default")}</Badge> : null}
          </span>
          <span className="font-mono text-muted-foreground">{row.original.key}</span>
        </div>
      ),
    },
    {
      id: "resources",
      header: t("config:classes.fields.resources"),
      cell: ({ row }) => (
        <span className="tabular-nums">
          {formatNumber(row.original.cpu_millis / 1000)} vCPU /{" "}
          {formatBytes(row.original.memory_bytes)} / {formatBytes(row.original.disk_bytes)}
        </span>
      ),
    },
    {
      id: "sandbox",
      header: t("config:classes.fields.sandbox"),
      meta: { label: t("config:classes.fields.sandbox") },
      cell: ({ row }) => (
        <span>
          {t(`machines:sandboxLevels.${row.original.sandbox_level}`, {
            defaultValue: row.original.sandbox_level,
          })}
        </span>
      ),
    },
    {
      id: "targets",
      header: t("config:classes.fields.targetTypes"),
      meta: { label: t("config:classes.fields.targetTypes") },
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          {row.original.allowed_target_types.map((x) => (
            <Badge key={x} variant="secondary">
              {t(`config:targetTypes.${x}` as never)}
            </Badge>
          ))}
        </div>
      ),
    },
    {
      id: "projects",
      header: t("config:classes.fields.projects"),
      meta: { label: t("config:classes.fields.projects") },
      cell: ({ row }) => (
        <AllowedProjectsCell
          projectIds={row.original.allowed_project_ids}
          projectsById={projectsById}
        />
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => (
        <DropdownMenu>
          <DropdownMenuTrigger
            render={
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={t("config:actionsFor", { name: row.original.name })}
              />
            }
          >
            <MoreHorizontalIcon />
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuGroup>
              <DropdownMenuItem onClick={() => setEditing(row.original)}>
                {t("common:actions.edit")}
              </DropdownMenuItem>
              {row.original.default ? null : (
                <DropdownMenuItem
                  onClick={() => {
                    if (row.original.allowed_project_ids.length > 0) {
                      setConfirmingDefault(row.original);
                    } else {
                      makeDefault.mutate(row.original);
                    }
                  }}
                >
                  <StarIcon />
                  {t("config:classes.makeDefault")}
                </DropdownMenuItem>
              )}
              {row.original.default ? null : (
                <DropdownMenuItem variant="destructive" onClick={() => setDeleting(row.original)}>
                  {t("common:actions.delete")}
                </DropdownMenuItem>
              )}
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      ),
    },
  ];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.instanceClasses")}
        actions={
          <Button onClick={() => setEditing("new")}>
            <PlusIcon data-icon="inline-start" />
            {t("config:classes.create")}
          </Button>
        }
      />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(c) => c.id}
        empty={{ icon: SlidersHorizontalIcon, title: t("config:classes.empty") }}
      />
      {editing ? (
        <LazyDialogBoundary
          load={loadInstanceClassDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            initial: editing === "new" ? null : editing,
            minSandboxLevel: currentTenant?.security_policy.min_sandbox_level,
            onClose: () => setEditing(null),
          }}
        />
      ) : null}
      {confirmingDefault ? (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setConfirmingDefault(null)}
          title={t("config:classes.makeDefaultTitle")}
          description={t("config:classes.makeDefaultDescription", {
            name: confirmingDefault.name,
            count: confirmingDefault.allowed_project_ids.length,
          })}
          confirmLabel={t("config:classes.makeDefault")}
          onConfirm={() => makeDefault.mutateAsync(confirmingDefault)}
        />
      ) : null}
      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setDeleting(null)}
          title={t("config:classes.deleteTitle")}
          description={t("config:classes.deleteDescription", { name: deleting.name })}
          confirmLabel={t("common:actions.delete")}
          destructive
          onConfirm={() => remove.mutateAsync(deleting)}
        />
      ) : null}
    </div>
  );
}
