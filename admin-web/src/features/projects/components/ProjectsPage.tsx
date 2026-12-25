import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  FolderKanbanIcon,
  MoreHorizontalIcon,
  PlusIcon,
  RotateCcwIcon,
  SearchIcon,
  XIcon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { can, isTenantAdmin } from "~/features/access/permissions";
import { CreateProjectDialog } from "~/features/projects/components/CreateProjectDialog";
import { useProjectActions } from "~/features/projects/useProjectActions";
import { useCurrentAccess } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type Project = components["schemas"]["Project"];
export type ProjectStatusFilter = "all" | "active" | "archived";

type ProjectsPageProps = { q: string; status: ProjectStatusFilter };

export function ProjectsPage({ q, status }: ProjectsPageProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["projects", "nav", "common", "shell"]);
  const access = useCurrentAccess()!;
  const tenant = access.tenant.slug;
  const admin = isTenantAdmin(access);
  const navigate = useNavigate({ from: "/t/$tenantSlug/projects/" });
  const query = useQuery(tenantProjectsQuery(tenant));
  const [createOpen, setCreateOpen] = useState(false);
  const actions = useProjectActions(tenant);
  const setSearch = (s: Partial<ProjectsPageProps>) =>
    void navigate({ search: (prev) => ({ ...prev, ...s }), replace: true });
  const qFilter = useSyncedDebouncedFilter(q || undefined, (next) => setSearch({ q: next ?? "" }));

  const needle = q.trim().toLowerCase();
  const managedProjectIds = admin ? null : new Set(access.managedProjectIds);
  const rows = query.data?.filter(
    (p) =>
      (admin || managedProjectIds!.has(p.id)) &&
      (status === "all" || p.status === status) &&
      (!needle || p.name.toLowerCase().includes(needle) || p.slug.includes(needle)),
  );

  const columns: ColumnDef<Project>[] = [
    {
      id: "name",
      header: t("projects:fields.name"),
      cell: ({ row }) => {
        const p = row.original;
        return can(access, "project.manage", { projectId: p.id }) ? (
          <Link
            to="/t/$tenantSlug/projects/$projectId"
            params={{ tenantSlug: tenant, projectId: p.id }}
            className="font-medium hover:underline"
          >
            {p.name}
          </Link>
        ) : (
          <span className="font-medium">{p.name}</span>
        );
      },
    },
    {
      id: "slug",
      header: t("projects:fields.slug"),
      meta: { label: t("projects:fields.slug") },
      cell: ({ row }) => (
        <span className="font-mono text-muted-foreground">{row.original.slug}</span>
      ),
    },
    {
      id: "status",
      header: t("projects:fields.status"),
      meta: { label: t("projects:fields.status") },
      cell: ({ row }) => <StatusBadge kind="project" status={row.original.status} />,
    },
    {
      id: "myRole",
      header: t("projects:fields.myRole"),
      meta: { label: t("projects:fields.myRole") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.my_role ? t(`shell:roles.${row.original.my_role}`) : "—"}
        </span>
      ),
    },
    {
      id: "members",
      header: t("projects:fields.members"),
      meta: { className: "tabular-nums" },
      cell: ({ row }) => formatNumber(row.original.member_count),
    },
    {
      id: "instances",
      header: t("projects:fields.instances"),
      meta: { className: "tabular-nums" },
      cell: ({ row }) => formatNumber(row.original.instance_count),
    },
    {
      id: "created",
      header: t("projects:fields.created"),
      meta: { label: t("projects:fields.created") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDate(row.original.created_at)}
        </span>
      ),
    },
  ];
  if (admin) {
    columns.push({
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => {
        const p = row.original;
        return (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={t("projects:actionsFor", { name: p.name })}
                />
              }
            >
              <MoreHorizontalIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuGroup>
                {p.status === "active" ? (
                  <DropdownMenuItem onClick={() => actions.request("archive", p)}>
                    {t("projects:archive.action")}
                  </DropdownMenuItem>
                ) : (
                  <DropdownMenuItem onClick={() => actions.request("unarchive", p)}>
                    {t("projects:unarchive.action")}
                  </DropdownMenuItem>
                )}
                <DropdownMenuItem
                  variant="destructive"
                  onClick={() => actions.request("delete", p)}
                >
                  {t("projects:delete.action")}
                </DropdownMenuItem>
              </DropdownMenuGroup>
            </DropdownMenuContent>
          </DropdownMenu>
        );
      },
    });
  }

  const filtered = qFilter.text.trim() !== "" || needle !== "" || status !== "all";
  const resetFilters = () => {
    qFilter.clear();
    setSearch({ q: "", status: "all" });
  };
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.projects")}
        actions={
          admin ? (
            <Button onClick={() => setCreateOpen(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("projects:create.open")}
            </Button>
          ) : null
        }
      />
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(p) => p.id}
        onRowClick={(row) =>
          void navigate({
            to: "/t/$tenantSlug/projects/$projectId",
            params: { tenantSlug: tenant, projectId: row.id },
          })
        }
        toolbar={
          <>
            <InputGroup className="w-64">
              <InputGroupInput
                placeholder={t("projects:search")}
                aria-label={t("projects:search")}
                value={qFilter.text}
                onChange={(e) => qFilter.onChange(e.target.value)}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
              {qFilter.text ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton
                    size="icon-xs"
                    aria-label={t("common:actions.clear")}
                    onClick={qFilter.clear}
                  >
                    <XIcon />
                  </InputGroupButton>
                </InputGroupAddon>
              ) : null}
            </InputGroup>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("projects:fields.status")}
              value={[status]}
              onValueChange={(v) => {
                const next = v[0] as ProjectStatusFilter | undefined;
                if (next) setSearch({ status: next });
              }}
            >
              {(["all", "active", "archived"] as const).map((s) => (
                <ToggleGroupItem key={s} value={s}>
                  {t(`projects:filter.${s}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            {filtered ? (
              <Button variant="ghost" size="sm" onClick={resetFilters}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </>
        }
        empty={
          filtered
            ? {
                icon: SearchIcon,
                title: t("projects:empty.filtered"),
                action: (
                  <Button variant="outline" size="sm" onClick={resetFilters}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: FolderKanbanIcon,
                title: t("projects:empty.title"),
                description: admin
                  ? t("projects:empty.adminDescription")
                  : t("projects:empty.description"),
                action: admin ? (
                  <Button onClick={() => setCreateOpen(true)}>{t("projects:create.open")}</Button>
                ) : undefined,
              }
        }
      />
      {admin ? (
        <CreateProjectDialog tenant={tenant} open={createOpen} onOpenChange={setCreateOpen} />
      ) : null}
      {actions.dialog}
    </div>
  );
}
