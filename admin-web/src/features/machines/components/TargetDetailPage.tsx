import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { LayersIcon, PlusIcon } from "~/components/icons";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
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
import { Textarea } from "~/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  machineKeys,
  nodeMutationFilters,
  nodesQuery,
  reclaimablePlacementsQuery,
  sandboxDriversQuery,
  targetQuery,
  tenantHeaders,
} from "~/features/machines/api";
import { PoolBadge } from "~/features/machines/components/PoolBadge";
import { TrustedHostBadge } from "~/features/machines/components/TrustedHostBadge";
import type { Visibility } from "~/features/machines/components/VisibilityEditor";
import { formatLabels, parseLabels } from "~/features/machines/labels";
import {
  isPoolTenant,
  isReadOnlyPool,
  POOL_SANDBOX_LEVELS,
  poolSandboxLevel,
} from "~/features/machines/pool";
import { sandboxDriverDisplayName } from "~/features/machines/sandboxCapabilities";
import { type AnyTargetTab, POOL_TARGET_TABS, TARGET_TABS } from "~/features/machines/search";
import { platformKeys } from "~/features/platform/api";
import { useCurrentAccess } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";
import type { Namespace } from "~/i18n";

type Target = components["schemas"]["Target"];

const SANDBOX_LEVELS: readonly Target["min_sandbox_level"][] = ["standard", "gvisor", "kata"];
const PLATFORM_NS: readonly Namespace[] = ["platform"];
const SANDBOX_SWITCHES_NS: readonly Namespace[] = ["sandboxSwitches"];

const loadConnectTargetWizard = () =>
  import("~/features/machines/components/ConnectTargetWizard").then((m) => ({
    default: m.ConnectTargetWizard,
  }));
const loadK8sCredentialCard = () =>
  import("~/features/machines/components/K8sCredentialCard").then((m) => ({
    default: m.K8sCredentialCard,
  }));
const loadSandboxTargetCard = () =>
  import("~/features/machines/components/SandboxTargetCard").then((m) => ({
    default: m.SandboxTargetCard,
  }));
const loadEgressReapplyCard = () =>
  import("~/features/machines/components/EgressReapplyCard").then((m) => ({
    default: m.EgressReapplyCard,
  }));
const loadClusterCard = () =>
  import("~/features/machines/components/ClusterCard").then((m) => ({
    default: m.ClusterCard,
  }));
const loadReclaimablePlacementsCard = () =>
  import("~/features/machines/components/ReclaimablePlacementsCard").then((m) => ({
    default: m.ReclaimablePlacementsCard,
  }));
const loadTargetPoolGrantsTab = () =>
  import("~/features/machines/components/TargetPoolGrantsTab").then((m) => ({
    default: m.TargetPoolGrantsTab,
  }));
const loadNodesTable = () =>
  import("~/features/machines/components/NodesTable").then((m) => ({
    default: m.NodesTable,
  }));
const loadVisibilityEditor = () =>
  import("~/features/machines/components/VisibilityEditor").then((m) => ({
    default: m.VisibilityEditor,
  }));

type TargetRole = NonNullable<Target["role"]>;

type TargetDetailPageProps = {
  tenant: string;
  targetId: string;
  tab: AnyTargetTab;
  onTabChange: (tab: AnyTargetTab) => void;
};
type AccessCardProps = { tenant: string; target: Target };
type SettingsCardProps = {
  tenant: string;
  target: Target;
  hasNodes: boolean;
  nodesDeleteBlocked: boolean;
  pool: boolean;
  onDeleted: () => void;
};

export function TargetDetailPage({ tenant, targetId, tab, onTabChange }: TargetDetailPageProps) {
  const { t, i18n } = useTranslation(["machines", "nav"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const canViewInstances = useCan("instances.view");
  const managePool = isPoolTenant(tenant);
  const tabs: readonly AnyTargetTab[] = managePool ? POOL_TARGET_TABS : TARGET_TABS;
  const current = tabs.includes(tab) ? tab : "nodes";
  const isNodesTab = current === "nodes";
  const needsNodes = current === "nodes" || current === "settings";
  const query = useQuery(targetQuery(tenant, targetId));
  const readOnly = query.data ? isReadOnlyPool(query.data, tenant) : false;
  const driversQuery = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: !managePool && query.data?.type === "sandbox",
    retry: false,
  });
  const baseNodesQuery = nodesQuery(tenant, targetId);
  const nodes = useQuery({
    ...baseNodesQuery,
    enabled: query.data !== undefined && !readOnly && query.data.type !== "sandbox" && needsNodes,
    refetchInterval: isNodesTab ? baseNodesQuery.refetchInterval : false,
  });
  const settingsScopeKey =
    current === "settings" && query.data !== undefined && !readOnly && query.data.type !== "sandbox"
      ? `${tenant}\0${targetId}`
      : null;
  const currentNodesUpdateCount =
    queryClient.getQueryState(baseNodesQuery.queryKey)?.dataUpdateCount ?? 0;
  const [settingsVisit, setSettingsVisit] = useState<{
    scopeKey: string | null;
    seq: number;
    needsRefetch: boolean;
    enteredUpdateCount: number;
  }>({ scopeKey: null, seq: 0, needsRefetch: false, enteredUpdateCount: 0 });
  const [verifiedSettingsSeq, setVerifiedSettingsSeq] = useState(0);
  let activeSettingsVisit = settingsVisit;
  if (settingsScopeKey !== settingsVisit.scopeKey) {
    const hadPriorResult = nodes.dataUpdatedAt > 0 || nodes.errorUpdatedAt > 0;
    activeSettingsVisit = {
      scopeKey: settingsScopeKey,
      seq: settingsScopeKey ? settingsVisit.seq + 1 : settingsVisit.seq,
      needsRefetch: Boolean(settingsScopeKey && hadPriorResult),
      enteredUpdateCount: currentNodesUpdateCount,
    };
    setSettingsVisit(activeSettingsVisit);
  }
  useEffect(() => {
    if (!settingsScopeKey || !activeSettingsVisit.needsRefetch) return;
    let cancelled = false;
    const seq = activeSettingsVisit.seq;
    void queryClient
      .fetchQuery({
        ...nodesQuery(tenant, targetId),
        staleTime: 0,
      })
      .then(
        () => {
          if (!cancelled) setVerifiedSettingsSeq(seq);
        },
        () => {},
      );
    return () => {
      cancelled = true;
    };
  }, [
    settingsScopeKey,
    activeSettingsVisit.needsRefetch,
    activeSettingsVisit.seq,
    queryClient,
    tenant,
    targetId,
  ]);
  const recoveredDuringVisit =
    nodes.isSuccess && currentNodesUpdateCount > activeSettingsVisit.enteredUpdateCount;
  const settingsNodesUnverified =
    activeSettingsVisit.needsRefetch &&
    verifiedSettingsSeq !== activeSettingsVisit.seq &&
    !recoveredDuringVisit;
  const hasNodes =
    query.data !== undefined &&
    query.data.type !== "sandbox" &&
    (nodes.data ? nodes.data.items.length > 0 : query.data.nodes_total > 0);
  const nodesDeleteBlocked =
    query.data !== undefined &&
    query.data.type !== "sandbox" &&
    (settingsNodesUnverified ||
      !nodes.isSuccess ||
      nodes.isError ||
      nodes.isRefetchError ||
      nodes.isFetching ||
      hasNodes);
  const reclaimable = useQuery({
    ...reclaimablePlacementsQuery(tenant, targetId),
    enabled: query.data !== undefined && !readOnly && current === "reclaimable",
    retry: false,
  });
  const reclaimableCount = reclaimable.data?.items.length ?? 0;
  const [addNode, setAddNode] = useState(false);
  const backToList = () =>
    managePool
      ? navigate({ to: "/platform/pool" })
      : navigate({ to: "/t/$tenantSlug/targets", params: { tenantSlug: tenant } });
  const sandboxDriverName = query.data?.sandbox
    ? sandboxDriverDisplayName(query.data.sandbox.driver, driversQuery.data?.items, (key) =>
        i18n.exists(`machines:sandbox.drivers.${key}`)
          ? t(`machines:sandbox.drivers.${key}` as never)
          : undefined,
      )
    : null;
  const showEgressReapply =
    query.data?.type === "sandbox" &&
    query.data.sandbox !== undefined &&
    query.data.sandbox.egress_mode !== "platform" &&
    (query.data.sandbox.capabilities.egress_profiles === true ||
      query.data.sandbox.egress_modes.includes("platform"));

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        {managePool ? (
          <BackLink to="/platform/pool">{t("nav:items.pool")}</BackLink>
        ) : (
          <BackLink to="/t/$tenantSlug/targets" params={{ tenantSlug: tenant }}>
            {t("nav:items.targets")}
          </BackLink>
        )}
        {query.isPending ? (
          <Skeleton className="h-7 w-48" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        ) : (
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-3">
              <h1 className="text-xl font-medium tracking-tight">{query.data.name}</h1>
              <StatusBadge kind="target" status={query.data.status} />
              <span className="text-xs text-muted-foreground">
                {t(`machines:types.${query.data.type}`)}
              </span>
              {sandboxDriverName ? <Badge variant="secondary">{sandboxDriverName}</Badge> : null}
              {query.data.type === "ssh" ? <TrustedHostBadge /> : null}
              {query.data.role === "builder" ? (
                <Badge variant="outline">{t("machines:builder.roles.builder")}</Badge>
              ) : null}
              {readOnly ? <PoolBadge /> : null}
            </div>
            {!managePool && canViewInstances ? (
              <Button
                variant="outline"
                size="sm"
                nativeButton={false}
                render={
                  <Link
                    to="/t/$tenantSlug/instances"
                    params={{ tenantSlug: tenant }}
                    search={{ target: targetId }}
                  />
                }
              >
                <LayersIcon data-icon="inline-start" />
                {t("machines:actions.viewInstances")}
              </Button>
            ) : null}
          </div>
        )}
      </div>
      {query.data && readOnly ? <PoolTargetCard target={query.data} /> : null}
      {query.data && !readOnly ? (
        <Tabs value={current} onValueChange={(v) => onTabChange(v as AnyTargetTab)}>
          <TabsList variant="line">
            {tabs.map((x) => (
              <TabsTrigger key={x} value={x}>
                {x === "nodes" && query.data.type === "sandbox"
                  ? t("machines:tabs.sandbox")
                  : t(`machines:tabs.${x}`)}
                {x === "reclaimable" && reclaimableCount > 0 ? (
                  <Badge
                    variant="ghost"
                    className="bg-warning/10 text-warning-foreground tabular-nums"
                  >
                    {reclaimableCount}
                  </Badge>
                ) : null}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent value="nodes" className="flex flex-col gap-3 pt-4">
            {query.data.access_mode === "api" ? (
              <LazyPanelBoundary
                load={loadK8sCredentialCard}
                componentProps={{ tenant, targetId }}
              />
            ) : null}
            {query.data.type === "sandbox" ? (
              <LazyPanelBoundary
                key={[
                  tenant,
                  targetId,
                  query.data.sandbox?.driver,
                  query.data.sandbox?.configuration_revision,
                ].join(":")}
                load={loadSandboxTargetCard}
                componentProps={{ tenant, target: query.data }}
              />
            ) : null}
            {showEgressReapply ? (
              <LazyPanelBoundary
                load={loadEgressReapplyCard}
                namespaces={SANDBOX_SWITCHES_NS}
                componentProps={{ tenant, targetId }}
              />
            ) : null}
            {query.data.type === "sandbox" ? null : (
              <LazyPanelBoundary
                load={loadNodesTable}
                fallback={<Skeleton className="h-48 w-full" />}
                componentProps={{
                  tenant,
                  targetId,
                  nodes: nodes.data?.items,
                  isPending: nodes.isPending,
                  error: nodes.error,
                  onRetry: () => void nodes.refetch(),
                  toolbar:
                    query.data.access_mode !== "api" &&
                    (query.data.type !== "kubernetes" ||
                      (nodes.data && nodes.data.items.length === 0)) ? (
                      <Button size="sm" onClick={() => setAddNode(true)}>
                        <PlusIcon data-icon="inline-start" />
                        {query.data.type === "kubernetes"
                          ? t("machines:wizard.issue")
                          : t("machines:addNode")}
                      </Button>
                    ) : null,
                  empty: {
                    title: t("machines:emptyNodes.title"),
                    description:
                      query.data.type === "kubernetes"
                        ? t("machines:emptyNodes.kubernetesDescription")
                        : t("machines:emptyNodes.description"),
                  },
                }}
              />
            )}
            {nodes.data?.items[0]?.cluster ? (
              <LazyPanelBoundary
                load={loadClusterCard}
                componentProps={{ cluster: nodes.data.items[0].cluster }}
              />
            ) : null}
          </TabsContent>
          <TabsContent value="reclaimable" className="pt-4">
            {current === "reclaimable" ? (
              <LazyPanelBoundary
                load={loadReclaimablePlacementsCard}
                componentProps={{ tenant, targetId }}
              />
            ) : null}
          </TabsContent>
          {managePool ? (
            <TabsContent value="grants" className="pt-4">
              {current === "grants" ? (
                <LazyPanelBoundary
                  load={loadTargetPoolGrantsTab}
                  namespaces={PLATFORM_NS}
                  componentProps={{ target: query.data }}
                />
              ) : null}
            </TabsContent>
          ) : (
            <TabsContent value="access" className="pt-4">
              {current === "access" ? (
                <AccessCard key={query.data.id} tenant={tenant} target={query.data} />
              ) : null}
            </TabsContent>
          )}
          <TabsContent value="settings" className="pt-4">
            {current === "settings" ? (
              <SettingsCard
                key={JSON.stringify({
                  id: query.data.id,
                  name: query.data.name,
                  level: query.data.min_sandbox_level,
                  labels: query.data.labels,
                  role: query.data.role ?? "instances",
                  build: query.data.build_enabled ?? false,
                })}
                tenant={tenant}
                target={query.data}
                hasNodes={hasNodes}
                nodesDeleteBlocked={nodesDeleteBlocked}
                pool={managePool}
                onDeleted={() => void backToList()}
              />
            ) : null}
          </TabsContent>
        </Tabs>
      ) : null}
      {query.data && !readOnly && addNode ? (
        <LazyDialogBoundary
          key={query.data.id}
          load={loadConnectTargetWizard}
          componentProps={{
            tenant,
            pool: managePool,
            open: addNode,
            onOpenChange: setAddNode,
            existing: query.data,
          }}
          onClose={() => setAddNode(false)}
        />
      ) : null}
    </div>
  );
}

type PoolTargetCardProps = { target: Target };

function PoolTargetCard({ target }: PoolTargetCardProps) {
  const { t } = useTranslation("machines");
  const rows = [
    { label: t("fields.type"), value: t(`types.${target.type}`) },
    { label: t("fields.status"), value: <StatusBadge kind="target" status={target.status} /> },
    {
      label: t("fields.nodes"),
      value: (
        <span className="tabular-nums">
          {t("nodesReady", { ready: target.nodes_ready, total: target.nodes_total })}
        </span>
      ),
    },
    {
      label: t("pool.effectiveSandbox"),
      value: (
        <span>
          {t(`sandboxLevels.${poolSandboxLevel(target.min_sandbox_level)}`, {
            defaultValue: poolSandboxLevel(target.min_sandbox_level),
          })}
        </span>
      ),
    },
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("pool.detailTitle")}</CardTitle>
      </CardHeader>
      <CardContent>
        <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-3 text-sm">
          {rows.map((r) => (
            <div key={r.label} className="contents">
              <dt className="text-muted-foreground">{r.label}</dt>
              <dd>{r.value}</dd>
            </div>
          ))}
        </dl>
      </CardContent>
    </Card>
  );
}

function AccessCard({ tenant, target }: AccessCardProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [value, setValue] = useState<Visibility>({
    mode: target.visibility,
    project_ids: target.project_ids,
  });
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.setVisibility({
        path: { target: target.id },
        headers: tenantHeaders(tenant),
        body: value,
      }),
    invalidate: [machineKeys.target(tenant, target.id), machineKeys.targetLists(tenant)],
    success: t("machines:visibility.saved"),
  });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("machines:visibility.label")}</CardTitle>
      </CardHeader>
      <CardContent>
        <LazyPanelBoundary
          load={loadVisibilityEditor}
          componentProps={{ tenant, value, onChange: setValue }}
          fallback={<Skeleton className="h-24 w-full" />}
        />
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={save.isPending || (value.mode === "projects" && value.project_ids.length === 0)}
          onClick={() => save.mutate()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {t("common:actions.save")}
        </Button>
      </CardFooter>
    </Card>
  );
}

function SettingsCard({
  tenant,
  target,
  hasNodes,
  nodesDeleteBlocked,
  pool,
  onDeleted,
}: SettingsCardProps) {
  const { t } = useTranslation(["machines", "common"]);
  const queryClient = useQueryClient();
  const access = useCurrentAccess();
  const superAdmin = pool || access?.isSuperAdmin === true;
  const [name, setName] = useState(target.name);
  const [level, setLevel] = useState(target.min_sandbox_level);
  const [labelsText, setLabelsText] = useState(formatLabels(target.labels));
  const [role, setRole] = useState<TargetRole>(target.role ?? "instances");
  const [buildEnabled, setBuildEnabled] = useState(target.build_enabled ?? false);
  const [deleting, setDeleting] = useState(false);
  const labels = parseLabels(labelsText);
  const editableSandboxLevel = pool || target.type === "docker" || target.type === "kubernetes";
  const showBuilder = superAdmin && (target.type === "docker" || target.type === "kubernetes");
  const sandboxLevelOptions = pool ? POOL_SANDBOX_LEVELS : SANDBOX_LEVELS;
  const sandboxHasInstances =
    target.type === "sandbox" && (target.sandbox?.running_instances ?? 0) > 0;
  const deleteDisabled = nodesDeleteBlocked || sandboxHasInstances;
  const initialLabelsText = formatLabels(target.labels);
  const roleChanged = showBuilder && pool && role !== (target.role ?? "instances");
  const buildEnabledChanged =
    showBuilder && !pool && buildEnabled !== (target.build_enabled ?? false);
  const dirty =
    name.trim() !== target.name ||
    labelsText !== initialLabelsText ||
    (editableSandboxLevel && level !== target.min_sandbox_level) ||
    roleChanged ||
    buildEnabledChanged;
  const update = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: target.id },
        headers: tenantHeaders(tenant),
        body: {
          name: name.trim(),
          labels: labels.labels,
          ...(editableSandboxLevel ? { min_sandbox_level: level } : {}),
          ...(roleChanged ? { role } : {}),
          ...(buildEnabledChanged ? { build_enabled: buildEnabled } : {}),
        },
      }),
    invalidate: [machineKeys.target(tenant, target.id), machineKeys.targetLists(tenant)],
    success: t("machines:saved"),
    toastError: false,
  });
  const remove = useApiMutation({
    mutationFn: () =>
      api.targets.delete({ path: { target: target.id }, headers: tenantHeaders(tenant) }),
    invalidate: pool ? [platformKeys.poolGrants()] : [],
    invalidateFilters: () => nodeMutationFilters(tenant, target.id),
    success: t("machines:deleted"),
    onSuccess: onDeleted,
  });
  return (
    <div className="flex flex-col gap-6">
      <Card>
        <form
          noValidate
          onSubmit={(e) => {
            e.preventDefault();
            if (dirty && name.trim() !== "" && labels.invalid.length === 0 && !update.isPending) {
              update.mutate();
            }
          }}
        >
          <CardHeader>
            <CardTitle>{t("machines:tabs.settings")}</CardTitle>
            <CardDescription>
              {t("machines:settingsDescription", {
                level: t(`machines:sandboxLevels.${target.min_sandbox_level}`, {
                  defaultValue: target.min_sandbox_level,
                }),
              })}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              {update.error ? (
                <ErrorAlert
                  error={update.error}
                  message={
                    isApiError(update.error, "INVALID_STATE")
                      ? t("machines:builder.errors.INVALID_STATE")
                      : undefined
                  }
                />
              ) : null}
              <Field data-invalid={name.trim() === ""}>
                <FieldLabel htmlFor="target-edit-name">{t("machines:fields.name")}</FieldLabel>
                <Input
                  id="target-edit-name"
                  maxLength={100}
                  value={name}
                  disabled={update.isPending}
                  onChange={(e) => setName(e.target.value)}
                />
              </Field>
              {editableSandboxLevel ? (
                <Field>
                  <FieldLabel>{t("machines:fields.minSandbox")}</FieldLabel>
                  <OptionSelect
                    label={t("machines:fields.minSandbox")}
                    value={level}
                    disabled={update.isPending}
                    options={sandboxLevelOptions.map((x) => ({
                      value: x,
                      label: t(`machines:sandboxLevels.${x}`, { defaultValue: x }),
                    }))}
                    onChange={(v) => {
                      if (v === "standard" || v === "gvisor" || v === "kata") setLevel(v);
                    }}
                  />
                  <FieldDescription>
                    {pool ? t("machines:pool.sandboxHelp") : t("machines:minSandboxHelp")}
                  </FieldDescription>
                </Field>
              ) : null}
              <Field data-invalid={labels.invalid.length > 0}>
                <FieldLabel htmlFor="target-edit-labels">{t("machines:fields.labels")}</FieldLabel>
                <Textarea
                  id="target-edit-labels"
                  rows={2}
                  value={labelsText}
                  disabled={update.isPending}
                  onChange={(e) => setLabelsText(e.target.value)}
                />
                <FieldDescription>{t("machines:labelsHelp")}</FieldDescription>
                {labels.invalid.length > 0 ? (
                  <FieldError>
                    {t("machines:validation.labels", { items: labels.invalid.join(", ") })}
                  </FieldError>
                ) : null}
              </Field>
              {showBuilder ? (
                <div className="flex flex-col gap-3 border-t pt-4">
                  <p className="text-sm font-medium">{t("machines:builder.title")}</p>
                  {target.type === "kubernetes" ? (
                    <FieldDescription>{t("machines:builder.kubernetesHelp")}</FieldDescription>
                  ) : null}
                  {pool ? (
                    <Field>
                      <FieldLabel>{t("machines:builder.role")}</FieldLabel>
                      <ToggleGroup
                        variant="outline"
                        aria-label={t("machines:builder.role")}
                        value={[role]}
                        disabled={update.isPending}
                        onValueChange={(v) => {
                          const next = v[0] as TargetRole | undefined;
                          if (next) setRole(next);
                        }}
                      >
                        <ToggleGroupItem value="instances">
                          {t("machines:builder.roles.instances")}
                        </ToggleGroupItem>
                        <ToggleGroupItem value="builder">
                          {t("machines:builder.roles.builder")}
                        </ToggleGroupItem>
                      </ToggleGroup>
                      <FieldDescription>{t(`machines:builder.roleHelp.${role}`)}</FieldDescription>
                    </Field>
                  ) : (
                    <Field orientation="horizontal">
                      <Switch
                        id="target-build-enabled"
                        checked={buildEnabled}
                        disabled={update.isPending}
                        onCheckedChange={setBuildEnabled}
                      />
                      <FieldContent>
                        <FieldLabel htmlFor="target-build-enabled">
                          {t("machines:builder.buildEnabled")}
                        </FieldLabel>
                        <FieldDescription>
                          {t("machines:builder.buildEnabledHelp")}
                        </FieldDescription>
                      </FieldContent>
                    </Field>
                  )}
                </div>
              ) : null}
            </FieldGroup>
          </CardContent>
          <CardFooter className="justify-end">
            <Button
              type="submit"
              disabled={
                !dirty || name.trim() === "" || labels.invalid.length > 0 || update.isPending
              }
            >
              {update.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.save")}
            </Button>
          </CardFooter>
        </form>
      </Card>
      <Card className="ring-destructive/40">
        <CardHeader>
          <CardTitle>{t("machines:delete.title")}</CardTitle>
          {hasNodes ? (
            <CardDescription>{t("machines:delete.hasNodes")}</CardDescription>
          ) : sandboxHasInstances ? (
            <CardDescription>{t("machines:delete.hasInstances")}</CardDescription>
          ) : null}
        </CardHeader>
        <CardFooter className="justify-end border-destructive/30 bg-destructive/5">
          <Button variant="destructive" disabled={deleteDisabled} onClick={() => setDeleting(true)}>
            {t("machines:delete.action")}
          </Button>
        </CardFooter>
      </Card>
      <ConfirmDialog
        open={deleting}
        onOpenChange={setDeleting}
        title={t("machines:delete.confirmTitle")}
        description={t("machines:delete.confirmDescription", { name: target.name })}
        confirmLabel={t("machines:delete.action")}
        confirmDisabled={deleteDisabled}
        destructive
        typeToConfirm={target.name}
        onConfirm={async () => {
          if (deleteDisabled) {
            throw new Error("Target deletion is currently blocked");
          }
          if (target.type !== "sandbox") {
            const state = queryClient.getQueryState<{ items: unknown[] }>(
              machineKeys.nodes(tenant, target.id),
            );
            if (
              !state ||
              state.status !== "success" ||
              state.error != null ||
              state.fetchStatus === "fetching" ||
              (state.data?.items.length ?? 0) > 0
            ) {
              throw new Error("Target deletion requires confirmed empty nodes");
            }
            const fresh = await queryClient.fetchQuery({
              ...nodesQuery(tenant, target.id),
              staleTime: 0,
            });
            if (fresh.items.length > 0) {
              throw new Error("Target deletion requires confirmed empty nodes");
            }
          }
          return remove.mutateAsync();
        }}
      />
    </div>
  );
}
