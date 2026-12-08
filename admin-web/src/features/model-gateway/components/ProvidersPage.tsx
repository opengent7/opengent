import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { CableIcon, PlusIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { type GatewayProvider, gatewayProvidersPageQuery } from "~/features/model-gateway/api";
import { ConnectionTestButton } from "~/features/model-gateway/components/ConnectionTestButton";
import { DeleteProviderDialog } from "~/features/model-gateway/components/DeleteProviderDialog";
import type { ExternalPluginKey } from "~/features/model-gateway/components/ExternalConnectorEditor";
import { GatewayDisabledNotice } from "~/features/model-gateway/components/GatewayDisabledNotice";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { PluginsDrawerButton } from "~/features/model-gateway/components/PluginsDrawer";
import {
  type ProviderEditorDuplicate,
  ProviderEditorSheet,
} from "~/features/model-gateway/components/ProviderEditorSheet";
import { ProviderKindBadge } from "~/features/model-gateway/components/ProviderKindBadge";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useCursorPage } from "~/hooks/useCursorPage";

type ProvidersPageProps = {
  tenant: string;
  cursor?: string;
  pluginsOpen?: boolean;
  onPluginsOpenChange?: (open: boolean) => void;
};

export function ProvidersPage({
  tenant,
  cursor,
  pluginsOpen,
  onPluginsOpenChange,
}: ProvidersPageProps) {
  const { t } = useTranslation("nav");
  const [externalRequest, setExternalRequest] = useState<{
    pluginKey: ExternalPluginKey;
    nonce: number;
  } | null>(null);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("items.modelGateway")}
        description={t("descriptions.modelGateway")}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <PluginsDrawerButton
              tenant={tenant}
              open={pluginsOpen}
              onOpenChange={onPluginsOpenChange}
              onAddConnector={(pluginKey) => setExternalRequest({ pluginKey, nonce: Date.now() })}
            />
            <GatewaySettingsButton tenant={tenant} focusSection="runtime" />
          </div>
        }
      />
      <ModelGatewayGate>
        <GatewayDisabledNotice tenant={tenant} />
        <ProvidersTable
          tenant={tenant}
          cursor={cursor}
          externalRequest={externalRequest}
          onClearExternalRequest={() => setExternalRequest(null)}
        />
      </ModelGatewayGate>
    </div>
  );
}

function ProvidersTable({
  tenant,
  cursor,
  externalRequest,
  onClearExternalRequest,
}: ProvidersPageProps & {
  externalRequest: { pluginKey: ExternalPluginKey; nonce: number } | null;
  onClearExternalRequest: () => void;
}) {
  const { t } = useTranslation(["modelGateway", "common", "config"]);
  const navigate = useNavigate();
  const setCursor = (c: string | undefined) =>
    void navigate({ to: ".", search: (prev) => ({ ...prev, cursor: c }), replace: true });
  const query = useQuery(gatewayProvidersPageQuery(tenant, cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "gateway_providers", tenant },
  );
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [editing, setEditing] = useState<GatewayProvider | "new" | null>(null);
  const [duplicateTemplate, setDuplicateTemplate] = useState<ProviderEditorDuplicate | null>(null);
  const [deleting, setDeleting] = useState<GatewayProvider | null>(null);
  const activeEditing = externalRequest ? "new" : editing;
  const projectName = (id: string) => projects.data?.find((p) => p.id === id)?.name ?? id;
  const columns: ColumnDef<GatewayProvider>[] = [
    {
      id: "name",
      header: t("modelGateway:providers.fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          {row.original.provider_kind === "native" ? (
            <button
              type="button"
              className="w-fit text-left font-medium hover:underline"
              onClick={() => setEditing(row.original)}
            >
              {row.original.name}
            </button>
          ) : (
            <Link
              to="/t/$tenantSlug/config/model-gateway/$providerId"
              params={{ tenantSlug: tenant, providerId: row.original.id }}
              className="w-fit font-medium hover:underline"
            >
              {row.original.name}
            </Link>
          )}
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
      meta: { className: "w-72 text-right" },
      cell: ({ row }) => (
        <div className="flex justify-end gap-1">
          <ConnectionTestButton provider={row.original} variant="ghost" />
          <Button variant="ghost" size="sm" onClick={() => setEditing(row.original)}>
            {t("common:actions.edit")}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            nativeButton={false}
            render={
              <Link
                to="/t/$tenantSlug/config/model-gateway/$providerId"
                params={{ tenantSlug: tenant, providerId: row.original.id }}
              />
            }
          >
            {t("modelGateway:providers.details")}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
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
          <Button
            size="sm"
            onClick={() => {
              onClearExternalRequest();
              setDuplicateTemplate(null);
              setEditing("new");
            }}
          >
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
      {activeEditing ? (
        <ProviderEditorSheet
          key={
            externalRequest
              ? `ext-${externalRequest.pluginKey}-${externalRequest.nonce}`
              : activeEditing === "new"
                ? `new-${duplicateTemplate?.name ?? ""}`
                : activeEditing.id
          }
          tenant={tenant}
          initial={activeEditing === "new" ? null : activeEditing}
          duplicateFrom={activeEditing === "new" ? duplicateTemplate : null}
          initialMode={externalRequest ? "external" : "native"}
          initialExternalPlugin={externalRequest?.pluginKey}
          defaultAutoPublishRoutes={activeEditing === "new" && !externalRequest}
          onClose={() => {
            setEditing(null);
            setDuplicateTemplate(null);
            onClearExternalRequest();
          }}
          onRequestDelete={(p) => setDeleting(p)}
          onRequestDuplicate={(tpl) => {
            onClearExternalRequest();
            setDuplicateTemplate(tpl);
            setEditing("new");
          }}
          onSaved={(p) => {
            if (activeEditing === "new" && p.provider_kind === "external_connector") {
              void navigate({
                to: "/t/$tenantSlug/config/model-gateway/$providerId",
                params: { tenantSlug: tenant, providerId: p.id },
              });
            }
          }}
        />
      ) : null}
      <DeleteProviderDialog tenant={tenant} provider={deleting} onClose={() => setDeleting(null)} />
    </>
  );
}

type ProviderEndpointProps = { provider: GatewayProvider };

function ProviderEndpoint({ provider }: ProviderEndpointProps) {
  const { t } = useTranslation("modelGateway");
  if (provider.provider_kind === "native") {
    const primaryUrl =
      provider.chat_base_url ||
      provider.responses_base_url ||
      provider.anthropic_base_url ||
      provider.upstream_base_url;
    const protoBadges = [
      provider.chat_base_url ? "OpenAI" : null,
      provider.responses_base_url ? "Responses" : null,
      provider.anthropic_base_url ? "Anthropic" : null,
    ].filter((x): x is string => x !== null);
    return (
      <div className="flex flex-col gap-0.5">
        <div className="flex flex-wrap items-center gap-1">
          <span>
            {provider.upstream_provider ? t(`upstreams.${provider.upstream_provider}`) : "—"}
          </span>
          {protoBadges.map((b) => (
            <Badge key={b} variant="secondary" className="h-4 px-1.5 text-[10px]">
              {b}
            </Badge>
          ))}
        </div>
        <span className="font-mono text-xs text-muted-foreground">
          {primaryUrl || t("providers.officialUrl")}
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
