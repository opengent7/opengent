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
  NetworkIcon,
  ServerIcon,
} from "~/components/icons";
import { type ReactNode, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary, type LazyPanelLoader } from "~/components/LazyPanelBoundary";
import {
  buildInstanceStateItems,
  OverviewMetric,
  type OverviewMetricProps,
  RunningHoursTrendCard,
  summarizeWakeStats,
  SystemStatusList,
} from "~/components/OverviewPrimitives";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import type { ChartConfig } from "~/components/ui/chart";
import { Skeleton } from "~/components/ui/skeleton";
import { useCan } from "~/features/access/useCan";
import {
  instructionsQuery,
  mcpQuery,
  pluginsQuery,
  skillsQuery,
  subagentsQuery,
} from "~/features/capabilities/api";
import { tenantQuotaQuery } from "~/features/config/api";
import { type Alert, CAPACITY_ALERT, targetUtilization } from "~/features/dashboard/alerts";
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
import { useRowWindow } from "~/hooks/useRowWindow";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes, formatNumber } from "~/lib/format";
import { cn } from "~/lib/utils";

type DashboardPageProps = {
  tenant: string;
  days?: TrendDays;
  onDaysChange?: (days: TrendDays) => void;
};
type MetricRoute =
  | "/t/$tenantSlug/targets"
  | "/t/$tenantSlug/nodes"
  | "/t/$tenantSlug/instances"
  | "/t/$tenantSlug/config/quotas"
  | "/t/$tenantSlug/capabilities";
type MetricProps = Omit<OverviewMetricProps, "renderLink" | "stackedOnNarrow"> & {
  to?: MetricRoute;
  tenant?: string;
};

const ALERT_ROW_HEIGHT = 28;
const ALERT_LIST_HEIGHT = 240;
const ALERT_VIRTUAL_THRESHOLD = 20;

type DashboardAlertItem = Alert & { id: string };

type DashboardCapacityChartProps = {
  data: { name: string; cpu: number; memory: number }[];
  config: ChartConfig;
  ariaLabel: string;
};

const failedChartLoaders = new WeakMap<object, boolean>();
const trackedChartLoaders = new WeakMap<object, LazyPanelLoader<DashboardCapacityChartProps>>();

function trackCapacityChartLoader(
  raw: LazyPanelLoader<DashboardCapacityChartProps>,
): LazyPanelLoader<DashboardCapacityChartProps> {
  const existing = trackedChartLoaders.get(raw);
  if (existing) return existing;
  const wrapped: LazyPanelLoader<DashboardCapacityChartProps> = () =>
    Promise.resolve()
      .then(() => raw())
      .then(
        (mod) => {
          failedChartLoaders.set(wrapped, false);
          return mod;
        },
        (err: unknown) => {
          failedChartLoaders.set(wrapped, true);
          throw err;
        },
      );
  trackedChartLoaders.set(raw, wrapped);
  return wrapped;
}

const loadDashboardCapacityChart: LazyPanelLoader<DashboardCapacityChartProps> = () =>
  import("~/features/dashboard/components/DashboardCharts").then((m) => ({
    default: m.DashboardCapacityChart,
  }));
export function DashboardPage({ tenant, days: controlledDays, onDaysChange }: DashboardPageProps) {
  const { t } = useTranslation(["dashboard", "nav"]);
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
  const systemStatus = useQuery(dashboardSystemStatusQuery(tenant));
  const skills = useQuery({ ...skillsQuery(tenant), enabled: canCaps });
  const mcp = useQuery({ ...mcpQuery(tenant), enabled: canCaps });
  const plugins = useQuery({ ...pluginsQuery(tenant), enabled: canCaps });
  const instructions = useQuery({ ...instructionsQuery(tenant), enabled: canCaps });
  const subagents = useQuery({ ...subagentsQuery(tenant), enabled: canCaps });

  const byState = instances.data?.by_state ?? {};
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

  const utilization = targetUtilization(nodes.nodes);
  const failedCount = (byState.failed ?? 0) + (byState.unavailable ?? 0);
  let alerts: DashboardAlertItem[] | null = null;
  if (targets.data && instances.data) {
    const out: DashboardAlertItem[] = [];
    for (const n of nodes.nodes) {
      if (n.status === "not_ready") {
        out.push({
          id: `nodeOffline:${n.target.id}:${n.id}`,
          kind: "nodeOffline",
          target: n.target.name,
          node: n.hostname || n.id,
        });
      }
    }
    for (const u of utilization) {
      const p = Math.max(u.cpu, u.memory);
      if (p > CAPACITY_ALERT) {
        out.push({
          id: `capacity:${u.target.id}`,
          kind: "capacity",
          target: u.target.name,
          percent: Math.round(p * 100),
        });
      }
    }
    if (failedCount > 0) {
      out.push({ id: "failedInstances", kind: "failedInstances", count: failedCount });
    }
    const deleting = byState.delete_pending ?? 0;
    if (deleting > 0) {
      out.push({ id: "pendingDeletion", kind: "pendingDeletion", count: deleting });
    }
    alerts = out;
  }
  const targetByName = new Map<string, (typeof items)[number]>();
  for (const item of items) {
    if (!targetByName.has(item.name)) targetByName.set(item.name, item);
  }
  const alertsError = targets.error ?? instances.error ?? null;
  const pendingActionItems = [
    {
      key: "egress",
      count: pending.egress,
      icon: NetworkIcon,
      to: "/t/$tenantSlug/config/egress",
      search: { tab: "requests", status: "pending" },
    },
    {
      key: "providerRequests",
      count: pending.providerRequests,
      icon: BotIcon,
      to: "/t/$tenantSlug/agents",
      search: { tab: "requests" },
    },
    {
      key: "customImages",
      count: pending.customImages,
      icon: ContainerIcon,
      to: "/t/$tenantSlug/config/custom-images",
      search: { approval: "pending" },
    },
  ] as const;
  const totalPending = pending.total;
  const pendingLoading = pending.isPending;
  const pendingError = pending.error;
  const capacity = utilization.map((u) => ({
    name: u.target.name,
    cpu: Math.round(u.cpu * 100),
    memory: Math.round(u.memory * 100),
  }));

  const instanceStateItems = buildInstanceStateItems(byState, instances.data?.total ?? 0);

  const capacityConfig = {
    cpu: { label: t("dashboard:capacity.cpu"), color: "var(--chart-1)" },
    memory: { label: t("dashboard:capacity.memory"), color: "var(--chart-2)" },
  } satisfies ChartConfig;

  const error = targets.error ?? nodes.error ?? instances.error ?? quota.error ?? null;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.dashboard")} />
      {error ? <ErrorAlert error={error} /> : null}
      <TenantSetupChecklist
        tenant={tenant}
        targets={targets.data?.items}
        instanceCount={instances.data?.total}
        instanceCountPending={instances.isPending}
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
          value={instances.data ? formatNumber(instances.data.total) : "—"}
          hint={instances.data?.total === 0 ? t("dashboard:stateBreakdown.empty") : ""}
          footer={
            !instances.isPending && instanceStateItems.length > 0 ? (
              <nav
                aria-label={t("dashboard:stateBreakdown.title")}
                className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-muted-foreground"
              >
                {instanceStateItems.map((s) =>
                  canInstances && s.key !== "other" ? (
                    <Link
                      key={s.key}
                      to="/t/$tenantSlug/instances"
                      params={{ tenantSlug: tenant }}
                      search={{
                        state: s.key === "failed" ? ["failed", "unavailable"] : [s.key],
                      }}
                      className="inline-flex items-center gap-1 transition-colors hover:text-foreground"
                    >
                      <span>{t(`dashboard:stateBreakdown.${s.key}`)}</span>
                      <span className="font-medium text-foreground tabular-nums">
                        {formatNumber(s.count)}
                      </span>
                    </Link>
                  ) : (
                    <span key={s.key} className="inline-flex items-center gap-1">
                      <span>{t(`dashboard:stateBreakdown.${s.key}`)}</span>
                      <span className="font-medium text-foreground tabular-nums">
                        {formatNumber(s.count)}
                      </span>
                    </span>
                  ),
                )}
              </nav>
            ) : undefined
          }
          bad={failedCount > 0}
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

      <DashboardTrendAndLlmSection
        tenant={tenant}
        tenantId={access?.tenant.id}
        canUsage={canUsage}
        controlledDays={controlledDays}
        onDaysChange={onDaysChange}
        aside={
          <div className="flex flex-col gap-6">
            {hasPendingScope ? (
              <Card>
                <CardHeader className="border-b">
                  <CardTitle>{t("dashboard:pendingActions.title")}</CardTitle>
                  {totalPending > 0 ? (
                    <CardAction>
                      <Badge
                        variant="secondary"
                        className="bg-warning/15 text-warning-foreground tabular-nums"
                      >
                        {t("dashboard:pendingActions.totalBadge", {
                          count: formatNumber(totalPending),
                        })}
                      </Badge>
                    </CardAction>
                  ) : null}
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
                        {pendingActionItems
                          .filter((item) => item.count > 0)
                          .map(({ key, count, icon: Icon, to, search }) => (
                            <li key={key} className="py-2 first:pt-0 last:pb-0">
                              <Link
                                to={to as never}
                                params={{ tenantSlug: tenant } as never}
                                search={search as never}
                                className="flex items-center justify-between gap-2 rounded-md text-xs transition-colors hover:text-foreground"
                              >
                                <span className="flex min-w-0 items-center gap-2 font-medium">
                                  <Icon className="size-4 shrink-0 text-warning-foreground" />
                                  <span className="truncate">
                                    {t(`dashboard:pendingActions.${key}`)}
                                  </span>
                                </span>
                                <span className="flex shrink-0 items-center gap-1 text-muted-foreground tabular-nums">
                                  <Badge variant="outline">
                                    {t("dashboard:pendingActions.count", {
                                      count: formatNumber(count),
                                    })}
                                  </Badge>
                                  <ChevronRightIcon className="size-3.5" />
                                </span>
                              </Link>
                            </li>
                          ))}
                      </ul>
                      {pendingError ? <ErrorAlert error={pendingError} /> : null}
                    </div>
                  )}
                </CardContent>
              </Card>
            ) : null}
            <DashboardAlertsCard
              tenant={tenant}
              alerts={alerts}
              alertsError={alertsError}
              targetByName={targetByName}
              onRetry={() => {
                void targets.refetch();
                void instances.refetch();
              }}
            />
          </div>
        }
      />

      <div className="grid gap-6 @3xl:grid-cols-2">
        <Card>
          <CardHeader className="border-b">
            <CardTitle>{t("dashboard:capacity.title")}</CardTitle>
          </CardHeader>
          <CardContent className="min-h-48">
            {nodes.isPending ? (
              <Skeleton className="h-48" />
            ) : capacity.length === 0 ? (
              <p className="text-xs text-muted-foreground">{t("dashboard:capacity.empty")}</p>
            ) : (
              <DashboardCapacityChartPanel
                data={capacity}
                config={capacityConfig}
                ariaLabel={t("dashboard:capacity.title")}
              />
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="border-b">
            <CardTitle>{t("dashboard:systemStatus.title")}</CardTitle>
          </CardHeader>
          <CardContent className="min-h-48">
            <SystemStatusList
              ariaLabel={t("dashboard:systemStatus.title")}
              items={systemStatus.data?.items ?? []}
              isPending={systemStatus.isPending}
              error={systemStatus.error}
              onRetry={() => void systemStatus.refetch()}
              skeletonCount={4}
              rowPaddingClassName="py-2.5"
              getLabel={(key) => t(`dashboard:systemStatus.items.${key}` as never)}
              getReadyCountLabel={(ready, total) =>
                t("dashboard:systemStatus.readyCount", { ready, total })
              }
            />
          </CardContent>
        </Card>
      </div>

      <DashboardFeeds tenant={tenant} />
    </div>
  );
}

type DashboardTrendAndLlmSectionProps = {
  tenant: string;
  tenantId?: string;
  canUsage: boolean;
  controlledDays?: TrendDays;
  onDaysChange?: (days: TrendDays) => void;
  aside: ReactNode;
};

function DashboardTrendAndLlmSection({
  tenant,
  tenantId,
  canUsage,
  controlledDays,
  onDaysChange,
  aside,
}: DashboardTrendAndLlmSectionProps) {
  const { t, i18n } = useTranslation(["dashboard"]);
  const [localDays, setLocalDays] = useState<TrendDays>(7);
  const days = controlledDays ?? localDays;
  const setDays = (next: TrendDays) => {
    setLocalDays(next);
    onDaysChange?.(next);
  };
  const { timeZone } = useTimeZoneFormats();
  const usage = useQuery(dashboardUsageQuery(tenant, timeZone, days));
  const llmRange = usagePresetRange(days === 7 ? "7d" : "30d", timeZone);
  const llmOverview = useQuery({
    ...llmUsageOverviewQuery(tenantId ?? tenant, {
      from: llmRange.from,
      to: llmRange.to,
      tz: timeZone,
    }),
    enabled: canUsage && Boolean(tenantId),
    retry: false,
  });

  const dailyItems = usage.data?.items ?? [];
  const today = dailyItems.at(-1);
  const { wakeRate, avgWakeSeconds } = summarizeWakeStats(dailyItems);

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

  return (
    <>
      <div className="grid gap-6 lg:grid-cols-3">
        <RunningHoursTrendCard
          title={t("dashboard:trend.title", { days })}
          rangeLabel={t("dashboard:trend.rangeLabel")}
          rangeItemLabel={(d) => t(`dashboard:trend.ranges.${d}`)}
          days={days}
          onDaysChange={setDays}
          todaySummary={
            today
              ? t("dashboard:trend.today", {
                  wakes: formatNumber(today.wake_count),
                  days,
                  average: avgWakeSeconds,
                  rate: wakeRate,
                })
              : undefined
          }
          hoursLabel={t("dashboard:trend.hours")}
          daily={dailyItems}
          language={i18n.language}
          isPending={usage.isPending}
          error={usage.error}
          onRetry={() => void usage.refetch()}
        />
        {aside}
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
    </>
  );
}

type DashboardAlertsCardProps = {
  tenant: string;
  alerts: readonly DashboardAlertItem[] | null;
  alertsError: unknown;
  targetByName: ReadonlyMap<string, { id: string }>;
  onRetry: () => void;
};

function DashboardAlertsCard({
  tenant,
  alerts,
  alertsError,
  targetByName,
  onRetry,
}: DashboardAlertsCardProps) {
  const { t } = useTranslation(["dashboard"]);
  const alertCount = alerts?.length ?? 0;
  const {
    range: alertsRange,
    ref: alertsRef,
    enabled: alertsVirtualized,
  } = useRowWindow<HTMLDivElement>(
    alertCount,
    ALERT_ROW_HEIGHT,
    ALERT_LIST_HEIGHT,
    ALERT_VIRTUAL_THRESHOLD,
  );
  const visibleAlerts = alerts
    ? alertsVirtualized
      ? alerts.slice(alertsRange.startIndex, alertsRange.endIndex)
      : alerts
    : [];

  return (
    <Card className="flex-1">
      <CardHeader className="border-b">
        <CardTitle>{t("dashboard:alerts.title")}</CardTitle>
        {alertCount > ALERT_VIRTUAL_THRESHOLD ? (
          <CardAction>
            <Badge
              variant="secondary"
              className="bg-warning/15 text-warning-foreground tabular-nums"
            >
              {formatNumber(alertCount)}
            </Badge>
          </CardAction>
        ) : null}
      </CardHeader>
      <CardContent className="min-h-24">
        {alertsError && alerts === null ? (
          <ErrorAlert error={alertsError} onRetry={onRetry} />
        ) : alerts === null ? (
          <Skeleton className="h-24" />
        ) : alerts.length === 0 ? (
          <p className="flex items-center gap-2 text-xs text-muted-foreground">
            <CircleCheckIcon className="size-4 text-success-foreground" />
            {t("dashboard:alerts.none")}
          </p>
        ) : (
          <div
            ref={alertsRef}
            className={alertsVirtualized ? "max-h-60 overflow-y-auto" : undefined}
          >
            <ul
              className={alertsVirtualized ? "flex flex-col" : "flex flex-col gap-2"}
              aria-label={t("dashboard:alerts.title")}
              style={
                alertsVirtualized
                  ? {
                      paddingTop: alertsRange.topSpacer,
                      paddingBottom: alertsRange.bottomSpacer,
                    }
                  : undefined
              }
            >
              {visibleAlerts.map((a, offset) => {
                const text = t(`dashboard:alerts.${a.kind}`, { ...a });
                const linkClass = cn(
                  "min-w-0 flex-1 hover:underline",
                  alertsVirtualized && "truncate",
                );
                const targetMatch =
                  a.kind === "nodeOffline" || a.kind === "capacity"
                    ? targetByName.get(a.target)
                    : undefined;
                const content =
                  a.kind === "nodeOffline" ? (
                    targetMatch ? (
                      <Link
                        to="/t/$tenantSlug/targets/$targetId"
                        params={{ tenantSlug: tenant, targetId: targetMatch.id }}
                        title={text}
                        className={linkClass}
                      >
                        {text}
                      </Link>
                    ) : (
                      <Link
                        to="/t/$tenantSlug/nodes"
                        params={{ tenantSlug: tenant }}
                        title={text}
                        className={linkClass}
                      >
                        {text}
                      </Link>
                    )
                  ) : a.kind === "capacity" ? (
                    targetMatch ? (
                      <Link
                        to="/t/$tenantSlug/targets/$targetId"
                        params={{ tenantSlug: tenant, targetId: targetMatch.id }}
                        title={text}
                        className={linkClass}
                      >
                        {text}
                      </Link>
                    ) : (
                      <Link
                        to="/t/$tenantSlug/targets"
                        params={{ tenantSlug: tenant }}
                        title={text}
                        className={linkClass}
                      >
                        {text}
                      </Link>
                    )
                  ) : a.kind === "failedInstances" ? (
                    <Link
                      to="/t/$tenantSlug/instances"
                      params={{ tenantSlug: tenant }}
                      search={{ state: ["failed", "unavailable"] }}
                      title={text}
                      className={linkClass}
                    >
                      {text}
                    </Link>
                  ) : (
                    <Link
                      to="/t/$tenantSlug/instances"
                      params={{ tenantSlug: tenant }}
                      search={{ state: ["delete_pending"] }}
                      title={text}
                      className={linkClass}
                    >
                      {text}
                    </Link>
                  );
                return (
                  <li
                    key={a.id}
                    aria-posinset={
                      alertsVirtualized ? alertsRange.startIndex + offset + 1 : undefined
                    }
                    aria-setsize={alertsVirtualized ? alertCount : undefined}
                    className={
                      alertsVirtualized
                        ? "flex h-7 items-center gap-2 text-xs leading-7"
                        : "flex items-start gap-2 text-xs"
                    }
                  >
                    <CircleAlertIcon
                      className={cn(
                        "size-4 shrink-0 text-warning-foreground",
                        !alertsVirtualized && "mt-0.5",
                      )}
                    />
                    {content}
                  </li>
                );
              })}
            </ul>
          </div>
        )}
      </CardContent>
    </Card>
  );
}

type DashboardCapacityChartPanelProps = DashboardCapacityChartProps & {
  load?: LazyPanelLoader<DashboardCapacityChartProps>;
};

export function DashboardCapacityChartPanel({
  data,
  config,
  ariaLabel,
  load = loadDashboardCapacityChart,
}: DashboardCapacityChartPanelProps) {
  const [reconnectGeneration, setReconnectGeneration] = useState(0);
  const trackedLoad = trackCapacityChartLoader(load);

  useEffect(() => {
    const onOnline = () => {
      if (failedChartLoaders.get(trackedLoad)) {
        failedChartLoaders.set(trackedLoad, false);
        setReconnectGeneration((g) => g + 1);
      }
    };
    window.addEventListener("online", onOnline);
    return () => window.removeEventListener("online", onOnline);
  }, [trackedLoad]);

  return (
    <LazyPanelBoundary
      key={reconnectGeneration}
      load={trackedLoad}
      componentProps={{ data, config, ariaLabel }}
      fallback={<Skeleton className="h-48 w-full" />}
    />
  );
}

function Metric({ to, tenant, ...props }: MetricProps) {
  return (
    <OverviewMetric
      {...props}
      stackedOnNarrow
      renderLink={
        to && tenant
          ? (body, cls) => (
              <Link to={to} params={{ tenantSlug: tenant }} className={cls}>
                {body}
              </Link>
            )
          : undefined
      }
    />
  );
}
