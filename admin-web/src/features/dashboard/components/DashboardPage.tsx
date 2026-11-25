import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, CircleCheckIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
} from "~/components/ui/chart";
import { Skeleton } from "~/components/ui/skeleton";
import { egressPendingCountQuery, tenantQuotaQuery } from "~/features/config/api";
import { dashboardInstanceStatsQuery, dashboardUsageQuery } from "~/features/dashboard/api";
import { dashboardAlerts, targetUtilization } from "~/features/dashboard/alerts";
import { targetsQuery, useAllNodes } from "~/features/machines/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatBytes, formatNumber } from "~/lib/format";
import { cn } from "~/lib/utils";

type DashboardPageProps = { tenant: string };
type MetricProps = {
  label: string;
  value: string;
  hint: ReactNode;
  loading: boolean;
  bad?: boolean;
  to?: "/t/$tenantSlug/targets" | "/t/$tenantSlug/nodes" | "/t/$tenantSlug/instances";
  tenant?: string;
};

/** 概览（需求文档 §10.2.1）：指标卡、近 7 天运行趋势、各机器容量、告警。 */
export function DashboardPage({ tenant }: DashboardPageProps) {
  const { t, i18n } = useTranslation(["dashboard", "nav"]);
  const targets = useQuery(targetsQuery(tenant));
  const nodes = useAllNodes(tenant, targets.data?.items);
  const instances = useQuery(dashboardInstanceStatsQuery(tenant));
  const quota = useQuery(tenantQuotaQuery(tenant));
  const { timeZone } = useTimeZoneFormats();
  const usage = useQuery(dashboardUsageQuery(tenant, timeZone));
  const egress = useQuery(egressPendingCountQuery(tenant));

  const byState = instances.data?.by_state ?? {};
  const count = (state: string) => byState[state] ?? 0;
  const items = targets.data?.items ?? [];
  const ready = items.filter((x) => x.status === "ready").length;
  const nodesReady = nodes.nodes.filter((n) => n.status === "ready").length;
  const today = usage.data?.items.at(-1);
  const wakeDuration = (usage.data?.items ?? []).reduce(
    (sum, day) => ({
      total: sum.total + day.wake_duration_ms,
      count: sum.count + day.wake_duration_count,
    }),
    { total: 0, count: 0 },
  );
  const alerts =
    targets.data && instances.data ? dashboardAlerts(nodes.nodes, byState, egress.data ?? 0) : null;
  const trend = (usage.data?.items ?? []).map((d) => ({
    day: new Intl.DateTimeFormat(i18n.language, { month: "numeric", day: "numeric" }).format(
      new Date(`${d.date}T00:00:00`),
    ),
    hours: Math.round((d.instance_running_seconds / 3600) * 10) / 10,
  }));
  const capacity = targetUtilization(nodes.nodes).map((u) => ({
    name: u.target.name,
    cpu: Math.round(u.cpu * 100),
    memory: Math.round(u.memory * 100),
  }));
  const trendConfig = {
    hours: { label: t("dashboard:trend.hours"), color: "var(--chart-1)" },
  } satisfies ChartConfig;
  const capacityConfig = {
    cpu: { label: t("dashboard:capacity.cpu"), color: "var(--chart-1)" },
    memory: { label: t("dashboard:capacity.memory"), color: "var(--chart-2)" },
  } satisfies ChartConfig;
  const error =
    targets.error ?? nodes.error ?? instances.error ?? quota.error ?? egress.error ?? null;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.dashboard")} description={t("nav:descriptions.dashboard")} />
      {error ? <ErrorAlert error={error} /> : null}
      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <Metric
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
          label={t("dashboard:metrics.nodes")}
          loading={nodes.isPending}
          value={`${nodesReady} / ${nodes.nodes.length}`}
          hint={t("dashboard:metrics.nodesReady")}
          bad={nodesReady < nodes.nodes.length}
          to="/t/$tenantSlug/nodes"
          tenant={tenant}
        />
        <Metric
          label={t("dashboard:metrics.instances")}
          loading={instances.isPending}
          value={formatNumber(instances.data?.total ?? 0)}
          hint={t("dashboard:metrics.instancesBreakdown", {
            running: count("running"),
            hibernated: count("hibernated"),
            stopped: count("stopped"),
          })}
          to="/t/$tenantSlug/instances"
          tenant={tenant}
        />
        <Metric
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
        />
      </div>
      <div className="grid gap-4 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader>
            <CardTitle>{t("dashboard:trend.title")}</CardTitle>
            <CardDescription>
              {today
                ? t("dashboard:trend.today", {
                    wakes: formatNumber(today.wake_count),
                    average:
                      wakeDuration.count > 0
                        ? formatNumber(Math.round(wakeDuration.total / wakeDuration.count) / 1000)
                        : "—",
                  })
                : t("dashboard:trend.description")}
            </CardDescription>
          </CardHeader>
          <CardContent>
            {usage.isPending ? (
              <Skeleton className="h-56" />
            ) : usage.isError ? (
              <ErrorAlert error={usage.error} />
            ) : (
              <ChartContainer
                config={trendConfig}
                className="h-56 w-full"
                role="img"
                aria-label={t("dashboard:trend.title")}
              >
                <BarChart data={trend}>
                  <CartesianGrid vertical={false} />
                  <XAxis dataKey="day" tickLine={false} axisLine={false} />
                  <YAxis tickLine={false} axisLine={false} width={32} />
                  <ChartTooltip content={<ChartTooltipContent />} />
                  <Bar dataKey="hours" fill="var(--color-hours)" radius={4} maxBarSize={40} />
                </BarChart>
              </ChartContainer>
            )}
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>{t("dashboard:alerts.title")}</CardTitle>
            <CardDescription>{t("dashboard:alerts.description")}</CardDescription>
          </CardHeader>
          <CardContent>
            {alerts === null ? (
              <Skeleton className="h-40" />
            ) : alerts.length === 0 ? (
              <p className="flex items-center gap-2 text-xs text-muted-foreground">
                <CircleCheckIcon className="size-4 text-success-foreground" />
                {t("dashboard:alerts.none")}
              </p>
            ) : (
              <ul className="flex flex-col gap-2" aria-label={t("dashboard:alerts.title")}>
                {alerts.map((a, i) => (
                  // oxlint-disable-next-line react/no-array-index-key -- 告警由当前数据计算，没有稳定 ID。
                  <li key={i} className="flex items-start gap-2 text-xs">
                    <CircleAlertIcon className="mt-0.5 size-4 shrink-0 text-warning-foreground" />
                    <span>{t(`dashboard:alerts.${a.kind}`, { ...a })}</span>
                  </li>
                ))}
              </ul>
            )}
          </CardContent>
        </Card>
      </div>
      <Card>
        <CardHeader>
          <CardTitle>{t("dashboard:capacity.title")}</CardTitle>
          <CardDescription>{t("dashboard:capacity.description")}</CardDescription>
        </CardHeader>
        <CardContent>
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
                <XAxis type="number" domain={[0, 100]} unit="%" tickLine={false} axisLine={false} />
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
    </div>
  );
}

function Metric({ label, value, hint, loading, bad, to, tenant }: MetricProps) {
  const body = (
    <Card className={cn("h-full", to && "transition-colors hover:bg-muted/40")}>
      <CardHeader>
        <CardDescription>{label}</CardDescription>
        {loading ? (
          <Skeleton className="h-7 w-20" />
        ) : (
          <CardTitle className="text-2xl tabular-nums">{value}</CardTitle>
        )}
        {loading ? null : (
          <p className={cn("text-xs text-muted-foreground", bad && "text-warning-foreground")}>
            {hint}
          </p>
        )}
      </CardHeader>
    </Card>
  );
  return to && tenant ? (
    <Link to={to} params={{ tenantSlug: tenant }}>
      {body}
    </Link>
  ) : (
    body
  );
}
