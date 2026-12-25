import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { HammerIcon, PlayIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable, type CursorPagination } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import {
  allRuntimesQuery,
  BUILD_PAGE_SIZE,
  buildsQuery,
  type CustomImage,
  type CustomImageBuild,
  recentBuildsPageQuery,
} from "~/features/custom-images/api";
import { CancelBuildButton } from "~/features/custom-images/components/CancelBuildButton";
import { formatDuration } from "~/features/custom-images/format";
import { prevOf, rememberPrev, useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes } from "~/lib/format";

type BuildsTabProps = {
  tenant: string;
  image: CustomImage;
  canManage?: boolean;
  onBuild: () => void;
};

export function BuildsTab({ tenant, image, canManage = true, onBuild }: BuildsTabProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [localPage, setLocalPage] = useState(0);
  const [cursor, setCursor] = useState<string | undefined>();
  const recentQuery = useQuery(recentBuildsPageQuery(tenant, image.id));
  const overflowQuery = useQuery({
    ...buildsQuery(tenant, image.id, cursor),
    enabled: cursor !== undefined,
  });
  const runtimes = useQuery(allRuntimesQuery(tenant));
  const scope = { list: "custom_image_builds", tenant, imageId: image.id };
  const overflowPagination = useCursorPage(
    cursor,
    setCursor,
    overflowQuery.data?.next_page_token,
    overflowQuery.isPlaceholderData,
    scope,
  );
  const recentItems = recentQuery.data?.items ?? [];
  const maxLocalPage = Math.max(0, Math.ceil(recentItems.length / BUILD_PAGE_SIZE) - 1);
  const safeLocalPage = Math.min(localPage, maxLocalPage);
  const pageStart = safeLocalPage * BUILD_PAGE_SIZE;
  const hasMoreLocal = pageStart + BUILD_PAGE_SIZE < recentItems.length;
  const overflowToken = recentQuery.data?.next_page_token;

  const pagination: CursorPagination =
    cursor !== undefined
      ? {
          ...overflowPagination,
          hasPrev: true,
          onPrev: () => {
            const prev = prevOf(cursor, scope);
            if (prev === undefined) {
              setCursor(undefined);
              setLocalPage(maxLocalPage);
            } else {
              setCursor(prev);
            }
          },
        }
      : {
          hasPrev: safeLocalPage > 0,
          hasNext: hasMoreLocal || Boolean(overflowToken),
          onNext: () => {
            if (hasMoreLocal) {
              setLocalPage(safeLocalPage + 1);
            } else if (overflowToken) {
              rememberPrev(overflowToken, undefined, scope);
              setCursor(overflowToken);
            }
          },
          onPrev: () => setLocalPage(Math.max(0, safeLocalPage - 1)),
        };

  const activeData =
    cursor !== undefined
      ? overflowQuery.data?.items
      : recentQuery.data
        ? recentItems.slice(pageStart, pageStart + BUILD_PAGE_SIZE)
        : undefined;
  const activePending = cursor !== undefined ? overflowQuery.isPending : recentQuery.isPending;
  const activeError = cursor !== undefined ? overflowQuery.error : recentQuery.error;
  const retryActive = () =>
    void (cursor !== undefined ? overflowQuery.refetch() : recentQuery.refetch());
  const runtimeNameById = new Map((runtimes.data ?? []).map((r) => [r.id, r.version]));
  const runtimeName = (id: string) => runtimeNameById.get(id) ?? id;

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
      data={activeData}
      isPending={activePending}
      error={activeError}
      onRetry={retryActive}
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
