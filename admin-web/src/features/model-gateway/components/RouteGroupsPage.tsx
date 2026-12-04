import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { PlusIcon, RouteIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { type RouteGroup, routeGroupsPageQuery } from "~/features/model-gateway/api";
import { GatewayDisabledNotice } from "~/features/model-gateway/components/GatewayDisabledNotice";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { RouteGroupDialog } from "~/features/model-gateway/components/RouteGroupDialog";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type RouteGroupsPageProps = { tenant: string; cursor?: string };

/** 模型路由组：对外模型名 → 有序成员；草稿修改后发布为不可变版本（plan-model-gateway-plugins.md §5.5、§8）。 */
export function RouteGroupsPage({ tenant, cursor }: RouteGroupsPageProps) {
  const { t } = useTranslation("nav");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("items.routeGroups")} description={t("descriptions.routeGroups")} />
      <ModelGatewayGate>
        <GatewayDisabledNotice tenant={tenant} />
        <RouteGroupsTable tenant={tenant} cursor={cursor} />
      </ModelGatewayGate>
    </div>
  );
}

function RouteGroupsTable({ tenant, cursor }: RouteGroupsPageProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const navigate = useNavigate();
  const setCursor = (c: string | undefined) =>
    void navigate({ to: ".", search: (prev) => ({ ...prev, cursor: c }), replace: true });
  const query = useQuery(routeGroupsPageQuery(tenant, cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "route_groups", tenant },
  );
  const [creating, setCreating] = useState(false);
  const columns: ColumnDef<RouteGroup>[] = [
    {
      id: "name",
      header: t("modelGateway:routeGroups.fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <Link
            to="/t/$tenantSlug/config/route-groups/$routeGroupId"
            params={{ tenantSlug: tenant, routeGroupId: row.original.id }}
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
      id: "slug",
      header: t("modelGateway:routeGroups.fields.slug"),
      cell: ({ row }) => <span className="font-mono">{row.original.model_slug}</span>,
    },
    {
      id: "status",
      header: t("modelGateway:routeGroups.fields.status"),
      cell: ({ row }) => <StatusBadge kind="routeGroup" status={row.original.status} />,
    },
    {
      id: "members",
      header: t("modelGateway:routeGroups.fields.members"),
      meta: { label: t("modelGateway:routeGroups.fields.members"), className: "text-right" },
      cell: ({ row }) => <span className="tabular-nums">{row.original.members.length}</span>,
    },
    {
      id: "version",
      header: t("modelGateway:routeGroups.fields.draftVersion"),
      meta: { label: t("modelGateway:routeGroups.fields.draftVersion") },
      cell: ({ row }) => (
        <span className="font-mono tabular-nums">
          {t("modelGateway:routeGroups.version", { n: row.original.draft_version })}
        </span>
      ),
    },
    {
      id: "published",
      header: t("modelGateway:routeGroups.fields.publishedAt"),
      meta: { label: t("modelGateway:routeGroups.fields.publishedAt") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {row.original.published_at
            ? formatDateTime(row.original.published_at)
            : t("modelGateway:routeGroups.neverPublished")}
        </span>
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(g) => g.id}
        pagination={pagination}
        toolbar={
          <Button size="sm" onClick={() => setCreating(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("modelGateway:routeGroups.create")}
          </Button>
        }
        empty={{
          icon: RouteIcon,
          title: t("modelGateway:routeGroups.empty"),
          description: t("modelGateway:routeGroups.emptyDescription"),
        }}
      />
      {creating ? (
        <RouteGroupDialog
          tenant={tenant}
          initial={null}
          onClose={() => setCreating(false)}
          onSaved={(g) =>
            void navigate({
              to: "/t/$tenantSlug/config/route-groups/$routeGroupId",
              params: { tenantSlug: tenant, routeGroupId: g.id },
            })
          }
        />
      ) : null}
    </>
  );
}
