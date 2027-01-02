import type { components } from "@opengent/sdk";
import { memo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  CenteredAxisTick,
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
  computeAxisTickLayout,
  EdgeAlignedAxisTick,
  EMPTY_GRID_COORDINATES,
} from "~/components/ui/chart";
import { Skeleton } from "~/components/ui/skeleton";
import { formatCurrency, formatHourBucket } from "~/features/usage/format";
import { formatCompactNumber, formatMonthDay } from "~/lib/format";

type LlmOverview = components["schemas"]["LlmUsageOverview"];
type LlmCost = components["schemas"]["LlmUsageCost"];

export const MAX_CHART_BUCKETS = 90;

const Y_AXIS_WIDTH = 56;
const Y_AXIS_RESERVED_WIDTH = Y_AXIS_WIDTH + 10;
const DAILY_LABEL_WIDTH_PX = 58;
const HOURLY_LABEL_WIDTH_PX = 84;
const DAILY_AXIS_MAX_TICKS = 7;
const HOURLY_AXIS_MAX_TICKS = 5;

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

function formatTrendTooltipLabel(_value: unknown, payload?: readonly { payload?: unknown }[]) {
  const point = payload?.[0]?.payload as LlmTrendPoint | undefined;
  return String(point?.tooltipLabel ?? point?.date ?? "");
}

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
  const [containerWidth, setContainerWidth] = useState(0);
  const chartKeys = costVisible
    ? (["requests", "tokens", "cost"] as const)
    : (["requests", "tokens"] as const);
  const xAxisLayout = computeAxisTickLayout({
    count: trend.length,
    containerWidth,
    reservedWidth: Y_AXIS_RESERVED_WIDTH,
    labelWidthPx: useHourlySeries ? HOURLY_LABEL_WIDTH_PX : DAILY_LABEL_WIDTH_PX,
    maxTicksCap: useHourlySeries ? HOURLY_AXIS_MAX_TICKS : DAILY_AXIS_MAX_TICKS,
  });
  const handleChartResize = (width: number) => {
    setContainerWidth((prev) => (prev === width ? prev : width));
  };
  const formatXAxisTick = (idx: number | string) => trend[Number(idx)]?.date ?? "";
  const formatYAxisCount = (v: number) => formatCompactNumber(v, locale);
  const formatYAxisCost = (v: number) => formatCurrency(String(v), locale);
  const formatCostTooltipValue = (val: unknown) => (
    <span className="font-mono font-medium tabular-nums">
      {formatCurrency(String(val), locale)}
    </span>
  );

  return (
    <div
      className={chartKeys.length === 3 ? "grid gap-4 lg:grid-cols-3" : "grid gap-4 lg:grid-cols-2"}
    >
      {chartKeys.map((key, chartIndex) => {
        const titleKey = useHourlySeries
          ? (`trend.${key}Hourly` as const)
          : (`trend.${key}` as const);
        return (
          <Card key={key}>
            <CardHeader>
              <CardTitle>{t(titleKey)}</CardTitle>
            </CardHeader>
            <CardContent>
              {isPending ? (
                <Skeleton className="h-56" />
              ) : (
                <ChartContainer
                  config={chartConfig}
                  className="aspect-auto h-56 w-full"
                  aria-label={t(titleKey)}
                  onResize={chartIndex === 0 ? handleChartResize : undefined}
                >
                  <BarChart data={trend} accessibilityLayer>
                    <CartesianGrid
                      vertical={false}
                      verticalCoordinatesGenerator={EMPTY_GRID_COORDINATES}
                    />
                    <XAxis
                      dataKey="idx"
                      ticks={xAxisLayout.ticks}
                      interval={0}
                      tickFormatter={formatXAxisTick}
                      tick={xAxisLayout.alignEdges ? EdgeAlignedAxisTick : CenteredAxisTick}
                      tickLine={false}
                      axisLine={false}
                    />
                    <YAxis
                      interval={0}
                      tickLine={false}
                      axisLine={false}
                      width={Y_AXIS_WIDTH}
                      tickFormatter={key === "cost" ? formatYAxisCost : formatYAxisCount}
                    />
                    <ChartTooltip
                      isAnimationActive={false}
                      content={
                        <ChartTooltipContent
                          labelFormatter={formatTrendTooltipLabel}
                          formatter={key === "cost" ? formatCostTooltipValue : undefined}
                        />
                      }
                    />
                    <Bar
                      dataKey={key}
                      fill={`var(--color-${key})`}
                      radius={0}
                      maxBarSize={40}
                      isAnimationActive={false}
                    />
                  </BarChart>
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
