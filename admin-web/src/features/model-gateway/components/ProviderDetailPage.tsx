import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ChevronLeftIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  type GatewayProvider,
  gatewayProviderQuery,
  modelGatewayKeys,
  type UpstreamModel,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { AccountsTable } from "~/features/model-gateway/components/AccountsTable";
import { CatalogDialog } from "~/features/model-gateway/components/CatalogDialog";
import { CatalogTable } from "~/features/model-gateway/components/CatalogTable";
import { ConnectionTestButton } from "~/features/model-gateway/components/ConnectionTestButton";
import { ConnectorCompatNotice } from "~/features/model-gateway/components/ConnectorCompatNotice";
import { ExternalAccountsCard } from "~/features/model-gateway/components/ExternalAccountsCard";
import { ExternalUsageCard } from "~/features/model-gateway/components/ExternalUsageCard";
import { KeyRotationCard } from "~/features/model-gateway/components/KeyRotationCard";
import { ManagementScopeStatus } from "~/features/model-gateway/components/ManagementScopeStatus";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { ModelSyncCard } from "~/features/model-gateway/components/ModelSyncCard";
import { ProviderDialog } from "~/features/model-gateway/components/ProviderDialog";
import { ProviderKindBadge } from "~/features/model-gateway/components/ProviderKindBadge";
import { ReconciliationCard } from "~/features/model-gateway/components/ReconciliationCard";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export const PROVIDER_TABS = ["accounts", "models", "externalAccounts", "reconciliation"] as const;
export type ProviderTab = (typeof PROVIDER_TABS)[number];

type ProviderDetailPageProps = {
  tenant: string;
  providerId: string;
  tab: ProviderTab;
  onTabChange: (tab: ProviderTab) => void;
};

/** 供应商配置 / 外部连接详情：连接信息、账户与模型目录。 */
export function ProviderDetailPage(props: ProviderDetailPageProps) {
  const { t } = useTranslation("nav");
  return (
    <div className="flex flex-col gap-6">
      <Button
        variant="link"
        className="w-fit px-0 text-muted-foreground"
        render={
          <Link to="/t/$tenantSlug/config/model-gateway" params={{ tenantSlug: props.tenant }} />
        }
      >
        <ChevronLeftIcon data-icon="inline-start" />
        {t("items.modelGateway")}
      </Button>
      <ModelGatewayGate>
        <ProviderDetail {...props} />
      </ModelGatewayGate>
    </div>
  );
}

function ProviderDetail({ tenant, providerId, tab, onTabChange }: ProviderDetailPageProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const navigate = useNavigate();
  const query = useQuery(gatewayProviderQuery(tenant, providerId));
  const [editing, setEditing] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [adding, setAdding] = useState<UpstreamModel | null>(null);
  const [deleteError, setDeleteError] = useState<unknown>(null);
  const remove = useApiMutation({
    mutationFn: () => api.modelGateway.deleteProvider({ path: { provider: providerId } }),
    invalidate: [modelGatewayKeys.providers(tenant)],
    success: t("modelGateway:providers.deleted"),
    error: (err) => gatewayErrorMessage(err, "providerDelete"),
    onSuccess: () =>
      navigate({ to: "/t/$tenantSlug/config/model-gateway", params: { tenantSlug: tenant } }),
  });

  if (query.isPending) {
    return (
      <div className="flex flex-col gap-3" aria-busy="true">
        <Skeleton className="h-7 w-48" />
        <Skeleton className="h-24" />
      </div>
    );
  }
  if (query.isError) return <ErrorAlert error={query.error} />;
  const p = query.data;
  const external = p.provider_kind === "external_connector";
  // "外部账号"与"对账"只对外部连接有意义：自有供应商配置回到账户。
  const tabs = PROVIDER_TABS.filter(
    (x) => external || (x !== "externalAccounts" && x !== "reconciliation"),
  );
  const current = tabs.includes(tab) ? tab : "accounts";
  return (
    <>
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="text-xl font-semibold tracking-tight">{p.name}</h1>
          <ProviderKindBadge kind={p.provider_kind} />
          <StatusBadge kind="gatewayProvider" status={p.status} />
          <span className="text-xs text-muted-foreground">
            {t(`modelGateway:plugins.${p.plugin_key}`)}
          </span>
        </div>
        <div className="flex flex-wrap items-center justify-end gap-2">
          <ConnectionTestButton provider={p} showResult />
          <Button variant="outline" size="sm" onClick={() => setEditing(true)}>
            {t("common:actions.edit")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              setDeleteError(null);
              setDeleting(true);
            }}
          >
            {t("common:actions.delete")}
          </Button>
        </div>
      </div>
      <ConnectorCompatNotice tenant={tenant} pluginKey={p.plugin_key} />
      <ProviderInfo tenant={tenant} provider={p} />
      {external ? <KeyRotationCard tenant={tenant} provider={p} /> : null}
      <ModelSyncCard tenant={tenant} provider={p} onAdd={setAdding} />
      {external ? <ExternalUsageCard tenant={tenant} provider={p} /> : null}
      <Tabs value={current} onValueChange={(v) => onTabChange(v as ProviderTab)}>
        <TabsList>
          {tabs.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`modelGateway:providerTabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="accounts" className="pt-4">
          <AccountsTable tenant={tenant} provider={p} />
        </TabsContent>
        <TabsContent value="models" className="pt-4">
          <CatalogTable tenant={tenant} provider={p} />
        </TabsContent>
        {external ? (
          <TabsContent value="externalAccounts" className="pt-4">
            <ExternalAccountsCard tenant={tenant} provider={p} />
          </TabsContent>
        ) : null}
        {external ? (
          <TabsContent value="reconciliation" className="pt-4">
            <ReconciliationCard tenant={tenant} provider={p} />
          </TabsContent>
        ) : null}
      </Tabs>
      {editing ? (
        <ProviderDialog tenant={tenant} initial={p} onClose={() => setEditing(false)} />
      ) : null}
      {adding ? (
        <CatalogDialog
          key={adding.id}
          tenant={tenant}
          provider={p}
          initial={null}
          prefill={adding}
          onClose={() => setAdding(null)}
        />
      ) : null}
      <ConfirmDialog
        open={deleting}
        onOpenChange={setDeleting}
        title={t("modelGateway:providers.deleteTitle")}
        description={t("modelGateway:providers.deleteDescription", { name: p.name })}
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
        typeToConfirm={p.name}
        onConfirm={async () => {
          setDeleteError(null);
          try {
            await remove.mutateAsync();
          } catch (err) {
            setDeleteError(err);
            throw err;
          }
        }}
      />
    </>
  );
}

type ProviderInfoProps = { tenant: string; provider: GatewayProvider };

function ProviderInfo({ tenant, provider: p }: ProviderInfoProps) {
  const { t } = useTranslation(["modelGateway", "config"]);
  const projects = useQuery(tenantProjectsQuery(tenant));
  const projectNames =
    p.allowed_project_ids.length === 0
      ? t("config:allProjects")
      : p.allowed_project_ids
          .map((id) => projects.data?.find((x) => x.id === id)?.name ?? id)
          .join(t("modelGateway:listSeparator"));
  const rows: [string, ReactNode][] =
    p.provider_kind === "native"
      ? [
          [
            t("modelGateway:providers.fields.upstream"),
            p.upstream_provider ? t(`modelGateway:upstreams.${p.upstream_provider}`) : "—",
          ],
          [
            t("modelGateway:providers.fields.upstreamUrl"),
            <span key="url" className="font-mono">
              {p.upstream_base_url || t("modelGateway:providers.officialUrl")}
            </span>,
          ],
        ]
      : [
          [
            t("modelGateway:providers.fields.inferenceUrl"),
            <span key="url" className="font-mono">
              {p.inference_base_url}
            </span>,
          ],
          [
            t("modelGateway:providers.fields.conversion"),
            t(`modelGateway:conversion.${p.conversion}`),
          ],
          [
            t("modelGateway:providers.fields.inferenceKey"),
            <span key="key" className="font-mono">
              ••••{p.inference_key_last4}
            </span>,
          ],
          [
            t("modelGateway:providers.fields.managementUrl"),
            p.management_base_url ? (
              <span key="murl" className="font-mono">
                {p.management_base_url} · ••••{p.management_key_last4}
              </span>
            ) : (
              t("modelGateway:providers.noManagement")
            ),
          ],
          [
            t("modelGateway:providers.fields.managementScope"),
            <ManagementScopeStatus key="mscope" tenant={tenant} provider={p} />,
          ],
          [t("modelGateway:providers.fields.scopeRef"), p.external_scope_ref || "—"],
          [t("modelGateway:providers.fields.backendVersion"), p.backend_version || "—"],
        ];
  rows.push([t("modelGateway:providers.fields.projects"), projectNames]);
  return (
    <Card>
      <CardContent>
        <dl className="grid grid-cols-1 gap-x-6 gap-y-3 text-sm sm:grid-cols-[max-content_1fr]">
          {rows.map(([label, value]) => (
            <div key={label} className="contents">
              <dt className="text-muted-foreground">{label}</dt>
              <dd className="min-w-0 break-all">{value}</dd>
            </div>
          ))}
        </dl>
      </CardContent>
    </Card>
  );
}
