import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import {
  MoreHorizontalIcon,
  PackageIcon,
  PlusIcon,
  RotateCcwIcon,
  SearchIcon,
  TriangleAlertIcon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { LazyDeferredDialog, LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { desktopReleasePolicyQuery } from "~/features/desktop-releases/api";
import { platformKeys, runtimesQuery, systemSettingsQuery } from "~/features/platform/api";
import { findDesktopPolicyMismatches } from "~/features/platform/desktopPolicyAlignment";
import { runtimeFeatureKey, type RuntimeFeature } from "~/features/platform/runtimeFeatures";
import { RUNTIME_TABS, type RuntimeTab } from "~/features/platform/search";
import { isVerificationGateError } from "~/features/platform/verification";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import type { Namespace } from "~/i18n";

export {
  type ManifestValidationIssue,
  type ParseOfflineManifestResult,
  parseOfflineManifest,
} from "~/features/platform/runtimeManifest";

type Runtime = components["schemas"]["RuntimeVersion"];

const POLICY_TAB_NAMESPACES: readonly Namespace[] = ["agents", "settings"];

const loadRuntimeRolloutsSection = () =>
  import("~/features/platform/components/RuntimeRolloutsSection").then((m) => ({
    default: m.RuntimeRolloutsSection,
  }));
const loadRuntimeCliOverridesSection = () =>
  import("~/features/platform/components/RuntimeCliOverridesSection").then((m) => ({
    default: m.RuntimeCliOverridesSection,
  }));
const loadPlatformT3PolicyCard = () =>
  import("~/features/platform/components/PlatformT3PolicyCard").then((m) => ({
    default: m.PlatformT3PolicyCard,
  }));
const loadRuntimeRegistrationSettingsCard = () =>
  import("~/features/platform/components/RuntimeRegistrationSettingsCard").then((m) => ({
    default: m.RuntimeRegistrationSettingsCard,
  }));
const loadRuntimeVerificationSettingsCard = () =>
  import("~/features/platform/components/RuntimeVerificationSettingsCard").then((m) => ({
    default: m.RuntimeVerificationSettingsCard,
  }));
const loadRuntimeVerificationsDialog = () =>
  import("~/features/platform/components/RuntimeVerificationsDialog").then((m) => ({
    default: m.RuntimeVerificationsDialog,
  }));
const loadAddRuntimeDialog = () =>
  import("~/features/platform/components/AddRuntimeDialog").then((m) => ({
    default: m.AddRuntimeDialog,
  }));
const loadReasonDialog = () =>
  import("~/features/platform/components/ReasonDialog").then((m) => ({
    default: m.ReasonDialog,
  }));

type RuntimesPageProps = {
  tab?: RuntimeTab;
  status?: Runtime["status"];
  onTabChange?: (tab: RuntimeTab) => void;
  onStatusChange?: (status: Runtime["status"] | undefined) => void;
};

export function RuntimesPage({ tab, status, onTabChange, onStatusChange }: RuntimesPageProps = {}) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "nav", "common", "status"]);
  const [localTab, setLocalTab] = useState<RuntimeTab>("versions");
  const activeTab = tab ?? localTab;
  const setTab = (next: RuntimeTab) => {
    setLocalTab(next);
    onTabChange?.(next);
  };
  const query = useQuery(runtimesQuery());
  const desktopPolicies = useQuery(desktopReleasePolicyQuery());
  const desktopMismatches = findDesktopPolicyMismatches(
    query.data?.items,
    desktopPolicies.data?.items,
  );
  const [localStatusFilter, setLocalStatusFilter] = useState<Runtime["status"] | undefined>();
  const statusFilter = onStatusChange ? status : localStatusFilter;
  const setStatusFilter = (next: Runtime["status"] | undefined) => {
    setLocalStatusFilter(next);
    onStatusChange?.(next);
  };
  const [adding, setAdding] = useState(false);
  const [blocking, setBlocking] = useState<Runtime | null>(null);
  const [reports, setReports] = useState<Runtime | null>(null);
  const [forcing, setForcing] = useState<Runtime | null>(null);
  const [confirming, setConfirming] = useState<{
    rt: Runtime;
    op: "publish" | "setDefault" | "deprecate";
  } | null>(null);
  const invalidate = [platformKeys.runtimes()];
  const op = useApiMutation({
    mutationFn: (v: {
      rt: Runtime;
      op: "publish" | "setDefault" | "deprecate";
      force?: boolean;
      reason?: string;
    }) => {
      const path = { runtime_version: v.rt.version };
      if (v.op === "publish") return api.runtimes.publish({ path });
      if (v.op === "setDefault")
        return api.runtimes.setDefault({
          path,
          body: { force: v.force ?? false, reason: v.reason },
        });
      return api.runtimes.deprecate({ path });
    },
    invalidate,
    success: (_, v) => t(`platform:runtimes.done.${v.op}`, { version: v.rt.version }),
  });
  const verify = useApiMutation({
    mutationFn: (rt: Runtime) => api.runtimes.verify({ path: { runtime_version: rt.version } }),
    invalidate,
    success: t("platform:verification.started"),
    onSuccess: (_, rt) => setReports(rt),
  });
  const block = useApiMutation({
    mutationFn: (v: { rt: Runtime; reason: string }) =>
      api.runtimes.block({ path: { runtime_version: v.rt.version }, body: { reason: v.reason } }),
    invalidate,
    success: (_, v) => t("platform:runtimes.done.block", { version: v.rt.version }),
  });
  const columns: ColumnDef<Runtime>[] = [
    {
      id: "version",
      header: t("platform:runtimes.version"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <span className="flex items-center gap-1.5 font-mono font-medium">
            {row.original.version}
            {row.original.is_default ? <Badge>{t("platform:runtimes.default")}</Badge> : null}
          </span>
          {row.original.manifest_source ? (
            <span className="text-xs text-muted-foreground">
              {t(`platform:runtimes.sources.${row.original.manifest_source}`)}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "status",
      header: t("platform:runtimes.status"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <StatusBadge kind="runtime" status={row.original.status} className="w-fit" />
          {row.original.blocked_reason ? (
            <span className="text-muted-foreground">{row.original.blocked_reason}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "verification",
      header: t("platform:verification.latest"),
      cell: ({ row }) => (
        <StatusBadge
          kind="verification"
          status={row.original.latest_verification?.status ?? "none"}
        />
      ),
    },
    {
      id: "image",
      header: t("platform:runtimes.image"),
      cell: ({ row }) => (
        <span
          className="block max-w-80 truncate font-mono text-muted-foreground"
          title={row.original.image}
        >
          {row.original.image}
        </span>
      ),
    },
    {
      id: "t3",
      header: "T3",
      meta: { label: "T3" },
      cell: ({ row }) => {
        const rt = row.original;
        const digest = rt.settings_defaults_digest?.trim();
        const shortDigest = digest && digest.length > 12 ? digest.slice(0, 12) : digest;
        return (
          <div className="flex flex-col gap-1">
            <span className="font-mono">{rt.t3_version}</span>
            <div className="flex flex-wrap items-center gap-1">
              {rt.controlled_access_v2 === true ? (
                <Badge variant="secondary">{t("platform:runtimes.controlledAccessV2")}</Badge>
              ) : rt.controlled_access_v2_known && rt.controlled_access_v2 === false ? (
                <Badge variant="outline">{t("platform:runtimes.controlledAccessLegacy")}</Badge>
              ) : (
                <Badge variant="outline">{t("platform:runtimes.accessUnknown")}</Badge>
              )}
              {rt.metadata_revision !== undefined ? (
                <span>{t("platform:runtimes.revision", { revision: rt.metadata_revision })}</span>
              ) : null}
              {rt.manifest_version && rt.manifest_version !== rt.version ? (
                <span>
                  {t("platform:runtimes.manifestVersion", { version: rt.manifest_version })}
                </span>
              ) : null}
              {rt.t3_v2_migrations !== undefined ? (
                <Badge variant="outline" className="font-mono tabular-nums">
                  {t("platform:runtimes.v2MigrationsCount", {
                    count: rt.t3_v2_migrations.length,
                  })}
                </Badge>
              ) : null}
            </div>
            {shortDigest ? (
              <span className="font-mono text-xs text-muted-foreground" title={digest}>
                {t("platform:runtimes.settingsDigest", { digest: shortDigest })}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "installedClis",
      header: t("platform:runtimes.installedClis"),
      meta: { label: t("platform:runtimes.installedClis") },
      cell: ({ row }) => {
        const entries = Object.entries(row.original.installed_clis ?? {}).sort(([a], [b]) =>
          a.localeCompare(b),
        );
        if (entries.length === 0) {
          return (
            <span className="text-muted-foreground">{t("platform:runtimes.noInstalledClis")}</span>
          );
        }
        return (
          <div className="flex flex-wrap gap-1">
            {entries.map(([cli, ver]) => (
              <Badge key={cli} variant="outline" className="font-mono">
                {cli} {ver}
              </Badge>
            ))}
          </div>
        );
      },
    },
    {
      id: "features",
      header: t("platform:runtimes.features.label"),
      meta: { label: t("platform:runtimes.features.label") },
      cell: ({ row }) => <RuntimeFeatureBadges features={row.original.features} />,
    },
    {
      id: "agents",
      header: t("platform:runtimes.agentConstraints"),
      meta: { label: t("platform:runtimes.agentConstraints") },
      cell: ({ row }) => {
        const entries = Object.entries(row.original.agent_constraints ?? {});
        if (entries.length === 0) {
          return <span className="text-muted-foreground">{t("platform:runtimes.anyAgent")}</span>;
        }
        return (
          <div className="flex flex-wrap gap-1">
            {entries.map(([agent, range]) => (
              <Badge key={agent} variant="outline" className="font-mono">
                {agent} {range}
              </Badge>
            ))}
          </div>
        );
      },
    },
    {
      id: "client",
      header: t("platform:runtimes.minClient"),
      meta: { label: t("platform:runtimes.minClient") },
      cell: ({ row }) => (
        <span className="font-mono">{row.original.min_client_version || "—"}</span>
      ),
    },
    {
      id: "created",
      header: t("platform:agents.created"),
      meta: { label: t("platform:agents.created") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">{formatDate(row.original.created_at)}</span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => {
        const rt = row.original;
        const s = rt.status;
        return (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  disabled={op.isPending || verify.isPending}
                  aria-label={t("platform:actionsFor", { name: rt.version })}
                />
              }
            >
              <MoreHorizontalIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-44">
              <DropdownMenuGroup>
                <DropdownMenuItem
                  disabled={
                    s === "blocked" ||
                    rt.latest_verification?.status === "pending" ||
                    rt.latest_verification?.status === "running"
                  }
                  onClick={() => verify.mutate(rt)}
                >
                  {t("platform:verification.verify")}
                </DropdownMenuItem>
                <DropdownMenuItem onClick={() => setReports(rt)}>
                  {t("platform:verification.reports")}
                </DropdownMenuItem>
                {s === "testing" || s === "deprecated" ? (
                  <DropdownMenuItem
                    disabled={op.isPending}
                    onClick={() => setConfirming({ rt, op: "publish" })}
                  >
                    {t("platform:runtimes.publish")}
                  </DropdownMenuItem>
                ) : null}
                {s === "published" && !rt.is_default ? (
                  <DropdownMenuItem
                    disabled={op.isPending}
                    onClick={() => {
                      if (rt.latest_verification?.status !== "passed") {
                        setForcing(rt);
                        return;
                      }
                      setConfirming({ rt, op: "setDefault" });
                    }}
                  >
                    {t("platform:runtimes.setDefault")}
                  </DropdownMenuItem>
                ) : null}
                {s === "published" && !rt.is_default ? (
                  <DropdownMenuItem
                    disabled={op.isPending}
                    onClick={() => setConfirming({ rt, op: "deprecate" })}
                  >
                    {t("platform:runtimes.deprecate")}
                  </DropdownMenuItem>
                ) : null}
              </DropdownMenuGroup>
              {s !== "blocked" && !rt.is_default ? (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuGroup>
                    <DropdownMenuItem variant="destructive" onClick={() => setBlocking(rt)}>
                      {t("platform:runtimes.block")}
                    </DropdownMenuItem>
                  </DropdownMenuGroup>
                </>
              ) : null}
              {rt.is_default ? (
                <DropdownMenuGroup>
                  <DropdownMenuItem disabled>
                    {t("platform:runtimes.defaultLocked")}
                  </DropdownMenuItem>
                </DropdownMenuGroup>
              ) : null}
            </DropdownMenuContent>
          </DropdownMenu>
        );
      },
    },
  ];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.runtimes")}
        actions={
          activeTab === "versions" ? (
            <Button onClick={() => setAdding(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("platform:runtimes.add")}
            </Button>
          ) : undefined
        }
      />
      <Tabs value={activeTab} onValueChange={(v) => setTab(v as RuntimeTab)}>
        <TabsList variant="line">
          {RUNTIME_TABS.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`platform:runtimes.tabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="versions" className="flex flex-col gap-4 pt-4">
          {desktopMismatches.length > 0 ? (
            <Alert data-testid="runtime-desktop-policy-warning">
              <TriangleAlertIcon />
              <AlertTitle>{t("platform:runtimes.desktopPolicyWarning.title")}</AlertTitle>
              <AlertDescription className="flex flex-col gap-1.5">
                <p>{t("platform:runtimes.desktopPolicyWarning.description")}</p>
                <ul className="list-disc pl-4 text-xs">
                  {desktopMismatches.map((m) => (
                    <li key={`${m.runtimeVersion}:${m.channel}:${m.reason}`}>
                      {t(`platform:runtimes.desktopPolicyWarning.${m.reason}`, {
                        runtime: m.runtimeVersion,
                        required: m.requiredClient,
                        channel: t(`platform:desktop.channels.${m.channel}`),
                        actual: m.actual ?? "",
                      })}
                    </li>
                  ))}
                </ul>
              </AlertDescription>
            </Alert>
          ) : null}
          <DataTable
            columns={columns}
            data={
              query.data?.items
                ? statusFilter
                  ? query.data.items.filter((rt) => rt.status === statusFilter)
                  : query.data.items
                : undefined
            }
            isPending={query.isPending}
            error={query.error}
            onRetry={() => void query.refetch()}
            getRowId={(r) => r.id}
            toolbar={
              <>
                <FilterSelect
                  label={t("platform:runtimes.status")}
                  allLabel={t("platform:runtimes.allStatuses")}
                  value={statusFilter}
                  options={(["testing", "published", "deprecated", "blocked"] as const).map(
                    (s) => ({
                      value: s,
                      label: t(`status:runtime.${s}`),
                    }),
                  )}
                  onChange={(v) => setStatusFilter(v as Runtime["status"] | undefined)}
                />
                {statusFilter ? (
                  <Button variant="ghost" size="sm" onClick={() => setStatusFilter(undefined)}>
                    <RotateCcwIcon data-icon="inline-start" />
                    {t("common:actions.resetFilters")}
                  </Button>
                ) : null}
              </>
            }
            empty={
              statusFilter
                ? {
                    icon: SearchIcon,
                    title: t("common:table.noMatch"),
                    action: (
                      <Button
                        variant="outline"
                        size="sm"
                        onClick={() => setStatusFilter(undefined)}
                      >
                        {t("common:actions.resetFilters")}
                      </Button>
                    ),
                  }
                : {
                    icon: PackageIcon,
                    title: t("platform:runtimes.empty"),
                    description: t("platform:runtimes.emptyDescription"),
                    action: (
                      <Button onClick={() => setAdding(true)}>
                        <PlusIcon data-icon="inline-start" />
                        {t("platform:runtimes.emptyAction")}
                      </Button>
                    ),
                  }
            }
          />
        </TabsContent>
        <TabsContent value="rollouts" className="pt-4">
          {activeTab === "rollouts" ? (
            <LazyPanelBoundary
              load={loadRuntimeRolloutsSection}
              componentProps={{
                onVersions: () => setTab("versions"),
                versions: query.data?.items ?? [],
              }}
            />
          ) : null}
        </TabsContent>
        <TabsContent value="cli-overrides" className="pt-4">
          {activeTab === "cli-overrides" ? (
            <LazyPanelBoundary
              load={loadRuntimeCliOverridesSection}
              componentProps={{ readOnly: true }}
            />
          ) : null}
        </TabsContent>
        <TabsContent value="policy" className="flex flex-col gap-6 pt-4">
          {activeTab === "policy" ? (
            <>
              <LazyPanelBoundary
                load={loadPlatformT3PolicyCard}
                namespaces={POLICY_TAB_NAMESPACES}
                componentProps={{}}
              />
              <LazyPanelBoundary
                load={loadRuntimeRegistrationSettingsCard}
                namespaces={POLICY_TAB_NAMESPACES}
                componentProps={{}}
              />
              <RuntimeVerificationSection />
            </>
          ) : null}
        </TabsContent>
      </Tabs>
      {adding ? (
        <LazyDeferredDialog
          load={loadAddRuntimeDialog}
          componentProps={{ onClose: () => setAdding(false) }}
          onClose={() => setAdding(false)}
        />
      ) : null}
      {reports ? (
        <LazyDialogBoundary
          load={loadRuntimeVerificationsDialog}
          componentProps={{ version: reports.version, onClose: () => setReports(null) }}
          onClose={() => setReports(null)}
        />
      ) : null}
      {confirming ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setConfirming(null)}
          title={t(`platform:runtimes.confirm.${confirming.op}Title`, {
            version: confirming.rt.version,
          })}
          description={t(`platform:runtimes.confirm.${confirming.op}Description`)}
          confirmLabel={t(`platform:runtimes.${confirming.op}`)}
          destructive={confirming.op === "deprecate"}
          onConfirm={async () => {
            const target = confirming;
            try {
              await op.mutateAsync(target);
            } catch (error) {
              if (target.op === "setDefault" && isVerificationGateError(error)) {
                setConfirming(null);
                setForcing(target.rt);
                return;
              }
              throw error;
            }
          }}
        />
      ) : null}
      {forcing ? (
        <LazyDeferredDialog
          load={loadReasonDialog}
          componentProps={{
            title: t("platform:verification.force"),
            description: t("platform:verification.gateHelp"),
            label: t("platform:verification.reason"),
            confirmLabel: t("platform:verification.force"),
            maxLength: 500,
            onConfirm: (reason: string) =>
              op.mutateAsync({ rt: forcing, op: "setDefault", force: true, reason }),
            onClose: () => setForcing(null),
          }}
          onClose={() => setForcing(null)}
        />
      ) : null}
      {blocking ? (
        <LazyDeferredDialog
          load={loadReasonDialog}
          componentProps={{
            title: t("platform:runtimes.blockTitle", { version: blocking.version }),
            description: t("platform:runtimes.blockDescription"),
            label: t("platform:reason"),
            confirmLabel: t("platform:runtimes.block"),
            onConfirm: (reason: string) => block.mutateAsync({ rt: blocking, reason }),
            onClose: () => setBlocking(null),
          }}
          onClose={() => setBlocking(null)}
        />
      ) : null}
    </div>
  );
}

function RuntimeVerificationSection() {
  const { t } = useTranslation("platform");
  const settings = useQuery(systemSettingsQuery());
  if (settings.isPending || settings.isError) {
    return (
      <Card data-testid="runtime-verification-settings-card">
        <CardHeader>
          <CardTitle>{t("verification.settingsTitle")}</CardTitle>
        </CardHeader>
        <CardContent>
          {settings.isPending ? (
            <Skeleton className="h-40" />
          ) : (
            <ErrorAlert error={settings.error} onRetry={() => void settings.refetch()} />
          )}
        </CardContent>
      </Card>
    );
  }
  return (
    <LazyPanelBoundary
      key={`verification:${JSON.stringify(settings.data.verification ?? null)}`}
      load={loadRuntimeVerificationSettingsCard}
      namespaces={POLICY_TAB_NAMESPACES}
      componentProps={{ settings: settings.data }}
    />
  );
}

type RuntimeFeatureBadgesProps = { features: RuntimeFeature[] };

function RuntimeFeatureBadges({ features }: RuntimeFeatureBadgesProps) {
  const { t } = useTranslation("platform");
  if (features.length === 0)
    return <span className="text-muted-foreground">{t("runtimes.features.none")}</span>;
  return (
    <span className="flex flex-wrap gap-1">
      {features.map((feature) => {
        const key = runtimeFeatureKey(feature);
        return (
          <Badge key={feature} variant="outline" title={feature}>
            {key ? t(`runtimes.features.items.${key}.label`) : feature}
          </Badge>
        );
      })}
    </span>
  );
}
