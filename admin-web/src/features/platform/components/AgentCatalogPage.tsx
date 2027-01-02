import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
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
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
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
import {
  BINARY_PLATFORMS,
  type BinaryPlatform,
  type BinaryRow,
  buildPackages,
  describePackages,
  type PackagesForm,
} from "~/features/agents/packages";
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
import { ReasonDialog } from "~/features/platform/components/ReasonDialog";
import {
  type CliOverrideDriver,
  RuntimeCliOverridesSection,
} from "~/features/platform/components/RuntimeCliOverridesSection";
import { UploadArtifactDialog } from "~/features/platform/components/UploadArtifactDialog";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Agent = components["schemas"]["AgentDefinition"];
type Version = components["schemas"]["AgentVersion"];
type Runtime = components["schemas"]["RuntimeVersion"];
type CliSource = components["schemas"]["AgentPackageSettings"]["cli_source"];
type AutoPublishMode = NonNullable<components["schemas"]["AgentVersionPolicy"]["auto_publish"]>;
type ResolutionOutcome = components["schemas"]["AgentVersionResolutionOutcome"];
type TenantPreview = components["schemas"]["AgentTenantResolutionPreview"];

const SEMVER_RE = /^\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$/;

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
  const activeKey =
    (requested && items.some((a) => a.key === requested) ? requested : items[0]?.key) ?? "";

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
      ) : items.length === 0 ? (
        <p className="text-sm text-muted-foreground">{t("agents:empty")}</p>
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
          {items.map((a) => (
            <TabsContent key={a.key} value={a.key} className="flex flex-col gap-6 pt-4">
              <AgentTabPanel
                key={a.key}
                agent={a}
                defaultRuntime={defaultRuntime}
                runtimes={runtimes.data?.items ?? []}
                cliSource={packageSettings.data?.cli_source ?? "image"}
                status={status}
                channel={channel}
                onFilterChange={onFilterChange}
              />
            </TabsContent>
          ))}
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
      <ConfirmDialog
        open={pendingMode !== null}
        onOpenChange={(open) => {
          if (!open) {
            setPendingMode(null);
            update.reset();
          }
        }}
        title={t("platform:agents.cliSource.confirmTitle")}
        description={
          pendingMode
            ? t("platform:agents.cliSource.confirmDescription", {
                mode: t(`platform:agents.cliSource.modes.${pendingMode}`),
              })
            : ""
        }
        error={update.error ? <ErrorAlert error={update.error} /> : null}
        confirmLabel={t("platform:agents.cliSource.confirmAction")}
        onConfirm={() => update.mutateAsync(pendingMode ?? mode)}
      />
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
            <RuntimeCliOverridesSection
              filterDriver={overrideDriver}
              title={t("platform:agents.overrides.title")}
              description={t("platform:agents.overrides.description")}
              invalidateKeys={[catalogKeys.resolutionPreviewAll(agent.key)]}
              npmPackage={agent.npm_package ?? null}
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
        <EditAgentDisplayNameDialog agent={agent} onClose={() => setRenaming(false)} />
      ) : null}
      {adding ? (
        <AddVersionDialog
          agent={agent}
          runtimes={runtimes}
          defaultAttachPackages={cliSource === "managed"}
          onClose={() => setAdding(false)}
        />
      ) : null}
      {uploading ? (
        <UploadArtifactDialog
          agentKey={agent.key}
          agentName={agent.display_name}
          version={uploading.version}
          onClose={() => setUploading(null)}
        />
      ) : null}
      {blocking ? (
        <ReasonDialog
          title={t("platform:agents.blockTitle", { version: blocking.version })}
          description={t("platform:agents.blockDescription")}
          label={t("platform:reason")}
          confirmLabel={t("platform:agents.block")}
          onConfirm={(reason) => block.mutateAsync({ version: blocking, reason })}
          onClose={() => setBlocking(null)}
        />
      ) : null}
    </div>
  );
}

function EditAgentDisplayNameDialog({ agent, onClose }: { agent: Agent; onClose: () => void }) {
  const { t } = useTranslation(["platform", "common"]);
  const [name, setName] = useState(agent.display_name);
  const [touched, setTouched] = useState(false);
  const trimmed = name.trim();
  const runeCount = Array.from(trimmed).length;
  const valid = runeCount >= 1 && runeCount <= 100;
  const invalid = touched && !valid;
  const changed = trimmed !== agent.display_name;

  const save = useApiMutation({
    mutationFn: () =>
      api.agents.update({
        path: { agent: agent.key },
        body: { display_name: trimmed },
      }),
    invalidate: [catalogKeys.agents()],
    success: t("platform:agents.rename.saved", { name: trimmed }),
    toastError: false,
    onSuccess: onClose,
  });

  const guard = useDirtyGuard({
    dirty: name !== agent.display_name,
    blocked: save.isPending,
    onClose,
  });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("platform:agents.rename.title")}</DialogTitle>
          <DialogDescription>
            {t("platform:agents.rename.description", { key: agent.key })}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            setTouched(true);
            if (valid && changed && !save.isPending) save.mutate(undefined);
          }}
        >
          <FieldGroup>
            {save.error ? <ErrorAlert error={save.error} /> : null}
            <Field data-invalid={invalid}>
              <FieldLabel htmlFor="agent-display-name">
                {t("platform:agents.rename.label")}
              </FieldLabel>
              <Input
                id="agent-display-name"
                aria-invalid={invalid}
                value={name}
                disabled={save.isPending}
                onChange={(e) => {
                  setName(e.target.value);
                  setTouched(true);
                }}
                onBlur={() => setTouched(true)}
              />
              {invalid ? <FieldError>{t("platform:agents.rename.invalid")}</FieldError> : null}
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={save.isPending}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={!valid || !changed || save.isPending}>
                {save.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.save")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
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

const EMPTY_ROW: BinaryRow = { url: "", checksum: "", command: "" };

function AddVersionDialog({
  agent,
  runtimes,
  defaultAttachPackages,
  onClose,
}: {
  agent: Agent;
  runtimes: Runtime[];
  defaultAttachPackages: boolean;
  onClose: () => void;
}) {
  const { t } = useTranslation(["platform", "agents", "common"]);
  const queryClient = useQueryClient();
  const acp = agent.kind === "acp";
  const npmPackage = agent.acp?.npm_package ?? agent.npm_package;
  const binaryOnly = !acp && !npmPackage;
  const [version, setVersion] = useState("");
  const [runtime, setRuntime] = useState("");
  const [publishStable, setPublishStable] = useState(false);
  const [attachPackages, setAttachPackages] = useState(acp || defaultAttachPackages);
  const [dist, setDist] = useState<PackagesForm["kind"]>(
    binaryOnly || !npmPackage ? "binary" : "npm",
  );
  const [npm, setNpm] = useState("");
  const [npmTouched, setNpmTouched] = useState(false);
  const [integrity, setIntegrity] = useState("");
  const [binary, setBinary] = useState<Record<BinaryPlatform, BinaryRow>>({
    "linux-x64": EMPTY_ROW,
    "linux-arm64": EMPTY_ROW,
  });
  const [stepDone, setStepDone] = useState<{
    version: string;
    created: boolean;
    verified: boolean;
  } | null>(null);

  const effectiveDist: PackagesForm["kind"] = binaryOnly ? "binary" : dist;
  const validVersion = version.length > 0 && version.length <= 64 && SEMVER_RE.test(version);
  const npmSpec = npmTouched ? npm : npmPackage && version ? `${npmPackage}@${version}` : npm;
  const includePackages = acp || attachPackages;
  const packages = includePackages
    ? buildPackages(
        effectiveDist === "npm"
          ? { kind: "npm", npm: npmSpec, integrity }
          : { kind: "binary", binary },
        version,
        npmPackage,
      )
    : undefined;
  const hasPackageInput =
    npmTouched ||
    integrity !== "" ||
    BINARY_PLATFORMS.some(
      (p) => binary[p].url !== "" || (binary[p].checksum ?? "") !== "" || binary[p].command !== "",
    );
  const valid = validVersion && (packages === undefined || packages.ok);
  const setRow = (platform: BinaryPlatform, field: keyof BinaryRow, value: string) =>
    setBinary((b) => ({ ...b, [platform]: { ...b[platform], [field]: value.trim() } }));

  const invalidateVersionViews = () => {
    void queryClient.invalidateQueries({ queryKey: catalogKeys.versions(agent.key) });
    void queryClient.invalidateQueries({ queryKey: catalogKeys.resolutionPreviewAll(agent.key) });
  };

  const add = useApiMutation({
    mutationFn: async () => {
      let progress = stepDone?.created ? stepDone : { version, created: false, verified: false };
      if (!progress.created) {
        await api.agents.createVersion({
          path: { agent: agent.key },
          body: {
            version: progress.version,
            compatible_runtime: runtime || undefined,
            packages: packages?.ok ? packages.value : undefined,
          },
        });
        progress = { ...progress, created: true };
        setStepDone(progress);
        invalidateVersionViews();
      }
      if (!acp && publishStable) {
        if (!progress.verified) {
          await api.agents.verifyVersion({
            path: { agent: agent.key, version: progress.version },
          });
          progress = { ...progress, verified: true };
          setStepDone(progress);
          invalidateVersionViews();
        }
        await api.agents.publishVersion({
          path: { agent: agent.key, version: progress.version },
          body: { channel: "stable" },
        });
      }
    },
    invalidate: [catalogKeys.versions(agent.key), catalogKeys.resolutionPreviewAll(agent.key)],
    success:
      !acp && publishStable
        ? t("platform:agents.addedAndPublished", { version })
        : t("platform:agents.added", { version }),
    onSuccess: onClose,
    toastError: false,
  });

  const runtimeOptions = runtimes
    .filter((r) => r.status === "published" || r.status === "testing")
    .map((r) => `>=${r.version.replace(/^v/, "")}`);
  const runtimeListId = `agent-runtime-list-${agent.key}`;

  const creationLocked = Boolean(stepDone?.created);
  const fieldsDisabled = creationLocked || add.isPending;
  const dirty =
    !creationLocked &&
    (version !== "" ||
      runtime !== "" ||
      npm !== "" ||
      integrity !== "" ||
      BINARY_PLATFORMS.some(
        (p) =>
          binary[p].url !== "" || (binary[p].checksum ?? "") !== "" || binary[p].command !== "",
      ));
  const guard = useDirtyGuard({ dirty, blocked: add.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent
        className={
          includePackages
            ? "max-h-[85vh] overflow-y-auto sm:max-w-xl"
            : "max-h-[85vh] overflow-y-auto sm:max-w-md"
        }
      >
        <DialogHeader>
          <DialogTitle>
            {t("platform:agents.addVersionTitle", { name: agent.display_name })}
          </DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {add.error ? <ErrorAlert error={add.error} /> : null}
          {creationLocked ? (
            <Alert>
              <InfoIcon />
              <AlertDescription>
                {stepDone?.verified
                  ? t("platform:agents.retryPublishNotice", { version: stepDone.version })
                  : t("platform:agents.retryVerifyPublishNotice", { version: stepDone?.version })}
              </AlertDescription>
            </Alert>
          ) : null}
          <Field data-invalid={version !== "" && !validVersion}>
            <FieldLabel htmlFor="agent-version">{t("agents:fields.version")}</FieldLabel>
            <Input
              id="agent-version"
              className="font-mono"
              placeholder="2.1.340"
              disabled={fieldsDisabled}
              value={version}
              onChange={(e) => setVersion(e.target.value.trim())}
            />
            {version !== "" && !validVersion ? (
              <FieldDescription>{t("platform:agents.validation.semver")}</FieldDescription>
            ) : null}
          </Field>
          <Field>
            <FieldLabel htmlFor="agent-runtime">{t("agents:fields.runtime")}</FieldLabel>
            <Input
              id="agent-runtime"
              list={runtimeOptions.length > 0 ? runtimeListId : undefined}
              className="font-mono"
              placeholder=">=0.3.0"
              disabled={fieldsDisabled}
              value={runtime}
              onChange={(e) => setRuntime(e.target.value)}
            />
            {runtimeOptions.length > 0 ? (
              <datalist id={runtimeListId}>
                {runtimeOptions.map((opt) => (
                  <option key={opt} value={opt} />
                ))}
              </datalist>
            ) : null}
            <FieldDescription>{t("platform:agents.runtimeHelp")}</FieldDescription>
          </Field>
          {acp ? null : (
            <>
              <Field orientation="horizontal">
                <Checkbox
                  id="agent-publish-stable"
                  disabled={fieldsDisabled}
                  checked={publishStable}
                  onCheckedChange={(checked) => setPublishStable(checked === true)}
                />
                <FieldContent>
                  <FieldLabel htmlFor="agent-publish-stable">
                    {t("platform:agents.publishStableNow")}
                  </FieldLabel>
                  <FieldDescription>{t("platform:agents.publishStableNowHelp")}</FieldDescription>
                </FieldContent>
              </Field>
              <Field orientation="horizontal">
                <Checkbox
                  id="agent-attach-packages"
                  disabled={fieldsDisabled}
                  checked={attachPackages}
                  onCheckedChange={(checked) => setAttachPackages(checked === true)}
                />
                <FieldContent>
                  <FieldLabel htmlFor="agent-attach-packages">
                    {t("platform:agents.packages.optionalToggle")}
                  </FieldLabel>
                  <FieldDescription>
                    {t("platform:agents.packages.optionalToggleHelp")}
                  </FieldDescription>
                </FieldContent>
              </Field>
            </>
          )}
          {includePackages ? (
            <>
              <Field>
                <FieldLabel>{t("platform:agents.packages.distribution")}</FieldLabel>
                <OptionSelect
                  label={t("platform:agents.packages.distribution")}
                  disabled={fieldsDisabled || binaryOnly}
                  value={effectiveDist}
                  options={[
                    ...(binaryOnly
                      ? []
                      : [{ value: "npm", label: t("platform:agents.packages.npm") }]),
                    { value: "binary", label: t("platform:agents.packages.binary") },
                  ]}
                  onChange={(v) => setDist(v === "npm" ? "npm" : "binary")}
                />
                {binaryOnly ? (
                  <FieldDescription>
                    {t("platform:runtimes.cliOverrides.binaryOnlyHint")}
                  </FieldDescription>
                ) : null}
              </Field>
              {effectiveDist === "npm" ? (
                <>
                  <Field>
                    <FieldLabel htmlFor="agent-npm">
                      {t("platform:agents.packages.npmSpec")}
                    </FieldLabel>
                    <Input
                      id="agent-npm"
                      className="font-mono"
                      disabled={fieldsDisabled}
                      placeholder={`${npmPackage ?? "package"}@${version || "x.y.z"}`}
                      value={npmSpec}
                      onChange={(e) => {
                        setNpmTouched(true);
                        setNpm(e.target.value.trim());
                      }}
                    />
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="agent-integrity">
                      {t("platform:agents.packages.integrity")}
                    </FieldLabel>
                    <Input
                      id="agent-integrity"
                      className="font-mono"
                      disabled={fieldsDisabled}
                      placeholder="sha512-…"
                      value={integrity}
                      onChange={(e) => setIntegrity(e.target.value.trim())}
                    />
                    <FieldDescription>
                      {t("platform:agents.packages.integrityHelp")}
                    </FieldDescription>
                  </Field>
                </>
              ) : (
                BINARY_PLATFORMS.map((platform) => (
                  <div key={platform} className="flex flex-col gap-2 rounded-lg bg-muted/30 p-3">
                    <span className="font-mono text-xs font-medium text-foreground">
                      {platform}
                    </span>
                    <Field>
                      <FieldLabel htmlFor={`agent-bin-${platform}-url`}>
                        {t("platform:agents.packages.urlLabel")}
                      </FieldLabel>
                      <Input
                        id={`agent-bin-${platform}-url`}
                        className="font-mono"
                        disabled={fieldsDisabled}
                        placeholder="https://…"
                        aria-label={t("platform:agents.packages.url", { platform })}
                        value={binary[platform].url}
                        onChange={(e) => setRow(platform, "url", e.target.value)}
                      />
                    </Field>
                    <Field>
                      <FieldLabel htmlFor={`agent-bin-${platform}-checksum`}>
                        {t("platform:agents.packages.checksumLabel")}
                      </FieldLabel>
                      <Input
                        id={`agent-bin-${platform}-checksum`}
                        className="font-mono"
                        disabled={fieldsDisabled}
                        placeholder={t("platform:agents.packages.checksumPlaceholder")}
                        aria-label={t("platform:agents.packages.checksum", { platform })}
                        value={binary[platform].checksum ?? ""}
                        onChange={(e) => setRow(platform, "checksum", e.target.value)}
                      />
                    </Field>
                    <Field>
                      <FieldLabel htmlFor={`agent-bin-${platform}-command`}>
                        {t("platform:agents.packages.commandLabel")}
                      </FieldLabel>
                      <Input
                        id={`agent-bin-${platform}-command`}
                        className="font-mono"
                        disabled={fieldsDisabled}
                        placeholder={agent.key === "antigravity" ? "antigravity" : "bin/agent"}
                        aria-label={t("platform:agents.packages.command", { platform })}
                        value={binary[platform].command}
                        onChange={(e) => setRow(platform, "command", e.target.value)}
                      />
                    </Field>
                  </div>
                ))
              )}
              {packages && !packages.ok && (validVersion || hasPackageInput) ? (
                <FieldError>{t(`platform:agents.packages.errors.${packages.error}`)}</FieldError>
              ) : null}
            </>
          ) : null}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={add.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={(!creationLocked && !valid) || add.isPending}
            onClick={() => add.mutate()}
          >
            {add.isPending ? <Spinner data-icon="inline-start" /> : null}
            {creationLocked
              ? stepDone?.verified
                ? t("platform:agents.retryPublish")
                : t("platform:agents.retryVerifyPublish")
              : t("common:actions.add")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
