import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { BotIcon, InfoIcon, PlusIcon } from "~/components/icons";
import { maskSecretLast4 } from "~/lib/format";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { useCan } from "~/features/access/useCan";
import { configKeys, providerSettingsQuery, providersQuery } from "~/features/config/api";
import { AllowedProjectsCell } from "~/features/config/components/AllowedProjectsCell";
import {
  ProviderAutoTestCard,
  ProviderStatus,
} from "~/features/config/components/ProviderAutoTest";
import { ProviderTestButton } from "~/features/config/components/ProviderTestButton";
import { tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

const loadProviderDialog = () =>
  import("~/features/config/components/ProviderDialog").then((m) => ({
    default: m.ProviderDialog,
  }));

type Provider = components["schemas"]["ModelProvider"];
type ProvidersPageProps = { tenant: string };
type ProvidersTableProps = { tenant: string };

export function ProvidersPage({ tenant }: ProvidersPageProps) {
  const { t } = useTranslation(["config", "nav"]);
  const tenantDetail = useQuery(tenantQuery(tenant));
  const providers = useQuery(providersQuery(tenant));
  const canHideAutoTest =
    tenantDetail.isSuccess &&
    providers.isSuccess &&
    (tenantDetail.data.security_policy.instance_model_gateway ?? true) &&
    providers.data.items.length === 0;
  const showAutoTest = !canHideAutoTest;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.modelProviders")}
        actions={
          <Button
            variant="outline"
            size="sm"
            nativeButton={false}
            render={<Link to="/t/$tenantSlug/config/secrets" params={{ tenantSlug: tenant }} />}
          >
            {t("nav:items.secrets")}
          </Button>
        }
      />
      <ProvidersTable tenant={tenant} />
      {showAutoTest ? <ProviderAutoTestCard tenant={tenant} /> : null}
    </div>
  );
}

function ProvidersTable({ tenant }: ProvidersTableProps) {
  const { t } = useTranslation(["config", "common", "visibilitySwitches"]);
  const canGateway = useCan("model_gateway.manage");
  const tenantDetail = useQuery(tenantQuery(tenant));
  const query = useQuery(providersQuery(tenant));
  const hasProjectRestrictions = Boolean(
    query.data?.items.some((p) => p.allowed_project_ids.length > 0),
  );
  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: hasProjectRestrictions });
  const projectsById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const settings = useQuery(providerSettingsQuery(tenant));
  const autoTest = settings.data?.auto_test ?? false;
  const gatewayEnabled = tenantDetail.data?.security_policy.instance_model_gateway ?? true;
  const [editing, setEditing] = useState<Provider | "new" | null>(null);
  const [deleting, setDeleting] = useState<Provider | null>(null);
  const remove = useApiMutation({
    mutationFn: (p: Provider) =>
      api.modelProviders.delete({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: p.id },
      }),
    invalidate: [configKeys.providers(tenant)],
    success: t("config:providers.deleted"),
  });
  const used = (query.data?.items ?? []).map((p) => p.type);
  const columns: ColumnDef<Provider>[] = [
    {
      id: "name",
      header: t("config:providers.fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.name}</span>
          <span className="text-muted-foreground">
            {t(`config:providers.types.${row.original.type}`)}
          </span>
        </div>
      ),
    },
    {
      id: "url",
      header: t("config:providers.fields.baseUrl"),
      meta: { label: t("config:providers.fields.baseUrl") },
      cell: ({ row }) => (
        <span
          className="block max-w-44 truncate font-mono text-muted-foreground"
          title={row.original.base_url || undefined}
        >
          {row.original.base_url || "—"}
        </span>
      ),
    },
    {
      id: "models",
      header: t("config:providers.fields.models"),
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          {row.original.models.map((m) => (
            <Badge key={m.slug} variant="secondary" className="font-mono" title={m.name}>
              {m.slug}
            </Badge>
          ))}
        </div>
      ),
    },
    {
      id: "projects",
      header: t("config:providers.fields.projects"),
      meta: { label: t("config:providers.fields.projects") },
      cell: ({ row }) => (
        <AllowedProjectsCell
          projectIds={row.original.allowed_project_ids}
          projectsById={projectsById}
        />
      ),
    },
    {
      id: "credentialMode",
      header: t("config:providers.fields.credentialMode"),
      meta: { label: t("config:providers.fields.credentialMode") },
      cell: ({ row }) => (
        <Badge variant={row.original.credential_mode === "direct" ? "outline" : "secondary"}>
          {t(`config:providers.credentialModes.${row.original.credential_mode}`)}
        </Badge>
      ),
    },
    ...(autoTest
      ? [
          {
            id: "status",
            header: t("visibilitySwitches:providerTests.column"),
            meta: { label: t("visibilitySwitches:providerTests.column") },
            cell: ({ row }) => <ProviderStatus provider={row.original} />,
          } satisfies ColumnDef<Provider>,
        ]
      : []),
    {
      id: "key",
      header: t("config:providers.fields.apiKey"),
      cell: ({ row }) => (
        <span className="font-mono text-muted-foreground">
          {maskSecretLast4(row.original.api_key_last4)}
        </span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-48 text-right" },
      cell: ({ row }) => (
        <div className="flex justify-end gap-1">
          <ProviderTestButton
            tenant={tenant}
            provider={row.original}
            invalidate={autoTest ? [configKeys.providers(tenant)] : undefined}
          />
          <Button variant="ghost" size="sm" onClick={() => setEditing(row.original)}>
            {t("common:actions.edit")}
          </Button>
          <Button variant="ghost" size="sm" onClick={() => setDeleting(row.original)}>
            {t("common:actions.delete")}
          </Button>
        </div>
      ),
    },
  ];
  return (
    <>
      {gatewayEnabled ? (
        <Alert>
          <InfoIcon />
          <AlertTitle>{t("config:providers.gatewayDefaultBanner.title")}</AlertTitle>
          <AlertDescription className="flex flex-col gap-2">
            <span>{t("config:providers.gatewayDefaultBanner.description")}</span>
            {canGateway ? (
              <div className="flex flex-wrap gap-2">
                <Button
                  variant="outline"
                  size="sm"
                  nativeButton={false}
                  render={
                    <Link
                      to="/t/$tenantSlug/config/model-gateway"
                      params={{ tenantSlug: tenant }}
                    />
                  }
                >
                  {t("config:providers.gatewayDefaultBanner.goGateway")}
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  nativeButton={false}
                  render={
                    <Link to="/t/$tenantSlug/config/route-groups" params={{ tenantSlug: tenant }} />
                  }
                >
                  {t("config:providers.gatewayDefaultBanner.goRouteGroups")}
                </Button>
              </div>
            ) : null}
          </AlertDescription>
        </Alert>
      ) : used.length > 0 && canGateway ? (
        <Alert>
          <InfoIcon />
          <AlertTitle>{t("config:providers.legacyLimitBanner.title")}</AlertTitle>
          <AlertDescription className="flex flex-col gap-2">
            <span>{t("config:providers.legacyLimitBanner.description")}</span>
            <div>
              <Button
                variant="outline"
                size="sm"
                nativeButton={false}
                render={
                  <Link to="/t/$tenantSlug/config/model-gateway" params={{ tenantSlug: tenant }} />
                }
              >
                {t("config:providers.legacyLimitBanner.goGateway")}
              </Button>
            </div>
          </AlertDescription>
        </Alert>
      ) : null}
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(p) => p.id}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <Button
              size="sm"
              disabled={used.length >= 2}
              title={used.length >= 2 ? t("config:providers.singleConnectionLimitHint") : undefined}
              onClick={() => setEditing("new")}
            >
              <PlusIcon data-icon="inline-start" />
              {t("config:providers.create")}
            </Button>
            {used.length >= 2 ? (
              <span className="text-xs text-muted-foreground">
                {t("config:providers.singleConnectionLimitHint")}
              </span>
            ) : null}
          </div>
        }
        empty={{
          icon: BotIcon,
          title: t("config:providers.empty"),
          description: t("config:providers.emptyDescription"),
        }}
      />
      {editing ? (
        <LazyDeferredDialog
          load={loadProviderDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            initial: editing === "new" ? null : editing,
            usedTypes: used,
            onClose: () => setEditing(null),
          }}
        />
      ) : null}
      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setDeleting(null)}
          title={t("config:providers.deleteTitle")}
          description={t("config:providers.deleteDescription", { name: deleting.name })}
          confirmLabel={t("common:actions.delete")}
          destructive
          onConfirm={() => remove.mutateAsync(deleting)}
        />
      ) : null}
    </>
  );
}
