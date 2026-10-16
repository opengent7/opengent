import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { FolderKanbanIcon, SearchIcon } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { InputGroup, InputGroupAddon, InputGroupInput } from "~/components/ui/input-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allTenantsQuery, platformKeys } from "~/features/platform/api";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type Project = components["schemas"]["PlatformProject"];
export type PlatformProjectsSearch = { q?: string; tenant?: string; cursor?: string };
type PlatformProjectsPageProps = { search: PlatformProjectsSearch };
const ALL = "__all__";

/** 全部项目（需求文档 §10.2.14）：跨租户搜索，可以跳转到对应租户视图中处理。每次查询都写审计。 */
export function PlatformProjectsPage({ search }: PlatformProjectsPageProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "nav"]);
  const navigate = useNavigate({ from: "/platform/projects" });
  const tenants = useQuery(allTenantsQuery());
  const [text, setText] = useState(search.q ?? "");
  const q = useDebouncedValue(text);
  useEffect(() => {
    if ((search.q ?? "") !== q)
      void navigate({ search: { ...search, q: q || undefined, cursor: undefined }, replace: true });
  }, [q, search, navigate]);
  const query = useQuery({
    queryKey: platformKeys.projects(search),
    queryFn: () =>
      api.platform.listProjects({
        query: { q: search.q, tenant_id: search.tenant, page_size: 50, page_token: search.cursor },
      }),
    placeholderData: keepPreviousData,
  });
  const pagination = useCursorPage(
    search.cursor,
    (c) => void navigate({ search: { ...search, cursor: c }, replace: true }),
    query.data?.next_page_token,
  );
  const columns: ColumnDef<Project>[] = [
    {
      id: "name",
      header: t("platform:projects.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.name}</span>
          <span className="font-mono text-muted-foreground">{row.original.slug}</span>
        </div>
      ),
    },
    {
      id: "tenant",
      header: t("platform:projects.tenant"),
      cell: ({ row }) => (
        <Link
          to="/t/$tenantSlug/projects/$projectId"
          params={{ tenantSlug: row.original.tenant_slug, projectId: row.original.id }}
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
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.allProjects")}
        description={t("nav:descriptions.allProjects")}
      />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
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
                value={text}
                onChange={(e) => setText(e.target.value)}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
            </InputGroup>
            <OptionSelect
              className="w-48"
              label={t("platform:projects.tenant")}
              value={search.tenant ?? ALL}
              options={[
                { value: ALL, label: t("platform:allTenants") },
                ...(tenants.data ?? []).map((x) => ({ value: x.id, label: x.name })),
              ]}
              onChange={(v) =>
                void navigate({
                  search: { ...search, tenant: v === ALL ? undefined : v, cursor: undefined },
                  replace: true,
                })
              }
            />
          </>
        }
        empty={{ icon: FolderKanbanIcon, title: t("platform:projects.empty") }}
      />
    </div>
  );
}
