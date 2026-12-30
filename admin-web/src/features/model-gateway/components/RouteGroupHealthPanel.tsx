import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ActivityIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  ClockIcon,
  FlameIcon,
  GaugeIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  TriangleAlertIcon,
  WifiOffIcon,
} from "~/components/icons";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Label } from "~/components/ui/label";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "~/components/ui/table";
import {
  modelGatewayKeys,
  type ResetRouteCooldownRequest,
  type RouteAccountHealth,
  type RouteCooldown,
  type RouteGroup,
  type RouteGroupHealth,
  routeGroupHealthQuery,
} from "~/features/model-gateway/api";
import {
  gatewayErrorMessage,
  isResetOutcomeUnknown,
  isVersionConflict,
} from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useRowWindow } from "~/hooks/useRowWindow";
import { useCountdownTick } from "~/hooks/useSecondTick";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

const AUTO_REFRESH_MS = 10_000;
const HEALTH_ACCOUNTS_VIRTUAL_THRESHOLD = 40;
const HEALTH_TOTAL_ACCOUNTS_COLLAPSE_THRESHOLD = 100;
const HEALTH_ACCOUNT_ROW_HEIGHT = 64;
const HEALTH_TABLE_MAX_HEIGHT = 384;

type RouteMemberHealth = RouteGroupHealth["members"][number];

type RouteGroupHealthPanelProps = {
  tenant: string;
  group: RouteGroup;
};

function formatDurationSeconds(sec: number): string {
  const s = Math.max(0, Math.floor(sec));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  const rem = s % 60;
  if (m < 60) return rem > 0 ? `${m}m ${rem}s` : `${m}m`;
  const h = Math.floor(m / 60);
  const remM = m % 60;
  return remM > 0 ? `${h}h ${remM}m` : `${h}h`;
}

function formatCompactTokens(tokens: number): string {
  if (tokens >= 1_000_000) return `${(tokens / 1_000_000).toFixed(1)}M`;
  if (tokens >= 1_000) return `${(tokens / 1_000).toFixed(1)}k`;
  return String(tokens);
}

function accountHasResettableState(ac: RouteAccountHealth): boolean {
  return Boolean(ac.cooldown || ac.sunk || ac.slow_starts > 0);
}

function memberHasAttentionState(member: RouteMemberHealth): boolean {
  return (
    member.status !== "healthy" ||
    member.accounts.some((ac) => ac.status !== "healthy" || accountHasResettableState(ac))
  );
}

function HealthErrorAlert({
  error,
  isFetching,
  onRetry,
}: {
  error: unknown;
  isFetching: boolean;
  onRetry: () => void;
}) {
  const { t } = useTranslation("common");
  return (
    <div className="flex flex-col gap-2">
      <ErrorAlert error={error} message={gatewayErrorMessage(error, "routeHealth")} />
      <div>
        <Button type="button" variant="outline" size="sm" disabled={isFetching} onClick={onRetry}>
          {isFetching ? (
            <Spinner data-icon="inline-start" />
          ) : (
            <RefreshCwIcon data-icon="inline-start" />
          )}
          {t("actions.retry")}
        </Button>
      </div>
    </div>
  );
}

export function RouteGroupHealthPanel({ tenant, group }: RouteGroupHealthPanelProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const queryClient = useQueryClient();
  const [autoRefresh, setAutoRefresh] = useState(false);
  const [resetError, setResetError] = useState<unknown>(null);
  const [expandedMembers, setExpandedMembers] = useState<Record<string, boolean>>({});
  const [prevMemberAttention, setPrevMemberAttention] = useState<Record<string, boolean>>({});

  const query = useQuery({
    ...routeGroupHealthQuery(tenant, group.id),
    refetchInterval: (q) => backoffPollInterval(autoRefresh ? AUTO_REFRESH_MS : false, q),
  });

  const resetMutation = useApiMutation({
    mutationFn: (body: ResetRouteCooldownRequest) =>
      api.modelRouteGroups.resetCooldown({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: group.id },
        body,
      }),
    invalidate: [
      modelGatewayKeys.routeGroupHealth(tenant, group.id),
      modelGatewayKeys.globalHealth(tenant),
    ],
    success: (res, vars) => {
      if (vars.drain_only) {
        return res.drain_reset
          ? t("modelGateway:routeHealth.resetDrainOnlyDone")
          : t("modelGateway:routeHealth.resetDrainNoop");
      }
      if (res.drain_reset) {
        return t("modelGateway:routeHealth.resetDoneWithDrain", {
          cooldowns: res.cleared_cooldowns,
          sunk: res.cleared_sunk,
          slowStarts: res.cleared_slow_starts,
        });
      }
      if (res.cleared_cooldowns === 0 && res.cleared_sunk === 0 && res.cleared_slow_starts === 0) {
        return t("modelGateway:routeHealth.resetNoop");
      }
      return t("modelGateway:routeHealth.resetDone", {
        cooldowns: res.cleared_cooldowns,
        sunk: res.cleared_sunk,
        slowStarts: res.cleared_slow_starts,
      });
    },
    toastError: false,
  });

  if (query.isPending) {
    return (
      <div className="flex flex-col gap-3" aria-busy="true">
        <Skeleton className="h-12 w-full" />
        <Skeleton className="h-36 w-full" />
      </div>
    );
  }

  if (query.isError && !query.data) {
    return (
      <HealthErrorAlert
        error={query.error}
        isFetching={query.isFetching}
        onRetry={() => void query.refetch()}
      />
    );
  }

  const data = query.data!;
  if (!data.published) {
    return (
      <div className="flex flex-col gap-3">
        {query.isError ? (
          <HealthErrorAlert
            error={query.error}
            isFetching={query.isFetching}
            onRetry={() => void query.refetch()}
          />
        ) : null}
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <ActivityIcon />
            </EmptyMedia>
            <EmptyTitle>{t("modelGateway:routeHealth.unpublishedTitle")}</EmptyTitle>
            <EmptyDescription>
              {t("modelGateway:routeHealth.unpublishedDescription")}
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={query.isFetching}
              onClick={() => void query.refetch()}
            >
              {query.isFetching ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <RefreshCwIcon data-icon="inline-start" />
              )}
              {t("modelGateway:routeHealth.refresh")}
            </Button>
          </EmptyContent>
        </Empty>
      </div>
    );
  }

  const totalAccounts = data.members.reduce((sum, m) => sum + m.accounts.length, 0);
  const collapseEnabled = totalAccounts > HEALTH_TOTAL_ACCOUNTS_COLLAPSE_THRESHOLD;

  const currentMemberAttention: Record<string, boolean> = {};
  const newlyAttentionKeys: string[] = [];
  let attentionChanged = false;
  for (const member of data.members) {
    const memberKey = `${group.id}-${member.member_index}-${member.provider_id}-${member.backend_model}-${member.protocol}`;
    const needsAttention = memberHasAttentionState(member);
    currentMemberAttention[memberKey] = needsAttention;
    const prevAttention = prevMemberAttention[memberKey];
    if (prevAttention !== needsAttention) {
      attentionChanged = true;
      if (prevAttention === false && needsAttention) {
        newlyAttentionKeys.push(memberKey);
      }
    }
  }
  if (!attentionChanged) {
    const prevKeys = Object.keys(prevMemberAttention);
    if (prevKeys.length !== Object.keys(currentMemberAttention).length) {
      attentionChanged = true;
    }
  }
  if (attentionChanged) {
    setPrevMemberAttention(currentMemberAttention);
    if (newlyAttentionKeys.length > 0) {
      setExpandedMembers((prev) => {
        let changed = false;
        const next = { ...prev };
        for (const key of newlyAttentionKeys) {
          if (key in next) {
            delete next[key];
            changed = true;
          }
        }
        return changed ? next : prev;
      });
    }
  }
  const anyResettable = data.members.some((m) => m.accounts.some(accountHasResettableState));
  const hasReplicaId = Boolean(data.gateway_instance_id);
  const canReset = data.gateway_reachable && hasReplicaId && !query.isError;
  const triggerReset = (body: ResetRouteCooldownRequest) => {
    if (!canReset) return;
    setResetError(null);
    const payload: ResetRouteCooldownRequest = {
      ...(data.revision_id ? { expected_revision_id: data.revision_id } : {}),
      expected_gateway_instance_id: data.gateway_instance_id,
      ...body,
    };
    resetMutation.mutate(payload, {
      onError: (err) => {
        setResetError(err);
        if (isVersionConflict(err) || isResetOutcomeUnknown(err)) {
          void queryClient.invalidateQueries({
            queryKey: modelGatewayKeys.routeGroupHealth(tenant, group.id),
          });
        }
      },
    });
  };

  return (
    <div className="flex flex-col gap-4" data-testid="route-group-health-panel">
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border bg-card px-4 py-3">
        <div className="flex flex-wrap items-center gap-3 text-xs">
          {data.revision_no !== undefined ? (
            <span className="font-mono font-medium text-foreground">
              {t("modelGateway:routeHealth.revisionTag", { n: data.revision_no })}
            </span>
          ) : null}
          <span className="text-muted-foreground">
            {t(`modelGateway:strategies.${data.strategy}`)}
          </span>
          {data.gateway_reachable ? (
            <span className="text-success-foreground">
              {t("modelGateway:routeHealth.gatewayOnline")}
            </span>
          ) : (
            <Badge
              variant="outline"
              className="gap-1.5 border-warning/30 bg-warning/10 text-warning-foreground"
            >
              <WifiOffIcon className="size-3" />
              {t("modelGateway:routeHealth.gatewayOffline")}
            </Badge>
          )}
          <span className="text-muted-foreground tabular-nums">
            {t("modelGateway:routeHealth.checkedAt", { time: formatDateTime(data.checked_at) })}
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-3">
          <div className="flex items-center gap-2">
            <Switch
              id="route-health-auto-refresh"
              checked={autoRefresh}
              onCheckedChange={setAutoRefresh}
            />
            <Label htmlFor="route-health-auto-refresh" className="text-xs text-muted-foreground">
              {t("modelGateway:routeHealth.autoRefresh")}
            </Label>
          </div>

          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={query.isFetching}
            onClick={() => void query.refetch()}
          >
            {query.isFetching ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <RefreshCwIcon data-icon="inline-start" />
            )}
            {t("modelGateway:routeHealth.refresh")}
          </Button>

          {data.strategy === "drain" || data.strategy === "pace_drain" ? (
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={!canReset || resetMutation.isPending}
              onClick={() => triggerReset({ reset_drain: true, drain_only: true })}
            >
              <RotateCcwIcon data-icon="inline-start" />
              {t("modelGateway:routeHealth.resetDrain")}
            </Button>
          ) : null}

          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={!canReset || !anyResettable || resetMutation.isPending}
            onClick={() => triggerReset({})}
          >
            {resetMutation.isPending ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <RotateCcwIcon data-icon="inline-start" />
            )}
            {t("modelGateway:routeHealth.resetAll")}
          </Button>
        </div>
      </div>

      {!data.gateway_reachable ? (
        <div
          role="alert"
          className="flex items-start gap-2.5 rounded-lg border border-warning/30 bg-warning/10 px-4 py-3 text-xs text-warning-foreground"
        >
          <TriangleAlertIcon className="mt-0.5 size-4 shrink-0" />
          <span>{t("modelGateway:routeHealth.gatewayOfflineBanner")}</span>
        </div>
      ) : !hasReplicaId ? (
        <div
          role="alert"
          className="flex items-start gap-2.5 rounded-lg border border-warning/30 bg-warning/10 px-4 py-3 text-xs text-warning-foreground"
        >
          <TriangleAlertIcon className="mt-0.5 size-4 shrink-0" />
          <span>{t("modelGateway:routeHealth.legacyGatewayBanner")}</span>
        </div>
      ) : null}

      {query.isError ? (
        <HealthErrorAlert
          error={query.error}
          isFetching={query.isFetching}
          onRetry={() => void query.refetch()}
        />
      ) : null}

      {resetError ? (
        <ErrorAlert error={resetError} message={gatewayErrorMessage(resetError, "routeHealth")} />
      ) : null}

      <div className="flex flex-col gap-3">
        {data.members.map((member, memberListIdx) => {
          const memberKey = `${group.id}-${member.member_index}-${member.provider_id}-${member.backend_model}-${member.protocol}`;
          const collapsible = collapseEnabled && member.accounts.length > 0;
          const defaultExpanded = memberListIdx === 0 || memberHasAttentionState(member);
          const expanded = collapsible ? (expandedMembers[memberKey] ?? defaultExpanded) : true;
          return (
            <RouteMemberHealthCard
              key={memberKey}
              member={member}
              strategy={data.strategy}
              dataUpdatedAt={query.dataUpdatedAt}
              gatewayReachable={data.gateway_reachable}
              canReset={canReset}
              resetPending={resetMutation.isPending}
              collapsible={collapsible}
              expanded={expanded}
              onToggleExpanded={() =>
                setExpandedMembers((prev) => ({ ...prev, [memberKey]: !expanded }))
              }
              onTriggerReset={triggerReset}
            />
          );
        })}
      </div>

      <p className="text-xs text-muted-foreground">
        {t("modelGateway:routeHealth.inMemoryNotice")}
      </p>
    </div>
  );
}

type RouteMemberHealthCardProps = {
  member: RouteMemberHealth;
  strategy: RouteGroupHealth["strategy"];
  dataUpdatedAt: number;
  gatewayReachable: boolean;
  canReset: boolean;
  resetPending: boolean;
  collapsible: boolean;
  expanded: boolean;
  onToggleExpanded: () => void;
  onTriggerReset: (body: ResetRouteCooldownRequest) => void;
};

function RouteMemberHealthCard({
  member,
  strategy,
  dataUpdatedAt,
  gatewayReachable,
  canReset,
  resetPending,
  collapsible,
  expanded,
  onToggleExpanded,
  onTriggerReset,
}: RouteMemberHealthCardProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const bodyId = useId();
  const memberResettable = member.accounts.some(accountHasResettableState);

  return (
    <div
      className="overflow-hidden rounded-lg border bg-card"
      data-testid={`route-member-health-${member.member_index}`}
    >
      <div className="flex flex-wrap items-center justify-between gap-3 border-b bg-muted/20 px-4 py-3">
        <div className="flex flex-wrap items-center gap-2.5">
          {collapsible ? (
            <Button
              type="button"
              variant="ghost"
              size="icon-xs"
              aria-expanded={expanded}
              aria-controls={bodyId}
              aria-label={`${member.provider_name} ${member.backend_model}`}
              onClick={onToggleExpanded}
            >
              {expanded ? (
                <ChevronDownIcon className="size-3.5" />
              ) : (
                <ChevronRightIcon className="size-3.5" />
              )}
            </Button>
          ) : null}
          <span className="font-mono text-xs text-muted-foreground">#{member.priority + 1}</span>
          <span className="text-sm font-medium">{member.provider_name}</span>
          <span className="font-mono text-xs text-muted-foreground">{member.backend_model}</span>
          <span className="text-xs text-muted-foreground">{member.protocol}</span>
          {strategy === "weighted" ? (
            <span className="text-xs text-muted-foreground tabular-nums">w={member.weight}</span>
          ) : null}
          <StatusBadge kind="routeMemberHealth" status={member.status} className="text-xs" />
          {collapsible ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {member.accounts.length} {t("modelGateway:routeHealth.columns.account")}
            </span>
          ) : null}
          {member.drain_active ? (
            <Badge variant="outline" className="gap-1 border-primary/40 text-xs text-primary">
              <FlameIcon className="size-3" />
              {t("modelGateway:routeHealth.drainActive")}
            </Badge>
          ) : null}
        </div>

        <div className="flex flex-wrap items-center gap-2.5 text-xs text-muted-foreground">
          {member.ttft_ms !== undefined ? (
            <span className="inline-flex items-center gap-1 tabular-nums">
              <GaugeIcon className="size-3.5" />
              {t("modelGateway:routeHealth.ttftValue", { ms: member.ttft_ms })}
              {member.tps !== undefined
                ? `, ${t("modelGateway:routeHealth.tpsValue", { tps: member.tps })}`
                : ""}
            </span>
          ) : null}
          {memberResettable && canReset ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-7 px-2 text-xs"
              disabled={resetPending}
              onClick={() =>
                onTriggerReset({
                  ...(member.member_id
                    ? { member_id: member.member_id }
                    : { member_index: member.member_index }),
                  provider_id: member.provider_id,
                  backend_model: member.backend_model,
                  ...(member.provider_kind !== "external_connector"
                    ? { protocol: member.protocol }
                    : {}),
                })
              }
            >
              <RotateCcwIcon data-icon="inline-start" className="size-3" />
              {t("modelGateway:routeHealth.resetMember")}
            </Button>
          ) : null}
        </div>
      </div>

      {member.disabled_reason ? (
        <div className="border-b bg-muted/30 px-4 py-2 text-xs text-muted-foreground">
          {t(`modelGateway:routeHealth.disabledReasons.${member.disabled_reason}`)}
        </div>
      ) : null}

      {member.accounts.length === 0 ? (
        <p className="px-4 py-4 text-xs text-muted-foreground">
          {t("modelGateway:routeHealth.noAccounts")}
        </p>
      ) : expanded ? (
        <div id={bodyId}>
          <MemberAccountsTable
            member={member}
            dataUpdatedAt={dataUpdatedAt}
            gatewayReachable={gatewayReachable}
            canReset={canReset}
            resetPending={resetPending}
            onTriggerReset={onTriggerReset}
          />
        </div>
      ) : null}
    </div>
  );
}

type MemberAccountsTableProps = {
  member: RouteMemberHealth;
  dataUpdatedAt: number;
  gatewayReachable: boolean;
  canReset: boolean;
  resetPending: boolean;
  onTriggerReset: (body: ResetRouteCooldownRequest) => void;
};

function MemberAccountsTable({
  member,
  dataUpdatedAt,
  gatewayReachable,
  canReset,
  resetPending,
  onTriggerReset,
}: MemberAccountsTableProps) {
  const { t } = useTranslation("modelGateway");
  const {
    range: rows,
    ref: scroller,
    enabled: virtualEnabled,
  } = useRowWindow<HTMLDivElement>(
    member.accounts.length,
    HEALTH_ACCOUNT_ROW_HEIGHT,
    HEALTH_TABLE_MAX_HEIGHT,
    HEALTH_ACCOUNTS_VIRTUAL_THRESHOLD,
  );
  const visibleAccounts = virtualEnabled
    ? member.accounts.slice(rows.startIndex, rows.endIndex)
    : member.accounts;

  const tableEl = (
    <Table
      containerRef={virtualEnabled ? scroller : undefined}
      containerClassName={
        virtualEnabled ? "max-h-96 overflow-y-auto rounded-none border-0" : undefined
      }
    >
      <TableHeader className={virtualEnabled ? "sticky top-0 z-10 bg-muted" : undefined}>
        <TableRow>
          <TableHead>{t("routeHealth.columns.account")}</TableHead>
          <TableHead>{t("routeHealth.columns.status")}</TableHead>
          <TableHead>{t("routeHealth.columns.cooldown")}</TableHead>
          <TableHead>{t("routeHealth.columns.speed")}</TableHead>
          <TableHead>{t("routeHealth.columns.load")}</TableHead>
          <TableHead className="text-right">{t("routeHealth.columns.actions")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {virtualEnabled && rows.topSpacer > 0 ? (
          <tr aria-hidden="true">
            <td colSpan={6} style={{ height: rows.topSpacer, padding: 0 }} />
          </tr>
        ) : null}
        {visibleAccounts.map((ac) => (
          <AccountHealthRow
            key={`${member.provider_id}-${ac.account_id || "connection"}`}
            account={ac}
            dataUpdatedAt={dataUpdatedAt}
            gatewayReachable={gatewayReachable}
            canReset={canReset}
            resetPending={resetPending}
            rowHeight={virtualEnabled ? HEALTH_ACCOUNT_ROW_HEIGHT : undefined}
            onReset={() => {
              const explicitProto =
                member.provider_kind === "external_connector"
                  ? ac.cooldown?.scope === "protocol" && ac.cooldown.protocol
                    ? ac.cooldown.protocol
                    : undefined
                  : member.protocol;
              onTriggerReset({
                ...(member.member_id
                  ? { member_id: member.member_id }
                  : { member_index: member.member_index }),
                provider_id: member.provider_id,
                backend_model: member.backend_model,
                ...(explicitProto ? { protocol: explicitProto } : {}),
                ...(ac.account_id ? { account_id: ac.account_id } : {}),
              });
            }}
          />
        ))}
        {virtualEnabled && rows.bottomSpacer > 0 ? (
          <tr aria-hidden="true">
            <td colSpan={6} style={{ height: rows.bottomSpacer, padding: 0 }} />
          </tr>
        ) : null}
      </TableBody>
    </Table>
  );

  if (virtualEnabled) {
    return tableEl;
  }

  return <div className="overflow-x-auto">{tableEl}</div>;
}

type AccountHealthRowProps = {
  account: RouteAccountHealth;
  dataUpdatedAt: number;
  gatewayReachable: boolean;
  canReset: boolean;
  resetPending: boolean;
  rowHeight?: number;
  onReset: () => void;
};

function CooldownRemainingText({
  remainingSeconds,
  dataUpdatedAt,
}: {
  remainingSeconds: number;
  dataUpdatedAt: number;
}) {
  const { t } = useTranslation("modelGateway");
  const targetMs =
    dataUpdatedAt > 0 && remainingSeconds > 0 ? dataUpdatedAt + remainingSeconds * 1_000 : null;
  const nowMs = useCountdownTick(targetMs);
  const elapsedSec =
    dataUpdatedAt > 0 ? Math.max(0, Math.floor((nowMs - dataUpdatedAt) / 1_000)) : 0;
  const liveRemaining = Math.max(0, remainingSeconds - elapsedSec);
  return (
    <span>
      {liveRemaining > 0 ? formatDurationSeconds(liveRemaining) : t("routeHealth.recovering")}
    </span>
  );
}

function CooldownSummary({
  cooldown,
  dataUpdatedAt,
}: {
  cooldown: RouteCooldown;
  dataUpdatedAt: number;
}) {
  const { t } = useTranslation("modelGateway");
  const scopeText =
    cooldown.scope === "protocol"
      ? t("routeHealth.cooldownScope.protocol", { protocol: cooldown.protocol ?? "" })
      : t(`routeHealth.cooldownScope.${cooldown.scope}`);
  const reasonText = t(`routeHealth.cooldownReason.${cooldown.reason}`);
  const byText = t(`routeHealth.cooldownBy.${cooldown.by}`);

  return (
    <div className="flex flex-wrap items-center gap-1.5 text-xs">
      <Badge
        variant="outline"
        className="gap-1 border-destructive/30 bg-destructive/10 text-destructive tabular-nums"
      >
        <ClockIcon className="size-3" />
        <CooldownRemainingText
          remainingSeconds={cooldown.remaining_seconds}
          dataUpdatedAt={dataUpdatedAt}
        />
      </Badge>
      <span className="font-medium text-foreground">{reasonText}</span>
      <span className="text-muted-foreground">
        , {scopeText}, {byText}
        {cooldown.failures > 1
          ? `, ${t("routeHealth.failures", { count: cooldown.failures })}`
          : ""}
      </span>
    </div>
  );
}

function AccountHealthRow({
  account: ac,
  dataUpdatedAt,
  gatewayReachable,
  canReset: resetAllowed,
  resetPending,
  rowHeight,
  onReset,
}: AccountHealthRowProps) {
  const { t } = useTranslation("modelGateway");
  const canReset = resetAllowed && accountHasResettableState(ac);

  return (
    <TableRow style={rowHeight ? { height: rowHeight } : undefined}>
      <TableCell className="align-top">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="font-medium">{ac.account_label}</span>
          {ac.account_status !== "active" ? (
            <Badge variant="outline" className="text-xs text-muted-foreground">
              {t(`routeHealth.accountKind.${ac.account_status}`)}
            </Badge>
          ) : null}
          {ac.drain_active ? (
            <Badge variant="outline" className="border-primary/40 text-xs text-primary">
              {t("routeHealth.drainActive")}
            </Badge>
          ) : null}
        </div>
      </TableCell>
      <TableCell className="align-top">
        <StatusBadge kind="routeAccountHealth" status={ac.status} className="text-xs" />
      </TableCell>
      <TableCell className="align-top">
        <div className="flex flex-col gap-1">
          {!gatewayReachable ? (
            <span className="text-xs text-muted-foreground">{t("routeHealth.unavailable")}</span>
          ) : ac.cooldown ? (
            <CooldownSummary cooldown={ac.cooldown} dataUpdatedAt={dataUpdatedAt} />
          ) : !ac.sunk && ac.slow_starts === 0 ? (
            <span className="text-xs text-muted-foreground">{t("routeHealth.noCooldown")}</span>
          ) : null}
          {gatewayReachable ? (
            <div className="flex flex-wrap gap-1.5">
              {ac.sunk ? (
                <Badge
                  variant="outline"
                  className="border-warning/30 bg-warning/10 text-xs text-warning-foreground"
                >
                  {t("routeHealth.sunkTag")}
                </Badge>
              ) : null}
              {ac.slow_starts > 0 ? (
                <Badge
                  variant="outline"
                  className="border-warning/30 bg-warning/10 text-xs text-warning-foreground"
                >
                  {t("routeHealth.slowStarts", { count: ac.slow_starts })}
                </Badge>
              ) : null}
            </div>
          ) : null}
        </div>
      </TableCell>
      <TableCell className="align-top text-xs tabular-nums">
        {!gatewayReachable ? (
          <span className="text-muted-foreground">{t("routeHealth.unavailable")}</span>
        ) : ac.ttft_ms !== undefined ? (
          <div className="flex flex-col gap-0.5">
            <span>{t("routeHealth.ttftValue", { ms: ac.ttft_ms })}</span>
            {ac.tps !== undefined ? (
              <span className="text-muted-foreground">
                {t("routeHealth.tpsValue", { tps: ac.tps })}
              </span>
            ) : null}
          </div>
        ) : (
          <span className="text-muted-foreground">{t("routeHealth.noSpeed")}</span>
        )}
      </TableCell>
      <TableCell className="align-top text-xs tabular-nums">
        {!gatewayReachable ? (
          <div className="flex flex-col gap-0.5 text-muted-foreground">
            {ac.max_concurrency > 0 ? (
              <span>{t("routeHealth.limitConcConfigured", { max: ac.max_concurrency })}</span>
            ) : null}
            {ac.max_rpm > 0 ? (
              <span>{t("routeHealth.limitRpmConfigured", { max: ac.max_rpm })}</span>
            ) : null}
            {ac.max_concurrency === 0 && ac.max_rpm === 0 ? (
              <span>{t("routeHealth.loadUnknown")}</span>
            ) : null}
          </div>
        ) : (
          <div className="flex flex-col gap-0.5 text-muted-foreground">
            <span>
              {ac.max_concurrency > 0
                ? t("routeHealth.loadInflight", {
                    inflight: ac.inflight,
                    max: ac.max_concurrency,
                  })
                : t("routeHealth.loadInflightUnlimited", { inflight: ac.inflight })}
              {ac.queued > 0 ? `, ${t("routeHealth.loadQueued", { queued: ac.queued })}` : ""}
            </span>
            <span>
              {ac.max_rpm > 0 && ac.recent_rpm !== undefined
                ? t("routeHealth.loadRpm", { rpm: ac.recent_rpm, max: ac.max_rpm })
                : t("routeHealth.loadRpmUnlimited")}
              {ac.decayed_tokens > 0
                ? `, ${t("routeHealth.loadTokens", { tokens: formatCompactTokens(ac.decayed_tokens) })}`
                : ""}
            </span>
          </div>
        )}
      </TableCell>
      <TableCell className="text-right align-top">
        {canReset ? (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 px-2 text-xs"
            disabled={resetPending}
            onClick={onReset}
          >
            <RotateCcwIcon data-icon="inline-start" className="size-3" />
            {t("routeHealth.resetAccount")}
          </Button>
        ) : (
          <span className="text-xs text-muted-foreground">—</span>
        )}
      </TableCell>
    </TableRow>
  );
}
