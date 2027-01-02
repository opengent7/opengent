import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { BackLink } from "~/components/BackLink";
import { maskSecretLast4 } from "~/lib/format";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  type GatewayProvider,
  gatewayProviderQuery,
  type UpstreamModel,
} from "~/features/model-gateway/api";
import { ConnectionTestButton } from "~/features/model-gateway/components/ConnectionTestButton";
import { ConnectorCompatNotice } from "~/features/model-gateway/components/ConnectorCompatNotice";
import { DeleteProviderDialog } from "~/features/model-gateway/components/DeleteProviderDialog";
import { ManagementScopeStatus } from "~/features/model-gateway/components/ManagementScopeStatus";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import type { ProviderEditorDuplicate } from "~/features/model-gateway/components/ProviderEditorSheet";
import { ProviderKindBadge } from "~/features/model-gateway/components/ProviderKindBadge";
import { SINGLE_ACCOUNT_PLUGINS } from "~/features/model-gateway/components/SingleUpstreamAccountField";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { PROVIDER_TABS, type ProviderTab } from "~/features/model-gateway/search";

const loadProviderEditorSheet = () =>
  import("~/features/model-gateway/components/ProviderEditorSheet").then((m) => ({
    default: m.ProviderEditorSheet,
  }));

const loadCatalogDialog = () =>
  import("~/features/model-gateway/components/CatalogDialog").then((m) => ({
    default: m.CatalogDialog,
  }));

const loadAccountsTable = () =>
  import("~/features/model-gateway/components/AccountsTable").then((m) => ({
    default: m.AccountsTable,
  }));

const loadModelsTab = () =>
  Promise.all([
    import("~/features/model-gateway/components/ModelSyncCard"),
    import("~/features/model-gateway/components/CatalogTable"),
  ]).then(([syncMod, catalogMod]) => ({
    default: function ProviderModelsTab({
      tenant,
      provider,
      onAdd,
    }: {
      tenant: string;
      provider: GatewayProvider;
      onAdd: (model: UpstreamModel) => void;
    }) {
      return (
        <>
          {provider.fetch_models !== false ? (
            <syncMod.ModelSyncCard tenant={tenant} provider={provider} onAdd={onAdd} />
          ) : null}
          <catalogMod.CatalogTable tenant={tenant} provider={provider} />
        </>
      );
    },
  }));

const loadExternalAccountsTab = () =>
  Promise.all([
    import("~/features/model-gateway/components/KeyRotationCard"),
    import("~/features/model-gateway/components/ExternalAccountsCard"),
  ]).then(([rotationMod, accountsMod]) => ({
    default: function ProviderExternalAccountsTab({
      tenant,
      provider,
    }: {
      tenant: string;
      provider: GatewayProvider;
    }) {
      return (
        <>
          <rotationMod.KeyRotationCard tenant={tenant} provider={provider} />
          <accountsMod.ExternalAccountsCard tenant={tenant} provider={provider} />
        </>
      );
    },
  }));

const loadExternalUsageCard = () =>
  import("~/features/model-gateway/components/ExternalUsageCard").then((m) => ({
    default: m.ExternalUsageCard,
  }));

const loadReconciliationCard = () =>
  import("~/features/model-gateway/components/ReconciliationCard").then((m) => ({
    default: m.ReconciliationCard,
  }));

type ProviderDetailPageProps = {
  tenant: string;
  providerId: string;
  tab?: ProviderTab;
  onTabChange: (tab: ProviderTab) => void;
};

export function ProviderDetailPage(props: ProviderDetailPageProps) {
  const { t } = useTranslation("nav");
  const back = (
    <BackLink to="/t/$tenantSlug/config/model-gateway" params={{ tenantSlug: props.tenant }}>
      {t("items.modelGateway")}
    </BackLink>
  );
  return (
    <div className="flex flex-col gap-6">
      <ModelGatewayGate>
        <ProviderDetail {...props} back={back} />
      </ModelGatewayGate>
    </div>
  );
}

function ProviderDetail({
  tenant,
  providerId,
  tab,
  onTabChange,
  back,
}: ProviderDetailPageProps & { back: ReactNode }) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const navigate = useNavigate();
  const query = useQuery(gatewayProviderQuery(tenant, providerId));
  const [editing, setEditing] = useState(false);
  const [duplicateTemplate, setDuplicateTemplate] = useState<ProviderEditorDuplicate | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [adding, setAdding] = useState<UpstreamModel | null>(null);

  if (query.isPending) {
    return (
      <div className="flex flex-col gap-3" aria-busy="true">
        {back}
        <Skeleton className="h-7 w-48" />
        <Skeleton className="h-24" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <>
        {back}
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      </>
    );
  }
  const p = query.data;
  const external = p.provider_kind === "external_connector";
  const tabs = PROVIDER_TABS.filter((x) => {
    if (external) return x !== "accounts";
    return x === "accounts" || x === "models";
  });
  const defaultTab: ProviderTab = external ? "models" : "accounts";
  const current: ProviderTab = tab && tabs.includes(tab) ? tab : defaultTab;
  return (
    <>
      <div className="flex flex-col gap-2">
        {back}
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="flex flex-wrap items-center gap-3">
            <h1 className="text-xl font-medium tracking-tight">{p.name}</h1>
            <ProviderKindBadge kind={p.provider_kind} />
            <StatusBadge kind="gatewayProvider" status={p.status} />
            <span className="text-xs text-muted-foreground">
              {t(`modelGateway:plugins.${p.plugin_key}`)}
            </span>
          </div>
          <div className="flex flex-wrap items-center justify-end gap-2">
            <ConnectionTestButton tenant={tenant} provider={p} showResult />
            <Button variant="outline" size="sm" onClick={() => setEditing(true)}>
              {t("common:actions.edit")}
            </Button>
            <Button variant="outline" size="sm" onClick={() => setDeleting(true)}>
              {t("common:actions.delete")}
            </Button>
          </div>
        </div>
      </div>
      <ConnectorCompatNotice tenant={tenant} pluginKey={p.plugin_key} />
      <ProviderInfo tenant={tenant} provider={p} />
      <Tabs value={current} onValueChange={(v) => onTabChange(v as ProviderTab)}>
        <TabsList variant="line">
          {tabs.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`modelGateway:providerTabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        {!external ? (
          <TabsContent value="accounts" className="pt-4">
            {current === "accounts" ? (
              <LazyPanelBoundary
                load={loadAccountsTable}
                componentProps={{ tenant, provider: p }}
              />
            ) : null}
          </TabsContent>
        ) : null}
        <TabsContent value="models" className="flex flex-col gap-4 pt-4">
          {current === "models" ? (
            <LazyPanelBoundary
              load={loadModelsTab}
              componentProps={{ tenant, provider: p, onAdd: setAdding }}
            />
          ) : null}
        </TabsContent>
        {external ? (
          <TabsContent value="externalAccounts" className="flex flex-col gap-4 pt-4">
            {current === "externalAccounts" ? (
              <LazyPanelBoundary
                load={loadExternalAccountsTab}
                componentProps={{ tenant, provider: p }}
              />
            ) : null}
          </TabsContent>
        ) : null}
        {external ? (
          <TabsContent value="externalUsage" className="pt-4">
            {current === "externalUsage" ? (
              <LazyPanelBoundary
                load={loadExternalUsageCard}
                componentProps={{ tenant, provider: p }}
              />
            ) : null}
          </TabsContent>
        ) : null}
        {external ? (
          <TabsContent value="reconciliation" className="flex flex-col gap-4 pt-4">
            {current === "reconciliation" ? (
              <LazyPanelBoundary
                load={loadReconciliationCard}
                componentProps={{ tenant, provider: p }}
              />
            ) : null}
          </TabsContent>
        ) : null}
      </Tabs>
      {editing ? (
        <LazyDialogBoundary
          load={loadProviderEditorSheet}
          onClose={() => setEditing(false)}
          componentProps={{
            tenant,
            initial: p,
            defaultAutoPublishRoutes: true,
            onClose: () => setEditing(false),
            onRequestDelete: () => setDeleting(true),
            onRequestDuplicate: (tpl) => {
              setEditing(false);
              setDuplicateTemplate(tpl);
            },
          }}
        />
      ) : null}
      {duplicateTemplate ? (
        <LazyDialogBoundary
          load={loadProviderEditorSheet}
          onClose={() => setDuplicateTemplate(null)}
          componentProps={{
            tenant,
            initial: null,
            duplicateFrom: duplicateTemplate,
            defaultAutoPublishRoutes: true,
            onClose: () => setDuplicateTemplate(null),
            onSaved: (created) =>
              navigate({
                to: "/t/$tenantSlug/config/model-gateway/$providerId",
                params: { tenantSlug: tenant, providerId: created.id },
              }),
          }}
        />
      ) : null}
      {adding ? (
        <LazyDialogBoundary
          key={adding.id}
          load={loadCatalogDialog}
          onClose={() => setAdding(null)}
          componentProps={{
            tenant,
            provider: p,
            initial: null,
            prefill: adding,
            onClose: () => setAdding(null),
          }}
        />
      ) : null}
      <DeleteProviderDialog
        tenant={tenant}
        provider={deleting ? p : null}
        onClose={() => setDeleting(false)}
        onDeleted={() =>
          navigate({ to: "/t/$tenantSlug/config/model-gateway", params: { tenantSlug: tenant } })
        }
      />
    </>
  );
}

type ProviderInfoProps = { tenant: string; provider: GatewayProvider };

function ProviderInfo({ tenant, provider: p }: ProviderInfoProps) {
  const { t } = useTranslation(["modelGateway", "config", "gatewaySwitches"]);
  const hasAllowedProjects = (p?.allowed_project_ids?.length ?? 0) > 0;
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: Boolean(tenant) && hasAllowedProjects,
  });
  const projectNameById = new Map((projects.data ?? []).map((x) => [x.id, x.name]));
  const projectNames = !hasAllowedProjects
    ? t("config:allProjects")
    : p.allowed_project_ids
        .map((id) => projectNameById.get(id) ?? id)
        .join(t("modelGateway:listSeparator"));
  const protoUrlRows: readonly [string, string, string | undefined][] = [
    ["chat", t("modelGateway:providerEditor.chatUrlLabel"), p.chat_base_url],
    ["responses", t("modelGateway:providerEditor.responsesUrlLabel"), p.responses_base_url],
    ["anthropic", t("modelGateway:providerEditor.anthropicUrlLabel"), p.anthropic_base_url],
    ["gemini", t("modelGateway:providerEditor.geminiUrlLabel"), p.gemini_base_url],
  ];
  const configuredProtoUrlRows: [string, ReactNode][] = protoUrlRows
    .filter((entry): entry is [string, string, string] => Boolean(entry[2]))
    .map(([key, label, url]) => [
      label,
      <span key={key} className="font-mono break-all">
        {url}
      </span>,
    ]);
  const rows: [string, ReactNode][] =
    p.provider_kind === "native"
      ? [
          [
            t("modelGateway:providers.fields.upstream"),
            p.upstream_provider ? t(`modelGateway:upstreams.${p.upstream_provider}`) : "—",
          ],
          ...configuredProtoUrlRows,
          ...(configuredProtoUrlRows.length === 0
            ? ([
                [
                  t("modelGateway:providers.fields.upstreamUrl"),
                  <span key="url" className="font-mono break-all">
                    {p.upstream_base_url || t("modelGateway:providers.officialUrl")}
                  </span>,
                ],
              ] satisfies [string, ReactNode][])
            : []),
          ...(p.models_url
            ? ([
                [
                  t("modelGateway:providerEditor.modelsUrlLabel"),
                  <span key="models-url" className="font-mono break-all">
                    {p.models_url}
                  </span>,
                ],
              ] satisfies [string, ReactNode][])
            : []),
          ...(p.base_api
            ? ([
                [
                  t("modelGateway:providers.fields.baseApi"),
                  t(`modelGateway:protocols.${p.base_api}` as never),
                ],
              ] satisfies [string, ReactNode][])
            : []),
          [
            t("modelGateway:providerEditor.fetchModelsToggle"),
            p.fetch_models
              ? t("modelGateway:providers.enabledYes")
              : t("modelGateway:providers.enabledNo"),
          ],
          ...(p.auth_header
            ? ([
                [
                  t("modelGateway:authHeader.label"),
                  t(`modelGateway:authHeader.${p.auth_header}` as never),
                ],
              ] satisfies [string, ReactNode][])
            : []),
        ]
      : [
          [
            t("modelGateway:providers.fields.inferenceUrl"),
            <span key="url" className="font-mono break-all">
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
              {maskSecretLast4(p.inference_key_last4)}
            </span>,
          ],
          [
            t("modelGateway:providers.fields.managementUrl"),
            p.management_base_url ? (
              <span key="murl" className="font-mono break-all">
                {p.management_base_url} / {maskSecretLast4(p.management_key_last4)}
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
          ...(SINGLE_ACCOUNT_PLUGINS.includes(p.plugin_key)
            ? ([
                [
                  t("gatewaySwitches:connection.singleAccount"),
                  p.single_upstream_account
                    ? t("gatewaySwitches:connection.singleAccountOn")
                    : t("gatewaySwitches:connection.singleAccountOff"),
                ],
              ] satisfies [string, ReactNode][])
            : []),
        ];
  rows.push([
    t("gatewaySwitches:connection.effortRounding"),
    t(`gatewaySwitches:connection.${p.effort_rounding ?? "inherit"}` as never),
  ]);
  rows.push([
    t("modelGateway:providerEditor.priceRateLabel"),
    p.count_free ? t("modelGateway:providers.countFreeActive") : `${p.price_rate ?? 1}×`,
  ]);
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
