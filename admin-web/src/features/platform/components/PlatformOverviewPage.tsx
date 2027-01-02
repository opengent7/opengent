import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  BoxIcon,
  Building2Icon,
  CircleAlertIcon,
  CircleCheckIcon,
  GaugeIcon,
  PackageIcon,
  UsersIcon,
} from "~/components/icons";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { runtimeCatalogQuery } from "~/api/runtimes";
import { ErrorAlert } from "~/components/ErrorAlert";
import {
  buildInstanceStateItems,
  OverviewMetric,
  type OverviewMetricProps,
  RunningHoursTrendCard,
  summarizeWakeStats,
  SystemStatusList,
} from "~/components/OverviewPrimitives";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import {
  agentsQuery,
  platformKeys,
  platformOverviewQuery,
  type PlatformTrendDays,
  suspendedTenantsQuery,
  systemSettingsQuery,
} from "~/features/platform/api";
import { PlatformOverviewFeeds } from "~/features/platform/components/PlatformOverviewFeeds";
import { PlatformSetupChecklist } from "~/features/platform/components/PlatformSetupChecklist";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes, formatNumber } from "~/lib/format";

type Runtime = components["schemas"]["RuntimeVersion"];
type Agent = components["schemas"]["AgentDefinition"];
type PlatformMetricRoute = "/platform/tenants" | "/platform/projects" | "/platform/runtimes";

type MetricProps = Omit<OverviewMetricProps, "renderLink" | "stackedOnNarrow"> & {
  to?: PlatformMetricRoute;
};

type PlatformOverviewPageProps = {
  days?: PlatformTrendDays;
  onDaysChange?: (days: PlatformTrendDays) => void;
};

export function PlatformOverviewPage({
  days: controlledDays,
  onDaysChange,
}: PlatformOverviewPageProps = {}) {
  const { t, i18n } = useTranslation(["platform", "nav"]);
  const [localDays, setLocalDays] = useState<PlatformTrendDays>(7);
  const days = controlledDays ?? localDays;
  const setDays = (next: PlatformTrendDays) => {
    setLocalDays(next);
    onDaysChange?.(next);
  };
  const { timeZone } = useTimeZoneFormats();

  const queryClient = useQueryClient();
  const overview = useQuery(platformOverviewQuery(timeZone, days));
  const hasOverviewData = Boolean(overview.data);
  const hasSuspendedTenants = (overview.data?.counts.tenants_suspended ?? 0) > 0;
  const suspendedTenants = useQuery({
    ...suspendedTenantsQuery(),
    enabled: hasSuspendedTenants,
  });

  useEffect(() => {
    if (hasOverviewData && !hasSuspendedTenants) {
      queryClient.removeQueries({ queryKey: platformKeys.suspendedTenants(), exact: true });
    }
  }, [hasOverviewData, hasSuspendedTenants, queryClient]);
  const runtimes = useQuery(runtimeCatalogQuery());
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
  const failedCount = (byState.failed ?? 0) + (byState.unavailable ?? 0);
  const instancesTotal = instStats?.total ?? 0;
  const instanceStateItems = buildInstanceStateItems(byState, instancesTotal);

  const totalTargets =
    (targetStats?.tenant_targets_total ?? 0) + (targetStats?.pool_targets_total ?? 0);
  const readyTargets =
    (targetStats?.tenant_targets_ready ?? 0) + (targetStats?.pool_targets_ready ?? 0);
  const abnormalTargets = Math.max(0, totalTargets - readyTargets);

  const dailyItems = overview.data?.daily ?? [];
  const today = dailyItems.at(-1);
  const { wakeRate, avgWakeSeconds } = summarizeWakeStats(dailyItems);

  const suspendedList = hasSuspendedTenants ? (suspendedTenants.data?.items ?? []) : [];
  const suspendedTotal = hasSuspendedTenants
    ? (counts?.tenants_suspended ?? suspendedTenants.data?.total ?? 0)
    : 0;
  const suspendedError = hasSuspendedTenants ? suspendedTenants.error : null;
  const alertsError = overview.error ?? runtimes.error ?? suspendedError ?? null;
  const alertsReady = Boolean(
    overview.data && runtimes.data && (!hasSuspendedTenants || suspendedTenants.data),
  );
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

  const error = overview.error ?? suspendedError ?? runtimes.error ?? agents.error ?? null;
  const retryAll = () => {
    void overview.refetch();
    if (hasSuspendedTenants) {
      void suspendedTenants.refetch();
    }
    void runtimes.refetch();
    void agents.refetch();
  };

  return (
    <div className="flex flex-col gap-6">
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
          bad={hasSuspendedTenants}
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
          value={instStats ? formatNumber(instStats.total) : "—"}
          hint={instStats?.total === 0 ? t("platform:overview.stateBreakdown.empty") : ""}
          footer={
            !overview.isPending && instanceStateItems.length > 0 ? (
              <div
                aria-label={t("platform:overview.stateBreakdown.title")}
                className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-muted-foreground"
              >
                {instanceStateItems.map((s) => (
                  <span key={s.key} className="inline-flex items-center gap-1">
                    <span>{t(`platform:overview.stateBreakdown.${s.key}`)}</span>
                    <span className="font-medium text-foreground tabular-nums">
                      {formatNumber(s.count)}
                    </span>
                  </span>
                ))}
              </div>
            ) : undefined
          }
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

      <div className="grid gap-6 lg:grid-cols-3">
        <RunningHoursTrendCard
          title={t("platform:overview.trend.title", { days })}
          rangeLabel={t("platform:overview.trend.rangeLabel")}
          rangeItemLabel={(d) => t(`platform:overview.trend.ranges.${d}`)}
          days={days}
          onDaysChange={setDays}
          todaySummary={
            today
              ? t("platform:overview.trend.today", {
                  wakes: formatNumber(today.wake_count),
                  days,
                  average: avgWakeSeconds,
                  rate: wakeRate,
                })
              : undefined
          }
          hoursLabel={t("platform:overview.trend.hours")}
          daily={dailyItems}
          language={i18n.language}
          isPending={overview.isPending}
          error={overview.error}
          onRetry={() => void overview.refetch()}
        />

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

      <div className="grid gap-6 @3xl:grid-cols-2">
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
            <SystemStatusList
              ariaLabel={t("platform:overview.systemStatus.title")}
              items={systemStatus?.items ?? []}
              isPending={overview.isPending}
              error={overview.error}
              onRetry={() => void overview.refetch()}
              skeletonCount={5}
              rowPaddingClassName="py-2"
              getLabel={(key) => t(`platform:overview.systemStatus.items.${key}` as never)}
              getReadyCountLabel={(ready, total) =>
                t("platform:overview.systemStatus.readyCount", { ready, total })
              }
            />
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

function Metric({ to, ...props }: MetricProps) {
  return (
    <OverviewMetric
      {...props}
      renderLink={
        to
          ? (body, cls) => (
              <Link to={to} className={cls}>
                {body}
              </Link>
            )
          : undefined
      }
    />
  );
}
