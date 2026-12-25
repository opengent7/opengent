import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BotIcon, RocketIcon, TriangleAlertIcon } from "~/components/icons";
import { type RefObject, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Field, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  agentVersionsQuery,
  agentsQuery,
  tenantAgentKeys,
  tenantAgentsQuery,
  tenantProviderKeys,
} from "~/features/agents/api";
import { describePackages, pinnableVersions, tenantAgentHint } from "~/features/agents/packages";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { instanceKeys } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Version = components["schemas"]["AgentVersion"];
type Agent = components["schemas"]["AgentDefinition"];
type TenantAgent = components["schemas"]["TenantAgent"];
type UpgradePolicy = NonNullable<TenantAgent["upgrade_policy"]>;

type SheetCloseGuard = () => "handled" | "busy" | "none";

type AgentCardProps = {
  tenant: string;
  agent: Agent;
  setting?: TenantAgent;
  settingPending: boolean;
  versions?: Version[];
  pending: boolean;
  error: unknown;
  closeGuardRef: RefObject<SheetCloseGuard | null>;
};
type TenantAgentControlsProps = {
  tenant: string;
  agent: Agent;
  setting: TenantAgent;
  versions?: Version[];
};

const FOLLOW_STABLE = " stable";

type AgentVersionsSheetProps = {
  tenant: string;
  agentKey: string;
  displayName: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

export function AgentVersionsSheet({
  tenant,
  agentKey,
  displayName,
  open,
  onOpenChange,
}: AgentVersionsSheetProps) {
  const { t } = useTranslation(["agents", "common"]);
  const closeGuardRef = useRef<SheetCloseGuard | null>(null);
  return (
    <Sheet
      open={open}
      onOpenChange={(next) => {
        if (!next) {
          const handled = closeGuardRef.current?.();
          if (handled === "handled" || handled === "busy") return;
        }
        onOpenChange(next);
      }}
    >
      <SheetContent className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-3xl">
        <SheetHeader className="border-b px-6 py-4">
          <SheetTitle>{t("versions.title", { name: displayName })}</SheetTitle>
          <SheetDescription>{t("versions.description")}</SheetDescription>
        </SheetHeader>
        <div className="flex-1 overflow-y-auto px-6 py-5">
          {open ? (
            <AgentVersionsPanel tenant={tenant} agentKey={agentKey} closeGuardRef={closeGuardRef} />
          ) : null}
        </div>
      </SheetContent>
    </Sheet>
  );
}

function AgentVersionsPanel({
  tenant,
  agentKey,
  closeGuardRef,
}: {
  tenant: string;
  agentKey: string;
  closeGuardRef: RefObject<SheetCloseGuard | null>;
}) {
  const { t } = useTranslation(["agents", "common"]);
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
        closeGuardRef={closeGuardRef}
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
  closeGuardRef,
}: AgentCardProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["agents", "common"]);
  const acp = agent.kind === "acp";
  const recommended = (ch: "stable" | "beta") =>
    versions?.find((v) => v.status === "published" && v.channel === ch)?.version;
  const hasPackages = acp || (versions ?? []).some((v) => Boolean(describePackages(v.packages)));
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
          <StatusBadge kind="agentVersion" status={row.original.status} className="w-fit" />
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
    ...(hasPackages
      ? [
          {
            id: "packages",
            header: t("fields.packages"),
            cell: ({ row }) => (
              <span className="font-mono text-muted-foreground">
                {describePackages(row.original.packages) ?? "—"}
              </span>
            ),
          } satisfies ColumnDef<Version>,
        ]
      : []),
    ...(acp
      ? []
      : [
          {
            id: "runtime",
            header: t("fields.runtime"),
            cell: ({ row }) => (
              <span className="font-mono text-muted-foreground">
                {row.original.compatible_runtime || "—"}
              </span>
            ),
          } satisfies ColumnDef<Version>,
        ]),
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
          <div className="flex flex-wrap items-center gap-2 font-medium">
            {agent.display_name}
            {acp ? <Badge variant="outline">{t("kinds.acp")}</Badge> : null}
            {setting?.effective_source ? (
              <Badge variant="secondary">{t(`tenant.sources.${setting.effective_source}`)}</Badge>
            ) : null}
          </div>
          <p className="text-sm text-muted-foreground">
            {acp && setting
              ? t("tenant.effective", { version: setting.effective_version ?? "—" })
              : t("recommended", {
                  stable: recommended("stable") ?? "—",
                  beta: recommended("beta") ?? "—",
                })}
          </p>
          {setting ? (
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
              <span>
                {t("tenant.platformRange", {
                  range: setting.platform_range || t("tenant.platformRangeUnrestricted"),
                })}
              </span>
              {setting.image_version ? (
                <span className="font-mono">
                  {t("tenant.imageVersion", { version: setting.image_version })}
                </span>
              ) : null}
            </div>
          ) : null}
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
      {setting ? (
        <TenantVersionPolicyPanel
          key={`${agent.key}:${setting.version_range ?? ""}:${setting.upgrade_policy ?? "keep"}`}
          tenant={tenant}
          agent={agent}
          setting={setting}
          versions={versions}
          closeGuardRef={closeGuardRef}
        />
      ) : null}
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

function TenantVersionPolicyPanel({
  tenant,
  agent,
  setting,
  versions,
  closeGuardRef,
}: {
  tenant: string;
  agent: Agent;
  setting: TenantAgent;
  versions?: Version[];
  closeGuardRef: RefObject<SheetCloseGuard | null>;
}) {
  const { t } = useTranslation(["agents", "common"]);
  const [range, setRange] = useState(setting.version_range ?? "");
  const [confirmUpgrade, setConfirmUpgrade] = useState(false);
  const upgradeTriggerRef = useRef<HTMLButtonElement>(null);
  const cancelUpgrade = () => {
    setConfirmUpgrade(false);
    upgradeAll.reset();
    queueMicrotask(() => upgradeTriggerRef.current?.focus());
  };
  const rangeSuggestions = [
    ...new Set(
      (versions ?? [])
        .filter((v) => v.status === "published")
        .slice(0, 8)
        .flatMap((v) => [`>=${v.version}`, `^${v.version}`]),
    ),
  ];
  const rangeListId = `tenant-range-suggestions-${agent.key}`;

  const update = useApiMutation({
    mutationFn: (body: components["schemas"]["UpdateTenantAgentRequest"]) =>
      api.agents.updateTenant({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { agent: agent.key },
        body,
      }),
    invalidate: [
      tenantAgentKeys.all(tenant),
      tenantProviderKeys.all(tenant),
      instanceKeys.all(tenant),
    ],
    success: t("tenant.saved"),
    toastError: false,
  });

  const upgradeAll = useApiMutation({
    mutationFn: () =>
      api.agents.upgradeTenantInstances({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { agent: agent.key },
      }),
    invalidate: [tenantAgentKeys.all(tenant), instanceKeys.all(tenant)],
    success: (res) =>
      res.affected_instances > 0
        ? t("tenant.upgradeInstancesDone", {
            count: res.affected_instances,
            name: agent.display_name,
          })
        : t("tenant.upgradeInstancesNone"),
    toastError: false,
  });

  const upgradePolicy: UpgradePolicy = setting.upgrade_policy ?? "keep";
  const rangeChanged = range.trim() !== (setting.version_range ?? "");

  useEffect(() => {
    closeGuardRef.current = () => {
      if (upgradeAll.isPending) return "busy";
      if (confirmUpgrade) {
        cancelUpgrade();
        return "handled";
      }
      return "none";
    };
    return () => {
      closeGuardRef.current = null;
    };
  });

  return (
    <div className="flex flex-col gap-3 rounded-lg bg-muted/30 p-3.5">
      {update.error ? <ErrorAlert error={update.error} /> : null}
      <div className="grid gap-3 sm:grid-cols-2">
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor={`tenant-range-${agent.key}`}>
              {t("tenant.versionRange")}
            </FieldLabel>
            <HelpTip content={t("tenant.versionRangeHelp")} />
          </div>
          <div className="flex items-center gap-2">
            <Input
              id={`tenant-range-${agent.key}`}
              list={rangeSuggestions.length > 0 ? rangeListId : undefined}
              className="font-mono"
              placeholder={t("tenant.versionRangePlaceholder")}
              maxLength={128}
              disabled={update.isPending}
              value={range}
              onChange={(e) => setRange(e.target.value)}
            />
            {rangeSuggestions.length > 0 ? (
              <datalist id={rangeListId}>
                {rangeSuggestions.map((s) => (
                  <option key={s} value={s} />
                ))}
              </datalist>
            ) : null}
            <Button
              size="sm"
              variant="outline"
              disabled={!rangeChanged || update.isPending}
              onClick={() => update.mutate({ version_range: range.trim() })}
            >
              {t("tenant.saveRange")}
            </Button>
            {setting.version_range ? (
              <Button
                size="sm"
                variant="ghost"
                disabled={update.isPending}
                onClick={() => {
                  setRange("");
                  update.mutate({ version_range: "" });
                }}
              >
                {t("tenant.clearRange")}
              </Button>
            ) : null}
          </div>
        </Field>
        <Field>
          <FieldLabel>{t("tenant.upgradePolicy")}</FieldLabel>
          <div className="flex flex-wrap items-center gap-2">
            <OptionSelect
              label={t("tenant.upgradePolicy")}
              className="min-w-48 flex-1"
              value={upgradePolicy}
              disabled={update.isPending}
              options={[
                { value: "keep", label: t("tenant.upgradePolicies.keep") },
                { value: "follow_latest", label: t("tenant.upgradePolicies.follow_latest") },
              ]}
              onChange={(v) =>
                update.mutate({
                  upgrade_policy: v === "follow_latest" ? "follow_latest" : "keep",
                })
              }
            />
            <Button
              ref={upgradeTriggerRef}
              size="sm"
              variant="outline"
              disabled={upgradeAll.isPending || confirmUpgrade}
              onClick={() => {
                upgradeAll.reset();
                setConfirmUpgrade(true);
              }}
            >
              {upgradeAll.isPending ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <RocketIcon data-icon="inline-start" />
              )}
              {t("tenant.upgradeInstances")}
            </Button>
          </div>
        </Field>
      </div>
      {confirmUpgrade ? (
        <div
          role="region"
          aria-labelledby={`upgrade-confirm-title-${agent.key}`}
          aria-describedby={`upgrade-confirm-desc-${agent.key}`}
          data-testid="upgrade-instances-confirm"
          className="flex flex-col gap-3 rounded-lg bg-card p-3.5 text-xs"
        >
          <div className="flex flex-col gap-1">
            <span id={`upgrade-confirm-title-${agent.key}`} className="font-medium text-foreground">
              {t("tenant.upgradeInstancesTitle", { name: agent.display_name })}
            </span>
            <span id={`upgrade-confirm-desc-${agent.key}`} className="text-muted-foreground">
              {t("tenant.upgradeInstancesDescription", { name: agent.display_name })}
            </span>
          </div>
          {upgradeAll.error ? <ErrorAlert error={upgradeAll.error} /> : null}
          <div className="flex items-center justify-end gap-2">
            <Button
              type="button"
              size="sm"
              variant="outline"
              autoFocus
              disabled={upgradeAll.isPending}
              onClick={cancelUpgrade}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button
              type="button"
              size="sm"
              disabled={upgradeAll.isPending}
              onClick={async () => {
                try {
                  await upgradeAll.mutateAsync();
                  setConfirmUpgrade(false);
                } catch {}
              }}
            >
              {upgradeAll.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("tenant.upgradeInstances")}
            </Button>
          </div>
        </div>
      ) : null}
    </div>
  );
}

function TenantAgentControls({ tenant, agent, setting, versions }: TenantAgentControlsProps) {
  const { t } = useTranslation(["agents", "common"]);
  const update = useApiMutation({
    mutationFn: (body: components["schemas"]["UpdateTenantAgentRequest"]) =>
      api.agents.updateTenant({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { agent: agent.key },
        body,
      }),
    invalidate: [
      tenantAgentKeys.all(tenant),
      tenantProviderKeys.all(tenant),
      instanceKeys.all(tenant),
    ],
    success: t("tenant.saved"),
  });
  const options = [
    { value: FOLLOW_STABLE, label: t("tenant.followStable") },
    ...pinnableVersions(versions).map((v) => ({
      value: v.version,
      label: v.channel ? `${v.version} (${t(`channels.${v.channel}`)})` : v.version,
    })),
  ];
  if (setting.pinned_version && !options.some((o) => o.value === setting.pinned_version)) {
    options.push({ value: setting.pinned_version, label: setting.pinned_version });
  }
  return (
    <OptionSelect
      label={t("tenant.version")}
      className="w-48"
      value={setting.pinned_version ?? FOLLOW_STABLE}
      options={options}
      disabled={update.isPending}
      onChange={(v) =>
        update.mutate(
          v === FOLLOW_STABLE ? { pinned_version: "" } : { pinned_version: v, version_range: "" },
        )
      }
    />
  );
}

function BuiltinAgentControls({ tenant, agent, setting, versions }: TenantAgentControlsProps) {
  const { t } = useTranslation(["agents", "common"]);
  const update = useApiMutation({
    mutationFn: (body: components["schemas"]["UpdateTenantAgentRequest"]) =>
      api.agents.updateTenant({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { agent: agent.key },
        body,
      }),
    invalidate: [
      tenantAgentKeys.all(tenant),
      tenantProviderKeys.all(tenant),
      instanceKeys.all(tenant),
    ],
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
        onChange={(v) =>
          update.mutate(
            v === FOLLOW_STABLE ? { pinned_version: "" } : { pinned_version: v, version_range: "" },
          )
        }
      />
    </div>
  );
}

function TenantAgentHintAlert({ setting }: { setting: TenantAgent }) {
  const { t } = useTranslation(["agents", "common"]);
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
