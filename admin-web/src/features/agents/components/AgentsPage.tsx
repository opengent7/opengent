import type { components } from "@opengent/sdk";
import { useQueries, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BotIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  agentVersionsQuery,
  agentsQuery,
  providerRequestsQuery,
  tenantAgentKeys,
  tenantAgentsQuery,
  tenantProviderKeys,
} from "~/features/agents/api";
import { AgentPackagePolicyCard } from "~/features/agents/components/AgentPackagePolicyCard";
import { ProviderRequestsSection } from "~/features/agents/components/ProviderRequestsSection";
import { TenantPersonalLoginCard } from "~/features/agents/components/TenantPersonalLoginCard";
import { TenantProvidersSection } from "~/features/agents/components/TenantProvidersSection";
import { describePackages, pinnableVersions, tenantAgentHint } from "~/features/agents/packages";
import { AGENT_TABS, type AgentTab } from "~/features/agents/search";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Version = components["schemas"]["AgentVersion"];
type Agent = components["schemas"]["AgentDefinition"];
type TenantAgent = components["schemas"]["TenantAgent"];
type AgentsPageProps = {
  tenant: string;
  tab?: AgentTab;
  onTabChange?: (tab: AgentTab) => void;
};
type AgentCardProps = {
  tenant: string;
  agent: Agent;
  setting?: TenantAgent;
  settingPending: boolean;
  versions?: Version[];
  pending: boolean;
  error: unknown;
};
type TenantAgentControlsProps = {
  tenant: string;
  agent: Agent;
  setting: TenantAgent;
  versions?: Version[];
};

/** 跟随 stable 通道的选项值（不是合法版本号，不会与版本冲突）。 */
const FOLLOW_STABLE = " stable";

export function AgentsPage({ tenant, tab, onTabChange }: AgentsPageProps) {
  const { t } = useTranslation(["agents", "nav"]);
  const [localTab, setLocalTab] = useState<AgentTab>("policy");
  const activeTab = tab ?? localTab;
  const setTab = (next: AgentTab) => {
    setLocalTab(next);
    onTabChange?.(next);
  };
  const pendingRequests = useQuery(providerRequestsQuery(tenant, "pending"));
  const pendingCount = pendingRequests.data?.items.length ?? 0;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.agents")} description={t("nav:descriptions.agents")} />
      <Tabs value={activeTab} onValueChange={(v) => setTab(v as AgentTab)}>
        <TabsList variant="line">
          {AGENT_TABS.map((x) => (
            <TabsTrigger key={x} value={x} className="gap-1.5">
              <span>{t(`agents:tabs.${x}`)}</span>
              {x === "requests" && pendingCount > 0 ? (
                <Badge variant="secondary" className="h-4 px-1.5 text-[10px] tabular-nums">
                  {pendingCount}
                </Badge>
              ) : null}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="policy" className="flex flex-col gap-6 pt-4">
          <TenantProvidersSection tenant={tenant} />
          <TenantPersonalLoginCard tenant={tenant} />
        </TabsContent>
        <TabsContent value="requests" className="flex flex-col gap-6 pt-4">
          <ProviderRequestsSection tenant={tenant} />
        </TabsContent>
        <TabsContent value="versions" className="flex flex-col gap-6 pt-4">
          <AgentCatalogVersionsSection tenant={tenant} />
        </TabsContent>
      </Tabs>
    </div>
  );
}

function AgentCatalogVersionsSection({ tenant }: { tenant: string }) {
  const { t } = useTranslation("agents");
  const agents = useQuery(agentsQuery());
  const settings = useQuery(tenantAgentsQuery(tenant));
  const list = (agents.data?.items ?? []) as Agent[];
  const versions = useQueries({
    queries: list.map((a) => agentVersionsQuery(a.key)),
  });
  const byKey = new Map(
    ((settings.data?.items ?? []) as TenantAgent[]).map((s) => [s.agent_key, s]),
  );
  return (
    <section className="flex flex-col gap-4" aria-labelledby="agent-catalog-section-heading">
      <div className="flex flex-col gap-1">
        <h2 id="agent-catalog-section-heading" className="text-lg font-semibold tracking-tight">
          {t("catalogSection.title")}
        </h2>
        <p className="text-sm text-muted-foreground">{t("catalogSection.description")}</p>
      </div>
      <AgentPackagePolicyCard tenant={tenant} />
      {settings.isError ? <ErrorAlert error={settings.error} /> : null}
      {agents.isPending ? (
        <Skeleton className="h-48" />
      ) : agents.isError ? (
        <ErrorAlert error={agents.error} />
      ) : list.length === 0 ? (
        <p className="text-xs text-muted-foreground">{t("empty")}</p>
      ) : (
        list.map((a, i) => (
          <AgentCard
            key={a.key}
            tenant={tenant}
            agent={a}
            setting={byKey.get(a.key)}
            settingPending={settings.isPending}
            versions={versions[i]?.data?.items as Version[] | undefined}
            pending={versions[i]?.isPending ?? true}
            error={versions[i]?.error}
          />
        ))
      )}
    </section>
  );
}

function AgentCard({
  tenant,
  agent,
  setting,
  settingPending,
  versions,
  pending,
  error,
}: AgentCardProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation("agents");
  const acp = agent.kind === "acp";
  const recommended = (ch: "stable" | "beta") =>
    versions?.find((v) => v.status === "published" && v.channel === ch)?.version;
  const columns: ColumnDef<Version>[] = [
    {
      id: "version",
      header: t("fields.version"),
      cell: ({ row }) => <span className="font-mono font-medium">{row.original.version}</span>,
    },
    {
      id: "status",
      header: t("fields.status"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <Badge
            variant={
              row.original.status === "blocked"
                ? "destructive"
                : row.original.status === "published"
                  ? "default"
                  : "secondary"
            }
          >
            {t(`statuses.${row.original.status}`)}
          </Badge>
          {row.original.blocked_reason ? (
            <span className="text-muted-foreground">{row.original.blocked_reason}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "channel",
      header: t("fields.channel"),
      cell: ({ row }) => (row.original.channel ? t(`channels.${row.original.channel}`) : "—"),
    },
    acp
      ? {
          id: "packages",
          header: t("fields.packages"),
          cell: ({ row }) => (
            <span className="font-mono text-muted-foreground">
              {describePackages(row.original.packages) ?? "—"}
            </span>
          ),
        }
      : {
          id: "runtime",
          header: t("fields.runtime"),
          cell: ({ row }) => (
            <span className="font-mono text-muted-foreground">
              {row.original.compatible_runtime || "—"}
            </span>
          ),
        },
    {
      id: "released",
      header: t("fields.released"),
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.released_at ? formatDate(row.original.released_at) : "—"}
        </span>
      ),
    },
  ];
  return (
    <Card>
      <CardHeader className="flex flex-row items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <CardTitle className="flex items-center gap-2">
            {agent.display_name}
            {acp ? <Badge variant="outline">{t("kinds.acp")}</Badge> : null}
          </CardTitle>
          <CardDescription>
            {acp && setting
              ? t("tenant.effective", { version: setting.effective_version ?? "—" })
              : t("recommended", {
                  stable: recommended("stable") ?? "—",
                  beta: recommended("beta") ?? "—",
                })}
          </CardDescription>
        </div>
        {settingPending ? (
          <Skeleton className="h-8 w-64" />
        ) : setting ? (
          acp ? (
            <TenantAgentControls
              tenant={tenant}
              agent={agent}
              setting={setting}
              versions={versions}
            />
          ) : (
            <BuiltinAgentControls
              tenant={tenant}
              agent={agent}
              setting={setting}
              versions={versions}
            />
          )
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {acp && setting ? <TenantAgentHintAlert setting={setting} /> : null}
        {!acp && setting ? (
          <p className="text-xs text-muted-foreground">
            {t("tenant.builtinHint", { version: setting.effective_version ?? "—" })}
          </p>
        ) : null}
        <DataTable
          columns={columns}
          data={versions}
          isPending={pending}
          error={error}
          getRowId={(v) => v.id}
          empty={{ icon: BotIcon, title: t("noVersions") }}
        />
      </CardContent>
    </Card>
  );
}

function TenantAgentControls({ tenant, agent, setting, versions }: TenantAgentControlsProps) {
  const { t } = useTranslation("agents");
  const update = useApiMutation({
    mutationFn: (body: components["schemas"]["UpdateTenantAgentRequest"]) =>
      api.agents.updateTenant({ path: { agent: agent.key }, body }),
    invalidate: [tenantAgentKeys.all(tenant), tenantProviderKeys.all(tenant)],
    success: t("tenant.saved"),
  });
  const options = [
    { value: FOLLOW_STABLE, label: t("tenant.followStable") },
    ...pinnableVersions(versions).map((v) => ({
      value: v.version,
      label: v.channel ? `${v.version} (${t(`channels.${v.channel}`)})` : v.version,
    })),
  ];
  // 固定的版本被拉黑或弃用后不在可选列表中，仍显示当前值，避免误以为已跟随 stable。
  if (setting.pinned_version && !options.some((o) => o.value === setting.pinned_version)) {
    options.push({ value: setting.pinned_version, label: setting.pinned_version });
  }
  const id = `tenant-agent-${agent.key}`;
  return (
    <div className="flex items-center gap-4">
      <OptionSelect
        label={t("tenant.version")}
        className="w-48"
        value={setting.pinned_version ?? FOLLOW_STABLE}
        options={options}
        disabled={update.isPending}
        onChange={(v) => update.mutate({ pinned_version: v === FOLLOW_STABLE ? "" : v })}
      />
      <Field orientation="horizontal" className="w-auto">
        <Switch
          id={id}
          checked={setting.enabled}
          disabled={update.isPending}
          onCheckedChange={(enabled) => update.mutate({ enabled })}
        />
        <FieldLabel htmlFor={id}>{t("tenant.enabled")}</FieldLabel>
      </Field>
    </div>
  );
}

function BuiltinAgentControls({ tenant, agent, setting, versions }: TenantAgentControlsProps) {
  const { t } = useTranslation("agents");
  const update = useApiMutation({
    mutationFn: (body: components["schemas"]["UpdateTenantAgentRequest"]) =>
      api.agents.updateTenant({ path: { agent: agent.key }, body }),
    invalidate: [tenantAgentKeys.all(tenant), tenantProviderKeys.all(tenant)],
    success: t("tenant.saved"),
  });
  const channel = setting.channel ?? "stable";
  const options = [
    { value: FOLLOW_STABLE, label: t("tenant.followChannel") },
    ...pinnableVersions(versions).map((v) => ({
      value: v.version,
      label: v.channel ? `${v.version} (${t(`channels.${v.channel}`)})` : v.version,
    })),
  ];
  if (setting.pinned_version && !options.some((o) => o.value === setting.pinned_version)) {
    options.push({ value: setting.pinned_version, label: setting.pinned_version });
  }
  return (
    <div className="flex items-center gap-2">
      <OptionSelect
        label={t("tenant.channel")}
        className="w-36"
        value={channel}
        options={[
          { value: "stable", label: t("channels.stable") },
          { value: "beta", label: t("channels.beta") },
        ]}
        disabled={update.isPending}
        onChange={(v) => update.mutate({ channel: v === "beta" ? "beta" : "stable" })}
      />
      <OptionSelect
        label={t("tenant.version")}
        className="w-48"
        value={setting.pinned_version ?? FOLLOW_STABLE}
        options={options}
        disabled={update.isPending}
        onChange={(v) => update.mutate({ pinned_version: v === FOLLOW_STABLE ? "" : v })}
      />
    </div>
  );
}

function TenantAgentHintAlert({ setting }: { setting: TenantAgent }) {
  const { t } = useTranslation("agents");
  const hint = tenantAgentHint(setting);
  if (!hint) return null;
  return (
    <Alert>
      <TriangleAlertIcon />
      <AlertDescription>
        {t(`tenant.hints.${hint}`, {
          provider: setting.required_provider_type ?? "—",
          version: setting.pinned_version ?? "—",
        })}
      </AlertDescription>
    </Alert>
  );
}
