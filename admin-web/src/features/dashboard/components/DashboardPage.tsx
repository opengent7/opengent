import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  BlocksIcon,
  BotIcon,
  BoxIcon,
  ChevronRightIcon,
  CircleAlertIcon,
  CircleCheckIcon,
  ContainerIcon,
  CpuIcon,
  GaugeIcon,
  type AppIcon,
  NetworkIcon,
  ServerIcon,
} from "~/components/icons";
import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";
import { Bar, BarChart, CartesianGrid, Cell, Pie, PieChart, XAxis, YAxis } from "recharts";

import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
} from "~/components/ui/chart";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import {
  instructionsQuery,
  mcpQuery,
  pluginsQuery,
  skillsQuery,
  subagentsQuery,
} from "~/features/capabilities/api";
import { tenantQuotaQuery } from "~/features/config/api";
import { dashboardAlerts, targetUtilization } from "~/features/dashboard/alerts";
import {
  dashboardInstanceStatsQuery,
  dashboardSystemStatusQuery,
  dashboardUsageQuery,
  type TrendDays,
} from "~/features/dashboard/api";
import { DashboardFeeds } from "~/features/dashboard/components/DashboardFeeds";
import { TenantSetupChecklist } from "~/features/dashboard/components/TenantSetupChecklist";
import { targetsQuery, useAllNodes } from "~/features/machines/api";
import { isReadOnlyPool } from "~/features/machines/pool";
import { useCurrentAccess } from "~/features/shell/context";
import { useTenantPendingCounts } from "~/features/shell/pending";
import { llmUsageOverviewQuery } from "~/features/usage/api";
import {
  cacheHitRate,
  formatCurrency,
  formatDuration,
  formatPercent,
} from "~/features/usage/format";
import { usagePresetRange } from "~/features/usage/search";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes, formatNumber } from "~/lib/format";
import { cn } from "~/lib/utils";

type DashboardPageProps = { tenant: string };
type MetricRoute =
  | "/t/$tenantSlug/targets"
  | "/t/$tenantSlug/nodes"
  | "/t/$tenantSlug/instances"
  | "/t/$tenantSlug/config/quotas"
  | "/t/$tenantSlug/capabilities";
type MetricProps = {
  icon: AppIcon;
  label: string;
  value: string;
  hint: ReactNode;
  loading: boolean;
  bad?: boolean;
  to?: MetricRoute;
  tenant?: string;
  className?: string;
};

const TREND_DAYS: readonly TrendDays[] = [7, 30];

export function DashboardPage({ tenant }: DashboardPageProps) {
  const { t, i18n } = useTranslation(["dashboard", "nav"]);
  const [days, setDays] = useState<TrendDays>(7);
  const access = useCurrentAccess();
  const canCaps = useCan("capabilities.view");
  const canInstances = useCan("instances.view");
  const canConfig = useCan("config.view");
  const canUsage = useCan("usage.view");
  const pending = useTenantPendingCounts(access);
  const hasPendingScope = pending.hasScope;

  const targets = useQuery(targetsQuery(tenant));
  const ownTargets = targets.data?.items.filter((x) => !isReadOnlyPool(x, tenant));
  const nodes = useAllNodes(tenant, ownTargets);
  const instances = useQuery(dashboardInstanceStatsQuery(tenant));
  const quota = useQuery(tenantQuotaQuery(tenant));
  const { timeZone } = useTimeZoneFormats();
  const usage = useQuery(dashboardUsageQuery(tenant, timeZone, days));
  const llmRange = usagePresetRange(days === 7 ? "7d" : "30d", timeZone);
  const llmOverview = useQuery({
    ...llmUsageOverviewQuery(access?.tenant.id ?? tenant, {
      from: llmRange.from,
      to: llmRange.to,
      tz: timeZone,
    }),
    enabled: canUsage && Boolean(access?.tenant.id),
    retry: false,
  });
  const systemStatus = useQuery(dashboardSystemStatusQuery(tenant));
  const skills = useQuery({ ...skillsQuery(tenant), enabled: canCaps });
  const mcp = useQuery({ ...mcpQuery(tenant), enabled: canCaps });
  const plugins = useQuery({ ...pluginsQuery(tenant), enabled: canCaps });
  const instructions = useQuery({ ...instructionsQuery(tenant), enabled: canCaps });
  const subagents = useQuery({ ...subagentsQuery(tenant), enabled: canCaps });

  const byState = instances.data?.by_state ?? {};
  const count = (state: string) => byState[state] ?? 0;
  const items = targets.data?.items ?? [];
  const ready = items.filter((x) => x.status === "ready").length;
  const nodesReady = nodes.nodes.filter((n) => n.status === "ready").length;

  const allCaps = [
    ...(skills.data?.items ?? []),
    ...(mcp.data?.items ?? []),
    ...(plugins.data?.items ?? []),
    ...(instructions.data?.items ?? []),
    ...(subagents.data?.items ?? []),
  ];
  const activeCaps = allCaps.filter((c) => c.status === "active").length;
  const capsLoading =
    skills.isPending ||
    mcp.isPending ||
    plugins.isPending ||
    instructions.isPending ||
    subagents.isPending;
  const capsError =
    skills.error ?? mcp.error ?? plugins.error ?? instructions.error ?? subagents.error ?? null;

  const today = usage.data?.items.at(-1);
  const wakeStats = (usage.data?.items ?? []).reduce(
    (sum, day) => ({
      totalMs: sum.totalMs + day.wake_duration_ms,
      succeeded: sum.succeeded + day.wake_duration_count,
      failed: sum.failed + (day.wake_failed_count ?? 0),
    }),
    { totalMs: 0, succeeded: 0, failed: 0 },
  );
  const totalWakeAttempts = wakeStats.succeeded + wakeStats.failed;
  const wakeRate =
    totalWakeAttempts > 0
      ? `${formatNumber(Math.round((wakeStats.succeeded / totalWakeAttempts) * 1000) / 10)}%`
      : "—";
  const avgWakeSeconds =
    wakeStats.succeeded > 0
      ? formatNumber(Math.round(wakeStats.totalMs / wakeStats.succeeded / 100) / 10)
      : "—";

  const alerts = targets.data && instances.data ? dashboardAlerts(nodes.nodes, byState) : null;
  const alertsError = targets.error ?? instances.error ?? null;
  const pendingEgressCount = pending.egress;
  const pendingProviderCount = pending.providerRequests;
  const pendingImageCount = pending.customImages;
  const totalPending = pending.total;
  const pendingLoading = pending.isPending;
  const pendingError = pending.error;
  const dayFormatter = new Intl.DateTimeFormat(i18n.language, { month: "numeric", day: "numeric" });
  const trend = (usage.data?.items ?? []).map((d) => ({
    day: dayFormatter.format(new Date(`${d.date}T00:00:00`)),
    hours: Math.round((d.instance_running_seconds / 3600) * 10) / 10,
  }));
  const capacity = targetUtilization(nodes.nodes).map((u) => ({
    name: u.target.name,
    cpu: Math.round(u.cpu * 100),
    memory: Math.round(u.memory * 100),
  }));

  const runningCount = count("running");
  const hibernatedCount = count("hibernated");
  const stoppedCount = count("stopped");
  const failedCount = count("failed") + count("unavailable");
  const otherCount = Math.max(
    0,
    (instances.data?.total ?? 0) - runningCount - hibernatedCount - stoppedCount - failedCount,
  );
  const stateSlices = [
    { key: "running", count: runningCount, fill: "var(--chart-2)" },
    { key: "hibernated", count: hibernatedCount, fill: "var(--chart-1)" },
    { key: "stopped", count: stoppedCount, fill: "var(--chart-3)" },
    { key: "failed", count: failedCount, fill: "var(--chart-5)" },
    { key: "other", count: otherCount, fill: "var(--chart-4)" },
  ].filter((s) => s.count > 0);

  const trendConfig = {
    hours: { label: t("dashboard:trend.hours"), color: "var(--chart-1)" },
  } satisfies ChartConfig;
  const capacityConfig = {
    cpu: { label: t("dashboard:capacity.cpu"), color: "var(--chart-1)" },
    memory: { label: t("dashboard:capacity.memory"), color: "var(--chart-2)" },
  } satisfies ChartConfig;
  const stateConfig = {
    running: { label: t("dashboard:stateBreakdown.running"), color: "var(--chart-2)" },
    hibernated: { label: t("dashboard:stateBreakdown.hibernated"), color: "var(--chart-1)" },
    stopped: { label: t("dashboard:stateBreakdown.stopped"), color: "var(--chart-3)" },
    failed: { label: t("dashboard:stateBreakdown.failed"), color: "var(--chart-5)" },
    other: { label: t("dashboard:stateBreakdown.other"), color: "var(--chart-4)" },
  } satisfies ChartConfig;

  const llmTotals = llmOverview.data?.totals;
  const llmTokens = llmTotals
    ? llmTotals.input_tokens +
      llmTotals.output_tokens +
      llmTotals.cache_read_tokens +
      llmTotals.cache_write_tokens
    : 0;
  const llmFailRate =
    llmTotals && llmTotals.request_count > 0 ? llmTotals.failed_count / llmTotals.request_count : 0;
  const llmCacheHit = llmTotals
    ? cacheHitRate(
        llmTotals.input_tokens,
        llmTotals.cache_read_tokens,
        llmTotals.cache_write_tokens,
      )
    : null;
  const llmUsd = llmOverview.data?.cost_visible
    ? llmOverview.data.total_cost?.estimated.find((c) => c.currency === "USD")
    : undefined;

  const error = targets.error ?? nodes.error ?? instances.error ?? quota.error ?? null;

  return (
    <div className="flex flex-col gap-5">
      <PageHeader title={t("nav:items.dashboard")} />
      {error ? <ErrorAlert error={error} /> : null}
      <TenantSetupChecklist
        tenant={tenant}
        targets={targets.data?.items}
        instanceCount={instances.data?.total}
      />
      <div
        className={cn(
          "grid gap-px overflow-hidden rounded-xl bg-border ring-1 ring-border sm:grid-cols-2",
          canCaps ? "@3xl:grid-cols-5" : "@3xl:grid-cols-4",
        )}
      >
        <Metric
          icon={ServerIcon}
          label={t("dashboard:metrics.targets")}
          loading={targets.isPending}
          value={`${ready} / ${items.length}`}
          hint={
            items.length - ready > 0
              ? t("dashboard:metrics.targetsAbnormal", { count: items.length - ready })
              : t("dashboard:metrics.allReady")
          }
          bad={items.length - ready > 0}
          to="/t/$tenantSlug/targets"
          tenant={tenant}
        />
        <Metric
          icon={CpuIcon}
          label={t("dashboard:metrics.nodes")}
          loading={nodes.isPending}
          value={`${nodesReady} / ${nodes.nodes.length}`}
          hint={t("dashboard:metrics.nodesReady")}
          bad={nodesReady < nodes.nodes.length}
          to="/t/$tenantSlug/nodes"
          tenant={tenant}
        />
        <Metric
          icon={BoxIcon}
          label={t("dashboard:metrics.instances")}
          loading={instances.isPending}
          value={formatNumber(instances.data?.total ?? 0)}
          hint={t("dashboard:metrics.instancesBreakdown", {
            running: runningCount,
            hibernated: hibernatedCount,
            stopped: stoppedCount,
          })}
          to="/t/$tenantSlug/instances"
          tenant={tenant}
        />
        <Metric
          icon={GaugeIcon}
          label={t("dashboard:metrics.resources")}
          loading={quota.isPending}
          value={
            quota.data ? `${formatNumber(quota.data.tenant.usage.cpu_millis / 1000)} vCPU` : ""
          }
          hint={
            quota.data
              ? t("dashboard:metrics.memory", {
                  memory: formatBytes(quota.data.tenant.usage.memory_bytes),
                })
              : ""
          }
          to={canConfig ? "/t/$tenantSlug/config/quotas" : undefined}
          tenant={tenant}
        />
        {canCaps ? (
          <Metric
            icon={BlocksIcon}
            label={t("dashboard:metrics.capabilities")}
            loading={capsLoading}
            value={capsError ? "—" : formatNumber(allCaps.length)}
            hint={
              capsError
                ? ""
                : t("dashboard:metrics.capabilitiesActive", { active: formatNumber(activeCaps) })
            }
            bad={Boolean(capsError)}
            to="/t/$tenantSlug/capabilities"
            tenant={tenant}
            className="sm:col-span-2 @3xl:col-span-1"
          />
        ) : null}
      </div>

      <div className="grid gap-5 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader className="border-b">
            <CardTitle>{t("dashboard:trend.title", { days })}</CardTitle>
            <CardAction>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("dashboard:trend.rangeLabel")}
                value={[String(days)]}
                onValueChange={(v) => {
                  const next = Number(v[0]);
                  if (next === 7 || next === 30) setDays(next);
                }}
              >
                {TREND_DAYS.map((d) => (
                  <ToggleGroupItem key={d} value={String(d)}>
                    {t(`dashboard:trend.ranges.${d}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            </CardAction>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <div className="flex min-h-5 items-center text-xs text-muted-foreground tabular-nums">
              {usage.isPending ? (
                <Skeleton className="h-4 w-64" />
              ) : today ? (
                <span>
                  {t("dashboard:trend.today", {
                    wakes: formatNumber(today.wake_count),
                    days,
                    average: avgWakeSeconds,
                    rate: wakeRate,
                  })}
                </span>
              ) : null}
            </div>
            {usage.isPending ? (
              <Skeleton className="h-56 w-full" />
            ) : usage.isError ? (
              <div className="flex min-h-56 items-center">
                <ErrorAlert error={usage.error} onRetry={() => void usage.refetch()} />
              </div>
            ) : (
              <ChartContainer
                config={trendConfig}
                className="h-56 w-full"
                role="img"
                aria-label={t("dashboard:trend.title", { days })}
              >
                <BarChart data={trend}>
                  <CartesianGrid vertical={false} />
                  <XAxis dataKey="day" tickLine={false} axisLine={false} />
                  <YAxis tickLine={false} axisLine={false} width={32} />
                  <ChartTooltip content={<ChartTooltipContent />} />
                  <Bar
                    dataKey="hours"
                    fill="var(--color-hours)"
                    radius={4}
                    maxBarSize={days === 7 ? 40 : 18}
                  />
                </BarChart>
              </ChartContainer>
            )}
          </CardContent>
        </Card>
        <div className="flex flex-col gap-5">
          {hasPendingScope ? (
            <Card>
              <CardHeader className="border-b">
                <CardTitle className="flex items-center justify-between gap-2">
                  <span>{t("dashboard:pendingActions.title")}</span>
                  {totalPending > 0 ? (
                    <Badge
                      variant="secondary"
                      className="bg-warning/15 text-warning-foreground tabular-nums"
                    >
                      {t("dashboard:pendingActions.totalBadge", {
                        count: formatNumber(totalPending),
                      })}
                    </Badge>
                  ) : null}
                </CardTitle>
              </CardHeader>
              <CardContent className="min-h-16">
                {pendingLoading && totalPending === 0 ? (
                  <Skeleton className="h-16" />
                ) : totalPending === 0 && pendingError ? (
                  <ErrorAlert error={pendingError} onRetry={pending.refetchAll} />
                ) : totalPending === 0 ? (
                  <p className="flex items-center gap-2 text-xs text-muted-foreground">
                    <CircleCheckIcon className="size-4 text-success-foreground" />
                    {t("dashboard:pendingActions.none")}
                  </p>
                ) : (
                  <div className="flex flex-col gap-3">
                    <ul
                      className="flex flex-col divide-y"
                      aria-label={t("dashboard:pendingActions.title")}
                    >
                      {pendingEgressCount > 0 ? (
                        <li className="py-2 first:pt-0 last:pb-0">
                          <Link
                            to="/t/$tenantSlug/config/egress"
                            params={{ tenantSlug: tenant }}
                            search={{ tab: "requests", status: "pending" }}
                            className="flex items-center justify-between gap-2 rounded-md text-xs transition-colors hover:text-foreground"
                          >
                            <span className="flex min-w-0 items-center gap-2 font-medium">
                              <NetworkIcon className="size-4 shrink-0 text-warning-foreground" />
                              <span className="truncate">
                                {t("dashboard:pendingActions.egress")}
                              </span>
                            </span>
                            <span className="flex shrink-0 items-center gap-1 text-muted-foreground tabular-nums">
                              <Badge variant="outline">
                                {t("dashboard:pendingActions.count", {
                                  count: formatNumber(pendingEgressCount),
                                })}
                              </Badge>
                              <ChevronRightIcon className="size-3.5" />
                            </span>
                          </Link>
                        </li>
                      ) : null}
                      {pendingProviderCount > 0 ? (
                        <li className="py-2 first:pt-0 last:pb-0">
                          <Link
                            to="/t/$tenantSlug/agents"
                            params={{ tenantSlug: tenant }}
                            search={{ tab: "requests" }}
                            className="flex items-center justify-between gap-2 rounded-md text-xs transition-colors hover:text-foreground"
                          >
                            <span className="flex min-w-0 items-center gap-2 font-medium">
                              <BotIcon className="size-4 shrink-0 text-warning-foreground" />
                              <span className="truncate">
                                {t("dashboard:pendingActions.providerRequests")}
                              </span>
                            </span>
                            <span className="flex shrink-0 items-center gap-1 text-muted-foreground tabular-nums">
                              <Badge variant="outline">
                                {t("dashboard:pendingActions.count", {
                                  count: formatNumber(pendingProviderCount),
                                })}
                              </Badge>
                              <ChevronRightIcon className="size-3.5" />
                            </span>
                          </Link>
                        </li>
                      ) : null}
                      {pendingImageCount > 0 ? (
                        <li className="py-2 first:pt-0 last:pb-0">
                          <Link
                            to="/t/$tenantSlug/config/custom-images"
                            params={{ tenantSlug: tenant }}
                            search={{ approval: "pending" }}
                            className="flex items-center justify-between gap-2 rounded-md text-xs transition-colors hover:text-foreground"
                          >
                            <span className="flex min-w-0 items-center gap-2 font-medium">
                              <ContainerIcon className="size-4 shrink-0 text-warning-foreground" />
                              <span className="truncate">
                                {t("dashboard:pendingActions.customImages")}
                              </span>
                            </span>
                            <span className="flex shrink-0 items-center gap-1 text-muted-foreground tabular-nums">
                              <Badge variant="outline">
                                {t("dashboard:pendingActions.count", {
                                  count: formatNumber(pendingImageCount),
                                })}
                              </Badge>
                              <ChevronRightIcon className="size-3.5" />
                            </span>
                          </Link>
                        </li>
                      ) : null}
                    </ul>
                    {pendingError ? <ErrorAlert error={pendingError} /> : null}
                  </div>
                )}
              </CardContent>
            </Card>
          ) : null}
          <Card className="flex-1">
            <CardHeader className="border-b">
              <CardTitle>{t("dashboard:alerts.title")}</CardTitle>
            </CardHeader>
            <CardContent className="min-h-24">
              {alertsError && alerts === null ? (
                <ErrorAlert
                  error={alertsError}
                  onRetry={() => {
                    void targets.refetch();
                    void instances.refetch();
                  }}
                />
              ) : alerts === null ? (
                <Skeleton className="h-24" />
              ) : alerts.length === 0 ? (
                <p className="flex items-center gap-2 text-xs text-muted-foreground">
                  <CircleCheckIcon className="size-4 text-success-foreground" />
                  {t("dashboard:alerts.none")}
                </p>
              ) : (
                <ul className="flex flex-col gap-2" aria-label={t("dashboard:alerts.title")}>
                  {alerts.map((a, i) => {
                    const text = t(`dashboard:alerts.${a.kind}`, { ...a });
                    const targetMatch =
                      a.kind === "nodeOffline" || a.kind === "capacity"
                        ? items.find((x) => x.name === a.target)
                        : undefined;
                    const content =
                      a.kind === "nodeOffline" ? (
                        targetMatch ? (
                          <Link
                            to="/t/$tenantSlug/targets/$targetId"
                            params={{ tenantSlug: tenant, targetId: targetMatch.id }}
                            className="hover:underline"
                          >
                            {text}
                          </Link>
                        ) : (
                          <Link
                            to="/t/$tenantSlug/nodes"
                            params={{ tenantSlug: tenant }}
                            className="hover:underline"
                          >
                            {text}
                          </Link>
                        )
                      ) : a.kind === "capacity" ? (
                        targetMatch ? (
                          <Link
                            to="/t/$tenantSlug/targets/$targetId"
                            params={{ tenantSlug: tenant, targetId: targetMatch.id }}
                            className="hover:underline"
                          >
                            {text}
                          </Link>
                        ) : (
                          <Link
                            to="/t/$tenantSlug/targets"
                            params={{ tenantSlug: tenant }}
                            className="hover:underline"
                          >
                            {text}
                          </Link>
                        )
                      ) : a.kind === "failedInstances" ? (
                        <Link
                          to="/t/$tenantSlug/instances"
                          params={{ tenantSlug: tenant }}
                          search={{ state: ["failed", "unavailable"] }}
                          className="hover:underline"
                        >
                          {text}
                        </Link>
                      ) : (
                        <Link
                          to="/t/$tenantSlug/instances"
                          params={{ tenantSlug: tenant }}
                          search={{ state: ["delete_pending"] }}
                          className="hover:underline"
                        >
                          {text}
                        </Link>
                      );
                    return (
                      // oxlint-disable-next-line react/no-array-index-key -- 告警由当前数据计算，没有稳定 ID。
                      <li key={i} className="flex items-start gap-2 text-xs">
                        <CircleAlertIcon className="mt-0.5 size-4 shrink-0 text-warning-foreground" />
                        {content}
                      </li>
                    );
                  })}
                </ul>
              )}
            </CardContent>
          </Card>
        </div>
      </div>

      {canUsage ? (
        <Card>
          <CardHeader className="border-b">
            <CardTitle>{t("dashboard:llmUsage.title", { days })}</CardTitle>
            <CardAction>
              <Link
                to="/t/$tenantSlug/usage"
                params={{ tenantSlug: tenant }}
                search={{ view: "llm" }}
                className="flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
              >
                {t("dashboard:llmUsage.viewAll")}
                <ChevronRightIcon className="size-3.5" />
              </Link>
            </CardAction>
          </CardHeader>
          <CardContent className="min-h-18">
            {llmOverview.isPending ? (
              <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
                {Array.from({ length: 4 }, (_, i) => (
                  <Skeleton key={i} className="h-18" />
                ))}
              </div>
            ) : llmOverview.isError ? (
              <ErrorAlert error={llmOverview.error} onRetry={() => void llmOverview.refetch()} />
            ) : !llmTotals || llmTotals.request_count === 0 ? (
              <p className="text-xs text-muted-foreground">{t("dashboard:llmUsage.empty")}</p>
            ) : (
              <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
                <div className="flex flex-col gap-0.5">
                  <span className="text-xs text-muted-foreground">
                    {t("dashboard:llmUsage.requests")}
                  </span>
                  <span className="text-xl font-medium tabular-nums">
                    {formatNumber(llmTotals.request_count, i18n.language)}
                  </span>
                  <span className="text-xs text-muted-foreground tabular-nums">
                    {t("dashboard:llmUsage.failedRate", {
                      failed: formatNumber(llmTotals.failed_count, i18n.language),
                      rate: formatPercent(llmFailRate, i18n.language),
                    })}
                  </span>
                </div>
                <div className="flex flex-col gap-0.5">
                  <span className="text-xs text-muted-foreground">
                    {t("dashboard:llmUsage.tokens")}
                  </span>
                  <span className="text-xl font-medium tabular-nums">
                    {formatNumber(llmTokens, i18n.language)}
                  </span>
                  {llmCacheHit !== null ? (
                    <span className="text-xs text-muted-foreground tabular-nums">
                      {t("dashboard:llmUsage.cacheHit", {
                        rate: formatPercent(llmCacheHit, i18n.language),
                      })}
                    </span>
                  ) : null}
                </div>
                <div className="flex flex-col gap-0.5">
                  <span className="text-xs text-muted-foreground">
                    {t("dashboard:llmUsage.avgLatency")}
                  </span>
                  <span className="text-xl font-medium tabular-nums">
                    {formatDuration(llmTotals.avg_latency_ms, i18n.language)}
                  </span>
                </div>
                {llmUsd ? (
                  <div className="flex flex-col gap-0.5">
                    <span className="text-xs text-muted-foreground">
                      {t("dashboard:llmUsage.estimatedCost")}
                    </span>
                    <span className="text-xl font-medium tabular-nums">
                      {formatCurrency(llmUsd.amount, i18n.language)}
                    </span>
                  </div>
                ) : null}
              </div>
            )}
          </CardContent>
        </Card>
      ) : null}

      <div className="grid gap-5 @3xl:grid-cols-2 @5xl:grid-cols-3">
        {canInstances ? (
          <Card>
            <CardHeader className="border-b">
              <CardTitle>{t("dashboard:stateBreakdown.title")}</CardTitle>
            </CardHeader>
            <CardContent className="min-h-48">
              {instances.isPending ? (
                <Skeleton className="h-48" />
              ) : instances.isError ? (
                <ErrorAlert error={instances.error} onRetry={() => void instances.refetch()} />
              ) : stateSlices.length === 0 ? (
                <p className="text-xs text-muted-foreground">
                  {t("dashboard:stateBreakdown.empty")}
                </p>
              ) : (
                <div className="flex flex-col items-center gap-4 sm:flex-row">
                  <ChartContainer
                    config={stateConfig}
                    className="h-36 w-36 shrink-0"
                    role="img"
                    aria-label={t("dashboard:stateBreakdown.title")}
                  >
                    <PieChart>
                      <ChartTooltip content={<ChartTooltipContent nameKey="key" />} />
                      <Pie
                        data={stateSlices}
                        dataKey="count"
                        nameKey="key"
                        innerRadius={38}
                        outerRadius={60}
                        strokeWidth={2}
                      >
                        {stateSlices.map((s) => (
                          <Cell key={s.key} fill={s.fill} />
                        ))}
                      </Pie>
                    </PieChart>
                  </ChartContainer>
                  <ul className="flex w-full min-w-0 flex-1 flex-col gap-2 text-xs">
                    {stateSlices.map((s) => {
                      const states =
                        s.key === "running"
                          ? (["running"] as const)
                          : s.key === "hibernated"
                            ? (["hibernated"] as const)
                            : s.key === "stopped"
                              ? (["stopped"] as const)
                              : s.key === "failed"
                                ? (["failed", "unavailable"] as const)
                                : undefined;
                      const content = (
                        <>
                          <span className="flex min-w-0 items-center gap-2">
                            <span
                              className="size-2.5 shrink-0 rounded-xs"
                              style={{ backgroundColor: s.fill }}
                            />
                            <span className="truncate text-muted-foreground">
                              {t(`dashboard:stateBreakdown.${s.key}` as never)}
                            </span>
                          </span>
                          <span className="font-medium tabular-nums">{formatNumber(s.count)}</span>
                        </>
                      );
                      return (
                        <li key={s.key}>
                          {states ? (
                            <Link
                              to="/t/$tenantSlug/instances"
                              params={{ tenantSlug: tenant }}
                              search={{ state: [...states] }}
                              className="flex items-center justify-between gap-2 rounded-sm transition-colors hover:text-foreground"
                            >
                              {content}
                            </Link>
                          ) : (
                            <div className="flex items-center justify-between gap-2">{content}</div>
                          )}
                        </li>
                      );
                    })}
                  </ul>
                </div>
              )}
            </CardContent>
          </Card>
        ) : null}

        <Card className={cn(!canInstances && "lg:col-span-2")}>
          <CardHeader className="border-b">
            <CardTitle>{t("dashboard:capacity.title")}</CardTitle>
          </CardHeader>
          <CardContent className="min-h-48">
            {nodes.isPending ? (
              <Skeleton className="h-48" />
            ) : capacity.length === 0 ? (
              <p className="text-xs text-muted-foreground">{t("dashboard:capacity.empty")}</p>
            ) : (
              <ChartContainer
                config={capacityConfig}
                className="h-48 w-full"
                role="img"
                aria-label={t("dashboard:capacity.title")}
              >
                <BarChart data={capacity} layout="vertical">
                  <CartesianGrid horizontal={false} />
                  <XAxis
                    type="number"
                    domain={[0, 100]}
                    unit="%"
                    tickLine={false}
                    axisLine={false}
                  />
                  <YAxis
                    type="category"
                    dataKey="name"
                    tickLine={false}
                    axisLine={false}
                    width={96}
                  />
                  <ChartTooltip content={<ChartTooltipContent />} />
                  <Bar dataKey="cpu" fill="var(--color-cpu)" radius={4} maxBarSize={40} />
                  <Bar dataKey="memory" fill="var(--color-memory)" radius={4} maxBarSize={40} />
                </BarChart>
              </ChartContainer>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="border-b">
            <CardTitle>{t("dashboard:systemStatus.title")}</CardTitle>
          </CardHeader>
          <CardContent className="min-h-48">
            {systemStatus.isPending ? (
              <div className="flex flex-col gap-3">
                {Array.from({ length: 4 }, (_, i) => (
                  <Skeleton key={i} className="h-7" />
                ))}
              </div>
            ) : systemStatus.isError ? (
              <ErrorAlert error={systemStatus.error} onRetry={() => void systemStatus.refetch()} />
            ) : (
              <ul
                className="flex flex-col divide-y text-sm"
                aria-label={t("dashboard:systemStatus.title")}
              >
                {(systemStatus.data?.items ?? []).map((item) => (
                  <li
                    key={item.key}
                    className="flex items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                  >
                    <div className="flex min-w-0 flex-col">
                      <span className="truncate font-medium">
                        {t(`dashboard:systemStatus.items.${item.key}`)}
                      </span>
                      {item.ready_count !== undefined && item.total_count !== undefined ? (
                        <span className="text-xs text-muted-foreground tabular-nums">
                          {t("dashboard:systemStatus.readyCount", {
                            ready: item.ready_count,
                            total: item.total_count,
                          })}
                        </span>
                      ) : null}
                    </div>
                    <StatusBadge kind="systemComponent" status={item.status} />
                  </li>
                ))}
              </ul>
            )}
          </CardContent>
        </Card>
      </div>

      <DashboardFeeds tenant={tenant} />
    </div>
  );
}

function Metric({
  icon: Icon,
  label,
  value,
  hint,
  loading,
  bad,
  to,
  tenant,
  className,
}: MetricProps) {
  const body = (
    <div
      className={cn(
        "flex h-full flex-col justify-between gap-3 bg-card p-4 @5xl:gap-5 @5xl:p-5",
        to &&
          "transition-colors hover:bg-muted/40 group-focus-visible/metric:ring-2 group-focus-visible/metric:ring-ring group-focus-visible/metric:ring-inset group-active/metric:bg-muted/70",
      )}
    >
      <div className="flex items-center gap-2.5">
        <span className="flex size-8 shrink-0 items-center justify-center rounded-md bg-muted text-muted-foreground">
          <Icon className="size-4" />
        </span>
        <span className="truncate text-sm font-medium">{label}</span>
      </div>
      {loading ? (
        <div className="flex flex-col gap-1 @6xl:flex-row @6xl:items-end @6xl:justify-between @6xl:gap-3">
          <Skeleton className="h-7 w-20" />
          <Skeleton className="h-5 w-24" />
        </div>
      ) : (
        <div className="flex flex-col gap-1 @6xl:flex-row @6xl:items-end @6xl:justify-between @6xl:gap-3">
          <span className="truncate text-xl font-medium tracking-tight tabular-nums">{value}</span>
          <span
            title={typeof hint === "string" ? hint : undefined}
            className={cn(
              "min-h-5 truncate text-xs text-muted-foreground @6xl:text-right",
              bad && "text-warning-foreground",
            )}
          >
            {hint}
          </span>
        </div>
      )}
    </div>
  );
  return to && tenant ? (
    <Link
      to={to}
      params={{ tenantSlug: tenant }}
      className={cn("group/metric relative h-full bg-card outline-none", className)}
    >
      {body}
    </Link>
  ) : (
    <div className={cn("h-full bg-card", className)}>{body}</div>
  );
}
