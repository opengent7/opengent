import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { BoxIcon } from "~/components/icons";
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

type ImageInstancesTabProps = {
  tenant: string;
  image: CustomImage;
  canViewBuilds?: boolean;
};

export function ImageInstancesTab({ tenant, image, canViewBuilds = true }: ImageInstancesTabProps) {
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
  const instanceItems = query.data?.items ?? [];
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: instanceItems.length > 0,
  });
  const members = useMemberNames(
    tenant,
    instanceItems.map((i) => i.owner_id),
  );
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const projectName = (id: string) => projectNameById.get(id) ?? id;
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
      cell: ({ row }) => (
        <UsageCell
          tenant={tenant}
          image={image}
          instance={row.original}
          canViewBuilds={canViewBuilds}
        />
      ),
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
  );
}

type UsageCellProps = {
  tenant: string;
  image: CustomImage;
  instance: Instance;
  canViewBuilds: boolean;
};

function UsageCell({ tenant, image, instance, canViewBuilds }: UsageCellProps) {
  const { t } = useTranslation("customImages");
  const pending = pendingImageId(instance);
  const using = instance.custom_image_id === image.id;
  return (
    <span className="flex flex-wrap items-center gap-2">
      {using && instance.custom_image_build_id ? (
        canViewBuilds ? (
          <Link
            to="/t/$tenantSlug/config/custom-images/builds/$buildId"
            params={{ tenantSlug: tenant, buildId: instance.custom_image_build_id }}
            className="font-mono hover:underline"
          >
            {instance.custom_image_build_id}
          </Link>
        ) : (
          <span className="font-mono text-muted-foreground">{instance.custom_image_build_id}</span>
        )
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
