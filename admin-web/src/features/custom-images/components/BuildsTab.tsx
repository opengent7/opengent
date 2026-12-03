import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { HammerIcon, PlayIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import {
  buildRuntimesQuery,
  buildsQuery,
  type CustomImage,
  type CustomImageBuild,
} from "~/features/custom-images/api";
import { CancelBuildButton } from "~/features/custom-images/components/CancelBuildButton";
import { formatDuration } from "~/features/custom-images/format";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes } from "~/lib/format";

type BuildsTabProps = {
  tenant: string;
  image: CustomImage;
  /** 能否构建与取消（超级管理员只读时为 false，第 64 项）。 */
  canManage?: boolean;
  onBuild: () => void;
};

/**
 * 构建列表（新的在前，游标分页）：状态、扫描结果、修订、Runtime 版本、触发方式、新增大小与耗时；进行中的构建可以取消。
 */
export function BuildsTab({ tenant, image, canManage = true, onBuild }: BuildsTabProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [cursor, setCursor] = useState<string | undefined>();
  const query = useQuery(buildsQuery(tenant, image.id, cursor));
  const runtimes = useQuery(buildRuntimesQuery(tenant));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "custom_image_builds", tenant, imageId: image.id },
  );
  const runtimeName = (id: string) => runtimes.data?.find((r) => r.id === id)?.version ?? id;

  const columns: ColumnDef<CustomImageBuild>[] = [
    {
      id: "id",
      header: t("customImages:fields.build"),
      cell: ({ row }) => (
        <Link
          to="/t/$tenantSlug/config/custom-images/builds/$buildId"
          params={{ tenantSlug: tenant, buildId: row.original.id }}
          className="font-mono hover:underline"
        >
          {row.original.id}
        </Link>
      ),
    },
    {
      id: "status",
      header: t("customImages:fields.status"),
      cell: ({ row }) => <StatusBadge kind="imageBuild" status={row.original.status} />,
    },
    {
      id: "scan",
      header: t("customImages:fields.scan"),
      meta: { label: t("customImages:fields.scan") },
      cell: ({ row }) =>
        row.original.scan_status === "pending" ? (
          <span className="text-muted-foreground">—</span>
        ) : (
          <Link
            to="/t/$tenantSlug/config/custom-images/builds/$buildId"
            params={{ tenantSlug: tenant, buildId: row.original.id }}
            search={{ tab: "scan" }}
            aria-label={t("customImages:scan.openReport", { id: row.original.id })}
          >
            <StatusBadge kind="imageScan" status={row.original.scan_status} />
          </Link>
        ),
    },
    {
      id: "revision",
      header: t("customImages:fields.revision"),
      meta: { label: t("customImages:fields.revision") },
      cell: ({ row }) => (
        <span className="font-mono tabular-nums">
          {t("customImages:revisionN", { n: row.original.revision })}
        </span>
      ),
    },
    {
      id: "runtime",
      header: t("customImages:fields.runtime"),
      meta: { label: t("customImages:fields.runtime") },
      cell: ({ row }) => (
        <span className="font-mono">{runtimeName(row.original.runtime_version_id)}</span>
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
      id: "added",
      header: t("customImages:fields.addedBytes"),
      meta: { label: t("customImages:fields.addedBytes"), className: "text-right" },
      cell: ({ row }) => (
        <span className="tabular-nums">
          {row.original.added_bytes > 0 ? formatBytes(row.original.added_bytes) : "—"}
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
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      cell: ({ row }) =>
        canManage ? (
          <div className="flex justify-end">
            <CancelBuildButton tenant={tenant} build={row.original} variant="ghost" />
          </div>
        ) : null,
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
      toolbar={
        canManage ? (
          <Button size="sm" onClick={onBuild}>
            <PlayIcon data-icon="inline-start" />
            {t("customImages:build.action")}
          </Button>
        ) : undefined
      }
      empty={{
        icon: HammerIcon,
        title: t("customImages:emptyBuilds.title"),
        description: t("customImages:emptyBuilds.description"),
      }}
    />
  );
}
