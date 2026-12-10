import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ChevronLeftIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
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
import { AccountsTable } from "~/features/model-gateway/components/AccountsTable";
import { CatalogDialog } from "~/features/model-gateway/components/CatalogDialog";
import { CatalogTable } from "~/features/model-gateway/components/CatalogTable";
import { ConnectionTestButton } from "~/features/model-gateway/components/ConnectionTestButton";
import { ConnectorCompatNotice } from "~/features/model-gateway/components/ConnectorCompatNotice";
import { DeleteProviderDialog } from "~/features/model-gateway/components/DeleteProviderDialog";
import { ExternalAccountsCard } from "~/features/model-gateway/components/ExternalAccountsCard";
import { ExternalUsageCard } from "~/features/model-gateway/components/ExternalUsageCard";
import { KeyRotationCard } from "~/features/model-gateway/components/KeyRotationCard";
import { ManagementScopeStatus } from "~/features/model-gateway/components/ManagementScopeStatus";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { ModelSyncCard } from "~/features/model-gateway/components/ModelSyncCard";
import {
  type ProviderEditorDuplicate,
  ProviderEditorSheet,
} from "~/features/model-gateway/components/ProviderEditorSheet";
import { ProviderKindBadge } from "~/features/model-gateway/components/ProviderKindBadge";
import { BackendCostSyncCard } from "~/features/model-gateway/components/BackendCostSyncCard";
import { ReconciliationCard } from "~/features/model-gateway/components/ReconciliationCard";
import { SINGLE_ACCOUNT_PLUGINS } from "~/features/model-gateway/components/SingleUpstreamAccountField";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { PROVIDER_TABS, type ProviderTab } from "~/features/model-gateway/search";

type ProviderDetailPageProps = {
  tenant: string;
  providerId: string;
  tab?: ProviderTab;
  onTabChange: (tab: ProviderTab) => void;
};

export function ProviderDetailPage(props: ProviderDetailPageProps) {
  const { t } = useTranslation("nav");
  return (
    <div className="flex flex-col gap-6">
      <Button
        variant="link"
        className="h-7 w-fit px-0 text-muted-foreground hover:text-foreground hover:no-underline"
        nativeButton={false}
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
  const [duplicateTemplate, setDuplicateTemplate] = useState<ProviderEditorDuplicate | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [adding, setAdding] = useState<UpstreamModel | null>(null);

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
  const hasManagement = external && Boolean(p.management_base_url);
  const tabs = PROVIDER_TABS.filter((x) => {
    if (external) return hasManagement ? x !== "accounts" : x === "models";
    return x === "accounts" || x === "models";
  });
  const defaultTab: ProviderTab = external ? "models" : "accounts";
  const current: ProviderTab = tab && tabs.includes(tab) ? tab : defaultTab;
  return (
    <>
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="text-2xl font-semibold tracking-tight">{p.name}</h1>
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
          <Button variant="outline" size="sm" onClick={() => setDeleting(true)}>
            {t("common:actions.delete")}
          </Button>
        </div>
      </div>
      <ConnectorCompatNotice tenant={tenant} pluginKey={p.plugin_key} />
      <ProviderInfo tenant={tenant} provider={p} />
      <ModelSyncCard tenant={tenant} provider={p} onAdd={setAdding} />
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
            <AccountsTable tenant={tenant} provider={p} />
          </TabsContent>
        ) : null}
        <TabsContent value="models" className="pt-4">
          <CatalogTable tenant={tenant} provider={p} />
        </TabsContent>
        {hasManagement ? (
          <TabsContent value="externalAccounts" className="flex flex-col gap-4 pt-4">
            <KeyRotationCard tenant={tenant} provider={p} />
            <ExternalAccountsCard tenant={tenant} provider={p} />
          </TabsContent>
        ) : null}
        {hasManagement ? (
          <TabsContent value="externalUsage" className="pt-4">
            <ExternalUsageCard tenant={tenant} provider={p} />
          </TabsContent>
        ) : null}
        {hasManagement ? (
          <TabsContent value="reconciliation" className="flex flex-col gap-4 pt-4">
            <ReconciliationCard tenant={tenant} provider={p} />
            <BackendCostSyncCard tenant={tenant} provider={p} />
          </TabsContent>
        ) : null}
      </Tabs>
      {editing ? (
        <ProviderEditorSheet
          tenant={tenant}
          initial={p}
          onClose={() => setEditing(false)}
          onRequestDelete={() => setDeleting(true)}
          onRequestDuplicate={(tpl) => {
            setEditing(false);
            setDuplicateTemplate(tpl);
          }}
        />
      ) : null}
      {duplicateTemplate ? (
        <ProviderEditorSheet
          tenant={tenant}
          initial={null}
          duplicateFrom={duplicateTemplate}
          onClose={() => setDuplicateTemplate(null)}
          onSaved={(created) =>
            navigate({
              to: "/t/$tenantSlug/config/model-gateway/$providerId",
              params: { tenantSlug: tenant, providerId: created.id },
            })
          }
        />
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
          ...(p.chat_base_url
            ? ([
                [
                  t("modelGateway:providerEditor.chatUrlLabel"),
                  <span key="chat" className="font-mono">
                    {p.chat_base_url}
                  </span>,
                ],
              ] satisfies [string, ReactNode][])
            : []),
          ...(p.responses_base_url
            ? ([
                [
                  t("modelGateway:providerEditor.responsesUrlLabel"),
                  <span key="resp" className="font-mono">
                    {p.responses_base_url}
                  </span>,
                ],
              ] satisfies [string, ReactNode][])
            : []),
          ...(p.anthropic_base_url
            ? ([
                [
                  t("modelGateway:providerEditor.anthropicUrlLabel"),
                  <span key="anth" className="font-mono">
                    {p.anthropic_base_url}
                  </span>,
                ],
              ] satisfies [string, ReactNode][])
            : []),
          ...(p.gemini_base_url
            ? ([
                [
                  t("modelGateway:providerEditor.geminiUrlLabel"),
                  <span key="gemini" className="font-mono">
                    {p.gemini_base_url}
                  </span>,
                ],
              ] satisfies [string, ReactNode][])
            : []),
          ...(!p.chat_base_url &&
          !p.responses_base_url &&
          !p.anthropic_base_url &&
          !p.gemini_base_url
            ? ([
                [
                  t("modelGateway:providers.fields.upstreamUrl"),
                  <span key="url" className="font-mono">
                    {p.upstream_base_url || t("modelGateway:providers.officialUrl")}
                  </span>,
                ],
              ] satisfies [string, ReactNode][])
            : []),
          ...(p.models_url
            ? ([
                [
                  t("modelGateway:providerEditor.modelsUrlLabel"),
                  <span key="models-url" className="font-mono">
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
