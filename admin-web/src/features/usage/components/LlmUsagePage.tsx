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
import { Tabs, TabsList, TabsTrigger } from "~/components/ui/tabs";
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
import { formatCurrency } from "~/features/usage/format";
import {
  defaultUsageRange,
  LLM_GROUP_BY,
  LLM_VIEWS,
  type LlmUsageFilters,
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

type LlmUsagePageProps = {
  access: TenantAccess;
  search: UsageSearch;
  onSearch: (search: UsageSearch) => void;
  /** 资源用量 / 模型用量切换（只有一种可见时为空）。 */
  tabs?: ReactNode;
};

/** 四类 Token 互不包含，合计直接相加；只来自报告了用量的请求。 */
export function tokenTotal(m: LlmMetrics): number {
  return m.input_tokens + m.output_tokens + m.cache_read_tokens + m.cache_write_tokens;
}

/** 估算费用统一来自 USD；忽略迁移前可能残留的其他币种记录。 */
function estimatedUSD(cost: LlmCost | undefined) {
  return cost?.estimated.find((item) => item.currency === "USD");
}

/**
 * 模型网关用量：日期范围、时区、项目、分组与报表游标同步到 URL。费用以接口返回为准（各角色在可见范围内都能看到内部估算费用）。
 */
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
  // 后端实际费用（第 202 项）只对租户管理员显示；其他角色打开该视图的链接时显示汇总。
  const backendCostsVisible = isTenantAdmin(access);
  const views = LLM_VIEWS.filter((v) => v !== "backend_costs" || backendCostsVisible);
  const llmView =
    search.llm_view === "backend_costs" && !backendCostsVisible ? "report" : search.llm_view;
  const valid = validUsageRange(from, to);

  // 首次访问也保存实际日期和时区，分享链接与稍后导出不会改变统计范围。
  useEffect(() => {
    if (search.from === undefined || search.to === undefined || search.tz === undefined) {
      onSearch({ ...search, from, to, tz });
    }
  }, [search, from, to, tz, onSearch]);

  // 筛选条件或分组变化时回到第一页（汇总报表与请求明细的游标都清空）。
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
  const allProjects = isTenantAdmin(access) || access.tenantRole === "auditor";
  const visibleProjects = (projects.data ?? []).filter(
    (p) => allProjects || access.managedProjectIds.includes(p.id),
  );
  const overview = useQuery({
    ...llmUsageOverviewQuery(access.tenant.id, filters),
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
  const trend = (overview.data?.daily ?? []).map((day) => ({
    date: shortDate.format(new Date(`${day.date}T00:00:00Z`)),
    requests: day.metrics.request_count,
    tokens: tokenTotal(day.metrics),
  }));
  const chartConfig = {
    requests: { label: t("metrics.requests"), color: "var(--chart-1)" },
    tokens: { label: t("metrics.tokens"), color: "var(--chart-2)" },
  } satisfies ChartConfig;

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
  const cards: { key: string; label: string; value: string; estimate?: boolean }[] = metrics
    ? [
        {
          key: "requests",
          label: t("metrics.requests"),
          value: formatNumber(metrics.request_count, locale),
        },
        {
          key: "failed",
          label: t("metrics.failed"),
          value: formatNumber(metrics.failed_count, locale),
        },
        {
          key: "tokens",
          label: t("metrics.tokens"),
          value: formatNumber(tokenTotal(metrics), locale),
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
        description={t("description")}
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
      <Tabs
        value={llmView}
        onValueChange={(value) => {
          const next = views.find((v) => v === value);
          if (next) set({ llm_view: next });
        }}
      >
        <TabsList aria-label={t("views.label")}>
          {views.map((value) => (
            <TabsTrigger key={value} value={value}>
              {t(`views.${value}`)}
            </TabsTrigger>
          ))}
        </TabsList>
      </Tabs>
      <FieldGroup className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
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
      <p className="text-xs text-muted-foreground">{t("timezone", { tz })}</p>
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
            <ErrorAlert error={overview.error} />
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
                        <CardContent className="text-xl font-semibold tabular-nums">
                          {card.value}
                        </CardContent>
                      </Card>
                    ))}
              </div>
              {totalCost ? <p className="text-xs text-muted-foreground">{t("cost.note")}</p> : null}
            </section>
          )}
          {overview.error ? null : (
            <div className="grid gap-4 lg:grid-cols-2">
              {(["requests", "tokens"] as const).map((key) => (
                <Card key={key}>
                  <CardHeader>
                    <CardTitle>{t(`trend.${key}`)}</CardTitle>
                    <CardDescription>{t("trend.description")}</CardDescription>
                  </CardHeader>
                  <CardContent>
                    {overview.isPending ? (
                      <Skeleton className="h-56" />
                    ) : (
                      <ChartContainer
                        config={chartConfig}
                        className="aspect-auto h-56 w-full"
                        aria-label={t(`trend.${key}`)}
                      >
                        <BarChart data={trend} accessibilityLayer>
                          <CartesianGrid vertical={false} />
                          <XAxis dataKey="date" tickLine={false} axisLine={false} minTickGap={16} />
                          <YAxis
                            tickLine={false}
                            axisLine={false}
                            width={56}
                            tickFormatter={(v: number) =>
                              new Intl.NumberFormat(locale, { notation: "compact" }).format(v)
                            }
                          />
                          <ChartTooltip content={<ChartTooltipContent />} />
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
              ))}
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
