import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ActivityIcon,
  AlertTriangleIcon,
  ArrowRightIcon,
  CheckCircle2Icon,
  ClockIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  RouteIcon,
  WifiOffIcon,
} from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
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
  globalRouteHealthQuery,
  modelGatewayKeys,
  type RouteGroupHealth,
} from "~/features/model-gateway/api";
import { GatewayDisabledNotice } from "~/features/model-gateway/components/GatewayDisabledNotice";
import { GatewaySettingsButton } from "~/features/model-gateway/components/GatewaySettingsDrawer";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { cn } from "~/lib/utils";

const AUTO_REFRESH_MS = 10_000;

export type SummaryStatus = "healthy" | "degraded" | "cooling" | "offline" | "unknown";

function formatDuration(sec: number): string {
  const s = Math.max(0, Math.floor(sec));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  const rem = s % 60;
  if (m < 60) return rem > 0 ? `${m}m ${rem}s` : `${m}m`;
  const h = Math.floor(m / 60);
  const remM = m % 60;
  return remM > 0 ? `${h}h ${remM}m` : `${h}h`;
}

/** 独立倒计时叶子组件，避免每秒 tick 触发整个健康总览表格重渲染。 */
function CooldownCountdown({
  checkedAt,
  remainingSeconds,
}: {
  checkedAt: string;
  remainingSeconds: number;
}) {
  const { t } = useTranslation("modelGateway");
  const [nowMs, setNowMs] = useState(() => Date.now());
  useEffect(() => {
    const id = window.setInterval(() => setNowMs(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, []);
  const checkedMs = Date.parse(checkedAt);
  const elapsed = !Number.isNaN(checkedMs)
    ? Math.max(0, Math.floor((nowMs - checkedMs) / 1000))
    : 0;
  const remaining = Math.max(0, remainingSeconds - elapsed);
  return <>{remaining > 0 ? formatDuration(remaining) : t("routeHealth.recovering")}</>;
}

export function summarizeGroupHealth(health: RouteGroupHealth | undefined): {
  status: SummaryStatus;
  coolingAccounts: number;
  resettableAccounts: number;
  inflight: number;
  queued: number;
} {
  if (!health) {
    return { status: "unknown", coolingAccounts: 0, resettableAccounts: 0, inflight: 0, queued: 0 };
  }
  if (!health.gateway_reachable) {
    return { status: "offline", coolingAccounts: 0, resettableAccounts: 0, inflight: 0, queued: 0 };
  }
  let coolingAccounts = 0;
  let resettableAccounts = 0;
  let healthyMembers = 0;
  let degradedMembers = 0;
  let inflight = 0;
  let queued = 0;

  for (const m of health.members) {
    if (m.status === "healthy") healthyMembers++;
    else if (m.status === "degraded") degradedMembers++;
    for (const ac of m.accounts) {
      inflight += ac.inflight;
      queued += ac.queued;
      if (ac.cooldown) coolingAccounts++;
      if (ac.cooldown || ac.sunk || ac.slow_starts > 0) resettableAccounts++;
    }
  }

  let status: SummaryStatus = "healthy";
  if (health.members.length === 0) status = "unknown";
  else if (healthyMembers === 0 && coolingAccounts > 0) status = "cooling";
  else if (healthyMembers === 0 && degradedMembers === 0) status = "unknown";
  else if (coolingAccounts > 0 || degradedMembers > 0 || healthyMembers < health.members.length)
    status = "degraded";

  return { status, coolingAccounts, resettableAccounts, inflight, queued };
}

function statusBadgeClass(status: SummaryStatus): string {
  switch (status) {
    case "healthy":
      return "border-success/30 bg-success/10 text-success-foreground";
    case "degraded":
      return "border-warning/30 bg-warning/10 text-warning-foreground";
    case "cooling":
    case "offline":
      return "border-destructive/30 bg-destructive/10 text-destructive";
    case "unknown":
      return "border-border bg-muted text-muted-foreground";
  }
}

export function GatewayHealthOverviewPage({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["modelGateway", "nav"]);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.modelGatewayHealth")}
        description={t("nav:descriptions.modelGatewayHealth")}
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <Button
              variant="outline"
              size="sm"
              nativeButton={false}
              render={
                <Link
                  to="/t/$tenantSlug/usage"
                  params={{ tenantSlug: tenant }}
                  search={{ view: "llm", llm_view: "requests" }}
                />
              }
            >
              {t("modelGateway:healthOverview.openRequests")}
              <ArrowRightIcon data-icon="inline-end" />
            </Button>
            <GatewaySettingsButton tenant={tenant} focusSection="runtime" />
          </div>
        }
      />
      <ModelGatewayGate>
        <GatewayDisabledNotice tenant={tenant} />
        <GatewayHealthOverviewBody tenant={tenant} />
      </ModelGatewayGate>
    </div>
  );
}

export function GatewayHealthOverviewBody({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const [autoRefresh, setAutoRefresh] = useState(true);

  const healthQuery = useQuery({
    ...globalRouteHealthQuery(tenant),
    refetchInterval: autoRefresh ? AUTO_REFRESH_MS : false,
  });

  const resetGroupMutation = useApiMutation({
    mutationFn: async ({
      routeGroupId,
      health,
    }: {
      routeGroupId: string;
      health: RouteGroupHealth;
    }) =>
      api.modelRouteGroups.resetCooldown({
        path: { route_group: routeGroupId },
        body: {
          ...(health.revision_id ? { expected_revision_id: health.revision_id } : {}),
          ...(health.gateway_instance_id
            ? { expected_gateway_instance_id: health.gateway_instance_id }
            : {}),
        },
      }),
    success: (res) =>
      t("modelGateway:routeHealth.resetDone", {
        cooldowns: res.cleared_cooldowns,
        sunk: res.cleared_sunk,
        slowStarts: res.cleared_slow_starts,
      }),
    error: (err) => gatewayErrorMessage(err, "routeHealth"),
    onSuccess: (_, { routeGroupId }) => {
      void queryClient.invalidateQueries({ queryKey: modelGatewayKeys.globalHealth(tenant) });
      void queryClient.invalidateQueries({
        queryKey: modelGatewayKeys.routeGroupHealth(tenant, routeGroupId),
      });
    },
  });

  if (healthQuery.isPending) {
    return (
      <div className="flex flex-col gap-4" aria-busy="true">
        <div className="grid gap-3 sm:grid-cols-4">
          <Skeleton className="h-20 rounded-xl" />
          <Skeleton className="h-20 rounded-xl" />
          <Skeleton className="h-20 rounded-xl" />
          <Skeleton className="h-20 rounded-xl" />
        </div>
        <Skeleton className="h-48 rounded-xl" />
      </div>
    );
  }

  if (healthQuery.isError) {
    return <ErrorAlert error={healthQuery.error} />;
  }

  const items = healthQuery.data?.items ?? [];

  if (items.length === 0) {
    return (
      <Empty className="border">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <RouteIcon />
          </EmptyMedia>
          <EmptyTitle>{t("modelGateway:healthOverview.emptyTitle")}</EmptyTitle>
          <EmptyDescription>{t("modelGateway:healthOverview.emptyDescription")}</EmptyDescription>
        </EmptyHeader>
        <EmptyContent>
          <Button
            size="sm"
            nativeButton={false}
            render={
              <Link to="/t/$tenantSlug/config/route-groups" params={{ tenantSlug: tenant }} />
            }
          >
            {t("modelGateway:healthOverview.goToRouteGroups")}
          </Button>
        </EmptyContent>
      </Empty>
    );
  }

  const rows = items.map((item) => ({
    item,
    summary: summarizeGroupHealth(item.health),
  }));

  const healthyCount = rows.filter((r) => r.summary.status === "healthy").length;
  const issueCount = rows.filter(
    (r) => r.summary.status === "degraded" || r.summary.status === "cooling",
  ).length;
  const totalCooling = rows.reduce((sum, r) => sum + r.summary.coolingAccounts, 0);
  const totalInflight = rows.reduce((sum, r) => sum + r.summary.inflight, 0);
  const anyOffline =
    !healthQuery.data?.gateway_reachable || rows.some((r) => r.summary.status === "offline");

  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="grid flex-1 gap-3 sm:grid-cols-4">
          <Card size="sm">
            <CardHeader className="pb-1">
              <CardTitle className="text-xs font-medium text-muted-foreground">
                {t("modelGateway:healthOverview.cards.published")}
              </CardTitle>
            </CardHeader>
            <CardContent className="flex items-baseline gap-2">
              <span className="text-2xl font-semibold tabular-nums">{items.length}</span>
              <span className="text-xs text-success-foreground tabular-nums">
                {t("modelGateway:healthOverview.cards.healthyCount", { count: healthyCount })}
              </span>
            </CardContent>
          </Card>
          <Card size="sm">
            <CardHeader className="pb-1">
              <CardTitle className="text-xs font-medium text-muted-foreground">
                {t("modelGateway:healthOverview.cards.attention")}
              </CardTitle>
            </CardHeader>
            <CardContent className="flex items-baseline gap-2">
              <span
                className={cn(
                  "text-2xl font-semibold tabular-nums",
                  issueCount > 0 ? "text-warning-foreground" : "text-foreground",
                )}
              >
                {issueCount}
              </span>
            </CardContent>
          </Card>
          <Card size="sm">
            <CardHeader className="pb-1">
              <CardTitle className="text-xs font-medium text-muted-foreground">
                {t("modelGateway:healthOverview.cards.cooling")}
              </CardTitle>
            </CardHeader>
            <CardContent>
              <span
                className={cn(
                  "text-2xl font-semibold tabular-nums",
                  totalCooling > 0 ? "text-destructive" : "text-foreground",
                )}
              >
                {totalCooling}
              </span>
            </CardContent>
          </Card>
          <Card size="sm">
            <CardHeader className="pb-1">
              <CardTitle className="text-xs font-medium text-muted-foreground">
                {t("modelGateway:healthOverview.cards.inflight")}
              </CardTitle>
            </CardHeader>
            <CardContent>
              <span className="text-2xl font-semibold tabular-nums">{totalInflight}</span>
            </CardContent>
          </Card>
        </div>
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-muted/20 px-4 py-2.5">
        <div className="flex items-center gap-2 text-xs text-muted-foreground">
          {anyOffline ? (
            <>
              <WifiOffIcon className="size-4 text-destructive" />
              <span>{t("modelGateway:routeHealth.gatewayOfflineBanner")}</span>
            </>
          ) : (
            <>
              <ActivityIcon className="size-4 text-success-foreground" />
              <span>{t("modelGateway:healthOverview.liveHint")}</span>
            </>
          )}
        </div>
        <div className="flex items-center gap-3">
          <div className="flex items-center gap-2">
            <Switch
              id="gw-health-overview-auto"
              checked={autoRefresh}
              onCheckedChange={setAutoRefresh}
            />
            <Label htmlFor="gw-health-overview-auto" className="text-xs font-normal">
              {t("modelGateway:routeHealth.autoRefresh")}
            </Label>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={healthQuery.isFetching}
            onClick={() => void healthQuery.refetch()}
          >
            {healthQuery.isFetching ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <RefreshCwIcon data-icon="inline-start" />
            )}
            {t("modelGateway:routeHealth.refresh")}
          </Button>
        </div>
      </div>

      <div className="flex flex-col gap-3">
        {rows.map(({ item, summary }) => {
          const health = item.health;
          const coolingItems = health.members.flatMap((m) =>
            m.accounts
              .filter((ac) => ac.cooldown || ac.sunk || ac.slow_starts > 0)
              .map((ac) => ({ member: m, account: ac })),
          );
          const canReset =
            Boolean(health.gateway_reachable && health.gateway_instance_id) &&
            summary.resettableAccounts > 0;
          return (
            <Card
              key={item.route_group_id}
              data-testid={`health-overview-group-${item.route_group_id}`}
            >
              <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-3 pb-3">
                <div className="flex flex-wrap items-center gap-2">
                  {summary.status === "healthy" ? (
                    <CheckCircle2Icon className="size-4 text-success-foreground" />
                  ) : summary.status === "offline" || summary.status === "cooling" ? (
                    <AlertTriangleIcon className="size-4 text-destructive" />
                  ) : (
                    <AlertTriangleIcon className="size-4 text-warning-foreground" />
                  )}
                  <Link
                    to="/t/$tenantSlug/config/route-groups/$routeGroupId"
                    params={{ tenantSlug: tenant, routeGroupId: item.route_group_id }}
                    search={{ tab: "health" }}
                    className="text-sm font-medium hover:underline"
                  >
                    {item.name}
                  </Link>
                  <Badge variant="outline" className="font-mono text-xs">
                    {item.model_slug}
                  </Badge>
                  <Badge variant="secondary" className="text-xs">
                    {t(`modelGateway:strategies.${item.strategy}`)}
                  </Badge>
                  <Badge
                    variant="outline"
                    className={cn("text-xs", statusBadgeClass(summary.status))}
                  >
                    {t(`modelGateway:healthOverview.status.${summary.status}`)}
                  </Badge>
                </div>

                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-xs text-muted-foreground tabular-nums">
                    {t("modelGateway:healthOverview.inflightSummary", {
                      inflight: summary.inflight,
                      queued: summary.queued,
                    })}
                  </span>
                  {canReset ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={resetGroupMutation.isPending}
                      onClick={() =>
                        void resetGroupMutation.mutateAsync({
                          routeGroupId: item.route_group_id,
                          health,
                        })
                      }
                    >
                      <RotateCcwIcon data-icon="inline-start" />
                      {t("modelGateway:routeHealth.resetAll")}
                    </Button>
                  ) : null}
                  <Button
                    variant="ghost"
                    size="sm"
                    nativeButton={false}
                    render={
                      <Link
                        to="/t/$tenantSlug/config/route-groups/$routeGroupId"
                        params={{ tenantSlug: tenant, routeGroupId: item.route_group_id }}
                        search={{ tab: "health" }}
                      />
                    }
                  >
                    {t("modelGateway:healthOverview.inspect")}
                    <ArrowRightIcon data-icon="inline-end" />
                  </Button>
                </div>
              </CardHeader>

              {coolingItems.length > 0 ? (
                <CardContent className="flex flex-col gap-2 border-t pt-3">
                  {coolingItems.map(({ member, account }) => (
                    <div
                      key={`${member.provider_id}-${member.backend_model}-${account.account_id}`}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-md border bg-muted/20 px-3 py-2 text-xs"
                    >
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-medium">{member.provider_name}</span>
                        <span className="font-mono text-muted-foreground">
                          {member.backend_model}
                        </span>
                        <span className="text-muted-foreground">· {account.account_label}</span>
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        {account.cooldown ? (
                          <Badge
                            variant="outline"
                            className="gap-1 border-destructive/30 bg-destructive/10 text-destructive tabular-nums"
                          >
                            <ClockIcon className="size-3" />
                            <CooldownCountdown
                              checkedAt={health.checked_at}
                              remainingSeconds={account.cooldown.remaining_seconds}
                            />
                            {" · "}
                            {t(
                              `modelGateway:routeHealth.cooldownReason.${account.cooldown.reason}`,
                            )}
                          </Badge>
                        ) : null}
                        {account.sunk ? (
                          <Badge
                            variant="outline"
                            className="border-warning/30 bg-warning/10 text-warning-foreground"
                          >
                            {t("modelGateway:routeHealth.sunkTag")}
                          </Badge>
                        ) : null}
                        {account.slow_starts > 0 ? (
                          <Badge
                            variant="outline"
                            className="border-warning/30 bg-warning/10 text-warning-foreground"
                          >
                            {t("modelGateway:routeHealth.slowStarts", {
                              count: account.slow_starts,
                            })}
                          </Badge>
                        ) : null}
                      </div>
                    </div>
                  ))}
                </CardContent>
              ) : null}
            </Card>
          );
        })}
      </div>
    </div>
  );
}
