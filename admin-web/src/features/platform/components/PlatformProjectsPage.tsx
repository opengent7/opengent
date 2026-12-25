import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { FolderKanbanIcon, RotateCcwIcon, SearchIcon, XIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { DataTable } from "~/components/DataTable";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { platformKeys } from "~/features/platform/api";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type Project = components["schemas"]["PlatformProject"];
type PlatformProjectStatusFilter = "active" | "archived";
export type PlatformProjectsSearch = {
  q?: string;
  tenant?: string;
  status?: PlatformProjectStatusFilter;
  cursor?: string;
};
type PlatformProjectsPageProps = { search: PlatformProjectsSearch };
const PROJECT_STATUSES: readonly PlatformProjectStatusFilter[] = ["active", "archived"];

export function PlatformProjectsPage({ search }: PlatformProjectsPageProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "nav", "status", "common"]);
  const navigate = useNavigate({ from: "/platform/projects" });
  const setSearch = (patch: Partial<PlatformProjectsSearch>) =>
    void navigate({ search: { ...search, cursor: undefined, ...patch }, replace: true });
  const qFilter = useSyncedDebouncedFilter(search.q, (q) => setSearch({ q }));
  const query = useQuery({
    queryKey: platformKeys.projects(search),
    queryFn: ({ signal }) =>
      api.platform.listProjects({
        query: {
          q: search.q,
          tenant_id: search.tenant,
          status: search.status,
          page_size: 50,
          page_token: search.cursor,
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousData,
  });
  const pagination = useCursorPage(
    search.cursor,
    (c) => void navigate({ search: { ...search, cursor: c }, replace: true }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    {
      list: "platform_projects",
      q: search.q ?? "",
      tenant: search.tenant ?? "",
      status: search.status ?? "",
    },
  );
  const columns: ColumnDef<Project>[] = [
    {
      id: "name",
      header: t("platform:projects.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <Link
            to="/t/$tenantSlug/projects/$projectId"
            params={{ tenantSlug: row.original.tenant_slug, projectId: row.original.id }}
            className="font-medium hover:underline"
          >
            {row.original.name}
          </Link>
          <span className="font-mono text-muted-foreground">{row.original.slug}</span>
        </div>
      ),
    },
    {
      id: "tenant",
      header: t("platform:projects.tenant"),
      cell: ({ row }) => (
        <Link
          to="/t/$tenantSlug"
          params={{ tenantSlug: row.original.tenant_slug }}
          className="hover:underline"
        >
          {row.original.tenant_name}
        </Link>
      ),
    },
    {
      id: "status",
      header: t("platform:projects.status"),
      cell: ({ row }) => <StatusBadge kind="project" status={row.original.status} />,
    },
    {
      id: "members",
      header: t("platform:projects.members"),
      meta: { className: "tabular-nums" },
      cell: ({ row }) => formatNumber(row.original.member_count),
    },
    {
      id: "instances",
      header: t("platform:projects.instances"),
      meta: { className: "tabular-nums" },
      cell: ({ row }) => formatNumber(row.original.instance_count),
    },
    {
      id: "created",
      header: t("platform:projects.created"),
      cell: ({ row }) => (
        <span className="text-muted-foreground">{formatDate(row.original.created_at)}</span>
      ),
    },
  ];
  const filtered = Boolean(qFilter.text.trim() || search.q || search.tenant || search.status);
  const resetFilters = () => {
    qFilter.clear();
    setSearch({ q: undefined, tenant: undefined, status: undefined });
  };
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.allProjects")} />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(p) => p.id}
        pagination={pagination}
        toolbar={
          <>
            <InputGroup className="w-64">
              <InputGroupInput
                placeholder={t("platform:projects.search")}
                aria-label={t("platform:projects.search")}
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
            <div className="w-48">
              <TenantPicker
                label={t("platform:projects.tenant")}
                placeholder={t("platform:allTenants")}
                allLabel={t("platform:allTenants")}
                value={search.tenant}
                onChange={(tenant) => setSearch({ tenant })}
              />
            </div>
            <FilterSelect
              label={t("platform:projects.status")}
              allLabel={t("platform:projects.allStatuses")}
              value={search.status}
              options={PROJECT_STATUSES.map((s) => ({
                value: s,
                label: t(`status:project.${s}`),
              }))}
              onChange={(s) => setSearch({ status: s as PlatformProjectStatusFilter | undefined })}
            />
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
                title: t("platform:projects.empty"),
                action: (
                  <Button variant="outline" size="sm" onClick={resetFilters}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : { icon: FolderKanbanIcon, title: t("platform:projects.empty") }
        }
      />
    </div>
  );
}
