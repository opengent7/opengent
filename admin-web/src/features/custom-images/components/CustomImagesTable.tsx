import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { ContainerIcon, PlusIcon, SearchIcon } from "~/components/icons";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import type { CustomImage } from "~/features/custom-images/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type CustomImagesTableProps = {
  tenant: string;
  rows: CustomImage[] | undefined;
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
  filtered: boolean;
  canCreate: boolean;
  projectNameById: ReadonlyMap<string, string>;
};

export function CustomImagesTable({
  tenant,
  rows,
  isPending,
  error,
  onRetry,
  filtered,
  canCreate,
  projectNameById,
}: CustomImagesTableProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const navigate = useNavigate();
  const { formatDateTime } = useTimeZoneFormats();
  const projectName = (id?: string) => (id ? (projectNameById.get(id) ?? id) : "");

  const columns: ColumnDef<CustomImage>[] = [
    {
      id: "name",
      header: t("customImages:fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <Link
            to="/t/$tenantSlug/config/custom-images/$imageId"
            params={{ tenantSlug: tenant, imageId: row.original.id }}
            className="font-medium hover:underline"
          >
            {row.original.name}
          </Link>
          {row.original.description ? (
            <span className="line-clamp-1 text-muted-foreground">{row.original.description}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "key",
      header: t("customImages:fields.key"),
      meta: { label: t("customImages:fields.key") },
      cell: ({ row }) => <span className="font-mono">{row.original.key}</span>,
    },
    {
      id: "scope",
      header: t("customImages:fields.scope"),
      meta: { label: t("customImages:fields.scope") },
      cell: ({ row }) =>
        row.original.scope === "project" ? (
          <span>
            {t("customImages:scope.projectOf", { name: projectName(row.original.project_id) })}
          </span>
        ) : (
          <span>{t("customImages:scope.tenant")}</span>
        ),
    },
    {
      id: "status",
      header: t("customImages:fields.status"),
      cell: ({ row }) => <StatusBadge kind="customImage" status={row.original.status} />,
    },
    {
      id: "revision",
      header: t("customImages:fields.revision"),
      meta: { label: t("customImages:fields.revision") },
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-mono tabular-nums">
            {row.original.published_revision
              ? t("customImages:revisionPublished", { n: row.original.published_revision })
              : t("customImages:unpublished")}
          </span>
          <span className="text-muted-foreground tabular-nums">
            {t("customImages:revisionLatest", { n: row.original.latest_revision })}
          </span>
          {row.original.pending_revisions > 0 ? (
            <Link
              to="/t/$tenantSlug/config/custom-images/$imageId"
              params={{ tenantSlug: tenant, imageId: row.original.id }}
              search={{ tab: "revisions" }}
            >
              <Badge variant="outline" className="hover:bg-accent">
                {t("customImages:pendingCount", { count: row.original.pending_revisions })}
              </Badge>
            </Link>
          ) : null}
        </div>
      ),
    },
    {
      id: "autoRebuild",
      header: t("customImages:fields.autoRebuild"),
      meta: { label: t("customImages:fields.autoRebuild") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.auto_rebuild ? t("customImages:yes") : t("customImages:no")}
        </span>
      ),
    },
    {
      id: "updated",
      header: t("customImages:fields.updatedAt"),
      meta: { label: t("customImages:fields.updatedAt") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDateTime(row.original.updated_at)}
        </span>
      ),
    },
  ];

  return (
    <DataTable
      columns={columns}
      data={rows}
      isPending={isPending}
      error={error}
      onRetry={onRetry}
      getRowId={(img) => img.id}
      onRowClick={(row) =>
        void navigate({
          to: "/t/$tenantSlug/config/custom-images/$imageId",
          params: { tenantSlug: tenant, imageId: row.id },
        })
      }
      defaultHidden={["autoRebuild"]}
      empty={
        filtered
          ? { icon: SearchIcon, title: t("customImages:empty.filtered") }
          : {
              icon: ContainerIcon,
              title: t("customImages:empty.title"),
              description: t("customImages:empty.description"),
              action: canCreate ? (
                <Button
                  nativeButton={false}
                  render={
                    <Link
                      to="/t/$tenantSlug/config/custom-images/new"
                      params={{ tenantSlug: tenant }}
                    />
                  }
                >
                  <PlusIcon data-icon="inline-start" />
                  {t("customImages:empty.action")}
                </Button>
              ) : undefined,
            }
      }
    />
  );
}
