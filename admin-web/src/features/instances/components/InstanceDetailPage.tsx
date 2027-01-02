import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { InfoIcon, MoreHorizontalIcon, PinIcon } from "~/components/icons";
import { type ReactNode, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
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
import { can, isTenantAdmin } from "~/features/access/permissions";
import { useCan } from "~/features/access/useCan";
import { InstanceBreakGlassCard } from "~/features/breakGlass/components/InstanceBreakGlassCard";
import { effectivePolicyQuery } from "~/features/config/api";
import {
  customImagesQuery,
  pendingImageId,
  projectImagesQuery,
} from "~/features/custom-images/api";
import {
  InstanceImage,
  InstanceImageAlert,
  involvesCustomImage,
  useImageNames,
} from "~/features/custom-images/components/InstanceImage";
import {
  canRenameInstanceState,
  canRun,
  capabilityUnavailableReason,
  isHibernateColdStart,
  type InstanceAction,
} from "~/features/instances/actions";
import { PolicyApplication } from "~/features/agents/components/PolicyApplication";
import {
  instanceSummaryFilters,
  instanceQuery,
  instanceRuntimesQuery,
} from "~/features/instances/api";
import { InstanceActivityCard } from "~/features/instances/components/InstanceActivityCard";
import { InstanceAgentVersionsCard } from "~/features/instances/components/InstanceAgentVersionsCard";
import { InstanceCapabilitiesCard } from "~/features/instances/components/InstanceCapabilitiesCard";
import { InstanceSecretBindingsCard } from "~/features/instances/components/InstanceSecretBindingsCard";
import { InstanceSnapshotsCard } from "~/features/instances/components/InstanceSnapshotsCard";
import { InstanceT3SyncCard } from "~/features/instances/components/InstanceT3SyncCard";
import {
  InstanceEgressWarningAlert,
  InstanceRebuildWarningAlert,
  SandboxUpgradePendingAlert,
} from "~/features/instances/components/SandboxInstanceNotices";
import { describeFailure } from "~/features/instances/failure";
import { formatResources } from "~/features/instances/format";
import { useInstanceActionUI } from "~/features/instances/useInstanceActionUI";
import { targetsQuery } from "~/features/machines/api";
import { projectQuery, useMemberNames } from "~/features/projects/api";
import { useCurrentAccess, useCurrentTenant, useMe } from "~/features/shell/context";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import type { Namespace } from "~/i18n";
import { formatRelative } from "~/lib/format";

const VISIBILITY_SWITCHES_NS: readonly Namespace[] = ["visibilitySwitches"];

const loadRenameInstanceDialog = () =>
  import("~/features/instances/components/RenameInstanceDialog").then((m) => ({
    default: m.RenameInstanceDialog,
  }));
const loadMigrateInstanceDialog = () =>
  import("~/features/instances/components/MigrateInstanceDialog").then((m) => ({
    default: m.MigrateInstanceDialog,
  }));
const loadInstanceLogsCard = () =>
  import("~/features/instances/components/InstanceLogsCard").then((m) => ({
    default: m.InstanceLogsCard,
  }));

const PRIMARY_CTA_ACTIONS = new Set<InstanceAction>([
  "start",
  "wake",
  "retry",
  "restore",
  "undelete",
]);
const INLINE_LIFECYCLE_ACTIONS: InstanceAction[] = [
  "start",
  "wake",
  "hibernate",
  "restart",
  "stop",
  "retry",
  "restore",
  "keepAwake",
  "snapshot",
  "undelete",
];
const OVERFLOW_ADMIN_ACTIONS: InstanceAction[] = ["rebuild", "archive", "transfer"];

type InstanceDetailPageProps = { tenant: string; instanceId: string };

export function InstanceDetailPage({ tenant, instanceId }: InstanceDetailPageProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["instances", "nav", "common"]);
  const access = useCurrentAccess();
  const currentTenant = useCurrentTenant();
  const me = useMe();
  const query = useQuery(instanceQuery(tenant, instanceId));
  const projectDetail = useQuery({
    ...projectQuery(tenant, query.data?.project_id ?? ""),
    enabled: Boolean(query.data?.project_id),
    retry: false,
  });
  const members = useMemberNames(tenant, [query.data?.owner_id]);
  const targets = useQuery(targetsQuery(tenant));
  const ui = useInstanceActionUI(tenant, currentTenant?.id);
  const [renaming, setRenaming] = useState(false);
  const [migrating, setMigrating] = useState(false);
  const [revokingSessions, setRevokingSessions] = useState(false);
  const revokeSessions = useApiMutation({
    mutationFn: () =>
      api.instances.revokeSessions({
        path: { instance: instanceId },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    invalidateFilters: () => instanceSummaryFilters(tenant, instanceId),
    success: (res) =>
      res.status === "revoked"
        ? t("instances:actions.revokeSessions.revoked", {
            name: query.data?.name ?? instanceId,
            count: res.revoked_count ?? 0,
          })
        : t("instances:actions.revokeSessions.pending", {
            name: query.data?.name ?? instanceId,
          }),
  });
  const runtimes = useQuery(instanceRuntimesQuery(currentTenant?.id ?? tenant));
  const needsImages = query.data ? involvesCustomImage(query.data) : false;
  const imageName = useImageNames(tenant, needsImages);
  const customImages = useQuery({ ...customImagesQuery(tenant), enabled: needsImages });

  const canViewInstances = useCan("instances.view");
  const canViewMachines = useCan("machines.view");
  const loadedInst = query.data;
  const loadedAdmin =
    loadedInst !== undefined &&
    access !== null &&
    can(access, "project.manage", { projectId: loadedInst.project_id });
  const loadedTenantAdmin = access !== null && isTenantAdmin(access);
  const canQueryEffectiveGrace =
    loadedInst !== undefined &&
    loadedInst.state !== "delete_pending" &&
    canRun(loadedInst.state, "delete", loadedAdmin, loadedTenantAdmin) &&
    canRun(loadedInst.state, "forceDelete", loadedAdmin, loadedTenantAdmin);
  const effectivePolicy = useQuery({
    ...effectivePolicyQuery(tenant, {
      instance_id: loadedInst?.id,
    }),
    enabled: canQueryEffectiveGrace && Boolean(loadedInst?.id),
  });
  const canQueryUpgradeImages =
    loadedInst !== undefined && canRun(loadedInst.state, "upgrade", loadedAdmin, loadedTenantAdmin);
  const projectImages = useQuery({
    ...projectImagesQuery(tenant, loadedInst?.project_id ?? ""),
    enabled: canQueryUpgradeImages,
    retry: false,
  });
  const canRename =
    loadedInst !== undefined &&
    canRenameInstanceState(loadedInst.state) &&
    (loadedAdmin || me.user.id === loadedInst.owner_id);
  if (renaming && !canRename) setRenaming(false);
  const canMigrate =
    loadedInst !== undefined &&
    Boolean(loadedInst.target_id) &&
    (loadedInst.state === "running" ||
      loadedInst.state === "hibernated" ||
      loadedInst.state === "stopped" ||
      loadedInst.state === "failed") &&
    (loadedAdmin || loadedTenantAdmin || me.user.id === loadedInst.owner_id);
  if (migrating && !canMigrate) setMigrating(false);
  const loadedProject = projectDetail.data;
  const back = canViewInstances ? (
    <BackLink to="/t/$tenantSlug/instances" params={{ tenantSlug: tenant }}>
      {t("nav:items.instances")}
    </BackLink>
  ) : query.data?.project_id ? (
    <BackLink
      to="/t/$tenantSlug/projects/$projectId"
      params={{ tenantSlug: tenant, projectId: query.data.project_id }}
      search={{ tab: "compute" }}
    >
      {loadedProject?.name ?? t("nav:items.projects")}
    </BackLink>
  ) : (
    <BackLink to="/t/$tenantSlug/projects" params={{ tenantSlug: tenant }}>
      {t("nav:items.projects")}
    </BackLink>
  );
  if (query.isPending) {
    return (
      <div className="flex flex-col gap-6">
        {back}
        <Skeleton className="h-7 w-56" />
        <Skeleton className="h-40" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <div className="flex flex-col gap-6">
        {back}
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      </div>
    );
  }
  const inst = query.data;
  const s = inst.state;
  const statusAction =
    (s === "failed" || s === "unavailable") && inst.status_reason
      ? describeFailure(inst.status_reason).action
      : undefined;
  const admin = access !== null && can(access, "project.manage", { projectId: inst.project_id });
  const tenantAdmin = access !== null && isTenantAdmin(access);
  const owner = members.member(inst.owner_id);
  const target = targets.data?.items.find((x) => x.id === inst.target_id);
  const targetCapabilities = target?.sandbox?.capabilities;
  const coldStartHibernate = isHibernateColdStart(targetCapabilities, inst.sandbox);
  const project = projectDetail.data;
  const runningId =
    inst.sandbox?.upgrade_pending?.sandbox_runtime_version_id ?? inst.runtime_version_id;
  const actualVersion = runtimes.data?.items.find((version) => version.id === runningId);
  const publishedRuntimes = runtimes.data?.items.filter((rt) => rt.status === "published") ?? [];
  const hasOtherRuntime = publishedRuntimes.some(
    (rt) => rt.id !== inst.runtime_version_id && rt.id !== inst.pending_runtime_version_id,
  );
  const pendingImg = pendingImageId(inst);
  const effectiveImageId = pendingImg !== undefined ? pendingImg : (inst.custom_image_id ?? null);
  const canChooseImage = projectImages.data?.can_choose ?? false;
  const canChooseStandard = projectImages.data?.can_choose_standard ?? true;
  const hasImageSwitch =
    canChooseImage &&
    ((effectiveImageId !== null && canChooseStandard) ||
      (projectImages.data?.items.some((img) => img.id !== effectiveImageId) ?? false));
  const currentCustomImage = inst.custom_image_id
    ? customImages.data?.items.find((x) => x.id === inst.custom_image_id)
    : undefined;
  const canViewBuild =
    access !== null &&
    (tenantAdmin ||
      (currentCustomImage !== undefined &&
        can(access, "custom_image.manage", {
          projectId:
            currentCustomImage.scope === "project" ? currentCustomImage.project_id : undefined,
        })));
  const inlineActions = INLINE_LIFECYCLE_ACTIONS.filter((a) => canRun(s, a, admin, tenantAdmin));
  const primaryAction = inlineActions.find(
    (a) =>
      PRIMARY_CTA_ACTIONS.has(a) && capabilityUnavailableReason(a, targetCapabilities) === null,
  );
  const canUpgrade =
    canRun(s, "upgrade", admin, tenantAdmin, targetCapabilities) &&
    (hasOtherRuntime || hasImageSwitch);
  const adminOverflowActions: InstanceAction[] = [
    ...OVERFLOW_ADMIN_ACTIONS.filter((a) => canRun(s, a, admin, tenantAdmin, targetCapabilities)),
    ...(inst.pinned ? (["unpin"] as const) : (["pin"] as const)).filter((a) =>
      canRun(s, a, admin, tenantAdmin, targetCapabilities),
    ),
  ];
  const canRevokeSessions = s !== "purged" && (admin || me.user.id === inst.owner_id);
  const hideRedundantForceDelete =
    s !== "delete_pending" &&
    canRun(s, "delete", admin, tenantAdmin, targetCapabilities) &&
    effectivePolicy.data?.values.deletion_grace_hours === 0;
  const destructiveOverflowActions: InstanceAction[] = (["delete", "forceDelete"] as const).filter(
    (a) =>
      canRun(s, a, admin, tenantAdmin, targetCapabilities) &&
      !(a === "forceDelete" && hideRedundantForceDelete),
  );
  const hasOverflowActions =
    canRename ||
    canMigrate ||
    adminOverflowActions.length > 0 ||
    canRevokeSessions ||
    destructiveOverflowActions.length > 0;

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        {back}
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="text-xl font-medium tracking-tight">{inst.name}</h1>
          <StatusBadge kind="instance" status={s} />
          {inst.pinned ? (
            <Badge variant="outline">
              <PinIcon data-icon="inline-start" />
              {t("instances:pinned")}
            </Badge>
          ) : null}
          <span className="inline-flex items-center gap-1 font-mono text-xs text-muted-foreground">
            {inst.id}
            <CopyButton value={inst.id} label={inst.id} />
          </span>
        </div>
      </div>
      <div
        className="flex flex-wrap items-center gap-2"
        role="toolbar"
        aria-label={t("instances:lifecycle")}
      >
        {inlineActions.map((a) => {
          const disabledReason = capabilityUnavailableReason(a, targetCapabilities);
          const title = disabledReason
            ? t(`instances:capabilityDisabled.${disabledReason}`)
            : a === "hibernate" && coldStartHibernate
              ? t("instances:hibernateColdStartNotice")
              : undefined;
          return (
            <Button
              key={a}
              variant={a === primaryAction ? "default" : "outline"}
              size="sm"
              disabled={disabledReason !== null}
              title={title}
              onClick={() => ui.request(a, inst)}
            >
              {t(`instances:actions.${a}.label`)}
            </Button>
          );
        })}
        {canUpgrade ? (
          <Button variant="outline" size="sm" onClick={() => ui.request("upgrade", inst)}>
            {t("instances:actions.upgrade.label")}
          </Button>
        ) : null}
        {hasOverflowActions ? (
          <DropdownMenu>
            <DropdownMenuTrigger render={<Button variant="outline" size="sm" />}>
              <MoreHorizontalIcon data-icon="inline-start" />
              {t("common:actions.more")}
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start" className="w-44">
              {canRename || canMigrate || adminOverflowActions.length > 0 ? (
                <DropdownMenuGroup>
                  {canRename ? (
                    <DropdownMenuItem onClick={() => setRenaming(true)}>
                      {t("instances:actions.rename.label")}
                    </DropdownMenuItem>
                  ) : null}
                  {canMigrate ? (
                    <DropdownMenuItem onClick={() => setMigrating(true)}>
                      {t("instances:migrate.action")}
                    </DropdownMenuItem>
                  ) : null}
                  {adminOverflowActions.map((a) => (
                    <DropdownMenuItem key={a} onClick={() => ui.request(a, inst)}>
                      {t(`instances:actions.${a}.label`)}
                    </DropdownMenuItem>
                  ))}
                </DropdownMenuGroup>
              ) : null}
              {(canRename || canMigrate || adminOverflowActions.length > 0) &&
              (canRevokeSessions || destructiveOverflowActions.length > 0) ? (
                <DropdownMenuSeparator />
              ) : null}
              {canRevokeSessions || destructiveOverflowActions.length > 0 ? (
                <DropdownMenuGroup>
                  {canRevokeSessions ? (
                    <DropdownMenuItem
                      variant="destructive"
                      disabled={revokeSessions.isPending}
                      onClick={() => setRevokingSessions(true)}
                    >
                      {t("instances:actions.revokeSessions.label")}
                    </DropdownMenuItem>
                  ) : null}
                  {destructiveOverflowActions.map((a) => (
                    <DropdownMenuItem
                      key={a}
                      variant="destructive"
                      onClick={() => ui.request(a, inst)}
                    >
                      {t(`instances:actions.${a}.label`)}
                    </DropdownMenuItem>
                  ))}
                </DropdownMenuGroup>
              ) : null}
            </DropdownMenuContent>
          </DropdownMenu>
        ) : null}
      </div>
      {coldStartHibernate && (s === "running" || s === "hibernated") ? (
        <Alert>
          <InfoIcon />
          <AlertDescription>{t("instances:hibernateColdStartNotice")}</AlertDescription>
        </Alert>
      ) : null}
      {s === "running"
        ? [
            {
              key: "capability",
              active: Boolean(inst.capability_restart_required_at),
              title: t("instances:capabilityRestartRequiredTitle"),
              description: t("instances:capabilityRestartRequiredDescription"),
            },
            {
              key: "model",
              active: Boolean(inst.model_restart_required_at),
              title: t("instances:modelRestartRequiredTitle"),
              description: inst.model_restart_required_at
                ? t("instances:modelRestartRequiredDescription", {
                    when: formatDateTime(inst.model_restart_required_at),
                  })
                : "",
            },
            {
              key: "policy",
              active: Boolean(inst.policy_restart_required_at),
              title: t("instances:policyRestartRequiredTitle"),
              description: inst.policy_restart_required_at
                ? t("instances:policyRestartRequiredDescription", {
                    when: formatDateTime(inst.policy_restart_required_at),
                  })
                : "",
            },
          ]
            .filter((item) => item.active)
            .map((item) => (
              <Alert key={item.key}>
                <InfoIcon />
                <AlertTitle>{item.title}</AlertTitle>
                <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
                  <span>{item.description}</span>
                  {canRun(s, "restart", admin, tenantAdmin, targetCapabilities) ? (
                    <Button size="sm" variant="outline" onClick={() => ui.request("restart", inst)}>
                      {t("instances:actions.restart.label")}
                    </Button>
                  ) : null}
                </AlertDescription>
              </Alert>
            ))
        : null}
      {(inst.mcp_gateway_unsupported_servers?.length ?? 0) > 0 ? (
        <Alert>
          <InfoIcon />
          <AlertTitle>{t("instances:mcpGatewayUnsupportedTitle")}</AlertTitle>
          <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
            <span>
              {t("instances:mcpGatewayUnsupportedDescription", {
                servers: inst.mcp_gateway_unsupported_servers!.join(", "),
              })}
            </span>
            {canUpgrade ? (
              <Button size="sm" variant="outline" onClick={() => ui.request("upgrade", inst)}>
                {t("instances:actions.upgrade.label")}
              </Button>
            ) : null}
          </AlertDescription>
        </Alert>
      ) : null}
      {runtimes.isError ? (
        <ErrorAlert
          error={runtimes.error}
          onRetry={
            isApiError(runtimes.error, "PERMISSION_DENIED")
              ? undefined
              : () => void runtimes.refetch()
          }
        />
      ) : null}
      {inst.status_reason || inst.status_message ? (
        <Alert variant={s === "failed" || s === "unavailable" ? "destructive" : "default"}>
          <InfoIcon />
          <AlertTitle>
            {inst.status_reason
              ? describeFailure(inst.status_reason).reason
              : t("instances:status")}
          </AlertTitle>
          {statusAction || inst.status_message ? (
            <AlertDescription>
              {statusAction ? <p>{statusAction}</p> : null}
              {inst.status_message ? <p>{inst.status_message}</p> : null}
            </AlertDescription>
          ) : null}
        </Alert>
      ) : null}
      <InstanceImageAlert instance={inst} imageName={imageName} />
      <InstanceEgressWarningAlert instance={inst} />
      <InstanceRebuildWarningAlert
        instance={inst}
        onConfirmFallback={
          canRun(s, "rebuild", admin, tenantAdmin, targetCapabilities)
            ? (snapshotId) =>
                ui.request("rebuild", inst, {
                  snapshotId,
                  confirmSnapshotFallback: true,
                })
            : undefined
        }
      />
      <SandboxUpgradePendingAlert
        instance={inst}
        runtimeVersion={(id) => runtimes.data?.items.find((rt) => rt.id === id)?.version ?? id}
      />
      {s === "delete_pending" && inst.delete_after ? (
        <Alert>
          <InfoIcon />
          <AlertTitle>{t("instances:deletePending.title")}</AlertTitle>
          <AlertDescription>
            {t("instances:deletePending.description", { when: formatDateTime(inst.delete_after) })}
          </AlertDescription>
        </Alert>
      ) : null}
      <div className="grid gap-4 lg:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle>{t("instances:sections.ownership")}</CardTitle>
          </CardHeader>
          <CardContent>
            <dl className="grid grid-cols-[8rem_1fr] gap-x-4 gap-y-2 text-xs">
              <Row label={t("instances:fields.project")}>
                {project ? (
                  <Link
                    to="/t/$tenantSlug/projects/$projectId"
                    params={{ tenantSlug: tenant, projectId: project.id }}
                    className="hover:underline"
                  >
                    {project.name}
                  </Link>
                ) : (
                  inst.project_id
                )}
              </Row>
              <Row label={t("instances:fields.owner")}>
                {owner ? (
                  owner.name ? (
                    `${owner.name} / ${owner.email}`
                  ) : (
                    owner.email
                  )
                ) : members.query.isPending ? (
                  <Skeleton className="h-4 w-36" />
                ) : (
                  inst.owner_id
                )}
              </Row>
              <Row label={t("instances:fields.created")}>{formatDateTime(inst.created_at)}</Row>
              <Row label={t("instances:fields.lastActive")}>
                {inst.last_active_at ? formatRelative(inst.last_active_at) : "—"}
              </Row>
              <Row label={t("instances:fields.keepAwakeUntil")}>
                {inst.keep_awake_until ? formatDateTime(inst.keep_awake_until) : "—"}
              </Row>
              {inst.hibernate_at ? (
                <Row label={t("instances:fields.hibernateAt")}>
                  {formatDateTime(inst.hibernate_at)}
                </Row>
              ) : null}
              {inst.reclaim_at ? (
                <Row label={t("instances:fields.reclaimAt")}>{formatDateTime(inst.reclaim_at)}</Row>
              ) : null}
              {inst.wake_estimate_seconds !== undefined ? (
                <Row label={t("instances:fields.wakeEstimate")}>
                  <span className="tabular-nums">
                    {t("instances:t3.wakeEstimateValue", { seconds: inst.wake_estimate_seconds })}
                  </span>
                </Row>
              ) : null}
              {inst.archive_expires_at ? (
                <Row label={t("instances:fields.archiveExpiresAt")}>
                  {formatDateTime(inst.archive_expires_at)}
                </Row>
              ) : null}
            </dl>
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>{t("instances:sections.placement")}</CardTitle>
          </CardHeader>
          <CardContent>
            <dl className="grid grid-cols-[8rem_1fr] gap-x-4 gap-y-2 text-xs">
              <Row label={t("instances:fields.class")}>
                <span className="font-mono">{inst.instance_class}</span>
              </Row>
              <Row label={t("instances:fields.resources")}>{formatResources(inst.resources)}</Row>
              <Row label={t("instances:fields.target")}>
                {target ? (
                  canViewMachines ? (
                    <Link
                      to="/t/$tenantSlug/targets/$targetId"
                      params={{ tenantSlug: tenant, targetId: target.id }}
                      className="hover:underline"
                    >
                      {target.name}
                    </Link>
                  ) : (
                    target.name
                  )
                ) : (
                  (inst.target_id ?? "—")
                )}
              </Row>
              <Row label={t("instances:fields.node")}>
                <span className="font-mono">{inst.node_id ?? "—"}</span>
              </Row>
              <Row label={t("instances:fields.runtime")}>
                <span className="flex flex-wrap items-center gap-2">
                  <span className="font-mono">{actualVersion?.version ?? runningId}</span>
                  {inst.pending_runtime_version_id || inst.sandbox?.upgrade_pending ? (
                    <Badge variant="secondary">
                      {t("instances:upgrade.pending", {
                        version:
                          runtimes.data?.items.find(
                            (rt) =>
                              rt.id ===
                              (inst.pending_runtime_version_id ?? inst.runtime_version_id),
                          )?.version ??
                          inst.pending_runtime_version_id ??
                          inst.runtime_version_id,
                      })}
                    </Badge>
                  ) : null}
                </span>
              </Row>
              <Row label={t("instances:t3.minimum")}>
                {actualVersion?.min_client_version || t("instances:t3.unknown")}
              </Row>
              <Row label={t("instances:t3.connection")}>{t("instances:t3.connectionUnknown")}</Row>
              <Row label={t("instances:t3.application")}>
                <PolicyApplication receipt={inst.policy_application} />
              </Row>
              <Row label={t("instances:fields.image")}>
                <InstanceImage
                  tenant={tenant}
                  instance={inst}
                  imageName={imageName}
                  showBuild={canViewBuild}
                />
              </Row>
              <Row label={t("instances:fields.desired")}>
                {t(`instances:desired.${inst.desired_state}`)}
              </Row>
              {inst.capability_sync_revision !== undefined && inst.capability_sync_revision > 0 ? (
                <Row label={t("instances:fields.capabilitySyncRevision")}>
                  <span className="font-mono tabular-nums">
                    {t("instances:capabilities.syncRevision", {
                      rev: inst.capability_sync_revision,
                    })}
                  </span>
                </Row>
              ) : null}
              {inst.session_deadline ? (
                <Row label={t("instances:fields.sessionDeadline")}>
                  {formatDateTime(inst.session_deadline)}
                </Row>
              ) : null}
              {inst.planned_restart_at ? (
                <Row label={t("instances:fields.plannedRestart")}>
                  {formatDateTime(inst.planned_restart_at)}
                </Row>
              ) : null}
              {inst.forced_restart_at ? (
                <Row label={t("instances:fields.forcedRestart")}>
                  {formatDateTime(inst.forced_restart_at)}
                </Row>
              ) : null}
            </dl>
            {inst.planned_restart_at ? (
              <p className="mt-3 text-xs text-muted-foreground">
                {t("instances:sessionRestartHint")}
              </p>
            ) : null}
          </CardContent>
        </Card>
      </div>
      <InstanceT3SyncCard instance={inst} />
      <InstanceAgentVersionsCard
        key={`agent-versions:${inst.id}`}
        tenant={tenant}
        instance={inst}
        isOwner={me.user.id === inst.owner_id}
        canManage={admin || me.user.id === inst.owner_id}
      />
      <InstanceCapabilitiesCard
        tenant={tenant}
        instance={inst}
        isOwner={me.user.id === inst.owner_id}
      />
      <InstanceSecretBindingsCard
        key={`secrets:${inst.id}`}
        tenant={tenant}
        instance={inst}
        isOwner={me.user.id === inst.owner_id}
      />
      <InstanceSnapshotsCard
        key={`snapshots:${inst.id}`}
        tenant={tenant}
        instance={inst}
        isAdmin={admin}
        canManage={admin || me.user.id === inst.owner_id}
        onRebuildFrom={(snap) => ui.request("rebuild", inst, { snapshotId: snap.id })}
      />
      <InstanceActivityCard key={`activity:${inst.id}`} tenant={tenant} instance={inst} />
      {admin ? (
        <LazyPanelBoundary
          key={`logs:${inst.id}`}
          load={loadInstanceLogsCard}
          namespaces={VISIBILITY_SWITCHES_NS}
          componentProps={{ tenant, instance: inst }}
          fallback={<Skeleton className="h-28 w-full" />}
        />
      ) : null}
      {currentTenant ? (
        <InstanceBreakGlassCard
          key={`${currentTenant.id}:${inst.id}`}
          tenantId={currentTenant.id}
          tenantSlug={tenant}
          instance={inst}
          approvalMode={currentTenant.security_policy.break_glass_approval ?? "notify"}
        />
      ) : null}
      {ui.dialog}
      {renaming && canRename ? (
        <LazyDialogBoundary
          load={loadRenameInstanceDialog}
          onClose={() => setRenaming(false)}
          componentProps={{ tenant, instance: inst, onClose: () => setRenaming(false) }}
        />
      ) : null}
      {migrating && canMigrate ? (
        <LazyDialogBoundary
          load={loadMigrateInstanceDialog}
          onClose={() => setMigrating(false)}
          componentProps={{
            tenant,
            instance: inst,
            sourceTargetName: target?.name,
            onClose: () => setMigrating(false),
          }}
        />
      ) : null}
      <ConfirmDialog
        open={revokingSessions}
        onOpenChange={setRevokingSessions}
        title={t("instances:actions.revokeSessions.title", { name: inst.name })}
        description={t(
          s === "running"
            ? "instances:actions.revokeSessions.descriptionRunning"
            : "instances:actions.revokeSessions.descriptionStopped",
        )}
        confirmLabel={t("instances:actions.revokeSessions.label")}
        destructive
        onConfirm={() => revokeSessions.mutateAsync()}
      />
    </div>
  );
}

type RowProps = { label: string; children: ReactNode };

function Row({ label, children }: RowProps) {
  const labelId = useId();
  return (
    <>
      <dt id={labelId} className="text-muted-foreground">
        {label}
      </dt>
      <dd aria-labelledby={labelId} className="min-w-0 break-words">
        {children}
      </dd>
    </>
  );
}
