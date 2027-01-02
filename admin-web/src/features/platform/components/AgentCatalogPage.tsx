import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import {
  BotIcon,
  InfoIcon,
  MoreHorizontalIcon,
  PencilIcon,
  PlusIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  SearchIcon,
  TriangleAlertIcon,
} from "~/components/icons";
import { memo, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { runtimeCatalogQuery } from "~/api/runtimes";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { LazyDeferredDialog, LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { VendorLogo } from "~/components/VendorLogo";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { describePackages } from "~/features/agents/packages";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  agentPackageSettingsQuery,
  agentResolutionPreviewQuery,
  agentsQuery,
  agentVersionsQuery,
  catalogKeys,
  platformKeys,
} from "~/features/platform/api";
import { ArtifactList } from "~/features/platform/components/ArtifactList";
import type { CliOverrideDriver } from "~/features/platform/components/RuntimeCliOverridesSection";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Agent = components["schemas"]["AgentDefinition"];
type Version = components["schemas"]["AgentVersion"];
type Runtime = components["schemas"]["RuntimeVersion"];
type CliSource = components["schemas"]["AgentPackageSettings"]["cli_source"];
type AutoPublishMode = NonNullable<components["schemas"]["AgentVersionPolicy"]["auto_publish"]>;
type ResolutionOutcome = components["schemas"]["AgentVersionResolutionOutcome"];
type TenantPreview = components["schemas"]["AgentTenantResolutionPreview"];

const AGENT_TABS_PICKER_THRESHOLD = 30;

const loadRuntimeCliOverridesSection = () =>
  import("~/features/platform/components/RuntimeCliOverridesSection").then((m) => ({
    default: m.RuntimeCliOverridesSection,
  }));
const loadEditAgentDisplayNameDialog = () =>
  import("~/features/platform/components/EditAgentDisplayNameDialog").then((m) => ({
    default: m.EditAgentDisplayNameDialog,
  }));
const loadAddAgentVersionDialog = () =>
  import("~/features/platform/components/AddAgentVersionDialog").then((m) => ({
    default: m.AddAgentVersionDialog,
  }));
const loadUploadArtifactDialog = () =>
  import("~/features/platform/components/UploadArtifactDialog").then((m) => ({
    default: m.UploadArtifactDialog,
  }));
const loadReasonDialog = () =>
  import("~/features/platform/components/ReasonDialog").then((m) => ({
    default: m.ReasonDialog,
  }));

const CAN = {
  verify: ["discovered", "testing"],
  publish: ["verified", "deprecated", "published"],
  deprecate: ["published"],
} as const;

const AGENT_KEY_TO_DRIVER: Record<string, CliOverrideDriver> = {
  "claude-code": "claudeAgent",
  codex: "codex",
  opencode: "opencode",
  pi: "pi",
  antigravity: "antigravity",
};

export type AgentCatalogPageProps = {
  selectedAgent?: string;
  status?: Version["status"];
  channel?: "stable" | "beta";
  onSelectAgent?: (agentKey: string) => void;
  onFilterChange?: (next: { status?: Version["status"]; channel?: "stable" | "beta" }) => void;
};

export function AgentCatalogPage({
  selectedAgent,
  status,
  channel,
  onSelectAgent,
  onFilterChange,
}: AgentCatalogPageProps = {}) {
  const { t } = useTranslation(["platform", "agents", "nav"]);
  const agents = useQuery(agentsQuery());
  const runtimes = useQuery(runtimeCatalogQuery());
  const packageSettings = useQuery(agentPackageSettingsQuery());
  const [localAgent, setLocalAgent] = useState<string | undefined>(selectedAgent);

  const defaultRuntime = (runtimes.data?.items ?? []).find((r) => r.is_default);
  const items = (agents.data?.items ?? []) as Agent[];
  const requested = selectedAgent ?? localAgent;
  const activeAgent = (requested ? items.find((a) => a.key === requested) : undefined) ?? items[0];
  const activeKey = activeAgent?.key ?? "";

  const handleTabChange = (next: string) => {
    setLocalAgent(next);
    onSelectAgent?.(next);
  };

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.agentCatalog")} />
      <AgentCliDeliveryCard
        settings={packageSettings.data}
        isPending={packageSettings.isPending}
        error={packageSettings.error}
        onRetry={() => void packageSettings.refetch()}
      />
      {agents.isPending ? (
        <Skeleton className="h-64" />
      ) : agents.isError ? (
        <ErrorAlert error={agents.error} onRetry={() => void agents.refetch()} />
      ) : !activeAgent ? (
        <p className="text-sm text-muted-foreground">{t("agents:empty")}</p>
      ) : items.length > AGENT_TABS_PICKER_THRESHOLD ? (
        <div className="flex flex-col gap-6">
          <OptionSelect
            searchable
            label={t("nav:items.agentCatalog")}
            className="w-full sm:w-80"
            value={activeKey}
            options={items.map((a) => ({
              value: a.key,
              label:
                a.kind === "acp" ? `${a.display_name} (${t("agents:kinds.acp")})` : a.display_name,
            }))}
            onChange={handleTabChange}
          />
          <AgentTabPanel
            key={activeAgent.key}
            agent={activeAgent}
            defaultRuntime={defaultRuntime}
            runtimes={runtimes.data?.items ?? []}
            cliSource={packageSettings.data?.cli_source ?? "image"}
            status={status}
            channel={channel}
            onFilterChange={onFilterChange}
          />
        </div>
      ) : (
        <Tabs value={activeKey} onValueChange={(v) => handleTabChange(String(v))}>
          <TabsList variant="line">
            {items.map((a) => (
              <TabsTrigger key={a.key} value={a.key} className="gap-1.5">
                <VendorLogo vendor={a.key} />
                <span>{a.display_name}</span>
                {a.kind === "acp" ? (
                  <span className="text-xs text-muted-foreground">{t("agents:kinds.acp")}</span>
                ) : null}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent
            key={activeAgent.key}
            value={activeAgent.key}
            className="flex flex-col gap-6 pt-4"
          >
            <AgentTabPanel
              key={activeAgent.key}
              agent={activeAgent}
              defaultRuntime={defaultRuntime}
              runtimes={runtimes.data?.items ?? []}
              cliSource={packageSettings.data?.cli_source ?? "image"}
              status={status}
              channel={channel}
              onFilterChange={onFilterChange}
            />
          </TabsContent>
        </Tabs>
      )}
    </div>
  );
}

function AgentCliDeliveryCard({
  settings,
  isPending,
  error,
  onRetry,
}: {
  settings?: components["schemas"]["AgentPackageSettings"];
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
}) {
  const { t } = useTranslation(["platform"]);
  const [pendingMode, setPendingMode] = useState<CliSource | null>(null);
  const update = useApiMutation({
    mutationFn: (cli_source: CliSource) =>
      api.platform.updateAgentPackageSettings({
        body: {
          cli_source,
          auto_fetch_on_publish: settings?.auto_fetch_on_publish ?? false,
        },
      }),
    invalidate: [platformKeys.agentPackageSettings(), catalogKeys.agents()],
    success: t("platform:agents.cliSource.saved"),
    toastError: false,
  });
  const mode: CliSource = settings?.cli_source ?? "image";
  const options: { value: CliSource; label: string }[] = [
    { value: "image", label: t("platform:agents.cliSource.modes.image") },
    { value: "managed", label: t("platform:agents.cliSource.modes.managed") },
    ...(mode === "package"
      ? [{ value: "package" as const, label: t("platform:agents.cliSource.modes.package") }]
      : []),
  ];

  return (
    <>
      <Card data-testid="agent-cli-delivery-card">
        <CardHeader>
          <CardTitle>{t("platform:agents.cliSource.title")}</CardTitle>
          {isPending ? (
            <CardAction>
              <Skeleton className="h-9 w-72" />
            </CardAction>
          ) : error ? null : (
            <CardAction>
              <OptionSelect
                label={t("platform:agents.cliSource.mode")}
                className="w-full sm:w-80"
                value={mode}
                disabled={update.isPending}
                options={options}
                onChange={(v) => {
                  const next = v as CliSource;
                  if (next !== mode) {
                    update.reset();
                    setPendingMode(next);
                  }
                }}
              />
            </CardAction>
          )}
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {error ? (
            <ErrorAlert error={error} onRetry={onRetry} />
          ) : (
            <>
              <p className="text-xs text-muted-foreground">
                {t(`platform:agents.cliSource.help.${mode}`)}
              </p>
              {mode === "package" ? (
                <Alert data-testid="agent-cli-source-deprecated">
                  <TriangleAlertIcon />
                  <AlertDescription className="text-xs">
                    {t("platform:agents.cliSource.deprecatedBanner")}
                  </AlertDescription>
                </Alert>
              ) : null}
              {settings?.effective === false ? (
                <Alert variant="destructive" data-testid="agent-cli-source-ineffective">
                  <TriangleAlertIcon />
                  <AlertDescription>
                    {settings.ineffective_reason === "object_storage_not_configured"
                      ? t("platform:agents.cliSource.ineffective.object_storage_not_configured")
                      : t("platform:agents.cliSource.ineffective.generic", {
                          reason: settings.ineffective_reason ?? "",
                        })}
                  </AlertDescription>
                </Alert>
              ) : null}
            </>
          )}
        </CardContent>
      </Card>
      {pendingMode ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) {
              setPendingMode(null);
              update.reset();
            }
          }}
          title={t("platform:agents.cliSource.confirmTitle")}
          description={t("platform:agents.cliSource.confirmDescription", {
            mode: t(`platform:agents.cliSource.modes.${pendingMode}`),
          })}
          error={update.error ? <ErrorAlert error={update.error} /> : null}
          confirmLabel={t("platform:agents.cliSource.confirmAction")}
          onConfirm={() => update.mutateAsync(pendingMode)}
        />
      ) : null}
    </>
  );
}

function AgentTabPanel({
  agent,
  defaultRuntime,
  runtimes,
  cliSource,
  status,
  channel,
  onFilterChange,
}: {
  agent: Agent;
  defaultRuntime?: Runtime;
  runtimes: Runtime[];
  cliSource: CliSource;
  status?: Version["status"];
  channel?: "stable" | "beta";
  onFilterChange?: (next: { status?: Version["status"]; channel?: "stable" | "beta" }) => void;
}) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "agents", "common", "status"]);
  const versions = useQuery(agentVersionsQuery(agent.key));
  const [localStatusFilter, setLocalStatusFilter] = useState<Version["status"] | undefined>();
  const [localChannelFilter, setLocalChannelFilter] = useState<"stable" | "beta" | undefined>();
  const statusFilter = onFilterChange ? status : localStatusFilter;
  const channelFilter = onFilterChange ? channel : localChannelFilter;
  const setStatusFilter = (next: Version["status"] | undefined) => {
    setLocalStatusFilter(next);
    onFilterChange?.({ status: next, channel: channelFilter });
  };
  const setChannelFilter = (next: "stable" | "beta" | undefined) => {
    setLocalChannelFilter(next);
    onFilterChange?.({ status: statusFilter, channel: next });
  };
  const resetFilters = () => {
    setLocalStatusFilter(undefined);
    setLocalChannelFilter(undefined);
    onFilterChange?.({ status: undefined, channel: undefined });
  };
  const [adding, setAdding] = useState(false);
  const [renaming, setRenaming] = useState(false);
  const [blocking, setBlocking] = useState<Version | null>(null);
  const [uploading, setUploading] = useState<Version | null>(null);
  const [confirming, setConfirming] = useState<{
    version: Version;
    op: "stable" | "beta" | "deprecate";
  } | null>(null);

  const invalidate = [catalogKeys.versions(agent.key), catalogKeys.resolutionPreviewAll(agent.key)];

  const fetchArtifacts = useApiMutation({
    mutationFn: (v: { version: Version; force: boolean }) =>
      api.agents.fetchArtifacts({
        path: { agent: agent.key, version: v.version.version },
        body: { force: v.force },
      }),
    invalidate,
    success: (_, v) => t("platform:agents.artifacts.fetched", { version: v.version.version }),
  });

  const op = useApiMutation({
    mutationFn: (v: { version: Version; op: "verify" | "deprecate" | "stable" | "beta" }) => {
      const path = { agent: agent.key, version: v.version.version };
      if (v.op === "verify") return api.agents.verifyVersion({ path });
      if (v.op === "deprecate") return api.agents.deprecateVersion({ path });
      return api.agents.publishVersion({ path, body: { channel: v.op } });
    },
    invalidate,
    success: (_, v) => t(`platform:agents.done.${v.op}`, { version: v.version.version }),
  });

  const block = useApiMutation({
    mutationFn: (v: { version: Version; reason: string }) =>
      api.agents.blockVersion({
        path: { agent: agent.key, version: v.version.version },
        body: { reason: v.reason },
      }),
    invalidate,
    success: (_, v) => t("platform:agents.done.block", { version: v.version.version }),
  });

  const acp = agent.kind === "acp";
  const preinstalledVersion = defaultRuntime?.installed_clis?.[agent.key];
  const versionItems = versions.data?.items as Version[] | undefined;
  const hasAnyArtifacts = (versionItems ?? []).some((v) => (v.artifacts?.length ?? 0) > 0);
  const showArtifactsCol = !acp && (cliSource === "package" || hasAnyArtifacts);
  const overrideDriver = AGENT_KEY_TO_DRIVER[agent.key];

  const columns: ColumnDef<Version>[] = [
    {
      id: "version",
      header: t("agents:fields.version"),
      cell: ({ row }) => (
        <div className="flex items-center gap-1.5">
          <span className="font-mono font-medium">{row.original.version}</span>
          {row.original.semver_valid === false ? (
            <Badge variant="outline" className="text-xs">
              {t("platform:agents.nonSemverBadge")}
            </Badge>
          ) : null}
        </div>
      ),
    },
    {
      id: "packages",
      header: t("agents:fields.packages"),
      cell: ({ row }) => {
        const desc = describePackages(row.original.packages);
        const platformCount = Object.values(row.original.packages?.platform_packages ?? {}).reduce(
          (sum, list) => sum + list.length,
          0,
        );
        return (
          <div className="flex flex-col gap-0.5">
            <span className="font-mono text-xs text-muted-foreground">{desc ?? "—"}</span>
            {platformCount > 0 ? (
              <span className="text-xs text-muted-foreground">
                {t("platform:agents.packages.platformCount", { count: platformCount })}
              </span>
            ) : null}
          </div>
        );
      },
    },
    ...(showArtifactsCol
      ? [
          {
            id: "artifacts",
            header: t("platform:agents.artifacts.title"),
            cell: ({ row }) => <ArtifactList artifacts={row.original.artifacts} />,
          } satisfies ColumnDef<Version>,
        ]
      : []),
    {
      id: "status",
      header: t("agents:fields.status"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <StatusBadge kind="agentVersion" status={row.original.status} className="w-fit" />
          {row.original.blocked_reason ? (
            <span className="text-xs text-muted-foreground">{row.original.blocked_reason}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "channel",
      header: t("agents:fields.channel"),
      cell: ({ row }) =>
        row.original.channel ? t(`agents:channels.${row.original.channel}`) : "—",
    },
    {
      id: "runtime",
      header: t("agents:fields.runtime"),
      cell: ({ row }) => (
        <span className="font-mono text-xs text-muted-foreground">
          {row.original.compatible_runtime || "—"}
        </span>
      ),
    },
    {
      id: "created",
      header: t("platform:agents.created"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5 text-xs text-muted-foreground">
          <span>{formatDate(row.original.created_at)}</span>
          {row.original.upstream_published_at ? (
            <span className="text-xs">
              {t("platform:agents.upstreamPublished")}:{" "}
              {formatDate(row.original.upstream_published_at)}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => {
        const v = row.original;
        const s = v.status;
        return (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  disabled={op.isPending || fetchArtifacts.isPending}
                  aria-label={t("platform:actionsFor", { name: v.version })}
                />
              }
            >
              <MoreHorizontalIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-48">
              <DropdownMenuGroup>
                {(CAN.verify as readonly string[]).includes(s) ? (
                  <DropdownMenuItem
                    disabled={op.isPending}
                    onClick={() => op.mutate({ version: v, op: "verify" })}
                  >
                    {t("platform:agents.verify")}
                  </DropdownMenuItem>
                ) : null}
                {(CAN.publish as readonly string[]).includes(s) ? (
                  <>
                    <DropdownMenuItem
                      disabled={op.isPending}
                      onClick={() => setConfirming({ version: v, op: "stable" })}
                    >
                      {s === "deprecated"
                        ? `${t("platform:agents.republish")} (stable)`
                        : t("platform:agents.publishStable")}
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      disabled={op.isPending}
                      onClick={() => setConfirming({ version: v, op: "beta" })}
                    >
                      {s === "deprecated"
                        ? `${t("platform:agents.republish")} (beta)`
                        : t("platform:agents.publishBeta")}
                    </DropdownMenuItem>
                  </>
                ) : null}
                {(CAN.deprecate as readonly string[]).includes(s) ? (
                  <DropdownMenuItem
                    disabled={op.isPending}
                    onClick={() => setConfirming({ version: v, op: "deprecate" })}
                  >
                    {t("platform:agents.deprecate")}
                  </DropdownMenuItem>
                ) : null}
              </DropdownMenuGroup>
              {!acp && cliSource === "package" && s !== "blocked" ? (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuGroup>
                    <DropdownMenuItem
                      onClick={() => fetchArtifacts.mutate({ version: v, force: false })}
                    >
                      {t("platform:agents.artifacts.fetch")}
                    </DropdownMenuItem>
                    {(v.artifacts ?? []).some((a) => a.status === "ready") ? (
                      <DropdownMenuItem
                        onClick={() => fetchArtifacts.mutate({ version: v, force: true })}
                      >
                        {t("platform:agents.artifacts.refetch")}
                      </DropdownMenuItem>
                    ) : null}
                    <DropdownMenuItem onClick={() => setUploading(v)}>
                      {t("platform:agents.artifacts.upload")}
                    </DropdownMenuItem>
                  </DropdownMenuGroup>
                </>
              ) : null}
              {s !== "blocked" ? (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuGroup>
                    <DropdownMenuItem variant="destructive" onClick={() => setBlocking(v)}>
                      {t("platform:agents.block")}
                    </DropdownMenuItem>
                  </DropdownMenuGroup>
                </>
              ) : null}
            </DropdownMenuContent>
          </DropdownMenu>
        );
      },
    },
  ];

  return (
    <div className="flex flex-col gap-6" data-testid={`agent-tab-${agent.key}`}>
      <Card>
        <CardHeader>
          <CardTitle className="flex flex-wrap items-center gap-2">
            {agent.display_name}
            <span className="font-mono text-xs font-normal text-muted-foreground">{agent.key}</span>
            {acp ? (
              <Badge variant="outline">{t("agents:kinds.acp")}</Badge>
            ) : (
              <Badge variant="secondary">{t("platform:agents.preinstalledBadge")}</Badge>
            )}
            {agent.npm_package ? (
              <Badge variant="outline" className="font-mono text-xs font-normal">
                {agent.npm_package}
              </Badge>
            ) : agent.upstream_sync_supported ? (
              <Badge variant="outline" className="text-xs font-normal">
                {t("platform:agents.manifestBadge")}
              </Badge>
            ) : null}
          </CardTitle>
          <CardDescription>
            {agent.acp
              ? t("platform:agents.acpInfo", {
                  registry: agent.acp.registry_id,
                  provider: agent.acp.model_provider_type,
                  auth: agent.acp.auth_method_id,
                })
              : t("platform:agents.executable", { executable: agent.executable })}
          </CardDescription>
          <CardAction className="flex flex-wrap items-center gap-2">
            {acp ? (
              <span className="text-xs text-muted-foreground">
                {t("platform:agents.acpTenantEnable")}
              </span>
            ) : preinstalledVersion ? (
              <Badge variant="outline" className="font-mono">
                {preinstalledVersion}
              </Badge>
            ) : null}
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label={t("platform:agents.rename.action")}
              title={t("platform:agents.rename.action")}
              onClick={() => setRenaming(true)}
            >
              <PencilIcon />
            </Button>
          </CardAction>
        </CardHeader>
        {!acp ? (
          <CardContent className="flex flex-col gap-2">
            <p className="text-xs text-muted-foreground">
              {defaultRuntime
                ? preinstalledVersion
                  ? t("platform:agents.preinstalledFromDefault", {
                      runtime: defaultRuntime.version,
                      version: preinstalledVersion,
                    })
                  : t("platform:agents.preinstalledUnknownFromDefault", {
                      runtime: defaultRuntime.version,
                    })
                : t("platform:agents.preinstalledNoDefault")}
            </p>
            {cliSource === "image" ? (
              <Alert data-testid={`agent-image-mode-note-${agent.key}`}>
                <InfoIcon />
                <AlertDescription className="text-xs">
                  {t("platform:agents.cliSource.imageModeCatalogNote")}
                </AlertDescription>
              </Alert>
            ) : null}
          </CardContent>
        ) : null}
      </Card>

      <AgentVersionPolicySection agent={agent} />

      <Card>
        <CardContent>
          <DataTable
            columns={columns}
            data={
              versionItems
                ? versionItems.filter((v) => {
                    if (statusFilter && v.status !== statusFilter) return false;
                    if (channelFilter && v.channel !== channelFilter) return false;
                    return true;
                  })
                : undefined
            }
            isPending={versions.isPending}
            error={versions.error}
            onRetry={() => void versions.refetch()}
            getRowId={(v) => v.id}
            toolbar={
              <div className="flex flex-wrap items-center gap-2">
                <FilterSelect
                  label={t("agents:fields.status")}
                  allLabel={t("platform:agents.allStatuses")}
                  value={statusFilter}
                  options={(
                    [
                      "discovered",
                      "testing",
                      "verified",
                      "published",
                      "deprecated",
                      "blocked",
                    ] as const
                  ).map((s) => ({ value: s, label: t(`status:agentVersion.${s}`) }))}
                  onChange={(v) => setStatusFilter(v as Version["status"] | undefined)}
                />
                <FilterSelect
                  label={t("agents:fields.channel")}
                  allLabel={t("platform:agents.allChannels")}
                  value={channelFilter}
                  options={(["stable", "beta"] as const).map((c) => ({
                    value: c,
                    label: t(`agents:channels.${c}`),
                  }))}
                  onChange={(v) => setChannelFilter(v as "stable" | "beta" | undefined)}
                />
                {statusFilter || channelFilter ? (
                  <Button variant="ghost" size="sm" onClick={resetFilters}>
                    <RotateCcwIcon data-icon="inline-start" />
                    {t("common:actions.resetFilters")}
                  </Button>
                ) : null}
                <Button size="sm" onClick={() => setAdding(true)}>
                  <PlusIcon data-icon="inline-start" />
                  {t("platform:agents.addVersion")}
                </Button>
              </div>
            }
            empty={
              statusFilter || channelFilter
                ? {
                    icon: SearchIcon,
                    title: t("common:table.noMatch"),
                    action: (
                      <Button variant="outline" size="sm" onClick={resetFilters}>
                        {t("common:actions.resetFilters")}
                      </Button>
                    ),
                  }
                : {
                    icon: BotIcon,
                    title: t("agents:noVersions"),
                    action: (
                      <Button size="sm" onClick={() => setAdding(true)}>
                        <PlusIcon data-icon="inline-start" />
                        {t("platform:agents.emptyAction")}
                      </Button>
                    ),
                  }
            }
          />
        </CardContent>
      </Card>

      {overrideDriver ? (
        <Card>
          <CardContent>
            <LazyPanelBoundary
              load={loadRuntimeCliOverridesSection}
              componentProps={{
                filterDriver: overrideDriver,
                title: t("platform:agents.overrides.title"),
                description: t("platform:agents.overrides.description"),
                invalidateKeys: [catalogKeys.resolutionPreviewAll(agent.key)],
                npmPackage: agent.npm_package ?? null,
              }}
            />
          </CardContent>
        </Card>
      ) : null}

      {confirming ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setConfirming(null)}
          title={t(`platform:agents.confirm.${confirming.op}Title`, {
            name: agent.display_name,
            version: confirming.version.version,
          })}
          description={t(`platform:agents.confirm.${confirming.op}Description`)}
          confirmLabel={
            confirming.op === "stable"
              ? t("platform:agents.publishStable")
              : confirming.op === "beta"
                ? t("platform:agents.publishBeta")
                : t("platform:agents.deprecate")
          }
          destructive={confirming.op === "deprecate"}
          onConfirm={() => op.mutateAsync(confirming)}
        />
      ) : null}
      {renaming ? (
        <LazyDeferredDialog
          load={loadEditAgentDisplayNameDialog}
          onClose={() => setRenaming(false)}
          componentProps={{ agent, onClose: () => setRenaming(false) }}
        />
      ) : null}
      {adding ? (
        <LazyDeferredDialog
          load={loadAddAgentVersionDialog}
          onClose={() => setAdding(false)}
          componentProps={{
            agent,
            runtimes,
            defaultAttachPackages: cliSource === "managed",
            onClose: () => setAdding(false),
          }}
        />
      ) : null}
      {uploading ? (
        <LazyDeferredDialog
          load={loadUploadArtifactDialog}
          onClose={() => setUploading(null)}
          componentProps={{
            agentKey: agent.key,
            agentName: agent.display_name,
            version: uploading.version,
            onClose: () => setUploading(null),
          }}
        />
      ) : null}
      {blocking ? (
        <LazyDeferredDialog
          load={loadReasonDialog}
          onClose={() => setBlocking(null)}
          componentProps={{
            title: t("platform:agents.blockTitle", { version: blocking.version }),
            description: t("platform:agents.blockDescription"),
            label: t("platform:reason"),
            confirmLabel: t("platform:agents.block"),
            onConfirm: (reason: string) => block.mutateAsync({ version: blocking, reason }),
            onClose: () => setBlocking(null),
          }}
        />
      ) : null}
    </div>
  );
}

function AgentVersionPolicySection({ agent }: { agent: Agent }) {
  const serverRange = agent.version_policy?.range ?? "";
  const [syncedServerRange, setSyncedServerRange] = useState(serverRange);
  const [draftRange, setDraftRange] = useState(serverRange);
  if (syncedServerRange !== serverRange) {
    setSyncedServerRange(serverRange);
    setDraftRange(serverRange);
  }
  const debouncedRange = useDebouncedValue(draftRange.trim(), 600);
  const policyKey = JSON.stringify([agent.version_policy, agent.invalid_policy_fields]);

  return (
    <div className="grid gap-6 xl:grid-cols-2">
      <AgentVersionPolicyCard
        key={policyKey}
        agent={agent}
        draftRange={draftRange}
        onDraftRangeChange={setDraftRange}
      />
      <AgentResolutionPreviewCard agent={agent} debouncedRange={debouncedRange} />
    </div>
  );
}

function AgentVersionPolicyCard({
  agent,
  draftRange,
  onDraftRangeChange,
}: {
  agent: Agent;
  draftRange: string;
  onDraftRangeChange: (next: string) => void;
}) {
  const { t } = useTranslation(["platform"]);
  const hasNpm = Boolean(agent.npm_package);
  const supportsSync = agent.upstream_sync_supported ?? hasNpm;
  const initial = agent.version_policy;
  const [autoDiscover, setAutoDiscover] = useState(Boolean(initial?.auto_discover));
  const [autoPublish, setAutoPublish] = useState<AutoPublishMode>(initial?.auto_publish ?? "off");
  const [cooldownRaw, setCooldownRaw] = useState(String(initial?.cooldown_hours ?? 48));
  const [allowUnrestricted, setAllowUnrestricted] = useState(false);
  const invalid = agent.invalid_policy_fields ?? [];
  const labels: Record<string, string> = {
    range: t("platform:agents.policy.range"),
    auto_discover: t("platform:agents.policy.autoDiscover"),
    auto_publish: t("platform:agents.policy.autoPublish"),
    cooldown_hours: t("platform:agents.policy.cooldownHours"),
  };
  const range = draftRange.trim();
  const rangeValid = looksLikeSemverRange(range);
  const needsRange = invalid.includes("range") && !range;

  const parsedCooldown = Number(cooldownRaw);
  const cooldownApplicable = supportsSync && autoPublish !== "off";
  const cooldownValid =
    !cooldownApplicable ||
    (cooldownRaw.trim() !== "" &&
      Number.isInteger(parsedCooldown) &&
      parsedCooldown >= 0 &&
      parsedCooldown <= 720);

  const patch: components["schemas"]["AgentVersionPolicy"] = {};
  if (invalid.includes("range") || range !== (initial?.range ?? "")) patch.range = range;
  if (invalid.includes("auto_discover") || autoDiscover !== Boolean(initial?.auto_discover)) {
    patch.auto_discover = supportsSync && autoDiscover;
  }
  if (invalid.includes("auto_publish") || autoPublish !== (initial?.auto_publish ?? "off")) {
    patch.auto_publish = supportsSync ? autoPublish : "off";
  }
  if (
    invalid.includes("cooldown_hours") ||
    (cooldownApplicable && parsedCooldown !== (initial?.cooldown_hours ?? 48))
  ) {
    patch.cooldown_hours = cooldownApplicable ? parsedCooldown : (initial?.cooldown_hours ?? 48);
  }

  const savePolicy = useApiMutation({
    mutationFn: () =>
      api.agents.update({
        path: { agent: agent.key },
        body: { version_policy: patch },
      }),
    invalidate: [catalogKeys.agents(), catalogKeys.resolutionPreviewAll(agent.key)],
    success: t("platform:agents.policy.saved", { name: agent.display_name }),
    toastError: false,
  });

  const syncNow = useApiMutation({
    mutationFn: () => api.agents.syncUpstreamVersions({ path: { agent: agent.key } }),
    invalidate: [catalogKeys.versions(agent.key), catalogKeys.resolutionPreviewAll(agent.key)],
    success: (res) =>
      res.discovered.length === 0 && res.published.length === 0
        ? t("platform:agents.policy.syncNone")
        : t("platform:agents.policy.synced", {
            discovered: res.discovered.length,
            published: res.published.length,
          }),
    toastError: false,
  });

  return (
    <Card data-testid={`agent-policy-${agent.key}`}>
      <CardHeader>
        <CardTitle>{t("platform:agents.policy.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {savePolicy.error ? <ErrorAlert error={savePolicy.error} /> : null}
        {syncNow.error ? <ErrorAlert error={syncNow.error} /> : null}
        {invalid.length > 0 && (
          <Alert variant="destructive">
            <TriangleAlertIcon />
            <AlertDescription>
              {t("platform:agents.policy.invalidFields", {
                fields: invalid.map((field) => labels[field] ?? field).join(", "),
              })}
            </AlertDescription>
          </Alert>
        )}
        <FieldGroup>
          <Field data-invalid={!rangeValid}>
            <FieldLabel htmlFor={`agent-range-${agent.key}`}>
              {t("platform:agents.policy.range")}
            </FieldLabel>
            <Input
              id={`agent-range-${agent.key}`}
              className="font-mono"
              placeholder={t("platform:agents.policy.rangePlaceholder")}
              maxLength={128}
              aria-invalid={!rangeValid}
              value={draftRange}
              onChange={(e) => {
                setAllowUnrestricted(false);
                onDraftRangeChange(e.target.value);
              }}
            />
            {!rangeValid ? (
              <FieldError>{t("platform:agents.policy.rangeInvalid")}</FieldError>
            ) : (
              <FieldDescription>{t("platform:agents.policy.rangeHelp")}</FieldDescription>
            )}
          </Field>
          {needsRange && (
            <Field orientation="horizontal">
              <Checkbox
                id={`agent-unrestricted-${agent.key}`}
                checked={allowUnrestricted}
                onCheckedChange={(value) => setAllowUnrestricted(value === true)}
              />
              <FieldLabel htmlFor={`agent-unrestricted-${agent.key}`}>
                {t("platform:agents.policy.confirmUnrestricted")}
              </FieldLabel>
            </Field>
          )}

          {supportsSync ? (
            <>
              <Field orientation="horizontal">
                <Switch
                  id={`agent-auto-discover-${agent.key}`}
                  checked={autoDiscover}
                  disabled={savePolicy.isPending}
                  onCheckedChange={(checked) => setAutoDiscover(checked === true)}
                />
                <FieldContent>
                  <FieldLabel htmlFor={`agent-auto-discover-${agent.key}`}>
                    {t("platform:agents.policy.autoDiscover")}
                  </FieldLabel>
                  <FieldDescription>
                    {hasNpm
                      ? t("platform:agents.policy.autoDiscoverHelp")
                      : t("platform:agents.policy.autoDiscoverManifestHelp")}
                  </FieldDescription>
                </FieldContent>
              </Field>

              <div className="grid gap-4 sm:grid-cols-2">
                <Field>
                  <FieldLabel>{t("platform:agents.policy.autoPublish")}</FieldLabel>
                  <OptionSelect
                    label={t("platform:agents.policy.autoPublish")}
                    value={autoPublish}
                    disabled={savePolicy.isPending}
                    options={[
                      { value: "off", label: t("platform:agents.policy.autoPublishModes.off") },
                      { value: "beta", label: t("platform:agents.policy.autoPublishModes.beta") },
                      {
                        value: "stable",
                        label: t("platform:agents.policy.autoPublishModes.stable"),
                      },
                    ]}
                    onChange={(v) => setAutoPublish(v as AutoPublishMode)}
                  />
                  <FieldDescription>{t("platform:agents.policy.autoPublishHelp")}</FieldDescription>
                </Field>
                {autoPublish !== "off" ? (
                  <Field data-invalid={!cooldownValid}>
                    <FieldLabel htmlFor={`agent-cooldown-${agent.key}`}>
                      {t("platform:agents.policy.cooldownHours")}
                    </FieldLabel>
                    <Input
                      id={`agent-cooldown-${agent.key}`}
                      type="number"
                      min={0}
                      max={720}
                      className="font-mono"
                      disabled={savePolicy.isPending}
                      value={cooldownRaw}
                      onChange={(e) => setCooldownRaw(e.target.value)}
                    />
                    <FieldDescription>
                      {t("platform:agents.policy.cooldownHoursHelp")}
                    </FieldDescription>
                    {!cooldownValid ? (
                      <FieldError>{t("platform:agents.policy.cooldownHoursInvalid")}</FieldError>
                    ) : null}
                  </Field>
                ) : null}
              </div>
            </>
          ) : (
            <p className="text-xs text-muted-foreground">
              {t("platform:agents.policy.syncNotSupportedNote")}
            </p>
          )}
        </FieldGroup>
      </CardContent>
      <CardFooter className="flex-wrap justify-end gap-2">
        {supportsSync ? (
          <Button
            size="sm"
            variant="outline"
            disabled={syncNow.isPending}
            onClick={() => syncNow.mutate()}
          >
            {syncNow.isPending ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <RefreshCwIcon data-icon="inline-start" />
            )}
            {t("platform:agents.policy.syncNow")}
          </Button>
        ) : null}
        <Button
          size="sm"
          disabled={
            !rangeValid ||
            !cooldownValid ||
            (needsRange && !allowUnrestricted) ||
            Object.keys(patch).length === 0 ||
            savePolicy.isPending
          }
          onClick={() => savePolicy.mutate()}
        >
          {savePolicy.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("platform:agents.policy.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}

function looksLikeSemverRange(raw: string): boolean {
  if (!raw) return true;
  if (raw.length > 128 || /[^0-9A-Za-z.*^~<>=!|+,\-\s]/.test(raw)) return false;
  const clauses = raw.split("||");
  for (const clause of clauses) {
    const trimmed = clause.trim();
    if (!trimmed) return false;
    if (/(?:>=|<=|!=|[><=^~,.])$/.test(trimmed)) return false;
    const tokens = trimmed.split(/[\s,]+/).filter(Boolean);
    for (const tok of tokens) {
      if (tok === "-" || tok === "*") continue;
      const body = tok.replace(/^(?:>=|<=|!=|[><=^~])/, "");
      if (
        !body ||
        !/^(?:v?(?:\d+|x|X|\*)(?:\.(?:\d+|x|X|\*)){0,2}(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)$/.test(
          body,
        )
      ) {
        return false;
      }
    }
  }
  return true;
}

const AgentResolutionPreviewCard = memo(function AgentResolutionPreviewCard({
  agent,
  debouncedRange,
}: {
  agent: Agent;
  debouncedRange: string;
}) {
  const { t } = useTranslation(["platform", "agents"]);
  const rangeSyntaxOk = looksLikeSemverRange(debouncedRange);
  const preview = useQuery({
    ...agentResolutionPreviewQuery(agent.key, debouncedRange),
    enabled: rangeSyntaxOk,
  });
  const data = preview.data;

  const tenantColumns: ColumnDef<TenantPreview>[] = [
    {
      id: "tenant",
      header: t("platform:agents.preview.tenant"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.tenant_name}</span>
          <span className="font-mono text-xs text-muted-foreground">
            {row.original.tenant_slug}
          </span>
        </div>
      ),
    },
    {
      id: "channel",
      header: t("platform:agents.preview.channel"),
      cell: ({ row }) => t(`agents:channels.${row.original.channel}`),
    },
    {
      id: "range",
      header: t("platform:agents.preview.range"),
      cell: ({ row }) => (
        <span className="font-mono text-xs text-muted-foreground">
          {row.original.version_range || row.original.pinned_version || "—"}
        </span>
      ),
    },
    {
      id: "resolved",
      header: t("platform:agents.preview.resolved"),
      cell: ({ row }) => (
        <OutcomeBadge
          outcome={{
            version: row.original.resolved_version,
            source: row.original.source,
            warning: row.original.warning,
          }}
        />
      ),
    },
  ];

  return (
    <Card data-testid={`agent-preview-${agent.key}`}>
      <CardHeader>
        <CardTitle>{t("platform:agents.preview.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {preview.isPending ? (
          <Skeleton className="h-32" />
        ) : preview.isError ? (
          <ErrorAlert error={preview.error} onRetry={() => void preview.refetch()} />
        ) : data ? (
          <>
            {data.override_version ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertDescription>
                  {t("platform:agents.preview.overrideActive", { version: data.override_version })}
                </AlertDescription>
              </Alert>
            ) : null}
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="flex flex-col gap-1.5 rounded-lg bg-muted/30 p-3">
                <span className="text-xs text-muted-foreground">
                  {t("platform:agents.preview.defaultStable")}
                </span>
                <OutcomeBadge outcome={data.default_stable} />
              </div>
              <div className="flex flex-col gap-1.5 rounded-lg bg-muted/30 p-3">
                <span className="text-xs text-muted-foreground">
                  {t("platform:agents.preview.defaultBeta")}
                </span>
                <OutcomeBadge outcome={data.default_beta} />
              </div>
            </div>
            <div className="flex flex-col gap-2">
              <h3 className="text-xs font-medium text-muted-foreground">
                {t("platform:agents.preview.tenantsTitle")}
              </h3>
              {data.tenants.length === 0 ? (
                <p className="text-xs text-muted-foreground">
                  {t("platform:agents.preview.noTenants")}
                </p>
              ) : (
                <DataTable
                  columns={tenantColumns}
                  data={data.tenants}
                  isPending={false}
                  error={null}
                  getRowId={(r) => r.tenant_id}
                  empty={{ icon: BotIcon, title: t("platform:agents.preview.noTenants") }}
                />
              )}
            </div>
          </>
        ) : null}
      </CardContent>
    </Card>
  );
});

function OutcomeBadge({ outcome }: { outcome: ResolutionOutcome }) {
  const { t } = useTranslation(["platform"]);
  const variant =
    outcome.source === "none" || outcome.source === "fallback_image"
      ? "destructive"
      : outcome.source === "override"
        ? "default"
        : "secondary";
  return (
    <div className="flex flex-col gap-1">
      <div className="flex flex-wrap items-center gap-1.5">
        <span className="font-mono text-sm font-medium">{outcome.version ?? "—"}</span>
        <Badge variant={variant}>{t(`platform:agents.preview.sources.${outcome.source}`)}</Badge>
      </div>
      {outcome.warning === "override_platform_pending" ? (
        <span className="inline-flex items-center gap-1 text-xs text-muted-foreground">
          <InfoIcon className="size-3" />
          {t("platform:agents.preview.warnings.override_platform_pending")}
        </span>
      ) : outcome.warning === "no_compatible_version" ? (
        <span className="inline-flex items-center gap-1 text-xs text-destructive">
          <InfoIcon className="size-3" />
          {t("platform:agents.preview.warnings.no_compatible_version")}
        </span>
      ) : null}
    </div>
  );
}
