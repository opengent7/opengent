import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import {
  ChevronDownIcon,
  ChevronRightIcon,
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
import { AdvancedSection } from "~/components/AdvancedSection";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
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
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { Textarea } from "~/components/ui/textarea";
import { desktopReleasePolicyQuery } from "~/features/desktop-releases/api";
import { platformKeys, runtimesQuery, systemSettingsQuery } from "~/features/platform/api";
import { PlatformT3PolicyCard } from "~/features/platform/components/PlatformT3PolicyCard";
import { ReasonDialog } from "~/features/platform/components/ReasonDialog";
import { RuntimeCliOverridesSection } from "~/features/platform/components/RuntimeCliOverridesSection";
import { RuntimeRegistrationSettingsCard } from "~/features/platform/components/RuntimeRegistrationSettingsCard";
import { RuntimeRolloutsSection } from "~/features/platform/components/RuntimeRolloutsSection";
import { RuntimeVerificationSettingsCard } from "~/features/platform/components/RuntimeVerificationSettingsCard";
import { RuntimeVerificationsDialog } from "~/features/platform/components/RuntimeVerificationsDialog";
import { findDesktopPolicyMismatches } from "~/features/platform/desktopPolicyAlignment";
import {
  missingTrustedIssuer,
  RUNTIME_FEATURES,
  runtimeFeatureKey,
  type RuntimeFeature,
} from "~/features/platform/runtimeFeatures";
import { RUNTIME_TABS, type RuntimeTab } from "~/features/platform/search";
import { isVerificationGateError } from "~/features/platform/verification";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Runtime = components["schemas"]["RuntimeVersion"];
type RuntimeManifest = components["schemas"]["RuntimeManifest"];
const IMAGE = /^[^@\s]+@sha256:[0-9a-f]{64}$/;
const VERSION_RE = /^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/;

function isValidRuntimeVersion(raw: string): boolean {
  const v = raw.trim();
  return VERSION_RE.test(v) && v.toLowerCase() !== "latest";
}

export type ManifestValidationIssue =
  | { code: "syntax"; detail: string }
  | {
      code:
        | "notObject"
        | "schema"
        | "version"
        | "t3_version"
        | "features"
        | "runtime_agent_version"
        | "min_client_version"
        | "variant"
        | "cli_order"
        | "clis"
        | "settings_defaults_digest"
        | "t3_v2_migrations"
        | "controlled_access_v2";
    };

export type ParseOfflineManifestResult =
  | { ok: true; value?: RuntimeManifest }
  | { ok: false; issues: ManifestValidationIssue[] };

export function parseOfflineManifest(raw: string): ParseOfflineManifestResult {
  const trimmed = raw.trim();
  if (!trimmed) return { ok: true };
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch (err) {
    return {
      ok: false,
      issues: [{ code: "syntax", detail: err instanceof Error ? err.message : String(err) }],
    };
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
    return { ok: false, issues: [{ code: "notObject" }] };
  }
  const obj = parsed as Record<string, unknown>;
  const issues: ManifestValidationIssue[] = [];

  if (obj.schema !== 1) issues.push({ code: "schema" });
  if (typeof obj.version !== "string" || !isValidRuntimeVersion(obj.version)) {
    issues.push({ code: "version" });
  }
  if (typeof obj.t3_version !== "string" || !VERSION_RE.test(obj.t3_version.trim())) {
    issues.push({ code: "t3_version" });
  }
  if (
    !Array.isArray(obj.features) ||
    !obj.features.every((f): f is RuntimeFeature => typeof f === "string")
  ) {
    issues.push({ code: "features" });
  }
  if (
    obj.runtime_agent_version !== undefined &&
    (typeof obj.runtime_agent_version !== "string" ||
      (obj.runtime_agent_version.trim() !== "" &&
        !VERSION_RE.test(obj.runtime_agent_version.trim())))
  ) {
    issues.push({ code: "runtime_agent_version" });
  }
  if (
    obj.min_client_version !== undefined &&
    (typeof obj.min_client_version !== "string" ||
      (obj.min_client_version.trim() !== "" && !VERSION_RE.test(obj.min_client_version.trim())))
  ) {
    issues.push({ code: "min_client_version" });
  }
  if (obj.variant !== undefined && typeof obj.variant !== "string") {
    issues.push({ code: "variant" });
  }
  if (
    obj.cli_order !== undefined &&
    (!Array.isArray(obj.cli_order) ||
      !obj.cli_order.every(
        (item): item is string => typeof item === "string" && item.trim() !== "",
      ))
  ) {
    issues.push({ code: "cli_order" });
  }
  if (obj.clis !== undefined) {
    if (
      !obj.clis ||
      typeof obj.clis !== "object" ||
      Array.isArray(obj.clis) ||
      !Object.values(obj.clis).every((v) => typeof v === "string")
    ) {
      issues.push({ code: "clis" });
    }
  }
  if (
    obj.settings_defaults_digest !== undefined &&
    typeof obj.settings_defaults_digest !== "string"
  ) {
    issues.push({ code: "settings_defaults_digest" });
  }
  if (
    obj.t3_v2_migrations !== undefined &&
    (!Array.isArray(obj.t3_v2_migrations) ||
      !obj.t3_v2_migrations.every(
        (n): n is number => typeof n === "number" && Number.isInteger(n) && n > 0,
      ))
  ) {
    issues.push({ code: "t3_v2_migrations" });
  }
  if (obj.controlled_access_v2 !== undefined && typeof obj.controlled_access_v2 !== "boolean") {
    issues.push({ code: "controlled_access_v2" });
  }

  if (issues.length > 0) return { ok: false, issues };

  const manifest: RuntimeManifest = {
    schema: 1,
    version: (obj.version as string).trim(),
    t3_version: (obj.t3_version as string).trim(),
    features: obj.features as RuntimeFeature[],
  };
  if (typeof obj.runtime_agent_version === "string" && obj.runtime_agent_version.trim() !== "") {
    manifest.runtime_agent_version = obj.runtime_agent_version.trim();
  }
  if (typeof obj.min_client_version === "string") {
    manifest.min_client_version = obj.min_client_version.trim();
  }
  if (typeof obj.variant === "string" && obj.variant.trim() !== "") {
    manifest.variant = obj.variant.trim();
  }
  if (Array.isArray(obj.cli_order)) {
    manifest.cli_order = obj.cli_order as string[];
  }
  if (obj.clis !== undefined) {
    manifest.clis = obj.clis as Record<string, string>;
  }
  if (
    typeof obj.settings_defaults_digest === "string" &&
    obj.settings_defaults_digest.trim() !== ""
  ) {
    manifest.settings_defaults_digest = obj.settings_defaults_digest.trim();
  }
  if (Array.isArray(obj.t3_v2_migrations)) {
    manifest.t3_v2_migrations = obj.t3_v2_migrations as number[];
  }
  if (typeof obj.controlled_access_v2 === "boolean") {
    manifest.controlled_access_v2 = obj.controlled_access_v2;
  }
  return { ok: true, value: manifest };
}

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
          <RuntimeRolloutsSection
            onVersions={() => setTab("versions")}
            versions={query.data?.items ?? []}
          />
        </TabsContent>
        <TabsContent value="cli-overrides" className="pt-4">
          <RuntimeCliOverridesSection readOnly />
        </TabsContent>
        <TabsContent value="policy" className="flex flex-col gap-6 pt-4">
          <PlatformT3PolicyCard />
          <RuntimeRegistrationSettingsCard />
          <RuntimeVerificationSection />
        </TabsContent>
      </Tabs>
      {adding ? <AddRuntimeDialog onClose={() => setAdding(false)} /> : null}
      {reports ? (
        <RuntimeVerificationsDialog version={reports.version} onClose={() => setReports(null)} />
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
        <ReasonDialog
          title={t("platform:verification.force")}
          description={t("platform:verification.gateHelp")}
          label={t("platform:verification.reason")}
          confirmLabel={t("platform:verification.force")}
          maxLength={500}
          onConfirm={(reason) =>
            op.mutateAsync({ rt: forcing, op: "setDefault", force: true, reason })
          }
          onClose={() => setForcing(null)}
        />
      ) : null}
      {blocking ? (
        <ReasonDialog
          title={t("platform:runtimes.blockTitle", { version: blocking.version })}
          description={t("platform:runtimes.blockDescription")}
          label={t("platform:reason")}
          confirmLabel={t("platform:runtimes.block")}
          onConfirm={(reason) => block.mutateAsync({ rt: blocking, reason })}
          onClose={() => setBlocking(null)}
        />
      ) : null}
    </div>
  );
}

type AddRuntimeDialogProps = { onClose: () => void };

function AddRuntimeDialog({ onClose }: AddRuntimeDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const queryClient = useQueryClient();
  const [mode, setMode] = useState<"auto" | "manual">("auto");
  const [showOffline, setShowOffline] = useState(false);
  const [image, setImage] = useState("");
  const [versionOverride, setVersionOverride] = useState("");
  const [manifestText, setManifestText] = useState("");
  const [skipAutoVerify, setSkipAutoVerify] = useState(false);

  const [manual, setManual] = useState({
    version: "",
    t3_version: "",
    runtime_agent_version: "",
    min_client_version: "",
  });
  const [features, setFeatures] = useState<RuntimeFeature[]>([]);
  const [publishNow, setPublishNow] = useState(false);
  const [createdVersion, setCreatedVersion] = useState<string | null>(null);

  const imageOk = IMAGE.test(image);
  const activeVersionOverride = showOffline ? versionOverride : "";
  const activeManifest = showOffline ? parseOfflineManifest(manifestText) : { ok: true as const };
  const activeSkipAutoVerify = showOffline ? skipAutoVerify : false;
  const overrideOk = activeVersionOverride === "" || isValidRuntimeVersion(activeVersionOverride);
  const autoValid = imageOk && overrideOk && activeManifest.ok;
  const manualVersionOk = isValidRuntimeVersion(manual.version);
  const manualT3Ok = VERSION_RE.test(manual.t3_version.trim());
  const manualAgentOk =
    manual.runtime_agent_version === "" || VERSION_RE.test(manual.runtime_agent_version);
  const manualMinClientOk =
    manual.min_client_version === "" || VERSION_RE.test(manual.min_client_version);
  const manualValid =
    manualVersionOk && imageOk && manualT3Ok && manualAgentOk && manualMinClientOk;

  const registerFromImage = useApiMutation({
    mutationFn: () =>
      api.runtimes.registerFromImage({
        body: {
          image,
          version: activeVersionOverride || undefined,
          manifest: activeManifest.ok ? activeManifest.value : undefined,
          auto_verify: activeSkipAutoVerify ? false : undefined,
        },
      }),
    invalidate: [platformKeys.runtimes()],
    success: (res) => {
      if (!res.created) {
        return t("platform:runtimes.alreadyRegistered", { version: res.runtime.version });
      }
      if (res.verification_id) {
        return t("platform:runtimes.autoRegisteredAndVerifying", { version: res.runtime.version });
      }
      return t("platform:runtimes.autoRegistered", { version: res.runtime.version });
    },
    onSuccess: onClose,
    toastError: false,
  });

  const addManual = useApiMutation({
    mutationFn: async () => {
      let versionToPublish = createdVersion;
      if (!versionToPublish) {
        const created = await api.runtimes.create({
          body: {
            version: manual.version,
            image,
            t3_version: manual.t3_version.trim(),
            runtime_agent_version: manual.runtime_agent_version || undefined,
            min_client_version: manual.min_client_version || undefined,
            features: RUNTIME_FEATURES.filter((f) => features.includes(f)),
          },
        });
        versionToPublish = created.version;
        setCreatedVersion(created.version);
        void queryClient.invalidateQueries({ queryKey: platformKeys.runtimes() });
      }
      if (publishNow) {
        await api.runtimes.publish({ path: { runtime_version: versionToPublish } });
      }
      return versionToPublish;
    },
    invalidate: [platformKeys.runtimes()],
    success: publishNow
      ? t("platform:runtimes.addedAndPublished", { version: manual.version })
      : t("platform:runtimes.added", { version: manual.version }),
    onSuccess: onClose,
    toastError: false,
  });

  const creationLocked = createdVersion !== null;
  const fieldsDisabled = creationLocked || addManual.isPending;

  const manualField = (k: keyof typeof manual, label: string, placeholder?: string) => (
    <Field>
      <FieldLabel htmlFor={`rt-${k}`}>{label}</FieldLabel>
      <Input
        id={`rt-${k}`}
        className="font-mono"
        placeholder={placeholder}
        disabled={fieldsDisabled}
        value={manual[k]}
        onChange={(e) => setManual({ ...manual, [k]: e.target.value.trim() })}
      />
    </Field>
  );

  const submitting = mode === "auto" ? registerFromImage.isPending : addManual.isPending;
  const activeError = mode === "auto" ? registerFromImage.error : addManual.error;
  const canSubmit = mode === "auto" ? autoValid : creationLocked || manualValid;
  const dirty =
    !creationLocked &&
    (image !== "" ||
      versionOverride !== "" ||
      manifestText !== "" ||
      manual.version !== "" ||
      manual.t3_version !== "" ||
      manual.runtime_agent_version !== "" ||
      manual.min_client_version !== "");
  const guard = useDirtyGuard({ dirty, blocked: submitting, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:runtimes.add")}</DialogTitle>
        </DialogHeader>
        {activeError ? <ErrorAlert error={activeError} /> : null}
        {mode === "auto" ? (
          <FieldGroup>
            <p className="text-xs text-muted-foreground">
              {t("platform:runtimes.autoRegisterHint")}
            </p>
            <Field data-invalid={image !== "" && !imageOk}>
              <FieldLabel htmlFor="rt-image">{t("platform:runtimes.image")}</FieldLabel>
              <Input
                id="rt-image"
                className="font-mono"
                placeholder="registry.example.com/opengent/runtime@sha256:…"
                disabled={fieldsDisabled}
                value={image}
                onChange={(e) => setImage(e.target.value.trim())}
              />
              <FieldDescription>{t("platform:runtimes.imageHelp")}</FieldDescription>
              {image !== "" && !imageOk ? (
                <FieldError>{t("platform:runtimes.imageInvalid")}</FieldError>
              ) : null}
            </Field>
            <div>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="-ml-2 h-8 text-xs text-muted-foreground"
                aria-expanded={showOffline}
                onClick={() => setShowOffline((v) => !v)}
              >
                {showOffline ? (
                  <ChevronDownIcon data-icon="inline-start" />
                ) : (
                  <ChevronRightIcon data-icon="inline-start" />
                )}
                {t("platform:runtimes.offlineOptionsToggle")}
              </Button>
            </div>
            {showOffline ? (
              <>
                <Field data-invalid={versionOverride !== "" && !overrideOk}>
                  <FieldLabel htmlFor="rt-version-override">
                    {t("platform:runtimes.versionOverride")}
                  </FieldLabel>
                  <Input
                    id="rt-version-override"
                    className="font-mono"
                    placeholder="v0.4.0"
                    value={versionOverride}
                    onChange={(e) => setVersionOverride(e.target.value.trim())}
                  />
                  <FieldDescription>{t("platform:runtimes.versionOverrideHelp")}</FieldDescription>
                </Field>
                <Field data-invalid={!activeManifest.ok}>
                  <FieldLabel htmlFor="rt-manifest-json">
                    {t("platform:runtimes.manifestJson")}
                  </FieldLabel>
                  <Textarea
                    id="rt-manifest-json"
                    rows={5}
                    className="font-mono text-xs"
                    placeholder='{"schema":1,"version":"v0.4.0","t3_version":"0.1.15","features":["trusted_issuer"]}'
                    value={manifestText}
                    onChange={(e) => setManifestText(e.target.value)}
                  />
                  <FieldDescription>{t("platform:runtimes.manifestJsonHelp")}</FieldDescription>
                  {!activeManifest.ok ? (
                    <div className="flex flex-col gap-1" data-testid="manifest-validation-hints">
                      <FieldError>{t("platform:runtimes.manifestJsonInvalid")}</FieldError>
                      <ul className="list-disc pl-4 text-xs text-destructive">
                        {activeManifest.issues.map((issue) => (
                          <li key={issue.code}>
                            {issue.code === "syntax"
                              ? t("platform:runtimes.manifestErrors.syntax", {
                                  detail: issue.detail,
                                })
                              : t(`platform:runtimes.manifestErrors.${issue.code}`)}
                          </li>
                        ))}
                      </ul>
                    </div>
                  ) : null}
                </Field>
                <Field orientation="horizontal">
                  <Checkbox
                    id="rt-skip-auto-verify"
                    checked={skipAutoVerify}
                    onCheckedChange={(checked) => setSkipAutoVerify(checked === true)}
                  />
                  <FieldContent>
                    <FieldLabel htmlFor="rt-skip-auto-verify">
                      {t("platform:runtimes.skipAutoVerify")}
                    </FieldLabel>
                    <FieldDescription>{t("platform:runtimes.skipAutoVerifyHelp")}</FieldDescription>
                  </FieldContent>
                </Field>
              </>
            ) : null}
            <div>
              <Button
                type="button"
                variant="link"
                size="sm"
                className="h-auto p-0 text-xs text-muted-foreground"
                disabled={submitting}
                onClick={() => setMode("manual")}
              >
                {t("platform:runtimes.switchToManual")}
              </Button>
            </div>
          </FieldGroup>
        ) : (
          <FieldGroup>
            <div className="flex items-center justify-between gap-2">
              <p className="text-xs text-muted-foreground">
                {t("platform:runtimes.manualFallbackHint")}
              </p>
              <Button
                type="button"
                variant="link"
                size="sm"
                className="h-auto shrink-0 p-0 text-xs"
                disabled={submitting || creationLocked}
                onClick={() => setMode("auto")}
              >
                {t("platform:runtimes.switchToAuto")}
              </Button>
            </div>
            {creationLocked ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertDescription>
                  {t("platform:runtimes.retryPublishNotice", { version: createdVersion })}
                </AlertDescription>
              </Alert>
            ) : null}
            <div className="grid grid-cols-2 gap-3">
              {manualField("version", t("platform:runtimes.version"), "0.4.0")}
              {manualField("t3_version", t("platform:runtimes.t3"), "0.0.46")}
            </div>
            <Field data-invalid={image !== "" && !imageOk}>
              <FieldLabel htmlFor="rt-image">{t("platform:runtimes.image")}</FieldLabel>
              <Input
                id="rt-image"
                className="font-mono"
                placeholder="registry.example.com/opengent/runtime@sha256:…"
                disabled={fieldsDisabled}
                value={image}
                onChange={(e) => setImage(e.target.value.trim())}
              />
              <FieldDescription>{t("platform:runtimes.imageHelp")}</FieldDescription>
              {image !== "" && !imageOk ? (
                <FieldError>{t("platform:runtimes.imageInvalid")}</FieldError>
              ) : null}
            </Field>
            <div className="grid grid-cols-2 gap-3">
              {manualField("runtime_agent_version", t("platform:runtimes.agentVersion"))}
              {manualField("min_client_version", t("platform:runtimes.minClient"))}
            </div>
            <FieldSet>
              <FieldLegend variant="label">{t("platform:runtimes.features.label")}</FieldLegend>
              <FieldDescription>{t("platform:runtimes.features.help")}</FieldDescription>
              {RUNTIME_FEATURES.filter((f) => f !== "agent-packages").map((feature) => {
                const key = runtimeFeatureKey(feature);
                if (!key) return null;
                return (
                  <Field key={feature} orientation="horizontal">
                    <Checkbox
                      id={`rt-feature-${key}`}
                      disabled={fieldsDisabled}
                      checked={features.includes(feature)}
                      onCheckedChange={(checked) =>
                        setFeatures(
                          checked ? [...features, feature] : features.filter((f) => f !== feature),
                        )
                      }
                    />
                    <FieldContent>
                      <FieldLabel htmlFor={`rt-feature-${key}`}>
                        {t(`platform:runtimes.features.items.${key}.label`)}
                        <span aria-hidden className="font-mono font-normal text-muted-foreground">
                          {feature}
                        </span>
                      </FieldLabel>
                      <FieldDescription>
                        {t(`platform:runtimes.features.items.${key}.help`)}
                      </FieldDescription>
                    </FieldContent>
                  </Field>
                );
              })}
              <AdvancedSection
                title={t("platform:runtimes.features.deprecatedTitle")}
                description={t("platform:runtimes.features.deprecatedDescription")}
                defaultOpen={features.includes("agent-packages")}
              >
                <Field orientation="horizontal">
                  <Checkbox
                    id="rt-feature-agent_packages"
                    disabled={fieldsDisabled}
                    checked={features.includes("agent-packages")}
                    onCheckedChange={(checked) =>
                      setFeatures(
                        checked
                          ? [...features, "agent-packages"]
                          : features.filter((f) => f !== "agent-packages"),
                      )
                    }
                  />
                  <FieldContent>
                    <FieldLabel htmlFor="rt-feature-agent_packages">
                      {t("platform:runtimes.features.items.agent_packages.label")}
                      <span aria-hidden className="font-mono font-normal text-muted-foreground">
                        {"agent-packages"}
                      </span>
                    </FieldLabel>
                    <FieldDescription>
                      {t("platform:runtimes.features.items.agent_packages.help")}
                    </FieldDescription>
                  </FieldContent>
                </Field>
              </AdvancedSection>
              {missingTrustedIssuer(features) ? (
                <Alert>
                  <TriangleAlertIcon />
                  <AlertDescription>
                    {t("platform:runtimes.features.mcpNeedsTrustedIssuer")}
                  </AlertDescription>
                </Alert>
              ) : null}
            </FieldSet>
            <Field orientation="horizontal">
              <Checkbox
                id="rt-publish-now"
                disabled={fieldsDisabled}
                checked={publishNow}
                onCheckedChange={(checked) => setPublishNow(checked === true)}
              />
              <FieldContent>
                <FieldLabel htmlFor="rt-publish-now">
                  {t("platform:runtimes.publishNow")}
                </FieldLabel>
                <FieldDescription>{t("platform:runtimes.publishNowHelp")}</FieldDescription>
              </FieldContent>
            </Field>
          </FieldGroup>
        )}
        <DialogFooter>
          <Button variant="outline" disabled={submitting} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!canSubmit || submitting}
            onClick={() => (mode === "auto" ? registerFromImage.mutate() : addManual.mutate())}
          >
            {submitting ? <Spinner data-icon="inline-start" /> : null}
            {mode === "auto"
              ? t("platform:runtimes.registerFromImage")
              : creationLocked
                ? t("platform:runtimes.retryPublish")
                : t("common:actions.add")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}

function RuntimeVerificationSection() {
  const settings = useQuery(systemSettingsQuery());
  if (!settings.data) return null;
  return (
    <RuntimeVerificationSettingsCard
      key={`verification:${JSON.stringify(settings.data.verification ?? null)}`}
      settings={settings.data}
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
