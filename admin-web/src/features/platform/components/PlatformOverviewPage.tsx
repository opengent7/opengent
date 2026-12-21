import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  BoxIcon,
  Building2Icon,
  CircleAlertIcon,
  CircleCheckIcon,
  GaugeIcon,
  type AppIcon,
  PackageIcon,
  UsersIcon,
} from "~/components/icons";
import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";
import { Bar, BarChart, CartesianGrid, Cell, Pie, PieChart, XAxis, YAxis } from "recharts";

import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
} from "~/components/ui/chart";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  agentsQuery,
  platformOverviewQuery,
  type PlatformTrendDays,
  runtimesQuery,
  suspendedTenantsQuery,
  systemSettingsQuery,
} from "~/features/platform/api";
import { PlatformOverviewFeeds } from "~/features/platform/components/PlatformOverviewFeeds";
import { PlatformSetupChecklist } from "~/features/platform/components/PlatformSetupChecklist";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes, formatNumber } from "~/lib/format";
import { cn } from "~/lib/utils";

type Runtime = components["schemas"]["RuntimeVersion"];
type Agent = components["schemas"]["AgentDefinition"];
type PlatformMetricRoute = "/platform/tenants" | "/platform/projects" | "/platform/runtimes";

type MetricProps = {
  icon: AppIcon;
  label: string;
  value: string;
  hint: ReactNode;
  loading: boolean;
  bad?: boolean;
  to?: PlatformMetricRoute;
  className?: string;
};

const TREND_DAYS: readonly PlatformTrendDays[] = [7, 30];

export function PlatformOverviewPage() {
  const { t, i18n } = useTranslation(["platform", "nav"]);
  const [days, setDays] = useState<PlatformTrendDays>(7);
  const { timeZone } = useTimeZoneFormats();

  const overview = useQuery(platformOverviewQuery(timeZone, days));
  const suspendedTenants = useQuery(suspendedTenantsQuery());
  const runtimes = useQuery(runtimesQuery());
  const agents = useQuery(agentsQuery());
  const systemSettings = useQuery(systemSettingsQuery());

  const counts = overview.data?.counts;
  const instStats = overview.data?.instances;
  const targetStats = overview.data?.targets;
  const imageBuilds = overview.data?.image_builds;
  const systemStatus = overview.data?.system_status;
  const topTenants = overview.data?.top_tenants ?? [];

  const rts = (runtimes.data?.items ?? []) as Runtime[];
  const agentItems = (agents.data?.items ?? []) as Agent[];
  const def = rts.find((r) => r.is_default);
  const blockedRuntimes = rts.filter((r) => r.status === "blocked").length;

  const byState = instStats?.by_state ?? {};
  const stateCount = (state: string) => byState[state] ?? 0;
  const runningCount = stateCount("running");
  const hibernatedCount = stateCount("hibernated");
  const stoppedCount = stateCount("stopped");
  const failedCount = stateCount("failed") + stateCount("unavailable");
  const otherCount = Math.max(
    0,
    (instStats?.total ?? 0) - runningCount - hibernatedCount - stoppedCount - failedCount,
  );

  const totalTargets =
    (targetStats?.tenant_targets_total ?? 0) + (targetStats?.pool_targets_total ?? 0);
  const readyTargets =
    (targetStats?.tenant_targets_ready ?? 0) + (targetStats?.pool_targets_ready ?? 0);
  const abnormalTargets = Math.max(0, totalTargets - readyTargets);

  const dailyItems = overview.data?.daily ?? [];
  const today = dailyItems.at(-1);
  const wakeStats = dailyItems.reduce(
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

  const trend = dailyItems.map((d) => ({
    day: new Intl.DateTimeFormat(i18n.language, { month: "numeric", day: "numeric" }).format(
      new Date(`${d.date}T00:00:00`),
    ),
    hours: Math.round((d.instance_running_seconds / 3600) * 10) / 10,
  }));

  const stateSlices = [
    { key: "running", count: runningCount, fill: "var(--chart-2)" },
    { key: "hibernated", count: hibernatedCount, fill: "var(--chart-1)" },
    { key: "stopped", count: stoppedCount, fill: "var(--chart-3)" },
    { key: "failed", count: failedCount, fill: "var(--chart-5)" },
    { key: "other", count: otherCount, fill: "var(--chart-4)" },
  ].filter((s) => s.count > 0);

  const trendConfig = {
    hours: { label: t("platform:overview.trend.hours"), color: "var(--chart-1)" },
  } satisfies ChartConfig;
  const stateConfig = {
    running: { label: t("platform:overview.stateBreakdown.running"), color: "var(--chart-2)" },
    hibernated: {
      label: t("platform:overview.stateBreakdown.hibernated"),
      color: "var(--chart-1)",
    },
    stopped: { label: t("platform:overview.stateBreakdown.stopped"), color: "var(--chart-3)" },
    failed: { label: t("platform:overview.stateBreakdown.failed"), color: "var(--chart-5)" },
    other: { label: t("platform:overview.stateBreakdown.other"), color: "var(--chart-4)" },
  } satisfies ChartConfig;

  const suspendedList = suspendedTenants.data?.items ?? [];
  const suspendedTotal = counts?.tenants_suspended ?? suspendedTenants.data?.total ?? 0;
  const alertsError = overview.error ?? runtimes.error ?? suspendedTenants.error ?? null;
  const alertsReady = Boolean(overview.data && runtimes.data && suspendedTenants.data);
  const abnormalPoolTargets = Math.max(
    0,
    (targetStats?.pool_targets_total ?? 0) - (targetStats?.pool_targets_ready ?? 0),
  );
  type PlatformAlertItem = {
    key: string;
    label: string;
    link?:
      | { to: "/platform/runtimes" }
      | { to: "/platform/tenants"; search?: { status?: "suspended" } }
      | { to: "/platform/signup-requests" }
      | { to: "/platform/pool" }
      | { to: "/platform/image-build"; search: { tab: "queue"; status?: "failed" } };
  };
  const alerts: PlatformAlertItem[] = [];
  if (alertsReady) {
    if (!def) {
      alerts.push({
        key: "no-default-runtime",
        label: t("platform:overview.noDefaultRuntime"),
        link: { to: "/platform/runtimes" },
      });
    }
    if (blockedRuntimes > 0) {
      alerts.push({
        key: "blocked-runtimes",
        label: t("platform:overview.blockedRuntimes", { count: blockedRuntimes }),
        link: { to: "/platform/runtimes" },
      });
    }
    for (const x of suspendedList) {
      alerts.push({
        key: `suspended-${x.id}`,
        label: t("platform:overview.suspended", { name: x.name }),
        link: { to: "/platform/tenants", search: { status: "suspended" } },
      });
    }
    const moreSuspended = suspendedTotal - suspendedList.length;
    if (moreSuspended > 0) {
      alerts.push({
        key: "more-suspended",
        label: t("platform:overview.moreSuspended", { count: moreSuspended }),
        link: { to: "/platform/tenants", search: { status: "suspended" } },
      });
    }
    if ((counts?.signup_requests_pending ?? 0) > 0) {
      alerts.push({
        key: "pending-signups",
        label: t("platform:overview.pendingSignups", {
          count: counts?.signup_requests_pending ?? 0,
        }),
        link: { to: "/platform/signup-requests" },
      });
    }
    if (systemStatus?.status === "degraded") {
      alerts.push({
        key: "degraded-components",
        label: t("platform:overview.degradedComponents"),
      });
    }
    if (abnormalTargets > 0) {
      alerts.push({
        key: "abnormal-targets",
        label: t("platform:overview.abnormalTargets", { count: abnormalTargets }),
        link: abnormalPoolTargets > 0 ? { to: "/platform/pool" } : undefined,
      });
    }
    if (failedCount > 0) {
      alerts.push({
        key: "failed-instances",
        label: t("platform:overview.failedInstances", { count: failedCount }),
      });
    }
    if ((imageBuilds?.failed_24h ?? 0) > 0) {
      alerts.push({
        key: "failed-image-builds",
        label: t("platform:overview.failedImageBuilds", { count: imageBuilds?.failed_24h ?? 0 }),
        link: { to: "/platform/image-build", search: { tab: "queue", status: "failed" } },
      });
    }
  }

  const error = overview.error ?? suspendedTenants.error ?? runtimes.error ?? agents.error ?? null;
  const retryAll = () => {
    void overview.refetch();
    void suspendedTenants.refetch();
    void runtimes.refetch();
    void agents.refetch();
  };

  return (
    <div className="flex flex-col gap-5">
      <PageHeader title={t("nav:items.overview")} />
      {error ? <ErrorAlert error={error} onRetry={retryAll} /> : null}
      <PlatformSetupChecklist runtimes={runtimes.data?.items} settings={systemSettings.data} />

      <div className="grid gap-px overflow-hidden rounded-xl bg-border ring-1 ring-border sm:grid-cols-2 @5xl:grid-cols-5">
        <Metric
          icon={Building2Icon}
          label={t("platform:overview.tenants")}
          loading={overview.isPending}
          value={formatNumber(counts?.tenants_total ?? 0)}
          hint={t("platform:overview.tenantsHint", {
            active: counts?.tenants_active ?? 0,
            suspended: counts?.tenants_suspended ?? 0,
          })}
          bad={(counts?.tenants_suspended ?? 0) > 0}
          to="/platform/tenants"
        />
        <Metric
          icon={UsersIcon}
          label={t("platform:overview.projectsAndUsers")}
          loading={overview.isPending}
          value={formatNumber(counts?.projects_total ?? 0)}
          hint={t("platform:overview.projectsAndUsersHint", {
            activeProjects: formatNumber(counts?.projects_active ?? 0),
            activeUsers: formatNumber(counts?.users_active ?? 0),
            totalUsers: formatNumber(counts?.users_total ?? 0),
          })}
          to="/platform/projects"
        />
        <Metric
          icon={BoxIcon}
          label={t("platform:overview.instances")}
          loading={overview.isPending}
          value={formatNumber(instStats?.total ?? 0)}
          hint={t("platform:overview.instancesBreakdown", {
            running: runningCount,
            hibernated: hibernatedCount,
            stopped: stoppedCount,
          })}
          bad={failedCount > 0}
        />
        <Metric
          icon={GaugeIcon}
          label={t("platform:overview.resources")}
          loading={overview.isPending}
          value={`${formatNumber((instStats?.running_cpu_millis ?? 0) / 1000)} vCPU`}
          hint={t("platform:overview.resourcesHint", {
            memory: formatBytes(instStats?.running_memory_bytes ?? 0),
            readyTargets: formatNumber(readyTargets),
            totalTargets: formatNumber(totalTargets),
          })}
          bad={abnormalTargets > 0}
        />
        <Metric
          icon={PackageIcon}
          label={t("platform:overview.defaultRuntime")}
          loading={runtimes.isPending || agents.isPending}
          value={def?.version ?? "—"}
          hint={
            blockedRuntimes > 0
              ? t("platform:overview.runtimesBlockedHint", {
                  count: formatNumber(rts.length),
                  blocked: formatNumber(blockedRuntimes),
                  agents: formatNumber(agentItems.length),
                })
              : t("platform:overview.runtimesHint", {
                  count: rts.length,
                  agents: formatNumber(agentItems.length),
                })
          }
          bad={!def || blockedRuntimes > 0}
          to="/platform/runtimes"
          className="sm:col-span-2 @5xl:col-span-1"
        />
      </div>

      <div className="grid gap-5 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader className="border-b">
            <CardTitle>{t("platform:overview.trend.title", { days })}</CardTitle>
            <CardAction>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("platform:overview.trend.rangeLabel")}
                value={[String(days)]}
                onValueChange={(v) => {
                  const next = Number(v[0]);
                  if (next === 7 || next === 30) setDays(next);
                }}
              >
                {TREND_DAYS.map((d) => (
                  <ToggleGroupItem key={d} value={String(d)}>
                    {t(`platform:overview.trend.ranges.${d}`)}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            </CardAction>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <div className="flex min-h-5 items-center text-xs text-muted-foreground tabular-nums">
              {overview.isPending ? (
                <Skeleton className="h-4 w-64" />
              ) : today ? (
                <span>
                  {t("platform:overview.trend.today", {
                    wakes: formatNumber(today.wake_count),
                    days,
                    average: avgWakeSeconds,
                    rate: wakeRate,
                  })}
                </span>
              ) : null}
            </div>
            {overview.isPending ? (
              <Skeleton className="h-56 w-full" />
            ) : overview.isError ? (
              <div className="flex min-h-56 items-center">
                <ErrorAlert error={overview.error} onRetry={() => void overview.refetch()} />
              </div>
            ) : (
              <ChartContainer
                config={trendConfig}
                className="h-56 w-full"
                role="img"
                aria-label={t("platform:overview.trend.title", { days })}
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

        <Card>
          <CardHeader className="border-b">
            <CardTitle>{t("platform:overview.alerts")}</CardTitle>
          </CardHeader>
          <CardContent>
            {alertsError ? (
              <ErrorAlert error={alertsError} onRetry={retryAll} />
            ) : !alertsReady ? (
              <Skeleton className="h-40" />
            ) : alerts.length === 0 ? (
              <p className="flex items-center gap-2 text-xs text-muted-foreground">
                <CircleCheckIcon className="size-4 text-success-foreground" />
                {t("platform:overview.allGood")}
              </p>
            ) : (
              <ul className="flex flex-col gap-2" aria-label={t("platform:overview.alerts")}>
                {alerts.map((a) => (
                  <li key={a.key} className="flex items-start gap-2 text-xs">
                    <CircleAlertIcon className="mt-0.5 size-4 shrink-0 text-warning-foreground" />
                    {a.link ? (
                      <Link {...a.link} className="hover:underline">
                        {a.label}
                      </Link>
                    ) : (
                      <span>{a.label}</span>
                    )}
                  </li>
                ))}
              </ul>
            )}
          </CardContent>
        </Card>
      </div>

      <div className="grid gap-5 @3xl:grid-cols-2 @5xl:grid-cols-3">
        <Card>
          <CardHeader className="border-b">
            <CardTitle>{t("platform:overview.stateBreakdown.title")}</CardTitle>
          </CardHeader>
          <CardContent>
            {overview.isPending ? (
              <Skeleton className="h-48" />
            ) : overview.isError ? (
              <ErrorAlert error={overview.error} onRetry={() => void overview.refetch()} />
            ) : stateSlices.length === 0 ? (
              <p className="text-xs text-muted-foreground">
                {t("platform:overview.stateBreakdown.empty")}
              </p>
            ) : (
              <div className="flex flex-col items-center gap-4 sm:flex-row">
                <ChartContainer
                  config={stateConfig}
                  className="h-36 w-36 shrink-0"
                  role="img"
                  aria-label={t("platform:overview.stateBreakdown.title")}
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
                  {stateSlices.map((s) => (
                    <li key={s.key} className="flex items-center justify-between gap-2">
                      <span className="flex min-w-0 items-center gap-2">
                        <span
                          className="size-2.5 shrink-0 rounded-xs"
                          style={{ backgroundColor: s.fill }}
                        />
                        <span className="truncate text-muted-foreground">
                          {t(`platform:overview.stateBreakdown.${s.key}` as never)}
                        </span>
                      </span>
                      <span className="font-medium tabular-nums">{formatNumber(s.count)}</span>
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="border-b">
            <CardTitle>{t("platform:overview.topTenants.title")}</CardTitle>
            <CardAction>
              <Link
                to="/platform/tenants"
                className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
              >
                {t("platform:overview.topTenants.viewAll")}
              </Link>
            </CardAction>
          </CardHeader>
          <CardContent>
            {overview.isPending ? (
              <div className="flex flex-col gap-3">
                {Array.from({ length: 4 }, (_, i) => (
                  <Skeleton key={i} className="h-9" />
                ))}
              </div>
            ) : overview.isError ? (
              <ErrorAlert error={overview.error} onRetry={() => void overview.refetch()} />
            ) : topTenants.length === 0 ? (
              <p className="text-xs text-muted-foreground">
                {t("platform:overview.topTenants.empty")}
              </p>
            ) : (
              <ul
                className="flex flex-col divide-y text-sm"
                aria-label={t("platform:overview.topTenants.title")}
              >
                {topTenants.map((item) => (
                  <li
                    key={item.id}
                    className="flex items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                  >
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <div className="flex items-center gap-2">
                        <Link
                          to="/t/$tenantSlug"
                          params={{ tenantSlug: item.slug }}
                          className="truncate font-medium hover:underline"
                        >
                          {item.name}
                        </Link>
                        <span className="truncate font-mono text-xs text-muted-foreground">
                          {item.slug}
                        </span>
                      </div>
                      <span className="truncate text-xs text-muted-foreground tabular-nums">
                        {t("platform:overview.topTenants.summary", {
                          projects: formatNumber(item.projects_count),
                          running: formatNumber(item.running_instances),
                          total: formatNumber(item.instances_total),
                        })}
                        {" / "}
                        {t("platform:overview.topTenants.compute", {
                          cpu: formatNumber(item.running_cpu_millis / 1000),
                          memory: formatBytes(item.running_memory_bytes),
                        })}
                      </span>
                    </div>
                    <StatusBadge kind="tenant" status={item.status} />
                  </li>
                ))}
              </ul>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="border-b">
            <CardTitle>{t("platform:overview.systemStatus.title")}</CardTitle>
            {systemStatus ? (
              <CardAction>
                <StatusBadge kind="systemComponent" status={systemStatus.status} />
              </CardAction>
            ) : null}
          </CardHeader>
          <CardContent>
            {overview.isPending ? (
              <div className="flex flex-col gap-3">
                {Array.from({ length: 5 }, (_, i) => (
                  <Skeleton key={i} className="h-7" />
                ))}
              </div>
            ) : overview.isError ? (
              <ErrorAlert error={overview.error} onRetry={() => void overview.refetch()} />
            ) : (
              <ul
                className="flex flex-col divide-y text-sm"
                aria-label={t("platform:overview.systemStatus.title")}
              >
                {(systemStatus?.items ?? []).map((item) => (
                  <li
                    key={item.key}
                    className="flex items-center justify-between gap-3 py-2 first:pt-0 last:pb-0"
                  >
                    <div className="flex min-w-0 flex-col">
                      <span className="truncate font-medium">
                        {t(`platform:overview.systemStatus.items.${item.key}`)}
                      </span>
                      {item.ready_count !== undefined && item.total_count !== undefined ? (
                        <span className="text-xs text-muted-foreground tabular-nums">
                          {t("platform:overview.systemStatus.readyCount", {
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

      <PlatformOverviewFeeds
        runtimes={rts}
        runtimesPending={runtimes.isPending}
        runtimesError={runtimes.error}
        agents={agentItems}
        agentsPending={agents.isPending}
        agentsError={agents.error}
        imageBuilds={imageBuilds}
        overviewPending={overview.isPending}
      />
    </div>
  );
}

function Metric({ icon: Icon, label, value, hint, loading, bad, to, className }: MetricProps) {
  const body = (
    <div
      className={cn(
        "flex h-full flex-col justify-between gap-4 bg-card p-4 @5xl:p-5",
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
        <div className="flex items-end justify-between gap-3">
          <Skeleton className="h-7 w-20" />
          <Skeleton className="h-5 w-24" />
        </div>
      ) : (
        <div className="flex items-end justify-between gap-3">
          <span className="truncate text-xl font-medium tracking-tight tabular-nums">{value}</span>
          <span
            title={typeof hint === "string" ? hint : undefined}
            className={cn(
              "min-h-5 truncate text-right text-xs text-muted-foreground",
              bad && "text-warning-foreground",
            )}
          >
            {hint}
          </span>
        </div>
      )}
    </div>
  );
  return to ? (
    <Link to={to} className={cn("group/metric relative h-full bg-card outline-none", className)}>
      {body}
    </Link>
  ) : (
    <div className={cn("h-full bg-card", className)}>{body}</div>
  );
}
