import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { BoxIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import {
  type CustomImage,
  imageInstancesQuery,
  type Instance,
  pendingImageId,
} from "~/features/custom-images/api";
import { useMemberNames } from "~/features/projects/api";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useCursorPage } from "~/hooks/useCursorPage";
import { formatRelative } from "~/lib/format";

type ImageInstancesTabProps = { tenant: string; image: CustomImage };

/**
 * 使用中的实例（plan-custom-images.md 第九节）：当前使用该镜像，或有换到该镜像的待生效变更的实例，范围与实例列表相同
 * （租户管理员为全部，项目管理员为所管理的项目）。实例列表按镜像筛选，服务端游标分页。
 */
export function ImageInstancesTab({ tenant, image }: ImageInstancesTabProps) {
  const { t } = useTranslation(["customImages", "instances"]);
  const [cursor, setCursor] = useState<string | undefined>();
  const query = useQuery(imageInstancesQuery(tenant, image.id, cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "custom_image_instances", tenant, imageId: image.id },
  );
  const projects = useQuery(tenantProjectsQuery(tenant));
  const members = useMemberNames(
    tenant,
    (query.data?.items ?? []).map((i) => i.owner_id),
  );
  const projectName = (id: string) => projects.data?.find((p) => p.id === id)?.name ?? id;
  const ownerName = (id: string) => members.name(id);
  const columns: ColumnDef<Instance>[] = [
    {
      id: "name",
      header: t("instances:fields.name"),
      cell: ({ row }) => (
        <Link
          to="/t/$tenantSlug/instances/$instanceId"
          params={{ tenantSlug: tenant, instanceId: row.original.id }}
          className="font-medium hover:underline"
        >
          {row.original.name}
        </Link>
      ),
    },
    {
      id: "project",
      header: t("instances:fields.project"),
      cell: ({ row }) => projectName(row.original.project_id),
    },
    {
      id: "owner",
      header: t("instances:fields.owner"),
      cell: ({ row }) => ownerName(row.original.owner_id),
    },
    {
      id: "state",
      header: t("instances:fields.state"),
      cell: ({ row }) => <StatusBadge kind="instance" status={row.original.state} />,
    },
    {
      id: "build",
      header: t("customImages:fields.build"),
      cell: ({ row }) => <UsageCell tenant={tenant} image={image} instance={row.original} />,
    },
    {
      id: "lastActive",
      header: t("instances:fields.lastActive"),
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.last_active_at ? formatRelative(row.original.last_active_at) : "—"}
        </span>
      ),
    },
  ];
  return (
    <div className="flex flex-col gap-3">
      <p className="text-xs text-muted-foreground">{t("customImages:instances.description")}</p>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(i) => i.id}
        pagination={pagination}
        empty={{ icon: BoxIcon, title: t("customImages:instances.empty") }}
      />
    </div>
  );
}

type UsageCellProps = { tenant: string; image: CustomImage; instance: Instance };

/** 当前构建，或"待生效"（下次启动换到该镜像 / 换走）。 */
function UsageCell({ tenant, image, instance }: UsageCellProps) {
  const { t } = useTranslation("customImages");
  const pending = pendingImageId(instance);
  const using = instance.custom_image_id === image.id;
  return (
    <span className="flex flex-wrap items-center gap-2">
      {using && instance.custom_image_build_id ? (
        <Link
          to="/t/$tenantSlug/config/custom-images/builds/$buildId"
          params={{ tenantSlug: tenant, buildId: instance.custom_image_build_id }}
          className="font-mono hover:underline"
        >
          {instance.custom_image_build_id}
        </Link>
      ) : null}
      {!using && pending === image.id ? (
        <Badge variant="secondary">{t("instances.switchingTo")}</Badge>
      ) : null}
      {using && pending !== undefined && pending !== image.id ? (
        <Badge variant="outline">{t("instances.switchingAway")}</Badge>
      ) : null}
      {using && pending === image.id ? (
        <Badge variant="secondary">{t("instances.newRevisionPending")}</Badge>
      ) : null}
    </span>
  );
}
