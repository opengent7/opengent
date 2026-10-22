import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { CableIcon, PlusIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  type GatewayProvider,
  gatewayProvidersPageQuery,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { ConnectionTestButton } from "~/features/model-gateway/components/ConnectionTestButton";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { ProviderDialog } from "~/features/model-gateway/components/ProviderDialog";
import { ProviderKindBadge } from "~/features/model-gateway/components/ProviderKindBadge";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";

type ProvidersPageProps = { tenant: string };

/** 模型网关：自有供应商配置与外部连接（plan-model-gateway-plugins.md §8）。 */
export function ProvidersPage({ tenant }: ProvidersPageProps) {
  const { t } = useTranslation("nav");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("items.modelGateway")} description={t("descriptions.modelGateway")} />
      <ModelGatewayGate>
        <ProvidersTable tenant={tenant} />
      </ModelGatewayGate>
    </div>
  );
}

function ProvidersTable({ tenant }: ProvidersPageProps) {
  const { t } = useTranslation(["modelGateway", "common", "config"]);
  const navigate = useNavigate();
  const [cursor, setCursor] = useState<string | undefined>();
  const query = useQuery(gatewayProvidersPageQuery(tenant, cursor));
  const pagination = useCursorPage(cursor, setCursor, query.data?.next_page_token);
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [editing, setEditing] = useState<GatewayProvider | "new" | null>(null);
  const [deleting, setDeleting] = useState<GatewayProvider | null>(null);
  const [deleteError, setDeleteError] = useState<unknown>(null);
  const remove = useApiMutation({
    mutationFn: (p: GatewayProvider) =>
      api.modelGateway.deleteProvider({ path: { provider: p.id } }),
    invalidate: [modelGatewayKeys.providers(tenant)],
    success: t("modelGateway:providers.deleted"),
    error: (err) => gatewayErrorMessage(err, "providerDelete"),
  });
  const projectName = (id: string) => projects.data?.find((p) => p.id === id)?.name ?? id;
  const columns: ColumnDef<GatewayProvider>[] = [
    {
      id: "name",
      header: t("modelGateway:providers.fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <Link
            to="/t/$tenantSlug/config/model-gateway/$providerId"
            params={{ tenantSlug: tenant, providerId: row.original.id }}
            className="font-medium hover:underline"
          >
            {row.original.name}
          </Link>
          <span className="text-muted-foreground">
            {t(`modelGateway:plugins.${row.original.plugin_key}`)}
          </span>
        </div>
      ),
    },
    {
      id: "kind",
      header: t("modelGateway:providers.fields.kind"),
      cell: ({ row }) => <ProviderKindBadge kind={row.original.provider_kind} />,
    },
    {
      id: "endpoint",
      header: t("modelGateway:providers.fields.endpoint"),
      meta: { label: t("modelGateway:providers.fields.endpoint") },
      cell: ({ row }) => <ProviderEndpoint provider={row.original} />,
    },
    {
      id: "credential",
      header: t("modelGateway:providers.fields.credential"),
      meta: { label: t("modelGateway:providers.fields.credential") },
      cell: ({ row }) =>
        row.original.provider_kind === "native" ? (
          <span className="text-muted-foreground">{t("modelGateway:providers.inAccounts")}</span>
        ) : (
          <span className="font-mono text-muted-foreground">
            ••••{row.original.inference_key_last4}
          </span>
        ),
    },
    {
      id: "projects",
      header: t("modelGateway:providers.fields.projects"),
      meta: { label: t("modelGateway:providers.fields.projects") },
      cell: ({ row }) =>
        row.original.allowed_project_ids.length === 0 ? (
          <span className="text-muted-foreground">{t("config:allProjects")}</span>
        ) : (
          <div className="flex flex-wrap gap-1">
            {row.original.allowed_project_ids.map((id) => (
              <Badge key={id} variant="outline">
                {projectName(id)}
              </Badge>
            ))}
          </div>
        ),
    },
    {
      id: "status",
      header: t("modelGateway:providers.fields.status"),
      cell: ({ row }) => <StatusBadge kind="gatewayProvider" status={row.original.status} />,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-64 text-right" },
      cell: ({ row }) => (
        <div className="flex justify-end gap-1">
          <ConnectionTestButton provider={row.original} variant="ghost" />
          <Button variant="ghost" size="sm" onClick={() => setEditing(row.original)}>
            {t("common:actions.edit")}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              setDeleteError(null);
              setDeleting(row.original);
            }}
          >
            {t("common:actions.delete")}
          </Button>
        </div>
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
        getRowId={(p) => p.id}
        pagination={pagination}
        toolbar={
          <Button size="sm" onClick={() => setEditing("new")}>
            <PlusIcon data-icon="inline-start" />
            {t("modelGateway:providers.create")}
          </Button>
        }
        empty={{
          icon: CableIcon,
          title: t("modelGateway:providers.empty"),
          description: t("modelGateway:providers.emptyDescription"),
        }}
      />
      {editing ? (
        <ProviderDialog
          tenant={tenant}
          initial={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
          onSaved={(p) => {
            // 新建后进入详情，继续添加账户与模型目录。
            if (editing === "new") {
              void navigate({
                to: "/t/$tenantSlug/config/model-gateway/$providerId",
                params: { tenantSlug: tenant, providerId: p.id },
              });
            }
          }}
        />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={t("modelGateway:providers.deleteTitle")}
        description={t("modelGateway:providers.deleteDescription", { name: deleting?.name ?? "" })}
        error={
          deleteError ? (
            <ErrorAlert
              error={deleteError}
              message={gatewayErrorMessage(deleteError, "providerDelete")}
            />
          ) : null
        }
        confirmLabel={t("common:actions.delete")}
        destructive
        typeToConfirm={deleting?.name}
        onConfirm={async () => {
          if (!deleting) return;
          setDeleteError(null);
          try {
            await remove.mutateAsync(deleting);
          } catch (err) {
            setDeleteError(err);
            throw err;
          }
        }}
      />
    </>
  );
}

type ProviderEndpointProps = { provider: GatewayProvider };

/** 自有类型显示上游供应商与地址（空为官方地址）；外部连接显示推理地址与是否有管理连接。 */
function ProviderEndpoint({ provider }: ProviderEndpointProps) {
  const { t } = useTranslation("modelGateway");
  if (provider.provider_kind === "native") {
    return (
      <div className="flex flex-col">
        <span>
          {provider.upstream_provider ? t(`upstreams.${provider.upstream_provider}`) : "—"}
        </span>
        <span className="font-mono text-muted-foreground">
          {provider.upstream_base_url || t("providers.officialUrl")}
        </span>
      </div>
    );
  }
  return (
    <div className="flex flex-col">
      <span className="font-mono">{provider.inference_base_url}</span>
      <span className="text-muted-foreground">
        {provider.management_base_url ? t("providers.hasManagement") : t("providers.noManagement")}
      </span>
    </div>
  );
}
