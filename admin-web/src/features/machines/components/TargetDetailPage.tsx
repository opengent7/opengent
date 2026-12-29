import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { LayersIcon, PlusIcon, ShareIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { Textarea } from "~/components/ui/textarea";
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
import { BuilderCard } from "~/features/machines/components/BuilderCard";
import { ClusterCard } from "~/features/machines/components/ClusterCard";
import { ConnectTargetWizard } from "~/features/machines/components/ConnectTargetWizard";
import { K8sCredentialCard } from "~/features/machines/components/K8sCredentialCard";
import { ReclaimablePlacementsCard } from "~/features/machines/components/ReclaimablePlacementsCard";
import { SandboxTargetCard } from "~/features/machines/components/SandboxTargetCard";
import { EgressReapplyCard } from "~/features/machines/components/EgressReapplyCard";
import { NodesTable } from "~/features/machines/components/NodesTable";
import { PoolBadge } from "~/features/machines/components/PoolBadge";
import { TrustedHostBadge } from "~/features/machines/components/TrustedHostBadge";
import { VisibilityEditor, type Visibility } from "~/features/machines/components/VisibilityEditor";
import { formatLabels, parseLabels } from "~/features/machines/labels";
import {
  isPoolTenant,
  isReadOnlyPool,
  POOL_SANDBOX_LEVELS,
  poolSandboxLevel,
} from "~/features/machines/pool";
import { sandboxDriverDisplayName } from "~/features/machines/sandboxCapabilities";
import { type AnyTargetTab, POOL_TARGET_TABS, TARGET_TABS } from "~/features/machines/search";
import { platformKeys, poolGrantsQuery } from "~/features/platform/api";
import { PoolGrantDialog } from "~/features/platform/components/PoolGrantDialog";
import { useCurrentAccess } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];
type PoolGrant = components["schemas"]["PoolGrant"];

const SANDBOX_LEVELS: readonly Target["min_sandbox_level"][] = ["standard", "gvisor", "kata"];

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
  const navigate = useNavigate();
  const canViewInstances = useCan("instances.view");
  const managePool = isPoolTenant(tenant);
  const tabs: readonly AnyTargetTab[] = managePool ? POOL_TARGET_TABS : TARGET_TABS;
  const current = tabs.includes(tab) ? tab : "nodes";
  const isNodesTab = current === "nodes" || current === "settings";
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
    enabled: query.data !== undefined && !readOnly && query.data.type !== "sandbox" && isNodesTab,
    refetchInterval: isNodesTab ? baseNodesQuery.refetchInterval : false,
    staleTime: 0,
  });
  const hasNodes =
    query.data !== undefined &&
    query.data.type !== "sandbox" &&
    (nodes.data ? nodes.data.items.length > 0 : query.data.nodes_total > 0);
  const nodesDeleteBlocked =
    query.data !== undefined &&
    query.data.type !== "sandbox" &&
    (!nodes.isSuccess || nodes.isFetching || hasNodes);
  const reclaimable = useQuery({
    ...reclaimablePlacementsQuery(tenant, targetId),
    enabled: query.data !== undefined && !readOnly,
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
              <K8sCredentialCard tenant={tenant} targetId={targetId} />
            ) : null}
            {query.data.type === "sandbox" ? (
              <SandboxTargetCard
                key={[
                  tenant,
                  targetId,
                  query.data.sandbox?.driver,
                  query.data.sandbox?.configuration_revision,
                ].join(":")}
                tenant={tenant}
                target={query.data}
              />
            ) : null}
            {showEgressReapply ? <EgressReapplyCard tenant={tenant} targetId={targetId} /> : null}
            {query.data.type === "sandbox" ? null : (
              <NodesTable
                tenant={tenant}
                targetId={targetId}
                nodes={nodes.data?.items}
                isPending={nodes.isPending}
                error={nodes.error}
                onRetry={() => void nodes.refetch()}
                toolbar={
                  query.data.access_mode !== "api" &&
                  (query.data.type !== "kubernetes" ||
                    (nodes.data && nodes.data.items.length === 0)) ? (
                    <Button size="sm" onClick={() => setAddNode(true)}>
                      <PlusIcon data-icon="inline-start" />
                      {query.data.type === "kubernetes"
                        ? t("machines:wizard.issue")
                        : t("machines:addNode")}
                    </Button>
                  ) : null
                }
                empty={{
                  title: t("machines:emptyNodes.title"),
                  description:
                    query.data.type === "kubernetes"
                      ? t("machines:emptyNodes.kubernetesDescription")
                      : t("machines:emptyNodes.description"),
                }}
              />
            )}
            {nodes.data?.items[0]?.cluster ? (
              <ClusterCard cluster={nodes.data.items[0].cluster} />
            ) : null}
          </TabsContent>
          <TabsContent value="reclaimable" className="pt-4">
            <ReclaimablePlacementsCard tenant={tenant} targetId={targetId} />
          </TabsContent>
          {managePool ? (
            <TabsContent value="grants" className="pt-4">
              {current === "grants" ? <PoolTargetGrantsTab target={query.data} /> : null}
            </TabsContent>
          ) : (
            <TabsContent value="access" className="pt-4">
              <AccessCard key={query.data.id} tenant={tenant} target={query.data} />
            </TabsContent>
          )}
          <TabsContent value="settings" className="pt-4">
            <SettingsCard
              key={query.data.id}
              tenant={tenant}
              target={query.data}
              hasNodes={hasNodes}
              nodesDeleteBlocked={nodesDeleteBlocked}
              pool={managePool}
              onDeleted={() => void backToList()}
            />
          </TabsContent>
        </Tabs>
      ) : null}
      {query.data && !readOnly ? (
        <ConnectTargetWizard
          key={query.data.id}
          tenant={tenant}
          pool={managePool}
          open={addNode}
          onOpenChange={setAddNode}
          existing={query.data}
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
        <VisibilityEditor tenant={tenant} value={value} onChange={setValue} />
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
  const [deleting, setDeleting] = useState(false);
  const labels = parseLabels(labelsText);
  const editableSandboxLevel = pool || target.type === "docker" || target.type === "kubernetes";
  const sandboxLevelOptions = pool ? POOL_SANDBOX_LEVELS : SANDBOX_LEVELS;
  const sandboxHasInstances =
    target.type === "sandbox" && (target.sandbox?.running_instances ?? 0) > 0;
  const deleteDisabled = nodesDeleteBlocked || sandboxHasInstances;
  const update = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: target.id },
        headers: tenantHeaders(tenant),
        body: {
          name: name.trim(),
          labels: labels.labels,
          ...(editableSandboxLevel ? { min_sandbox_level: level } : {}),
        },
      }),
    invalidate: [machineKeys.target(tenant, target.id), machineKeys.targetLists(tenant)],
    success: t("machines:saved"),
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
            <Field data-invalid={name.trim() === ""}>
              <FieldLabel htmlFor="target-edit-name">{t("machines:fields.name")}</FieldLabel>
              <Input
                id="target-edit-name"
                maxLength={100}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </Field>
            {editableSandboxLevel ? (
              <Field>
                <FieldLabel>{t("machines:fields.minSandbox")}</FieldLabel>
                <OptionSelect
                  label={t("machines:fields.minSandbox")}
                  value={level}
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
                onChange={(e) => setLabelsText(e.target.value)}
              />
              <FieldDescription>{t("machines:labelsHelp")}</FieldDescription>
              {labels.invalid.length > 0 ? (
                <FieldError>
                  {t("machines:validation.labels", { items: labels.invalid.join(", ") })}
                </FieldError>
              ) : null}
            </Field>
          </FieldGroup>
        </CardContent>
        <CardFooter className="justify-end">
          <Button
            disabled={name.trim() === "" || labels.invalid.length > 0 || update.isPending}
            onClick={() => update.mutate()}
          >
            {update.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </Card>
      {superAdmin && (target.type === "docker" || target.type === "kubernetes") ? (
        <BuilderCard key={target.id} tenant={tenant} target={target} pool={pool} />
      ) : null}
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
        onConfirm={() => {
          if (deleteDisabled) {
            return Promise.reject(new Error("Target deletion is currently blocked"));
          }
          if (target.type !== "sandbox") {
            const state = queryClient.getQueryState<{ items: unknown[] }>(
              machineKeys.nodes(tenant, target.id),
            );
            if (
              !state ||
              state.status !== "success" ||
              state.fetchStatus === "fetching" ||
              (state.data?.items.length ?? 0) > 0
            ) {
              return Promise.reject(new Error("Target deletion requires confirmed empty nodes"));
            }
          }
          return remove.mutateAsync();
        }}
      />
    </div>
  );
}

function poolGrantAssignee(g: PoolGrant): string {
  return g.plan_id ? (g.plan_name ?? g.plan_id) : (g.tenant_name ?? g.tenant_id ?? "");
}

function PoolTargetGrantsTab({ target }: { target: Target }) {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDate } = useTimeZoneFormats();
  const grants = useQuery(poolGrantsQuery());
  const [granting, setGranting] = useState(false);
  const [revoking, setRevoking] = useState<PoolGrant | null>(null);
  const revoke = useApiMutation({
    mutationFn: (id: string) => api.poolGrants.delete({ path: { pool_grant: id } }),
    invalidate: [platformKeys.poolGrants()],
    success: t("platform:pool.grants.revoked"),
    onSuccess: () => setRevoking(null),
  });
  const rows = grants.data?.items.filter((g) => g.target_id === target.id);
  const columns: ColumnDef<PoolGrant>[] = [
    {
      id: "assignee",
      header: t("platform:pool.grants.assignee"),
      cell: ({ row }) => (
        <div className="flex items-center gap-2">
          <Badge variant="outline">
            {t(
              row.original.plan_id
                ? "platform:pool.grants.kinds.plan"
                : "platform:pool.grants.kinds.tenant",
            )}
          </Badge>
          <span>{poolGrantAssignee(row.original)}</span>
        </div>
      ),
    },
    {
      id: "created",
      header: t("platform:pool.grants.created"),
      meta: { label: t("platform:pool.grants.created") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDate(row.original.created_at)}
        </span>
      ),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) => (
        <Button size="sm" variant="destructive-outline" onClick={() => setRevoking(row.original)}>
          {t("platform:pool.grants.revoke")}
        </Button>
      ),
    },
  ];
  return (
    <div className="flex flex-col gap-3">
      <p className="text-xs text-muted-foreground">{t("platform:pool.grants.description")}</p>
      <DataTable
        columns={columns}
        data={rows}
        isPending={grants.isPending}
        isRefreshing={grants.isFetching && !grants.isPending}
        error={grants.error}
        onRetry={() => void grants.refetch()}
        getRowId={(g) => g.id}
        toolbar={
          <Button size="sm" variant="outline" onClick={() => setGranting(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("platform:pool.grants.add")}
          </Button>
        }
        empty={{
          icon: ShareIcon,
          title: t("platform:pool.grants.empty"),
          description: t("platform:pool.grants.emptyDescription"),
          action: (
            <Button variant="outline" onClick={() => setGranting(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("platform:pool.grants.emptyAction")}
            </Button>
          ),
        }}
      />
      {granting ? (
        <PoolGrantDialog
          targets={[target]}
          defaultTargetId={target.id}
          onClose={() => setGranting(false)}
        />
      ) : null}
      {revoking ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setRevoking(null)}
          title={t("platform:pool.grants.revokeTitle")}
          description={t("platform:pool.grants.revokeDescription", {
            target: revoking.target_name || target.name,
            assignee: poolGrantAssignee(revoking),
          })}
          confirmLabel={t("platform:pool.grants.revoke")}
          destructive
          onConfirm={() => revoke.mutateAsync(revoking.id)}
        />
      ) : null}
    </div>
  );
}
