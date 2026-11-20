import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleAlertIcon, CircleCheckIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { agentsQuery, runtimesQuery, tenantOverviewQuery } from "~/features/platform/api";
import { formatNumber } from "~/lib/format";

type MetricProps = {
  label: string;
  value: string;
  hint: string;
  loading: boolean;
  to?: "/platform/tenants" | "/platform/runtimes" | "/platform/agents";
};

/**
 * 平台概览（需求文档 §10.2.14）：租户数与状态、默认 Runtime、Agent 目录；异常：停用中的租户、没有默认 Runtime、被拉黑的版本。
 * 全平台的项目、实例与资源汇总随平台统计接口提供（跨租户的项目 / 用户列表每次查询都写审计，概览不调用）。
 */
export function PlatformOverviewPage() {
  const { t } = useTranslation(["platform", "nav"]);
  const tenants = useQuery(tenantOverviewQuery());
  const runtimes = useQuery(runtimesQuery());
  const agents = useQuery(agentsQuery());
  const suspended = tenants.data?.suspended ?? [];
  const rts = runtimes.data?.items ?? [];
  const def = rts.find((r) => r.is_default);
  const blocked = rts.filter((r) => r.status === "blocked").length;
  const error = tenants.error ?? runtimes.error ?? agents.error ?? null;
  const alerts: string[] = [];
  if (runtimes.data && !def) alerts.push(t("platform:overview.noDefaultRuntime"));
  for (const x of suspended) alerts.push(t("platform:overview.suspended", { name: x.name }));
  const moreSuspended = (tenants.data?.suspendedTotal ?? 0) - suspended.length;
  if (moreSuspended > 0)
    alerts.push(t("platform:overview.moreSuspended", { count: moreSuspended }));
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.overview")} description={t("nav:descriptions.overview")} />
      {error ? <ErrorAlert error={error} /> : null}
      <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <Metric
          label={t("platform:overview.tenants")}
          loading={tenants.isPending}
          value={formatNumber(tenants.data?.total ?? 0)}
          hint={t("platform:overview.tenantsHint", {
            active: tenants.data?.active ?? 0,
            suspended: tenants.data?.suspendedTotal ?? 0,
          })}
          to="/platform/tenants"
        />
        <Metric
          label={t("platform:overview.defaultRuntime")}
          loading={runtimes.isPending}
          value={def?.version ?? "—"}
          hint={t("platform:overview.runtimesHint", { count: rts.length, blocked })}
          to="/platform/runtimes"
        />
        <Metric
          label={t("platform:overview.agents")}
          loading={agents.isPending}
          value={formatNumber(agents.data?.items.length ?? 0)}
          hint={t("platform:overview.agentsHint")}
          to="/platform/agents"
        />
        <Metric
          label={t("platform:overview.alertsCount")}
          loading={tenants.isPending || runtimes.isPending}
          value={formatNumber(alerts.length)}
          hint={
            alerts.length ? t("platform:overview.needsAttention") : t("platform:overview.allGood")
          }
        />
      </div>
      <Card>
        <CardHeader>
          <CardTitle>{t("platform:overview.alerts")}</CardTitle>
          <CardDescription>{t("platform:overview.alertsDescription")}</CardDescription>
        </CardHeader>
        <CardContent>
          {tenants.isPending || runtimes.isPending ? (
            <Skeleton className="h-20" />
          ) : alerts.length === 0 ? (
            <p className="flex items-center gap-2 text-xs text-muted-foreground">
              <CircleCheckIcon className="size-4 text-success-foreground" />
              {t("platform:overview.allGood")}
            </p>
          ) : (
            <ul className="flex flex-col gap-2" aria-label={t("platform:overview.alerts")}>
              {alerts.map((a) => (
                <li key={a} className="flex items-start gap-2 text-xs">
                  <CircleAlertIcon className="mt-0.5 size-4 shrink-0 text-warning-foreground" />
                  {a}
                </li>
              ))}
            </ul>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

function Metric({ label, value, hint, loading, to }: MetricProps) {
  const body = (
    <Card className="h-full transition-colors hover:bg-muted/40">
      <CardHeader>
        <CardDescription>{label}</CardDescription>
        {loading ? (
          <Skeleton className="h-7 w-20" />
        ) : (
          <CardTitle className="text-2xl tabular-nums">{value}</CardTitle>
        )}
        {loading ? null : <p className="text-xs text-muted-foreground">{hint}</p>}
      </CardHeader>
    </Card>
  );
  return to ? (
    <Link to={to} aria-label={label}>
      {body}
    </Link>
  ) : (
    body
  );
}
