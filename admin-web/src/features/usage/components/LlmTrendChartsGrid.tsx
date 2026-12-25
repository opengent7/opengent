import type { components } from "@opengent/sdk";
import { memo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
  computeMaxAxisTicks,
  EdgeAlignedAxisTick,
  EMPTY_GRID_COORDINATES,
  sampleAxisTickIndices,
} from "~/components/ui/chart";
import { Skeleton } from "~/components/ui/skeleton";
import { formatCurrency, formatHourBucket } from "~/features/usage/format";
import { formatCompactNumber, formatMonthDay } from "~/lib/format";

type LlmOverview = components["schemas"]["LlmUsageOverview"];
type LlmMetrics = components["schemas"]["LlmUsageMetrics"];
type LlmCost = components["schemas"]["LlmUsageCost"];

const ANIMATION_POINT_LIMIT = 30;
const Y_AXIS_WIDTH = 56;
const Y_AXIS_RESERVED_WIDTH = Y_AXIS_WIDTH + 10;
const DAILY_LABEL_WIDTH_PX = 58;
const HOURLY_LABEL_WIDTH_PX = 84;
const DAILY_AXIS_MAX_TICKS = 7;
const HOURLY_AXIS_MAX_TICKS = 5;

function tokenTotal(m: LlmMetrics): number {
  return m.input_tokens + m.output_tokens + m.cache_read_tokens + m.cache_write_tokens;
}

function estimatedUSD(cost: LlmCost | undefined) {
  return cost?.estimated.find((item) => item.currency === "USD");
}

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
  const [containerWidth, setContainerWidth] = useState(0);
  const useHourlySeries = effectiveGranularity === "hour" && (hourly?.length ?? 0) > 0;
  const trend = useHourlySeries
    ? (hourly ?? []).map((bucket, idx) => ({
        idx,
        date: formatHourBucket(bucket.hour, locale, tz),
        requests: bucket.metrics.request_count,
        tokens: tokenTotal(bucket.metrics),
        cost: Number(estimatedUSD(bucket.cost)?.amount ?? 0),
      }))
    : (daily ?? []).map((day, idx) => ({
        idx,
        date: formatMonthDay(`${day.date}T00:00:00Z`, locale, "UTC"),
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
  const animationActive = trend.length <= ANIMATION_POINT_LIMIT ? "auto" : false;
  const maxTicks = computeMaxAxisTicks(
    containerWidth,
    Y_AXIS_RESERVED_WIDTH,
    useHourlySeries ? HOURLY_LABEL_WIDTH_PX : DAILY_LABEL_WIDTH_PX,
    useHourlySeries ? HOURLY_AXIS_MAX_TICKS : DAILY_AXIS_MAX_TICKS,
  );
  const xAxisTicks = sampleAxisTickIndices(trend.length, maxTicks);
  const handleChartResize = (width: number) => {
    setContainerWidth((prev) => {
      if (prev === 0) return width;
      const nextDaily = computeMaxAxisTicks(
        width,
        Y_AXIS_RESERVED_WIDTH,
        DAILY_LABEL_WIDTH_PX,
        DAILY_AXIS_MAX_TICKS,
      );
      const prevDaily = computeMaxAxisTicks(
        prev,
        Y_AXIS_RESERVED_WIDTH,
        DAILY_LABEL_WIDTH_PX,
        DAILY_AXIS_MAX_TICKS,
      );
      const nextHourly = computeMaxAxisTicks(
        width,
        Y_AXIS_RESERVED_WIDTH,
        HOURLY_LABEL_WIDTH_PX,
        HOURLY_AXIS_MAX_TICKS,
      );
      const prevHourly = computeMaxAxisTicks(
        prev,
        Y_AXIS_RESERVED_WIDTH,
        HOURLY_LABEL_WIDTH_PX,
        HOURLY_AXIS_MAX_TICKS,
      );
      return nextDaily !== prevDaily || nextHourly !== prevHourly ? width : prev;
    });
  };

  return (
    <div
      className={chartKeys.length === 3 ? "grid gap-4 lg:grid-cols-3" : "grid gap-4 lg:grid-cols-2"}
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
              {isPending ? (
                <Skeleton className="h-56" />
              ) : (
                <ChartContainer
                  config={chartConfig}
                  className="aspect-auto h-56 w-full"
                  aria-label={t(titleKey)}
                  onResize={handleChartResize}
                >
                  <BarChart data={trend} accessibilityLayer>
                    <CartesianGrid
                      vertical={false}
                      verticalCoordinatesGenerator={EMPTY_GRID_COORDINATES}
                    />
                    <XAxis
                      dataKey="idx"
                      ticks={xAxisTicks}
                      interval={0}
                      tickFormatter={(idx) => trend[Number(idx)]?.date ?? ""}
                      tick={EdgeAlignedAxisTick}
                      tickLine={false}
                      axisLine={false}
                    />
                    <YAxis
                      interval={0}
                      tickLine={false}
                      axisLine={false}
                      width={Y_AXIS_WIDTH}
                      tickFormatter={(v: number) =>
                        key === "cost"
                          ? formatCurrency(String(v), locale)
                          : formatCompactNumber(v, locale)
                      }
                    />
                    <ChartTooltip
                      content={
                        <ChartTooltipContent
                          labelFormatter={(_value, payload) =>
                            String(
                              (payload?.[0]?.payload as { date?: string } | undefined)?.date ?? "",
                            )
                          }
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
                      radius={0}
                      maxBarSize={40}
                      isAnimationActive={animationActive}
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
