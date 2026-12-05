import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ActivityIcon,
  AlertTriangleIcon,
  ClockIcon,
  FlameIcon,
  GaugeIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  WifiOffIcon,
} from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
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
  type RouteMemberHealth,
  routeGroupHealthQuery,
} from "~/features/model-gateway/api";
import {
  gatewayErrorMessage,
  isResetOutcomeUnknown,
  isVersionConflict,
} from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { cn } from "~/lib/utils";

const AUTO_REFRESH_MS = 10_000;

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

function formatCheckedTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

function memberStatusBadgeClass(status: RouteMemberHealth["status"]): string {
  switch (status) {
    case "healthy":
      return "border-success/30 bg-success/10 text-success-foreground";
    case "degraded":
      return "border-warning/30 bg-warning/10 text-warning-foreground";
    case "cooling":
    case "no_accounts":
      return "border-destructive/30 bg-destructive/10 text-destructive";
    case "disabled":
    case "unknown":
      return "border-border bg-muted text-muted-foreground";
  }
}

function accountStatusBadgeClass(status: RouteAccountHealth["status"]): string {
  switch (status) {
    case "healthy":
      return "border-success/30 bg-success/10 text-success-foreground";
    case "degraded":
    case "busy":
      return "border-warning/30 bg-warning/10 text-warning-foreground";
    case "cooling":
      return "border-destructive/30 bg-destructive/10 text-destructive";
    case "disabled":
    case "unknown":
      return "border-border bg-muted text-muted-foreground";
  }
}

function accountHasResettableState(ac: RouteAccountHealth): boolean {
  return Boolean(ac.cooldown || ac.sunk || ac.slow_starts > 0);
}

/**
 * Live route group member & account health panel (D-125):
 * reads in-memory Gateway runtime state (cooldowns, TTFT/TPS, concurrency, RPM, sunk, drain)
 * and lets tenant admins clear cooldowns per account, per member, or across the whole published revision.
 */
export function RouteGroupHealthPanel({ tenant, group }: RouteGroupHealthPanelProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const [autoRefresh, setAutoRefresh] = useState(false);
  const [resetError, setResetError] = useState<unknown>(null);
  const [nowMs, setNowMs] = useState(() => Date.now());

  const query = useQuery({
    ...routeGroupHealthQuery(tenant, group.id),
    refetchInterval: autoRefresh ? AUTO_REFRESH_MS : false,
  });

  const hasActiveCooldown = useMemo(() => {
    const members = query.data?.members ?? [];
    return members.some((m) => m.accounts.some((a) => Boolean(a.cooldown)));
  }, [query.data]);

  // Lightweight 1-second local countdown tick ONLY while at least one cooldown is active.
  useEffect(() => {
    if (!hasActiveCooldown) return;
    const id = window.setInterval(() => setNowMs(Date.now()), 1_000);
    return () => window.clearInterval(id);
  }, [hasActiveCooldown]);

  const resetMutation = useApiMutation({
    mutationFn: (body: ResetRouteCooldownRequest) =>
      api.modelRouteGroups.resetCooldown({
        path: { route_group: group.id },
        body,
      }),
    invalidate: [modelGatewayKeys.routeGroupHealth(tenant, group.id)],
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
    error: (err) => gatewayErrorMessage(err, "routeHealth"),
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
      <div className="flex flex-col gap-3">
        <ErrorAlert error={query.error} message={gatewayErrorMessage(query.error, "routeHealth")} />
        <div>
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
            {t("common:actions.retry")}
          </Button>
        </div>
      </div>
    );
  }

  const data = query.data!;
  // Clock-skew-immune elapsed seconds since the browser received this sample (D-125).
  const elapsedSec =
    query.dataUpdatedAt > 0 ? Math.max(0, Math.floor((nowMs - query.dataUpdatedAt) / 1_000)) : 0;
  if (!data.published) {
    return (
      <div className="flex flex-col gap-3">
        {query.isError ? (
          <div className="flex flex-col gap-2">
            <ErrorAlert
              error={query.error}
              message={gatewayErrorMessage(query.error, "routeHealth")}
            />
            <div>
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
                {t("common:actions.retry")}
              </Button>
            </div>
          </div>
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
      {/* Summary & controls toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border bg-card px-4 py-3">
        <div className="flex flex-wrap items-center gap-2.5 text-xs">
          {data.revision_no !== undefined ? (
            <Badge variant="outline" className="font-mono">
              {t("modelGateway:routeHealth.revisionTag", { n: data.revision_no })}
            </Badge>
          ) : null}
          <Badge variant="secondary">{t(`modelGateway:strategies.${data.strategy}`)}</Badge>
          <Badge
            variant="outline"
            className={cn(
              "gap-1.5",
              data.gateway_reachable
                ? "border-success/30 bg-success/10 text-success-foreground"
                : "border-warning/30 bg-warning/10 text-warning-foreground",
            )}
          >
            {data.gateway_reachable ? (
              <span className="size-1.5 rounded-full bg-success" />
            ) : (
              <WifiOffIcon className="size-3" />
            )}
            {data.gateway_reachable
              ? t("modelGateway:routeHealth.gatewayOnline")
              : t("modelGateway:routeHealth.gatewayOffline")}
          </Badge>
          <span className="text-muted-foreground tabular-nums">
            {t("modelGateway:routeHealth.checkedAt", { time: formatCheckedTime(data.checked_at) })}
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

          {data.strategy === "drain" ? (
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
          <AlertTriangleIcon className="mt-0.5 size-4 shrink-0" />
          <span>{t("modelGateway:routeHealth.gatewayOfflineBanner")}</span>
        </div>
      ) : !hasReplicaId ? (
        <div
          role="alert"
          className="flex items-start gap-2.5 rounded-lg border border-warning/30 bg-warning/10 px-4 py-3 text-xs text-warning-foreground"
        >
          <AlertTriangleIcon className="mt-0.5 size-4 shrink-0" />
          <span>{t("modelGateway:routeHealth.legacyGatewayBanner")}</span>
        </div>
      ) : null}

      {query.isError ? (
        <div className="flex flex-col gap-2">
          <ErrorAlert
            error={query.error}
            message={gatewayErrorMessage(query.error, "routeHealth")}
          />
          <div>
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
              {t("common:actions.retry")}
            </Button>
          </div>
        </div>
      ) : null}

      {resetError ? (
        <ErrorAlert error={resetError} message={gatewayErrorMessage(resetError, "routeHealth")} />
      ) : null}

      {/* Per-member cards */}
      <div className="flex flex-col gap-3">
        {data.members.map((member) => {
          const memberResettable = member.accounts.some(accountHasResettableState);
          return (
            <div
              key={`${member.member_index}-${member.provider_id}-${member.backend_model}-${member.protocol}`}
              className="overflow-hidden rounded-lg border bg-card"
              data-testid={`route-member-health-${member.member_index}`}
            >
              <div className="flex flex-wrap items-center justify-between gap-3 border-b bg-muted/20 px-4 py-3">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-mono text-xs text-muted-foreground">
                    #{member.priority + 1}
                  </span>
                  <span className="text-sm font-medium">{member.provider_name}</span>
                  <Badge variant="outline" className="font-mono text-xs">
                    {member.backend_model}
                  </Badge>
                  <Badge variant="secondary" className="text-xs">
                    {member.protocol}
                  </Badge>
                  {data.strategy === "weighted" ? (
                    <Badge variant="outline" className="tabular-nums text-xs">
                      w={member.weight}
                    </Badge>
                  ) : null}
                  <Badge
                    variant="outline"
                    className={cn("text-xs", memberStatusBadgeClass(member.status))}
                  >
                    {t(`modelGateway:routeHealth.memberStatus.${member.status}`)}
                  </Badge>
                  {member.drain_active ? (
                    <Badge
                      variant="outline"
                      className="gap-1 border-primary/40 text-primary text-xs"
                    >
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
                        ? ` · ${t("modelGateway:routeHealth.tpsValue", { tps: member.tps })}`
                        : ""}
                    </span>
                  ) : null}
                  {memberResettable && canReset ? (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      className="h-7 px-2 text-xs"
                      disabled={resetMutation.isPending}
                      onClick={() =>
                        triggerReset({
                          ...(member.member_id
                            ? { member_id: member.member_id }
                            : { member_index: member.member_index }),
                          provider_id: member.provider_id,
                          backend_model: member.backend_model,
                          // For external connectors, always omit `protocol` on whole-member reset so
                          // conversion=backend clears account-wide and all protocol-level cooldowns;
                          // legacy snapshots without `member_id` identify the exact member via `member_index`.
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
              ) : (
                <div className="overflow-x-auto">
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>{t("modelGateway:routeHealth.columns.account")}</TableHead>
                        <TableHead>{t("modelGateway:routeHealth.columns.status")}</TableHead>
                        <TableHead>{t("modelGateway:routeHealth.columns.cooldown")}</TableHead>
                        <TableHead>{t("modelGateway:routeHealth.columns.speed")}</TableHead>
                        <TableHead>{t("modelGateway:routeHealth.columns.load")}</TableHead>
                        <TableHead className="text-right">
                          {t("modelGateway:routeHealth.columns.actions")}
                        </TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {member.accounts.map((ac) => (
                        <AccountHealthRow
                          key={`${member.provider_id}-${ac.account_id || "connection"}`}
                          account={ac}
                          elapsedSec={elapsedSec}
                          gatewayReachable={data.gateway_reachable}
                          canReset={canReset}
                          resetPending={resetMutation.isPending}
                          onReset={() => {
                            const explicitProto =
                              member.provider_kind === "external_connector"
                                ? ac.cooldown?.scope === "protocol" && ac.cooldown.protocol
                                  ? ac.cooldown.protocol
                                  : undefined
                                : member.protocol;
                            triggerReset({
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
                    </TableBody>
                  </Table>
                </div>
              )}
            </div>
          );
        })}
      </div>

      <p className="text-xs text-muted-foreground">
        {t("modelGateway:routeHealth.inMemoryNotice")}
      </p>
    </div>
  );
}

type AccountHealthRowProps = {
  account: RouteAccountHealth;
  elapsedSec: number;
  gatewayReachable: boolean;
  canReset: boolean;
  resetPending: boolean;
  onReset: () => void;
};

function CooldownSummary({
  cooldown,
  elapsedSec,
}: {
  cooldown: RouteCooldown;
  elapsedSec: number;
}) {
  const { t } = useTranslation("modelGateway");
  const liveRemaining = Math.max(0, cooldown.remaining_seconds - elapsedSec);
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
        {liveRemaining > 0 ? formatDurationSeconds(liveRemaining) : t("routeHealth.recovering")}
      </Badge>
      <span className="font-medium text-foreground">{reasonText}</span>
      <span className="text-muted-foreground">
        · {scopeText} · {byText}
        {cooldown.failures > 1
          ? ` · ${t("routeHealth.failures", { count: cooldown.failures })}`
          : ""}
      </span>
    </div>
  );
}

function AccountHealthRow({
  account: ac,
  elapsedSec,
  gatewayReachable,
  canReset: resetAllowed,
  resetPending,
  onReset,
}: AccountHealthRowProps) {
  const { t } = useTranslation("modelGateway");
  const canReset = resetAllowed && accountHasResettableState(ac);

  return (
    <TableRow>
      <TableCell className="align-top">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="font-medium">{ac.account_label}</span>
          {ac.account_status !== "active" ? (
            <Badge variant="outline" className="text-[11px] text-muted-foreground">
              {t(`routeHealth.accountKind.${ac.account_status}`)}
            </Badge>
          ) : null}
          {ac.drain_active ? (
            <Badge variant="outline" className="border-primary/40 text-primary text-[11px]">
              {t("routeHealth.drainActive")}
            </Badge>
          ) : null}
        </div>
      </TableCell>
      <TableCell className="align-top">
        <Badge variant="outline" className={cn("text-xs", accountStatusBadgeClass(ac.status))}>
          {t(`routeHealth.accountStatus.${ac.status}`)}
        </Badge>
      </TableCell>
      <TableCell className="align-top">
        <div className="flex flex-col gap-1">
          {!gatewayReachable ? (
            <span className="text-xs text-muted-foreground">{t("routeHealth.unavailable")}</span>
          ) : ac.cooldown ? (
            <CooldownSummary cooldown={ac.cooldown} elapsedSec={elapsedSec} />
          ) : !ac.sunk && ac.slow_starts === 0 ? (
            <span className="text-xs text-muted-foreground">{t("routeHealth.noCooldown")}</span>
          ) : null}
          {gatewayReachable ? (
            <div className="flex flex-wrap gap-1.5">
              {ac.sunk ? (
                <Badge
                  variant="outline"
                  className="border-warning/30 bg-warning/10 text-warning-foreground text-[11px]"
                >
                  {t("routeHealth.sunkTag")}
                </Badge>
              ) : null}
              {ac.slow_starts > 0 ? (
                <Badge
                  variant="outline"
                  className="border-warning/30 bg-warning/10 text-warning-foreground text-[11px]"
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
              {ac.queued > 0 ? ` · ${t("routeHealth.loadQueued", { queued: ac.queued })}` : ""}
            </span>
            <span>
              {ac.max_rpm > 0 && ac.recent_rpm !== undefined
                ? t("routeHealth.loadRpm", { rpm: ac.recent_rpm, max: ac.max_rpm })
                : t("routeHealth.loadRpmUnlimited")}
              {ac.decayed_tokens > 0
                ? ` · ${t("routeHealth.loadTokens", { tokens: formatCompactTokens(ac.decayed_tokens) })}`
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
