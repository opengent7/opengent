import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { BarChart3Icon, ListIcon, RefreshCwIcon, SearchIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
} from "~/components/ui/chart";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useMe } from "~/features/shell/context";
import { myLlmUsageOverviewQuery, myLlmUsageRequestsQuery } from "~/features/usage/api";
import {
  cacheHitRate,
  formatCurrency,
  formatDuration,
  formatHourBucket,
  formatPercent,
  formatRequestTime,
  formatSpeed,
} from "~/features/usage/format";
import {
  defaultUsageRange,
  LLM_ERROR_CLASSES,
  LLM_REQUEST_STATUSES,
  type LlmErrorClass,
  type LlmGranularity,
  type LlmRequestFilters,
  type LlmRequestStatus,
  type LlmUsageFilters,
  type UsageDatePreset,
  usagePresetRange,
  usageRangeDays,
  validUsageRange,
} from "~/features/usage/search";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type LlmMetrics = components["schemas"]["LlmUsageMetrics"];
type LlmCost = components["schemas"]["LlmUsageCost"];
type LlmRequest = components["schemas"]["LlmUsageRequest"];

const ALL = "__all__";
const DATE_PRESETS: readonly UsageDatePreset[] = ["today", "7d", "30d", "this_month", "last_month"];
const HOURLY_MAX_DAYS = 14;

export type MyLlmUsageSearch = {
  tenant?: string;
  from?: string;
  to?: string;
  granularity?: LlmGranularity;
  model?: string;
  virtual_key?: string;
  status?: LlmRequestStatus;
  error_class?: LlmErrorClass;
  retried?: boolean;
  cursor?: string;
};

function tokenTotal(m: LlmMetrics): number {
  return m.input_tokens + m.output_tokens + m.cache_read_tokens + m.cache_write_tokens;
}

function estimatedUSD(cost: LlmCost | undefined) {
  return cost?.estimated.find((item) => item.currency === "USD");
}

export function MyLlmUsagePage({ search }: { search: MyLlmUsageSearch }) {
  const { t, i18n } = useTranslation(["llmUsage", "status", "common"]);
  const locale = i18n.language;
  const me = useMe();
  const { timeZone } = useTimeZoneFormats();
  const navigate = useNavigate();
  const [autoRefresh, setAutoRefresh] = useState(false);

  const tenants = me.tenants.filter((m) => m.status === "active");
  const tenant =
    tenants.find((m) => m.slug === search.tenant)?.slug ??
    tenants.find((m) => m.id === me.last_tenant_id)?.slug ??
    tenants[0]?.slug;

  const defaults = defaultUsageRange(timeZone);
  const from = search.from ?? defaults.from;
  const to = search.to ?? defaults.to;
  const valid = validUsageRange(from, to);
  const daysSpan = valid ? usageRangeDays(from, to) : 0;
  const hourlyAllowed = valid && daysSpan <= HOURLY_MAX_DAYS;
  const effectiveGranularity: LlmGranularity =
    search.granularity === "hour" && hourlyAllowed ? "hour" : "day";

  const setSearch = (patch: Partial<MyLlmUsageSearch>) =>
    void navigate({
      to: ".",
      search: (prev) => ({ ...prev, cursor: undefined, ...patch }),
      replace: true,
    });

  const overviewFilters: LlmUsageFilters = {
    from,
    to,
    tz: timeZone,
    ...(effectiveGranularity === "hour" ? { granularity: "hour" } : {}),
  };
  const requestFilters: LlmRequestFilters = {
    from,
    to,
    tz: timeZone,
    ...(search.model ? { model: search.model } : {}),
    ...(search.virtual_key ? { virtual_key_id: search.virtual_key } : {}),
    ...(search.status ? { status: search.status } : {}),
    ...(search.error_class ? { error_class: search.error_class } : {}),
    ...(search.retried ? { retried_only: true } : {}),
  };

  const overview = useQuery({
    ...myLlmUsageOverviewQuery(me.user.id, tenant ?? "", overviewFilters),
    enabled: tenant !== undefined && valid,
  });
  const requests = useQuery({
    ...myLlmUsageRequestsQuery(me.user.id, tenant ?? "", requestFilters, search.cursor),
    enabled: tenant !== undefined && valid,
    refetchInterval: autoRefresh ? 10_000 : false,
  });
  const pagination = useCursorPage(
    search.cursor,
    (cursor) =>
      void navigate({
        to: ".",
        search: (prev) => ({ ...prev, cursor }),
        replace: true,
      }),
    requests.data?.next_page_token,
    requests.isPlaceholderData,
    { list: "my_llm_requests", userId: me.user.id, tenant, ...requestFilters },
  );

  const costVisible = overview.data?.cost_visible === true;
  const totalCost = costVisible ? overview.data?.total_cost : undefined;
  const metrics = overview.data?.totals;
  const totalCacheHit = metrics
    ? cacheHitRate(metrics.input_tokens, metrics.cache_read_tokens, metrics.cache_write_tokens)
    : null;
  const totalFailRate =
    metrics && metrics.request_count > 0 ? metrics.failed_count / metrics.request_count : null;

  const shortDate = new Intl.DateTimeFormat(locale, {
    month: "numeric",
    day: "numeric",
    timeZone: "UTC",
  });
  const useHourlySeries =
    effectiveGranularity === "hour" && (overview.data?.hourly?.length ?? 0) > 0;
  const trend = useHourlySeries
    ? (overview.data?.hourly ?? []).map((bucket) => ({
        date: formatHourBucket(bucket.hour, locale, timeZone),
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
    requests: { label: t("llmUsage:metrics.requests"), color: "var(--chart-1)" },
    tokens: { label: t("llmUsage:metrics.tokens"), color: "var(--chart-2)" },
    cost: { label: t("llmUsage:cost.estimated"), color: "var(--chart-3)" },
  } satisfies ChartConfig;
  const chartKeys = costVisible
    ? (["requests", "tokens", "cost"] as const)
    : (["requests", "tokens"] as const);

  const cards: { key: string; label: string; value: string; hint?: string; estimate?: boolean }[] =
    metrics
      ? [
          {
            key: "requests",
            label: t("llmUsage:metrics.requests"),
            value: formatNumber(metrics.request_count, locale),
          },
          {
            key: "failed",
            label: t("llmUsage:metrics.failed"),
            value: formatNumber(metrics.failed_count, locale),
            hint:
              totalFailRate !== null && metrics.failed_count > 0
                ? t("llmUsage:metrics.failureRate", { rate: formatPercent(totalFailRate, locale) })
                : undefined,
          },
          {
            key: "tokens",
            label: t("llmUsage:metrics.tokens"),
            value: formatNumber(tokenTotal(metrics), locale),
            hint:
              (metrics.reasoning_tokens ?? 0) > 0
                ? t("llmUsage:metrics.reasoningSub", {
                    tokens: formatNumber(metrics.reasoning_tokens ?? 0, locale),
                  })
                : undefined,
          },
          {
            key: "cache_hit_rate",
            label: t("llmUsage:metrics.cacheHitRate"),
            value: totalCacheHit !== null ? formatPercent(totalCacheHit, locale) : "—",
            hint:
              metrics.cache_write_tokens > 0
                ? t("llmUsage:metrics.cacheWriteSub", {
                    tokens: formatNumber(metrics.cache_write_tokens, locale),
                  })
                : undefined,
          },
          {
            key: "avg_latency",
            label: t("llmUsage:metrics.avgLatency"),
            value: metrics.request_count > 0 ? formatDuration(metrics.avg_latency_ms, locale) : "—",
          },
          ...(estimatedUSD(totalCost)
            ? [
                {
                  key: "cost_usd",
                  label: t("llmUsage:cost.estimated"),
                  value: formatCurrency(estimatedUSD(totalCost)!.amount, locale),
                  estimate: true,
                },
              ]
            : []),
          ...(totalCost && (totalCost.subscription_request_count ?? 0) > 0
            ? [
                {
                  key: "subscription",
                  label: t("llmUsage:cost.subscription"),
                  value: formatNumber(totalCost.subscription_request_count ?? 0, locale),
                },
              ]
            : []),
        ]
      : [];

  const dash = "—";
  const num = (v: number | undefined) => (v === undefined ? dash : formatNumber(v, locale));
  const right = (label: string) => ({ label, className: "text-right tabular-nums" });
  const appLabel = (r: LlmRequest) => {
    if (r.app) return t(`llmUsage:requests.apps.${r.app}`);
    if (r.client_protocol) return t(`llmUsage:requests.protocols.${r.client_protocol}`);
    return t(`llmUsage:requests.paths.${r.protocol_path}`);
  };

  const columns: ColumnDef<LlmRequest>[] = [
    {
      id: "project",
      header: t("llmUsage:requests.columns.project"),
      meta: { label: t("llmUsage:requests.columns.project") },
      cell: ({ row }) => (
        <span className="block max-w-32 truncate" title={row.original.project_label}>
          {row.original.project_label}
        </span>
      ),
    },
    {
      id: "time",
      header: t("llmUsage:requests.columns.time"),
      meta: {
        label: t("llmUsage:requests.columns.time"),
        className: "tabular-nums whitespace-nowrap",
      },
      cell: ({ row }) => formatRequestTime(row.original.occurred_at, locale, timeZone),
    },
    {
      id: "app",
      header: t("llmUsage:requests.columns.app"),
      meta: { label: t("llmUsage:requests.columns.app") },
      cell: ({ row }) => appLabel(row.original),
    },
    {
      id: "model",
      header: t("llmUsage:requests.columns.model"),
      meta: { label: t("llmUsage:requests.columns.model") },
      cell: ({ row: { original: r } }) => {
        const model = r.requested_model ?? r.served_model;
        return (
          <div className="flex flex-col gap-0.5">
            <span className="font-mono text-xs">{model ?? dash}</span>
            {r.requested_model && r.served_model && r.served_model !== r.requested_model ? (
              <span className="font-mono text-xs text-muted-foreground">
                {t("llmUsage:requests.servedBy", { model: r.served_model })}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "input",
      header: t("llmUsage:requests.columns.input"),
      meta: right(t("llmUsage:requests.columns.input")),
      cell: ({ row }) => num(row.original.input_tokens),
    },
    {
      id: "output",
      header: t("llmUsage:requests.columns.output"),
      meta: right(t("llmUsage:requests.columns.output")),
      cell: ({ row: { original: r } }) => (
        <div className="flex flex-col items-end">
          <span>{num(r.output_tokens)}</span>
          {(r.reasoning_tokens ?? 0) > 0 ? (
            <span className="text-[11px] text-muted-foreground">
              {t("llmUsage:metrics.reasoningSub", {
                tokens: formatNumber(r.reasoning_tokens ?? 0, locale),
              })}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "cache_read",
      header: t("llmUsage:requests.columns.cacheRead"),
      meta: right(t("llmUsage:requests.columns.cacheRead")),
      cell: ({ row: { original: r } }) => {
        const rate = cacheHitRate(r.input_tokens, r.cache_read_tokens, r.cache_write_tokens);
        return (
          <div className="flex flex-col items-end">
            <span>{num(r.cache_read_tokens)}</span>
            {rate !== null && (r.cache_read_tokens ?? 0) > 0 ? (
              <span className="text-[11px] text-muted-foreground">
                {formatPercent(rate, locale)}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "cost",
      header: t("llmUsage:requests.columns.cost"),
      meta: right(t("llmUsage:requests.columns.cost")),
      cell: ({ row }) =>
        row.original.cost_status === "subscription" ? (
          <Badge variant="secondary" className="text-[11px] font-normal">
            {t("llmUsage:cost.subscriptionBadge")}
          </Badge>
        ) : row.original.cost_usd ? (
          formatCurrency(row.original.cost_usd, locale)
        ) : (
          dash
        ),
    },
    {
      id: "speed",
      header: t("llmUsage:requests.columns.speed"),
      meta: right(t("llmUsage:requests.columns.speed")),
      cell: ({ row }) =>
        row.original.tokens_per_second === undefined
          ? dash
          : formatSpeed(row.original.tokens_per_second, locale),
    },
    {
      id: "latency",
      header: t("llmUsage:requests.columns.latency"),
      meta: right(t("llmUsage:requests.columns.latency")),
      cell: ({ row }) => formatDuration(row.original.latency_ms, locale),
    },
    {
      id: "status",
      header: t("llmUsage:requests.columns.status"),
      meta: { label: t("llmUsage:requests.columns.status") },
      cell: ({ row: { original: r } }) => (
        <div className="flex flex-col items-start gap-0.5">
          <StatusBadge kind="llmRequest" status={r.status} />
          {r.error_class !== "none" ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {t(`llmUsage:requests.errorClasses.${r.error_class}`)} · {r.status_code}
            </span>
          ) : null}
        </div>
      ),
    },
  ];

  const modelInput = useSyncedDebouncedFilter(search.model, (model) => setSearch({ model }));
  const hasRequestFilters = Boolean(
    search.model || search.virtual_key || search.status || search.error_class || search.retried,
  );
  const resetRequestFilters = () => {
    modelInput.clear();
    setSearch({
      model: undefined,
      virtual_key: undefined,
      status: undefined,
      error_class: undefined,
      retried: undefined,
    });
  };

  const toolbar = (
    <div className="flex flex-wrap items-center gap-2">
      <InputGroup className="w-56">
        <InputGroupInput
          aria-label={t("llmUsage:requests.filters.model")}
          placeholder={t("llmUsage:requests.filters.modelPlaceholder")}
          value={modelInput.text}
          onChange={(e) => modelInput.onChange(e.target.value)}
        />
        <InputGroupAddon>
          <SearchIcon />
        </InputGroupAddon>
        {modelInput.text ? (
          <InputGroupAddon align="inline-end">
            <InputGroupButton
              aria-label={t("common:actions.clear")}
              onClick={() => modelInput.clear()}
            >
              <XIcon />
            </InputGroupButton>
          </InputGroupAddon>
        ) : null}
      </InputGroup>
      <OptionSelect
        className="w-40"
        label={t("llmUsage:requests.filters.status")}
        value={search.status ?? ALL}
        options={[
          { value: ALL, label: t("llmUsage:requests.filters.allStatuses") },
          ...LLM_REQUEST_STATUSES.map((value) => ({
            value,
            label: t(`status:llmRequest.${value}`),
          })),
        ]}
        onChange={(value) => {
          const status = LLM_REQUEST_STATUSES.find((s) => s === value);
          setSearch({ status });
        }}
      />
      <OptionSelect
        className="w-40"
        label={t("llmUsage:requests.filters.errorClass")}
        value={search.error_class ?? ALL}
        options={[
          { value: ALL, label: t("llmUsage:requests.filters.allErrorClasses") },
          ...LLM_ERROR_CLASSES.map((value) => ({
            value,
            label: t(`llmUsage:requests.errorClasses.${value}`),
          })),
        ]}
        onChange={(value) => {
          const errorClass = LLM_ERROR_CLASSES.find((e) => e === value);
          setSearch({ error_class: errorClass });
        }}
      />
      <Button
        type="button"
        variant={search.retried ? "secondary" : "outline"}
        size="sm"
        onClick={() => setSearch({ retried: search.retried ? undefined : true })}
      >
        {t("llmUsage:requests.filters.retriedOnly")}
      </Button>
      <Button
        type="button"
        variant={autoRefresh ? "secondary" : "outline"}
        size="sm"
        onClick={() => setAutoRefresh((v) => !v)}
      >
        <RefreshCwIcon
          data-icon="inline-start"
          className={autoRefresh && requests.isFetching ? "animate-spin" : undefined}
        />
        {t("llmUsage:requests.filters.autoRefresh")}
      </Button>
      {search.virtual_key ? (
        <Badge variant="secondary" className="gap-1 font-mono text-xs">
          <span>{t("llmUsage:requests.diagnostics.virtualKey", { id: search.virtual_key })}</span>
          <button
            type="button"
            aria-label={`${t("common:actions.clear")} ${t("llmUsage:requests.diagnostics.virtualKey", { id: search.virtual_key })}`}
            className="rounded-xs hover:text-destructive focus-visible:ring-2 focus-visible:ring-ring"
            onClick={() => setSearch({ virtual_key: undefined })}
          >
            <XIcon className="size-3" />
          </button>
        </Badge>
      ) : null}
      {hasRequestFilters ? (
        <Button type="button" variant="ghost" size="sm" onClick={resetRequestFilters}>
          {t("common:actions.resetFilters")}
        </Button>
      ) : null}
      {search.virtual_key ? (
        <p className="w-full text-xs text-muted-foreground">
          {t("llmUsage:requests.diagnostics.virtualKeyTableOnlyNote")}
        </p>
      ) : null}
    </div>
  );

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("llmUsage:mine.title")} description={t("llmUsage:mine.description")} />
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div
          className="flex flex-wrap items-center gap-1.5"
          role="group"
          aria-label={t("llmUsage:filters.presets.label")}
        >
          {DATE_PRESETS.map((preset) => {
            const range = usagePresetRange(preset, timeZone);
            const active = from === range.from && to === range.to;
            return (
              <Button
                key={preset}
                type="button"
                variant={active ? "secondary" : "outline"}
                size="xs"
                onClick={() => setSearch({ from: range.from, to: range.to })}
              >
                {t(`llmUsage:filters.presets.${preset}`)}
              </Button>
            );
          })}
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("llmUsage:filters.granularity")}
          value={[effectiveGranularity]}
          onValueChange={(v) => {
            const next = v[0];
            if (next === "day") setSearch({ granularity: undefined });
            else if (next === "hour" && hourlyAllowed) setSearch({ granularity: "hour" });
          }}
        >
          <ToggleGroupItem value="day">{t("llmUsage:filters.granularityDay")}</ToggleGroupItem>
          <ToggleGroupItem
            value="hour"
            disabled={!hourlyAllowed}
            title={!hourlyAllowed ? t("llmUsage:filters.hourlyLimitHint") : undefined}
          >
            {t("llmUsage:filters.granularityHour")}
          </ToggleGroupItem>
        </ToggleGroup>
      </div>
      <FieldGroup className="grid gap-3 sm:grid-cols-3">
        {tenants.length > 1 ? (
          <Field>
            <FieldLabel>{t("llmUsage:filters.tenant")}</FieldLabel>
            <OptionSelect
              label={t("llmUsage:filters.tenant")}
              value={tenant}
              options={tenants.map((m) => ({ value: m.slug, label: m.name }))}
              onChange={(v) => setSearch({ tenant: v, virtual_key: undefined })}
            />
          </Field>
        ) : null}
        <Field data-invalid={!valid}>
          <FieldLabel htmlFor="my-llm-from">{t("llmUsage:filters.from")}</FieldLabel>
          <Input
            id="my-llm-from"
            type="date"
            value={from}
            aria-invalid={!valid}
            onChange={(e) => setSearch({ from: e.target.value })}
          />
        </Field>
        <Field data-invalid={!valid}>
          <FieldLabel htmlFor="my-llm-to">{t("llmUsage:filters.to")}</FieldLabel>
          <Input
            id="my-llm-to"
            type="date"
            value={to}
            aria-invalid={!valid}
            onChange={(e) => setSearch({ to: e.target.value })}
          />
        </Field>
      </FieldGroup>
      <p className="-mt-3 text-xs text-muted-foreground">
        {t("llmUsage:timezone", { tz: timeZone })}
      </p>
      {!valid ? <FieldError>{t("llmUsage:invalidRange")}</FieldError> : null}
      {valid && tenant ? (
        <>
          {overview.error ? (
            <ErrorAlert error={overview.error} onRetry={() => void overview.refetch()} />
          ) : (
            <section aria-label={t("llmUsage:totals")} className="flex flex-col gap-2">
              <div className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-3">
                {overview.isPending
                  ? Array.from({ length: 4 }, (_, i) => (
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
                              <Badge variant="outline">{t("llmUsage:cost.badge")}</Badge>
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
              {totalCost ? (
                <p className="text-xs text-muted-foreground">{t("llmUsage:cost.note")}</p>
              ) : null}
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
                  ? (`llmUsage:trend.${key}Hourly` as const)
                  : (`llmUsage:trend.${key}` as const);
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
            data={requests.data?.items}
            isPending={requests.isPending}
            error={requests.error}
            onRetry={() => void requests.refetch()}
            getRowId={(row) => row.request_id}
            pagination={pagination}
            toolbar={toolbar}
            empty={{
              icon: ListIcon,
              title: t("llmUsage:requests.empty.title"),
              description: t("llmUsage:requests.empty.description"),
            }}
          />
        </>
      ) : !tenant ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <BarChart3Icon />
            </EmptyMedia>
            <EmptyTitle>{t("llmUsage:mine.noTenantTitle")}</EmptyTitle>
            <EmptyDescription>{t("llmUsage:mine.noTenantDescription")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : null}
    </div>
  );
}
