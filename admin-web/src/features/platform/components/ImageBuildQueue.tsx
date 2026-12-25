import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { HammerIcon, SearchIcon, XIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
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

export function ImageBuildQueue({ search, onSearchChange }: ImageBuildQueueProps) {
  const { t } = useTranslation(["platform", "customImages", "status"]);
  const { formatDateTime } = useTimeZoneFormats();
  const pool = useQuery(targetsQuery(POOL_TENANT));
  const query = useQuery({
    queryKey: platformKeys.imageBuilds(search),
    queryFn: ({ signal }) =>
      api.platform.listImageBuilds({
        query: {
          status: buildStatusParam(search.status),
          tenant_id: search.tenant,
          builder_target_id: search.builder,
          page_size: 50,
          page_token: search.cursor,
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousData,
    refetchInterval: (q) =>
      backoffPollInterval(
        q.state.data?.items.some((b) => ACTIVE.has(b.status)) ? POLL_MS : false,
        q,
      ),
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
  const poolTargetIds = new Set((pool.data?.items ?? []).map((x) => x.id));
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
          <Link
            to="/t/$tenantSlug"
            params={{ tenantSlug: row.original.tenant_slug }}
            className="font-medium hover:underline"
          >
            {row.original.tenant_name}
          </Link>
          <span className="font-mono text-muted-foreground">{row.original.tenant_slug}</span>
        </div>
      ),
    },
    {
      id: "image",
      header: t("platform:imageBuildQueue.image"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <Link
            to="/t/$tenantSlug/config/custom-images/$imageId"
            params={{
              tenantSlug: row.original.tenant_slug,
              imageId: row.original.custom_image_id,
            }}
            className="font-medium hover:underline"
          >
            {row.original.custom_image_name}
          </Link>
          <span className="font-mono text-muted-foreground">
            {row.original.custom_image_key} /{" "}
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
      cell: ({ row }) => {
        const id = row.original.builder_target_id;
        const label = row.original.builder_target_name || id;
        if (!id || !label) return <span className="text-muted-foreground">—</span>;
        if (!pool.isSuccess) return <span className="text-muted-foreground">{label}</span>;
        return poolTargetIds.has(id) ? (
          <Link
            to="/platform/pool/$targetId"
            params={{ targetId: id }}
            className="text-muted-foreground hover:text-foreground hover:underline"
          >
            {label}
          </Link>
        ) : (
          <Link
            to="/t/$tenantSlug/targets/$targetId"
            params={{ tenantSlug: row.original.tenant_slug, targetId: id }}
            className="text-muted-foreground hover:text-foreground hover:underline"
          >
            {label}
          </Link>
        );
      },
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
