import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { HammerIcon, SearchIcon, XIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { FilterSelect } from "~/components/FilterSelect";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { formatDuration } from "~/features/custom-images/format";
import { POOL_TENANT, targetsQuery } from "~/features/machines/api";
import { platformKeys } from "~/features/platform/api";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import {
  BUILD_STATUS_FILTERS,
  BUILD_STATUS_GROUPS,
  type BuildStatusFilter,
  buildStatusParam,
  type PlatformImageBuild,
} from "~/features/platform/imageBuild";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

export type ImageBuildQueueSearch = {
  status?: BuildStatusFilter;
  tenant?: string;
  builder?: string;
  cursor?: string;
};

type ImageBuildQueueProps = {
  search: ImageBuildQueueSearch;
  onSearchChange: (s: ImageBuildQueueSearch) => void;
};

const POLL_MS = 5000;
const ACTIVE: ReadonlySet<string> = new Set(BUILD_STATUS_GROUPS.active);

/**
 * 跨租户构建队列（plan-custom-images.md 第九节平台区，`listPlatformImageBuilds`）：新的在前，按状态、租户与构建机筛选
 * （同步到 URL）；只含元数据，失败只显示错误码。有进行中的构建时定时刷新；每次查询都写审计。构建 ID 链接到该租户视图中的
 * 构建详情。
 */
export function ImageBuildQueue({ search, onSearchChange }: ImageBuildQueueProps) {
  const { t } = useTranslation(["platform", "customImages", "status"]);
  const { formatDateTime } = useTimeZoneFormats();
  const pool = useQuery(targetsQuery(POOL_TENANT));
  const query = useQuery({
    queryKey: platformKeys.imageBuilds(search),
    queryFn: () =>
      api.platform.listImageBuilds({
        query: {
          status: buildStatusParam(search.status),
          tenant_id: search.tenant,
          builder_target_id: search.builder,
          page_size: 50,
          page_token: search.cursor,
        },
      }),
    placeholderData: keepPreviousData,
    refetchInterval: (q) =>
      q.state.data?.items.some((b) => ACTIVE.has(b.status)) ? POLL_MS : false,
  });
  const set = (patch: Partial<ImageBuildQueueSearch>) =>
    onSearchChange({ ...search, ...patch, cursor: undefined });
  const pagination = useCursorPage(
    search.cursor,
    (cursor) => onSearchChange({ ...search, cursor }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    {
      list: "platform_image_builds",
      status: buildStatusParam(search.status),
      tenant_id: search.tenant,
      builder_target_id: search.builder,
    },
  );
  const builders = (pool.data?.items ?? []).filter((x) => x.role === "builder");
  const filtered = Boolean(search.status || search.tenant || search.builder);

  const columns: ColumnDef<PlatformImageBuild>[] = [
    {
      id: "id",
      header: t("customImages:fields.build"),
      cell: ({ row }) => (
        <Link
          to="/t/$tenantSlug/config/custom-images/builds/$buildId"
          params={{ tenantSlug: row.original.tenant_slug, buildId: row.original.id }}
          className="font-mono hover:underline"
        >
          {row.original.id}
        </Link>
      ),
    },
    {
      id: "tenant",
      header: t("platform:imageBuildQueue.tenant"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span>{row.original.tenant_name}</span>
          <span className="font-mono text-muted-foreground">{row.original.tenant_slug}</span>
        </div>
      ),
    },
    {
      id: "image",
      header: t("platform:imageBuildQueue.image"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span>{row.original.custom_image_name}</span>
          <span className="font-mono text-muted-foreground">
            {row.original.custom_image_key} ·{" "}
            {t("customImages:revisionN", { n: row.original.revision })}
          </span>
        </div>
      ),
    },
    {
      id: "runtime",
      header: t("customImages:fields.runtime"),
      meta: { label: t("customImages:fields.runtime") },
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-mono">{row.original.runtime_version}</span>
          <span className="text-muted-foreground">{row.original.platform}</span>
        </div>
      ),
    },
    {
      id: "trigger",
      header: t("customImages:fields.trigger"),
      meta: { label: t("customImages:fields.trigger") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {t(`customImages:triggers.${row.original.trigger}`)}
        </span>
      ),
    },
    {
      id: "status",
      header: t("customImages:fields.status"),
      cell: ({ row }) => (
        <div className="flex flex-col items-start gap-1">
          <StatusBadge kind="imageBuild" status={row.original.status} />
          {row.original.error_code ? (
            <span className="font-mono text-muted-foreground">{row.original.error_code}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "scan",
      header: t("customImages:fields.scan"),
      meta: { label: t("customImages:fields.scan") },
      cell: ({ row }) =>
        row.original.scan_status === "pending" ? (
          <span className="text-muted-foreground">—</span>
        ) : (
          <StatusBadge kind="imageScan" status={row.original.scan_status} />
        ),
    },
    {
      id: "builder",
      header: t("platform:imageBuildQueue.builder"),
      meta: { label: t("platform:imageBuildQueue.builder") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.builder_target_name || row.original.builder_target_id || "—"}
        </span>
      ),
    },
    {
      id: "duration",
      header: t("customImages:fields.duration"),
      meta: { label: t("customImages:fields.duration"), className: "text-right" },
      cell: ({ row }) => (
        <span className="tabular-nums">
          {row.original.build_seconds ? formatDuration(row.original.build_seconds) : "—"}
        </span>
      ),
    },
    {
      id: "created",
      header: t("customImages:fields.createdAt"),
      meta: { label: t("customImages:fields.createdAt") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDateTime(row.original.created_at)}
        </span>
      ),
    },
  ];

  return (
    <DataTable
      columns={columns}
      data={query.data?.items}
      isPending={query.isPending}
      error={query.error}
      onRetry={() => void query.refetch()}
      getRowId={(b) => b.id}
      pagination={pagination}
      defaultHidden={["trigger"]}
      toolbar={
        <>
          <FilterSelect
            label={t("customImages:fields.status")}
            allLabel={t("platform:imageBuildQueue.allStatuses")}
            value={search.status}
            options={BUILD_STATUS_FILTERS.map((s) => ({
              value: s,
              label:
                s in BUILD_STATUS_GROUPS
                  ? t(`platform:imageBuildQueue.groups.${s as keyof typeof BUILD_STATUS_GROUPS}`)
                  : t(`status:imageBuild.${s}` as never),
            }))}
            onChange={(status) => set({ status: status as BuildStatusFilter | undefined })}
          />
          <div className="w-44">
            <TenantPicker
              label={t("platform:imageBuildQueue.tenant")}
              placeholder={t("platform:allTenants")}
              allLabel={t("platform:allTenants")}
              value={search.tenant}
              onChange={(tenant) => set({ tenant })}
            />
          </div>
          <FilterSelect
            label={t("platform:imageBuildQueue.builder")}
            allLabel={t("platform:imageBuildQueue.allBuilders")}
            value={search.builder}
            options={[
              ...builders.map((x) => ({ value: x.id, label: x.name })),
              // 链接中的构建机不在资源池构建机中（例如租户的兼作构建机）时也保留为可选项。
              ...(search.builder && !builders.some((x) => x.id === search.builder)
                ? [{ value: search.builder, label: search.builder }]
                : []),
            ]}
            onChange={(builder) => set({ builder })}
          />
          {filtered ? (
            <Button
              variant="ghost"
              size="sm"
              onClick={() =>
                onSearchChange({ status: undefined, tenant: undefined, builder: undefined })
              }
            >
              <XIcon data-icon="inline-start" />
              {t("platform:imageBuildQueue.clear")}
            </Button>
          ) : null}
        </>
      }
      empty={
        filtered
          ? { icon: SearchIcon, title: t("platform:imageBuildQueue.emptyFiltered") }
          : {
              icon: HammerIcon,
              title: t("platform:imageBuildQueue.empty"),
              description: t("platform:imageBuildQueue.emptyHelp"),
            }
      }
    />
  );
}
