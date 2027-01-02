import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { RotateCcwIcon, SearchIcon, UserPlusIcon, UsersIcon } from "~/components/icons";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { Button } from "~/components/ui/button";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import { meKeys } from "~/features/auth/api";
import { AddProjectMemberDialog } from "~/features/projects/components/AddProjectMemberDialog";
import {
  projectKeys,
  projectListExactStaleFilter,
  projectMemberNonVerifyFilter,
  projectMembersQuery,
  projectMemberVerifyStaleFilter,
} from "~/features/projects/api";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Project = components["schemas"]["Project"];
type Member = components["schemas"]["ProjectMember"];
export const PROJECT_ROLES = ["project_admin", "project_member"] as const;
type Role = (typeof PROJECT_ROLES)[number];

type ProjectMembersTabProps = { tenant: string; project: Project };

export function ProjectMembersTab({ tenant, project }: ProjectMembersTabProps) {
  return <ProjectMembersTabInner key={project.id} tenant={tenant} project={project} />;
}

function ProjectMembersTabInner({ tenant, project }: ProjectMembersTabProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["projects", "common", "shell"]);
  const queryClient = useQueryClient();
  const router = useRouter({ warn: false });
  const [q, setQ] = useState<string | undefined>();
  const [cursor, setCursor] = useState<string>();
  const searchInput = useRef<SearchInputHandle>(null);
  const [hasSearchText, setHasSearchText] = useState(false);
  const query = useQuery(projectMembersQuery(tenant, project.id, cursor, q));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "project_members", tenant, projectId: project.id, q: q ?? "" },
  );
  const [adding, setAdding] = useState(false);
  const [removing, setRemoving] = useState<Member | null>(null);
  const handleSelfMembershipChange = async (userId: string) => {
    const me = queryClient.getQueryData<Awaited<ReturnType<typeof api.me.get>>>(meKeys.me());
    if (me && me.user.id === userId) {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: meKeys.me() }),
        queryClient.invalidateQueries(projectListExactStaleFilter(tenant)),
        queryClient.invalidateQueries({
          queryKey: projectKeys.detail(tenant, project.id),
          exact: true,
        }),
      ]);
      await router?.invalidate();
    }
  };
  const setRole = useApiMutation({
    mutationFn: (v: { user: string; role: Role }) =>
      api.projects.updateMember({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: project.id, user: v.user },
        body: { role: v.role },
      }),
    invalidateFilters: () => [projectMemberNonVerifyFilter(tenant, project.id)],
    success: t("projects:members.updated"),
    onSuccess: (_, v) => handleSelfMembershipChange(v.user),
  });
  const remove = useApiMutation({
    mutationFn: (user: string) =>
      api.projects.removeMember({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project: project.id, user },
      }),
    invalidateFilters: () => [
      projectMemberNonVerifyFilter(tenant, project.id),
      projectMemberVerifyStaleFilter(tenant, project.id),
      { queryKey: projectKeys.detail(tenant, project.id), exact: true, refetchType: "none" },
      projectListExactStaleFilter(tenant),
      { queryKey: tenantKeys.activeProjectWithMemberProbe(tenant), exact: true },
    ],
    success: t("projects:members.removed"),
    onSuccess: (_, user) => handleSelfMembershipChange(user),
  });

  const roleItems = PROJECT_ROLES.map((r) => ({ value: r, label: t(`shell:roles.${r}`) }));
  const columns: ColumnDef<Member>[] = [
    {
      id: "name",
      header: t("projects:members.member"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.name || row.original.email}</span>
          {row.original.name ? (
            <span className="text-muted-foreground">{row.original.email}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "role",
      header: t("projects:members.role"),
      cell: ({ row }) => (
        <Select<Role>
          value={row.original.role}
          items={roleItems}
          disabled={setRole.isPending}
          onValueChange={(v) => {
            if (v && v !== row.original.role)
              setRole.mutate({ user: row.original.user_id, role: v });
          }}
        >
          <SelectTrigger
            size="sm"
            aria-label={t("projects:members.roleFor", { name: row.original.email })}
          >
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              {roleItems.map((r) => (
                <SelectItem key={r.value} value={r.value}>
                  {r.label}
                </SelectItem>
              ))}
            </SelectGroup>
          </SelectContent>
        </Select>
      ),
    },
    {
      id: "added",
      header: t("projects:members.added"),
      meta: { label: t("projects:members.added") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDate(row.original.added_at)}
        </span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-24 text-right" },
      cell: ({ row }) => (
        <Button variant="ghost" size="sm" onClick={() => setRemoving(row.original)}>
          {t("common:actions.remove")}
        </Button>
      ),
    },
  ];

  const existing = new Set((query.data?.items ?? []).map((m) => m.user_id));
  const hasFilter = Boolean(hasSearchText || q);
  const resetFilters = () => {
    searchInput.current?.resetDraft();
    setQ(undefined);
    setCursor(undefined);
  };
  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(m) => m.user_id}
        pagination={pagination}
        toolbar={
          <div className="flex w-full flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <DebouncedSearchInput
                className="w-60"
                ref={searchInput}
                value={q}
                onCommit={(next) => {
                  setQ(next);
                  setCursor(undefined);
                }}
                clearSize="icon-xs"
                onHasTextChange={setHasSearchText}
                aria-label={t("projects:members.searchPlaceholder")}
                placeholder={t("projects:members.searchPlaceholder")}
              />
              {hasFilter ? (
                <Button variant="ghost" size="sm" onClick={resetFilters}>
                  <RotateCcwIcon data-icon="inline-start" />
                  {t("common:actions.resetFilters")}
                </Button>
              ) : null}
            </div>
            <Button size="sm" onClick={() => setAdding(true)}>
              <UserPlusIcon data-icon="inline-start" />
              {t("projects:members.add")}
            </Button>
          </div>
        }
        empty={
          hasFilter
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
            : { icon: UsersIcon, title: t("projects:members.empty") }
        }
      />
      <AddProjectMemberDialog
        tenant={tenant}
        projectId={project.id}
        exclude={existing}
        open={adding}
        onOpenChange={setAdding}
      />
      <ConfirmDialog
        open={removing !== null}
        onOpenChange={(o) => !o && setRemoving(null)}
        title={t("projects:members.removeTitle")}
        description={t("projects:members.removeDescription", {
          name: removing?.email ?? "",
          project: project.name,
        })}
        confirmLabel={t("common:actions.remove")}
        destructive
        onConfirm={async () => {
          if (removing) await remove.mutateAsync(removing.user_id);
        }}
      />
    </>
  );
}
