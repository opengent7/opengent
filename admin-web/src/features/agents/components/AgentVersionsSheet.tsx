import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BotIcon, TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import {
  agentVersionsQuery,
  agentsQuery,
  tenantAgentKeys,
  tenantAgentsQuery,
  tenantProviderKeys,
} from "~/features/agents/api";
import { describePackages, pinnableVersions, tenantAgentHint } from "~/features/agents/packages";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Version = components["schemas"]["AgentVersion"];
type Agent = components["schemas"]["AgentDefinition"];
type TenantAgent = components["schemas"]["TenantAgent"];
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

type AgentVersionsSheetProps = {
  tenant: string;
  agentKey: string;
  displayName: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

/** Provider 行上的「版本」抽屉：通道 / 固定版本 / 版本列表。 */
export function AgentVersionsSheet({
  tenant,
  agentKey,
  displayName,
  open,
  onOpenChange,
}: AgentVersionsSheetProps) {
  const { t } = useTranslation("agents");
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-3xl">
        <SheetHeader className="border-b px-6 py-4">
          <SheetTitle>{t("versions.title", { name: displayName })}</SheetTitle>
          <SheetDescription>{t("versions.description")}</SheetDescription>
        </SheetHeader>
        <div className="flex-1 overflow-y-auto px-6 py-5">
          {open ? <AgentVersionsPanel tenant={tenant} agentKey={agentKey} /> : null}
        </div>
      </SheetContent>
    </Sheet>
  );
}

function AgentVersionsPanel({ tenant, agentKey }: { tenant: string; agentKey: string }) {
  const { t } = useTranslation("agents");
  const agents = useQuery(agentsQuery());
  const settings = useQuery(tenantAgentsQuery(tenant));
  const versions = useQuery(agentVersionsQuery(agentKey));
  const agent = ((agents.data?.items ?? []) as Agent[]).find((a) => a.key === agentKey);
  const setting = ((settings.data?.items ?? []) as TenantAgent[]).find(
    (s) => s.agent_key === agentKey,
  );
  if (agents.isPending) return <Skeleton className="h-48" />;
  if (agents.isError) return <ErrorAlert error={agents.error} />;
  if (!agent) return <p className="text-xs text-muted-foreground">{t("versions.notFound")}</p>;
  return (
    <div className="flex flex-col gap-4">
      {settings.isError ? <ErrorAlert error={settings.error} /> : null}
      <AgentCard
        tenant={tenant}
        agent={agent}
        setting={setting}
        settingPending={settings.isPending}
        versions={versions.data?.items as Version[] | undefined}
        pending={versions.isPending}
        error={versions.error}
      />
    </div>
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
    <div className="flex flex-col gap-4" data-testid={`agent-versions-${agent.key}`}>
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-2 font-medium">
            {agent.display_name}
            {acp ? <Badge variant="outline">{t("kinds.acp")}</Badge> : null}
          </div>
          <p className="text-sm text-muted-foreground">
            {acp && setting
              ? t("tenant.effective", { version: setting.effective_version ?? "—" })
              : t("recommended", {
                  stable: recommended("stable") ?? "—",
                  beta: recommended("beta") ?? "—",
                })}
          </p>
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
      </div>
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
    </div>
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
  // 启停开关只保留在 Provider 行上（TenantProvidersSection），这里只管固定版本。
  return (
    <OptionSelect
      label={t("tenant.version")}
      className="w-48"
      value={setting.pinned_version ?? FOLLOW_STABLE}
      options={options}
      disabled={update.isPending}
      onChange={(v) => update.mutate({ pinned_version: v === FOLLOW_STABLE ? "" : v })}
    />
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
