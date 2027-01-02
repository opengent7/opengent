import type { components } from "@opengent/sdk";
import { memo } from "react";
import { useTranslation } from "react-i18next";

import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  BarChart,
  type BarChartSeries,
  type ChartConfig,
  ChartContainer,
} from "~/components/ui/chart";
import { Skeleton } from "~/components/ui/skeleton";
import { formatCurrency, formatHourBucket } from "~/features/usage/format";
import { formatCompactNumber, formatMonthDay } from "~/lib/format";

type LlmOverview = components["schemas"]["LlmUsageOverview"];
type LlmCost = components["schemas"]["LlmUsageCost"];

export const MAX_CHART_BUCKETS = 90;

const Y_AXIS_WIDTH = 56;
const COST_Y_AXIS_WIDTH = 64;
const DAILY_LABEL_WIDTH_PX = 58;
const HOURLY_LABEL_WIDTH_PX = 84;
const DAILY_AXIS_MAX_TICKS = 7;
const HOURLY_AXIS_MAX_TICKS = 5;
const MAX_COST_AXIS_FORMATTER_CACHE = 32;
const costAxisFormatterCache = new Map<string, Intl.NumberFormat>();

function getCostAxisFormatter(
  locale: string,
  kind: "zero" | "standard" | "compact",
): Intl.NumberFormat {
  const cacheKey = `${locale}\u0000${kind}`;
  const existing = costAxisFormatterCache.get(cacheKey);
  if (existing) return existing;
  const options: Intl.NumberFormatOptions =
    kind === "zero"
      ? { style: "currency", currency: "USD", maximumFractionDigits: 0 }
      : kind === "compact"
        ? {
            style: "currency",
            currency: "USD",
            notation: "compact",
            minimumFractionDigits: 0,
            maximumFractionDigits: 1,
          }
        : {
            style: "currency",
            currency: "USD",
            minimumFractionDigits: 0,
            maximumFractionDigits: 2,
          };
  const fmt = new Intl.NumberFormat(locale, options);
  if (costAxisFormatterCache.size >= MAX_COST_AXIS_FORMATTER_CACHE) {
    const oldest = costAxisFormatterCache.keys().next().value;
    if (oldest !== undefined) costAxisFormatterCache.delete(oldest);
  }
  costAxisFormatterCache.set(cacheKey, fmt);
  return fmt;
}

export function formatCompactCurrencyAxis(value: number, locale: string): string {
  if (!Number.isFinite(value) || value === 0) {
    try {
      return getCostAxisFormatter(locale, "zero").format(0);
    } catch {
      return "USD 0";
    }
  }
  const abs = Math.abs(value);
  if (abs < 1) {
    return formatCurrency(String(value), locale);
  }
  try {
    return getCostAxisFormatter(locale, abs >= 1000 ? "compact" : "standard").format(value);
  } catch {
    return formatCurrency(String(value), locale);
  }
}

const NON_SUMMABLE_BUCKET_KEYS = new Set([
  "idx",
  "date",
  "tooltipLabel",
  "startLabel",
  "endLabel",
  "bucketCount",
]);

function safeFiniteNumber(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

function estimatedUSD(cost: LlmCost | undefined) {
  return cost?.estimated.find((item) => item.currency === "USD");
}

export function formatTrendBucketShort(
  startLabel: string,
  endLabel: string,
  isLastBucket: boolean,
): string {
  return isLastBucket ? endLabel : startLabel;
}

export function formatTrendBucketLabel(
  startLabel: string,
  endLabel: string,
  count: number,
): string {
  if (count <= 1 || startLabel === endLabel) {
    return startLabel;
  }
  return `${startLabel} – ${endLabel}`;
}

export type TrendSeriesPoint = {
  date: string;
  idx?: number;
  tooltipLabel?: string;
  bucketCount?: number;
  [key: string]: unknown;
};

export type LlmTrendPoint = {
  idx: number;
  date: string;
  tooltipLabel: string;
  bucketCount: number;
  requests: number;
  tokens: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost: number;
};

const LLM_SERIES_BY_KEY: Record<
  "requests" | "tokens" | "cost",
  readonly BarChartSeries<LlmTrendPoint>[]
> = {
  requests: [{ dataKey: "requests" }],
  tokens: [{ dataKey: "tokens" }],
  cost: [{ dataKey: "cost" }],
};

export function bucketTrendSeries<T extends TrendSeriesPoint>(
  points: readonly T[],
  maxBuckets = MAX_CHART_BUCKETS,
): readonly T[] {
  const total = points.length;
  if (total === 0) {
    return [];
  }
  const limit =
    Number.isFinite(maxBuckets) && maxBuckets >= 1 ? Math.floor(maxBuckets) : MAX_CHART_BUCKETS;
  if (total <= limit) {
    return points;
  }

  const bucketed: T[] = [];
  for (let b = 0; b < limit; b++) {
    const start = Math.floor((b * total) / limit);
    const end = Math.floor(((b + 1) * total) / limit);
    const first = points[start]!;
    const last = points[end - 1]!;
    const count = end - start;
    const startLabel = first.date;
    const endLabel = last.date;

    const merged: Record<string, unknown> = {
      ...first,
      idx: b,
      date: formatTrendBucketShort(startLabel, endLabel, b === limit - 1),
      tooltipLabel: formatTrendBucketLabel(startLabel, endLabel, count),
      bucketCount: count,
    };

    const summedKeys = new Set<string>();
    for (let i = start; i < end; i++) {
      const point = points[i]!;
      for (const [field, rawValue] of Object.entries(point)) {
        if (NON_SUMMABLE_BUCKET_KEYS.has(field)) continue;
        if (typeof rawValue === "number") {
          if (!summedKeys.has(field)) {
            summedKeys.add(field);
            merged[field] = 0;
          }
          merged[field] = (merged[field] as number) + safeFiniteNumber(rawValue);
        }
      }
    }

    bucketed.push(merged as T);
  }
  return bucketed;
}

type RawTrendItem = {
  metrics: components["schemas"]["LlmUsageMetrics"];
  cost?: LlmCost;
};

function bucketRawTrendItems<TItem extends RawTrendItem>(
  items: readonly TItem[],
  formatLabel: (item: TItem) => string,
): LlmTrendPoint[] {
  const total = items.length;
  if (total === 0) return [];

  if (total <= MAX_CHART_BUCKETS) {
    const out = new Array<LlmTrendPoint>(total);
    for (let i = 0; i < total; i++) {
      const item = items[i]!;
      const label = formatLabel(item);
      const inputTokens = safeFiniteNumber(item.metrics.input_tokens);
      const outputTokens = safeFiniteNumber(item.metrics.output_tokens);
      const cacheReadTokens = safeFiniteNumber(item.metrics.cache_read_tokens);
      const cacheWriteTokens = safeFiniteNumber(item.metrics.cache_write_tokens);
      out[i] = {
        idx: i,
        date: label,
        tooltipLabel: label,
        bucketCount: 1,
        requests: safeFiniteNumber(item.metrics.request_count),
        tokens: inputTokens + outputTokens + cacheReadTokens + cacheWriteTokens,
        input_tokens: inputTokens,
        output_tokens: outputTokens,
        cache_read_tokens: cacheReadTokens,
        cache_write_tokens: cacheWriteTokens,
        cost: safeFiniteNumber(Number(estimatedUSD(item.cost)?.amount ?? 0)),
      };
    }
    return out;
  }

  const out = new Array<LlmTrendPoint>(MAX_CHART_BUCKETS);
  for (let b = 0; b < MAX_CHART_BUCKETS; b++) {
    const start = Math.floor((b * total) / MAX_CHART_BUCKETS);
    const end = Math.floor(((b + 1) * total) / MAX_CHART_BUCKETS);
    const count = end - start;
    let requests = 0;
    let inputTokens = 0;
    let outputTokens = 0;
    let cacheReadTokens = 0;
    let cacheWriteTokens = 0;
    let cost = 0;
    for (let i = start; i < end; i++) {
      const item = items[i]!;
      requests += safeFiniteNumber(item.metrics.request_count);
      inputTokens += safeFiniteNumber(item.metrics.input_tokens);
      outputTokens += safeFiniteNumber(item.metrics.output_tokens);
      cacheReadTokens += safeFiniteNumber(item.metrics.cache_read_tokens);
      cacheWriteTokens += safeFiniteNumber(item.metrics.cache_write_tokens);
      cost += safeFiniteNumber(Number(estimatedUSD(item.cost)?.amount ?? 0));
    }
    const startLabel = formatLabel(items[start]!);
    const endLabel = end - 1 === start ? startLabel : formatLabel(items[end - 1]!);
    out[b] = {
      idx: b,
      date: formatTrendBucketShort(startLabel, endLabel, b === MAX_CHART_BUCKETS - 1),
      tooltipLabel: formatTrendBucketLabel(startLabel, endLabel, count),
      bucketCount: count,
      requests,
      tokens: inputTokens + outputTokens + cacheReadTokens + cacheWriteTokens,
      input_tokens: inputTokens,
      output_tokens: outputTokens,
      cache_read_tokens: cacheReadTokens,
      cache_write_tokens: cacheWriteTokens,
      cost,
    };
  }
  return out;
}

export function buildLlmTrendSeries(
  daily: LlmOverview["daily"] | undefined,
  hourly: LlmOverview["hourly"] | undefined,
  useHourlySeries: boolean,
  locale: string,
  tz: string,
): LlmTrendPoint[] {
  return useHourlySeries
    ? bucketRawTrendItems(hourly ?? [], (bucket) => formatHourBucket(bucket.hour, locale, tz))
    : bucketRawTrendItems(daily ?? [], (day) =>
        formatMonthDay(`${day.date}T00:00:00Z`, locale, "UTC"),
      );
}

const formatTrendTooltipLabel = (datum: LlmTrendPoint) => datum.tooltipLabel || datum.date;

type LlmTrendChartsBodyProps = {
  trend: LlmTrendPoint[];
  chartConfig: ChartConfig;
  useHourlySeries: boolean;
  costVisible: boolean;
  isPending: boolean;
  locale: string;
};

const LlmTrendChartsBody = memo(function LlmTrendChartsBody({
  trend,
  chartConfig,
  useHourlySeries,
  costVisible,
  isPending,
  locale,
}: LlmTrendChartsBodyProps) {
  const { t } = useTranslation("llmUsage");
  const chartKeys = costVisible
    ? (["requests", "tokens", "cost"] as const)
    : (["requests", "tokens"] as const);
  const formatYAxisCount = (v: number) => formatCompactNumber(v, locale);
  const formatYAxisCost = (v: number) => formatCompactCurrencyAxis(v, locale);
  const formatCostTooltipValue = (val: number | string) => formatCurrency(String(val), locale);

  return (
    <div
      className={chartKeys.length === 3 ? "grid gap-4 lg:grid-cols-3" : "grid gap-4 lg:grid-cols-2"}
    >
      {chartKeys.map((key) => {
        const titleKey = useHourlySeries
          ? (`trend.${key}Hourly` as const)
          : (`trend.${key}` as const);
        const title = t(titleKey);
        return (
          <Card key={key}>
            <CardHeader>
              <CardTitle>{title}</CardTitle>
            </CardHeader>
            <CardContent>
              {isPending ? (
                <Skeleton className="h-56" />
              ) : (
                <ChartContainer
                  config={chartConfig}
                  className="aspect-auto h-56 w-full"
                  role="group"
                  aria-label={title}
                >
                  <BarChart
                    data={trend}
                    series={LLM_SERIES_BY_KEY[key]}
                    categoryKey="date"
                    ariaLabel={title}
                    maxBarSize={40}
                    yAxisWidth={key === "cost" ? COST_Y_AXIS_WIDTH : Y_AXIS_WIDTH}
                    xAxisLabelWidthPx={
                      useHourlySeries ? HOURLY_LABEL_WIDTH_PX : DAILY_LABEL_WIDTH_PX
                    }
                    xAxisMaxTicks={useHourlySeries ? HOURLY_AXIS_MAX_TICKS : DAILY_AXIS_MAX_TICKS}
                    valueTickFormatter={key === "cost" ? formatYAxisCost : formatYAxisCount}
                    tooltipLabelFormatter={formatTrendTooltipLabel}
                    tooltipValueFormatter={key === "cost" ? formatCostTooltipValue : undefined}
                  />
                </ChartContainer>
              )}
            </CardContent>
          </Card>
        );
      })}
    </div>
  );
});

type LlmTrendChartsGridProps = {
  daily: LlmOverview["daily"] | undefined;
  hourly: LlmOverview["hourly"] | undefined;
  effectiveGranularity: "day" | "hour";
  costVisible: boolean;
  isPending: boolean;
  locale: string;
  tz: string;
};

export const LlmTrendChartsGrid = memo(function LlmTrendChartsGrid({
  daily,
  hourly,
  effectiveGranularity,
  costVisible,
  isPending,
  locale,
  tz,
}: LlmTrendChartsGridProps) {
  const { t } = useTranslation("llmUsage");
  const useHourlySeries = effectiveGranularity === "hour" && (hourly?.length ?? 0) > 0;
  const trend = buildLlmTrendSeries(daily, hourly, useHourlySeries, locale, tz);
  const chartConfig = {
    requests: { label: t("metrics.requests"), color: "var(--chart-1)" },
    tokens: { label: t("metrics.tokens"), color: "var(--chart-2)" },
    cost: { label: t("cost.estimated"), color: "var(--chart-3)" },
  } satisfies ChartConfig;

  return (
    <LlmTrendChartsBody
      trend={trend}
      chartConfig={chartConfig}
      useHourlySeries={useHourlySeries}
      costVisible={costVisible}
      isPending={isPending}
      locale={locale}
    />
  );
});
