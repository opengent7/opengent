import type { components } from "@opengent/sdk";
import { useMutation, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BotMessageSquareIcon, DownloadIcon } from "lucide-react";
import { type ReactNode, useEffect } from "react";
import { useTranslation } from "react-i18next";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
} from "~/components/ui/chart";
import { Field, FieldError, FieldGroup, FieldLabel, FieldTitle } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { LlmBackendCostsView } from "~/features/usage/components/LlmBackendCostsView";
import { LlmRequestsTable } from "~/features/usage/components/LlmRequestsTable";
import {
  exportLlmUsageReport,
  llmUsageOverviewQuery,
  llmUsageReportQuery,
} from "~/features/usage/api";
import {
  cacheHitRate,
  formatCurrency,
  formatDuration,
  formatHourBucket,
  formatPercent,
} from "~/features/usage/format";
import {
  defaultUsageRange,
  LLM_GROUP_BY,
  type LlmUsageFilters,
  type UsageDatePreset,
  usagePresetRange,
  usageRangeDays,
  type UsageSearch,
  validUsageRange,
} from "~/features/usage/search";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type LlmMetrics = components["schemas"]["LlmUsageMetrics"];
type LlmRow = components["schemas"]["LlmUsageReportRow"];
type LlmCost = components["schemas"]["LlmUsageCost"];

const ALL = "__all__";
const DATE_PRESETS: readonly UsageDatePreset[] = ["today", "7d", "30d", "this_month", "last_month"];
const HOURLY_MAX_DAYS = 14;

type LlmUsagePageProps = {
  access: TenantAccess;
  search: UsageSearch;
  onSearch: (search: UsageSearch) => void;
  tabs?: ReactNode;
};

/** 四类 Token 互不包含，合计直接相加；只来自报告了用量的请求。 */
function tokenTotal(m: LlmMetrics): number {
  return m.input_tokens + m.output_tokens + m.cache_read_tokens + m.cache_write_tokens;
}

/** 估算费用统一来自 USD；忽略迁移前可能残留的其他币种记录。 */
function estimatedUSD(cost: LlmCost | undefined) {
  return cost?.estimated.find((item) => item.currency === "USD");
}

export function LlmUsagePage({ access, search, onSearch, tabs }: LlmUsagePageProps) {
  const { t, i18n } = useTranslation("llmUsage");
  const locale = i18n.language;
  const { timeZone } = useTimeZoneFormats();
  const tz = search.tz ?? timeZone;
  const defaults = defaultUsageRange(tz);
  const filters: LlmUsageFilters = {
    from: search.from ?? defaults.from,
    to: search.to ?? defaults.to,
    tz,
    ...(search.project_id ? { project_id: search.project_id } : {}),
  };
  const { from, to } = filters;
  const groupBy = search.llm_group_by;
  const backendCostsVisible = isTenantAdmin(access);
  const llmView =
    search.llm_view === "backend_costs" && !backendCostsVisible ? "report" : search.llm_view;
  const valid = validUsageRange(from, to);
  const daysSpan = valid ? usageRangeDays(from, to) : 0;
  const hourlyAllowed = valid && daysSpan <= HOURLY_MAX_DAYS;
  const effectiveGranularity = search.llm_granularity === "hour" && hourlyAllowed ? "hour" : "day";
  const overviewFilters: LlmUsageFilters =
    effectiveGranularity === "hour" ? { ...filters, granularity: "hour" } : filters;

  // 首次访问也保存实际日期和时区，分享链接与稍后导出不会改变统计范围。
  useEffect(() => {
    if (search.from === undefined || search.to === undefined || search.tz === undefined) {
      onSearch({ ...search, from, to, tz });
    }
  }, [search, from, to, tz, onSearch]);

  const set = (patch: Partial<UsageSearch>) =>
    onSearch({
      ...search,
      from,
      to,
      tz,
      view: "llm",
      llm_cursor: undefined,
      req_cursor: undefined,
      bc_cursor: undefined,
      ...patch,
    });
  const projects = useQuery(tenantProjectsQuery(access.tenant.slug));
  const isAuditorOnly = access.tenantRole === "auditor" && !isTenantAdmin(access);
  const allProjects = isTenantAdmin(access) || access.tenantRole === "auditor";
  const auditorProjectsReport = useQuery({
    ...llmUsageReportQuery(access.tenant.id, { from, to, tz }, "project"),
    enabled: valid && isAuditorOnly && llmView !== "backend_costs",
  });
  const projectOptionMap = new Map<string, string>();
  for (const p of projects.data ?? []) {
    if (allProjects || access.managedProjectIds.includes(p.id)) {
      projectOptionMap.set(p.id, p.name);
    }
  }
  if (isAuditorOnly) {
    for (const row of auditorProjectsReport.data?.items ?? []) {
      if (row.key && !projectOptionMap.has(row.key)) {
        projectOptionMap.set(row.key, row.label || row.key);
      }
    }
  }
  if (filters.project_id && !projectOptionMap.has(filters.project_id)) {
    projectOptionMap.set(filters.project_id, filters.project_id);
  }
  const visibleProjects = Array.from(projectOptionMap, ([id, name]) => ({ id, name }));
  const presetTz = llmView === "backend_costs" ? "UTC" : tz;
  const overview = useQuery({
    ...llmUsageOverviewQuery(access.tenant.id, overviewFilters),
    enabled: valid && llmView === "report",
  });
  const report = useQuery({
    ...llmUsageReportQuery(access.tenant.id, filters, groupBy, search.llm_cursor),
    enabled: valid && llmView === "report",
  });
  const pagination = useCursorPage(
    search.llm_cursor,
    (cursor) => onSearch({ ...search, from, to, tz, view: "llm", llm_cursor: cursor }),
    report.data?.next_page_token,
    report.isPlaceholderData,
    { list: "llm_report", tenant: access.tenant.id, groupBy, ...filters },
  );
  const download = useMutation({
    mutationFn: () => exportLlmUsageReport(access.tenant.id, filters, groupBy),
  });

  const costVisible = overview.data?.cost_visible === true;
  const totalCost = costVisible ? overview.data?.total_cost : undefined;
  const reportCostVisible = report.data?.cost_visible === true;
  const shortDate = new Intl.DateTimeFormat(locale, {
    month: "numeric",
    day: "numeric",
    timeZone: "UTC",
  });
  const useHourlySeries =
    effectiveGranularity === "hour" && (overview.data?.hourly?.length ?? 0) > 0;
  const trend = useHourlySeries
    ? (overview.data?.hourly ?? []).map((bucket) => ({
        date: formatHourBucket(bucket.hour, locale, tz),
        requests: bucket.metrics.request_count,
        tokens: tokenTotal(bucket.metrics),
        cost: Number(estimatedUSD(bucket.cost)?.amount ?? 0),
      }))
    : (overview.data?.daily ?? []).map((day) => ({
        date: shortDate.format(new Date(`${day.date}T00:00:00Z`)),
        requests: day.metrics.request_count,
        tokens: tokenTotal(day.metrics),
        cost: Number(estimatedUSD(day.cost)?.amount ?? 0),
      }));
  const chartConfig = {
    requests: { label: t("metrics.requests"), color: "var(--chart-1)" },
    tokens: { label: t("metrics.tokens"), color: "var(--chart-2)" },
    cost: { label: t("cost.estimated"), color: "var(--chart-3)" },
  } satisfies ChartConfig;
  const chartKeys = costVisible
    ? (["requests", "tokens", "cost"] as const)
    : (["requests", "tokens"] as const);
  const showReasoningCol = (report.data?.items ?? []).some(
    (r) => (r.metrics.reasoning_tokens ?? 0) > 0,
  );
  const showSubscriptionCol =
    reportCostVisible &&
    (report.data?.items ?? []).some((r) => (r.cost?.subscription_request_count ?? 0) > 0);

  const number = (label: string, value: (m: LlmMetrics) => number, id: string) =>
    ({
      id,
      header: label,
      meta: { label, className: "text-right tabular-nums" },
      cell: ({ row }) => formatNumber(value(row.original.metrics), locale),
    }) satisfies ColumnDef<LlmRow>;
  const columns: ColumnDef<LlmRow>[] = [
    {
      id: "label",
      header: t(`groups.${groupBy}`),
      cell: ({ row: { original: row } }) => (
        <div className="flex flex-col gap-0.5">
          <span className="font-medium">{row.label || row.key || t("unassigned")}</span>
          {row.requested_model ? (
            <span className="text-xs text-muted-foreground">
              {t("models.requested")}: {row.requested_model}
              {row.served_model ? ` · ${t("models.served")}: ${row.served_model}` : ""}
            </span>
          ) : null}
          {row.key && row.key !== row.label ? (
            <span className="font-mono text-xs text-muted-foreground">{row.key}</span>
          ) : null}
        </div>
      ),
    },
    number(t("metrics.requests"), (m) => m.request_count, "requests"),
    number(t("metrics.failed"), (m) => m.failed_count, "failed"),
    number(t("metrics.attempts"), (m) => m.attempt_count ?? 0, "attempts"),
    number(t("metrics.tokens"), tokenTotal, "tokens"),
    number(t("metrics.inputTokens"), (m) => m.input_tokens, "input"),
    number(t("metrics.outputTokens"), (m) => m.output_tokens, "output"),
    {
      id: "cache_read",
      header: t("metrics.cacheReadTokens"),
      meta: { label: t("metrics.cacheReadTokens"), className: "text-right tabular-nums" },
      cell: ({ row: { original: r } }) => {
        const rate = cacheHitRate(
          r.metrics.input_tokens,
          r.metrics.cache_read_tokens,
          r.metrics.cache_write_tokens,
        );
        return (
          <div className="flex flex-col items-end">
            <span>{formatNumber(r.metrics.cache_read_tokens, locale)}</span>
            {rate !== null && r.metrics.cache_read_tokens > 0 ? (
              <span className="text-[11px] text-muted-foreground">
                {formatPercent(rate, locale)}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "cache_write",
      header: t("metrics.cacheWriteTokens"),
      meta: { label: t("metrics.cacheWriteTokens"), className: "text-right tabular-nums" },
      cell: ({ row: { original: r } }) => (
        <div className="flex flex-col items-end">
          <span>{formatNumber(r.metrics.cache_write_tokens, locale)}</span>
          {(r.metrics.cache_write_1h_tokens ?? 0) > 0 ? (
            <span className="text-[11px] text-muted-foreground">
              {t("metrics.cacheWrite1h", {
                tokens: formatNumber(r.metrics.cache_write_1h_tokens ?? 0, locale),
              })}
            </span>
          ) : null}
        </div>
      ),
    },
    ...(showReasoningCol
      ? [number(t("metrics.reasoningTokens"), (m) => m.reasoning_tokens ?? 0, "reasoning")]
      : []),
    {
      id: "avg_latency",
      header: t("metrics.avgLatency"),
      meta: { label: t("metrics.avgLatency"), className: "text-right tabular-nums" },
      cell: ({ row }) =>
        row.original.metrics.request_count > 0
          ? formatDuration(row.original.metrics.avg_latency_ms, locale)
          : "—",
    },
    ...(reportCostVisible
      ? [
          {
            id: "cost_usd",
            header: t("cost.estimated"),
            meta: { label: t("cost.estimated"), className: "text-right tabular-nums" },
            cell: ({ row }) => {
              const c = estimatedUSD(row.original.cost);
              return c ? formatCurrency(c.amount, locale) : "—";
            },
          } satisfies ColumnDef<LlmRow>,
        ]
      : []),
    ...(showSubscriptionCol
      ? [
          {
            id: "subscription",
            header: t("cost.subscription"),
            meta: { label: t("cost.subscription"), className: "text-right tabular-nums" },
            cell: ({ row }) =>
              formatNumber(row.original.cost?.subscription_request_count ?? 0, locale),
          } satisfies ColumnDef<LlmRow>,
        ]
      : []),
    ...(reportCostVisible
      ? [
          {
            id: "unpriced",
            header: t("cost.unpriced"),
            meta: { label: t("cost.unpriced"), className: "text-right tabular-nums" },
            cell: ({ row }) => formatNumber(row.original.cost?.unpriced_request_count ?? 0, locale),
          } satisfies ColumnDef<LlmRow>,
        ]
      : []),
  ];

  const metrics = overview.data?.totals;
  const totalCacheHit = metrics
    ? cacheHitRate(metrics.input_tokens, metrics.cache_read_tokens, metrics.cache_write_tokens)
    : null;
  const totalFailRate =
    metrics && metrics.request_count > 0 ? metrics.failed_count / metrics.request_count : null;
  const cards: { key: string; label: string; value: string; hint?: string; estimate?: boolean }[] =
    metrics
      ? [
          {
            key: "requests",
            label: t("metrics.requests"),
            value: formatNumber(metrics.request_count, locale),
            hint:
              metrics.denied_count > 0 || metrics.aborted_count > 0
                ? t("metrics.deniedAborted", {
                    denied: formatNumber(metrics.denied_count, locale),
                    aborted: formatNumber(metrics.aborted_count, locale),
                  })
                : undefined,
          },
          {
            key: "failed",
            label: t("metrics.failed"),
            value: formatNumber(metrics.failed_count, locale),
            hint:
              totalFailRate !== null && metrics.failed_count > 0
                ? t("metrics.failureRate", { rate: formatPercent(totalFailRate, locale) })
                : undefined,
          },
          {
            key: "tokens",
            label: t("metrics.tokens"),
            value: formatNumber(tokenTotal(metrics), locale),
            hint:
              (metrics.reasoning_tokens ?? 0) > 0
                ? t("metrics.reasoningSub", {
                    tokens: formatNumber(metrics.reasoning_tokens ?? 0, locale),
                  })
                : undefined,
          },
          {
            key: "cache_hit_rate",
            label: t("metrics.cacheHitRate"),
            value: totalCacheHit !== null ? formatPercent(totalCacheHit, locale) : "—",
            hint:
              metrics.cache_write_tokens > 0
                ? t("metrics.cacheWriteSub", {
                    tokens: formatNumber(metrics.cache_write_tokens, locale),
                  })
                : undefined,
          },
          {
            key: "avg_latency",
            label: t("metrics.avgLatency"),
            value: metrics.request_count > 0 ? formatDuration(metrics.avg_latency_ms, locale) : "—",
            hint:
              (metrics.web_search_requests ?? 0) > 0
                ? t("metrics.webSearchSub", {
                    count: formatNumber(metrics.web_search_requests ?? 0, locale),
                  })
                : undefined,
          },
          ...(estimatedUSD(totalCost)
            ? [
                {
                  key: "cost_usd",
                  label: t("cost.estimated"),
                  value: formatCurrency(estimatedUSD(totalCost)!.amount, locale),
                  estimate: true,
                },
              ]
            : []),
          ...(totalCost && (totalCost.subscription_request_count ?? 0) > 0
            ? [
                {
                  key: "subscription",
                  label: t("cost.subscription"),
                  value: formatNumber(totalCost.subscription_request_count ?? 0, locale),
                },
              ]
            : []),
          ...(totalCost
            ? [
                {
                  key: "unpriced",
                  label: t("cost.unpriced"),
                  value: formatNumber(totalCost.unpriced_request_count, locale),
                },
              ]
            : []),
        ]
      : [];

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("title")}
        actions={
          llmView === "report" ? (
            <Button disabled={!valid || download.isPending} onClick={() => download.mutate()}>
              <DownloadIcon data-icon="inline-start" />
              {download.isPending ? t("exporting") : t("export")}
            </Button>
          ) : null
        }
      />
      {tabs}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div
          className="flex flex-wrap items-center gap-1.5"
          role="group"
          aria-label={t("filters.presets.label")}
        >
          {DATE_PRESETS.map((preset) => {
            const range = usagePresetRange(preset, presetTz);
            const active = from === range.from && to === range.to;
            return (
              <Button
                key={preset}
                type="button"
                variant={active ? "secondary" : "outline"}
                size="xs"
                onClick={() => set({ from: range.from, to: range.to })}
              >
                {t(`filters.presets.${preset}`)}
              </Button>
            );
          })}
        </div>
        {llmView === "report" ? (
          <div className="flex items-center gap-2">
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("filters.granularity")}
              value={[effectiveGranularity]}
              onValueChange={(v) => {
                const next = v[0];
                if (next === "day") set({ llm_granularity: undefined });
                else if (next === "hour" && hourlyAllowed) set({ llm_granularity: "hour" });
              }}
            >
              <ToggleGroupItem value="day">{t("filters.granularityDay")}</ToggleGroupItem>
              <ToggleGroupItem
                value="hour"
                disabled={!hourlyAllowed}
                title={!hourlyAllowed ? t("filters.hourlyLimitHint") : undefined}
              >
                {t("filters.granularityHour")}
              </ToggleGroupItem>
            </ToggleGroup>
          </div>
        ) : null}
      </div>
      <FieldGroup
        className={
          llmView === "report"
            ? "grid gap-3 sm:grid-cols-2 lg:grid-cols-4"
            : llmView === "requests"
              ? "grid gap-3 sm:grid-cols-3"
              : "grid gap-3 sm:grid-cols-2"
        }
      >
        {llmView === "report" ? (
          <Field>
            <FieldTitle>{t("filters.groupBy")}</FieldTitle>
            <OptionSelect
              label={t("filters.groupBy")}
              value={groupBy}
              options={LLM_GROUP_BY.map((value) => ({ value, label: t(`groups.${value}`) }))}
              onChange={(value) => {
                const group = LLM_GROUP_BY.find((g) => g === value);
                if (group) set({ llm_group_by: group });
              }}
            />
          </Field>
        ) : null}
        <Field data-invalid={!valid}>
          <FieldLabel htmlFor="llm-usage-from">{t("filters.from")}</FieldLabel>
          <Input
            id="llm-usage-from"
            type="date"
            value={from}
            aria-invalid={!valid}
            aria-describedby={!valid ? "llm-usage-range-error" : undefined}
            onChange={(event) => set({ from: event.target.value })}
          />
        </Field>
        <Field data-invalid={!valid}>
          <FieldLabel htmlFor="llm-usage-to">{t("filters.to")}</FieldLabel>
          <Input
            id="llm-usage-to"
            type="date"
            value={to}
            aria-invalid={!valid}
            aria-describedby={!valid ? "llm-usage-range-error" : undefined}
            onChange={(event) => set({ to: event.target.value })}
          />
        </Field>
        {llmView === "backend_costs" ? null : (
          <Field>
            <FieldTitle>{t("filters.project")}</FieldTitle>
            <OptionSelect
              label={t("filters.project")}
              value={filters.project_id ?? ALL}
              disabled={projects.isPending || projects.isError}
              options={[
                { value: ALL, label: allProjects ? t("allProjects") : t("managedProjects") },
                ...visibleProjects.map((p) => ({ value: p.id, label: p.name })),
              ]}
              onChange={(value) => set({ project_id: value === ALL ? undefined : value })}
            />
          </Field>
        )}
      </FieldGroup>
      <p className="-mt-3 text-xs text-muted-foreground">
        {llmView === "backend_costs" ? t("backendCosts.timezone") : t("timezone", { tz })}
      </p>
      {!valid ? <FieldError id="llm-usage-range-error">{t("invalidRange")}</FieldError> : null}
      {projects.error ? <ErrorAlert error={projects.error} /> : null}
      {download.error ? <ErrorAlert error={download.error} title={t("exportFailed")} /> : null}
      {valid && llmView === "requests" ? (
        <LlmRequestsTable access={access} filters={filters} search={search} onSearch={onSearch} />
      ) : null}
      {valid && llmView === "backend_costs" ? (
        <LlmBackendCostsView
          access={access}
          from={from}
          to={to}
          search={search}
          onSearch={onSearch}
        />
      ) : null}
      {valid && llmView === "report" ? (
        <>
          {overview.error ? (
            <ErrorAlert error={overview.error} onRetry={() => void overview.refetch()} />
          ) : (
            <section aria-label={t("totals")} className="flex flex-col gap-2">
              <div className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-3">
                {overview.isPending
                  ? Array.from({ length: 3 }, (_, i) => (
                      <Card key={i} size="sm">
                        <CardHeader>
                          <Skeleton className="h-4 w-24" />
                        </CardHeader>
                        <CardContent>
                          <Skeleton className="h-7 w-28" />
                        </CardContent>
                      </Card>
                    ))
                  : cards.map((card) => (
                      <Card key={card.key} size="sm">
                        <CardHeader>
                          <CardDescription className="flex items-center gap-2">
                            {card.label}
                            {card.estimate ? (
                              <Badge variant="outline">{t("cost.badge")}</Badge>
                            ) : null}
                          </CardDescription>
                        </CardHeader>
                        <CardContent className="flex flex-col gap-0.5">
                          <span className="text-xl font-semibold tabular-nums">{card.value}</span>
                          {card.hint ? (
                            <span className="text-xs text-muted-foreground tabular-nums">
                              {card.hint}
                            </span>
                          ) : null}
                        </CardContent>
                      </Card>
                    ))}
              </div>
              {totalCost ? <p className="text-xs text-muted-foreground">{t("cost.note")}</p> : null}
            </section>
          )}
          {overview.error ? null : (
            <div
              className={
                chartKeys.length === 3 ? "grid gap-4 lg:grid-cols-3" : "grid gap-4 lg:grid-cols-2"
              }
            >
              {chartKeys.map((key) => {
                const titleKey = useHourlySeries
                  ? (`trend.${key}Hourly` as const)
                  : (`trend.${key}` as const);
                return (
                  <Card key={key}>
                    <CardHeader>
                      <CardTitle>{t(titleKey)}</CardTitle>
                    </CardHeader>
                    <CardContent>
                      {overview.isPending ? (
                        <Skeleton className="h-56" />
                      ) : (
                        <ChartContainer
                          config={chartConfig}
                          className="aspect-auto h-56 w-full"
                          aria-label={t(titleKey)}
                        >
                          <BarChart data={trend} accessibilityLayer>
                            <CartesianGrid vertical={false} />
                            <XAxis
                              dataKey="date"
                              tickLine={false}
                              axisLine={false}
                              minTickGap={16}
                            />
                            <YAxis
                              tickLine={false}
                              axisLine={false}
                              width={56}
                              tickFormatter={(v: number) =>
                                key === "cost"
                                  ? formatCurrency(String(v), locale)
                                  : new Intl.NumberFormat(locale, { notation: "compact" }).format(v)
                              }
                            />
                            <ChartTooltip
                              content={
                                <ChartTooltipContent
                                  formatter={
                                    key === "cost"
                                      ? (val) => (
                                          <span className="font-mono font-medium tabular-nums">
                                            {formatCurrency(String(val), locale)}
                                          </span>
                                        )
                                      : undefined
                                  }
                                />
                              }
                            />
                            <Bar
                              dataKey={key}
                              fill={`var(--color-${key})`}
                              radius={4}
                              maxBarSize={40}
                            />
                          </BarChart>
                        </ChartContainer>
                      )}
                    </CardContent>
                  </Card>
                );
              })}
            </div>
          )}
          <DataTable
            columns={columns}
            data={report.data?.items}
            isPending={report.isPending}
            error={report.error}
            onRetry={() => void report.refetch()}
            getRowId={(row) => row.key}
            pagination={pagination}
            empty={{
              icon: BotMessageSquareIcon,
              title: t("empty.title"),
              description: t("empty.description"),
            }}
          />
        </>
      ) : null}
    </div>
  );
}
