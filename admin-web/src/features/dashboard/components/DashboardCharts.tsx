import {
  BarChart,
  type BarChartSeries,
  type ChartConfig,
  ChartContainer,
} from "~/components/ui/chart";

const TREND_Y_AXIS_WIDTH = 32;
const TREND_LABEL_WIDTH_PX = 58;
const TREND_MAX_TICKS = 8;
const CAPACITY_Y_AXIS_WIDTH = 96;
const CAPACITY_Y_AXIS_MAX_TICKS = 6;
const CAPACITY_WIDE_TICKS = [0, 25, 50, 75, 100] as const;
const CAPACITY_NARROW_TICKS = [0, 50, 100] as const;
const CAPACITY_COMPACT_TICKS = [0, 100] as const;
const CAPACITY_DOMAIN = [0, 100] as const;

export const DASHBOARD_TREND_MAX_BUCKETS = 90;
export const CAPACITY_MAX_TARGETS = 20;

export type TrendPoint = { day: string; hours: number };
export type BucketedTrendPoint = {
  day: string;
  tooltipLabel: string;
  hours: number;
  bucketCount: number;
};
export type CapacityPoint = { name: string; cpu: number; memory: number };

const TREND_SERIES: readonly BarChartSeries<BucketedTrendPoint>[] = [{ dataKey: "hours" }];
const CAPACITY_SERIES: readonly BarChartSeries<CapacityPoint>[] = [
  { dataKey: "cpu" },
  { dataKey: "memory" },
];

function safeFiniteNumber(value: number): number {
  return Number.isFinite(value) ? value : 0;
}

export function bucketDashboardTrend(
  data: readonly TrendPoint[],
  maxBuckets = DASHBOARD_TREND_MAX_BUCKETS,
): BucketedTrendPoint[] {
  const total = data.length;
  if (total === 0) return [];
  const limit =
    Number.isFinite(maxBuckets) && maxBuckets >= 1
      ? Math.floor(maxBuckets)
      : DASHBOARD_TREND_MAX_BUCKETS;

  if (total <= limit) {
    return data.map((point) => ({
      day: point.day,
      tooltipLabel: point.day,
      hours: safeFiniteNumber(point.hours),
      bucketCount: 1,
    }));
  }

  const out: BucketedTrendPoint[] = [];
  for (let b = 0; b < limit; b++) {
    const start = Math.floor((b * total) / limit);
    const end = Math.floor(((b + 1) * total) / limit);
    let hours = 0;
    for (let i = start; i < end; i++) {
      hours += safeFiniteNumber(data[i]!.hours);
    }
    const startLabel = data[start]!.day;
    const endLabel = data[end - 1]!.day;
    const count = end - start;
    out.push({
      day: b === limit - 1 ? endLabel : startLabel,
      tooltipLabel:
        count > 1 && startLabel !== endLabel ? `${startLabel} – ${endLabel}` : startLabel,
      hours,
      bucketCount: count,
    });
  }
  return out;
}

function selectCapacityPercentTicks(plotWidth: number): readonly number[] {
  if (plotWidth >= 260) return CAPACITY_WIDE_TICKS;
  if (plotWidth >= 100) return CAPACITY_NARROW_TICKS;
  return CAPACITY_COMPACT_TICKS;
}

export function selectTopCapacityTargets(
  data: readonly CapacityPoint[],
  limit = CAPACITY_MAX_TARGETS,
): CapacityPoint[] {
  if (data.length <= limit) return [...data];
  return data
    .map((point, index) => ({ point, index, peak: Math.max(point.cpu, point.memory) }))
    .sort((a, b) => b.peak - a.peak || a.index - b.index)
    .slice(0, limit)
    .map((entry) => entry.point);
}

const formatPercentTick = (value: number) => `${value}%`;
const formatPercentTooltipValue = (value: number | string) => `${value}%`;
const formatTrendTooltipLabel = (datum: BucketedTrendPoint) => datum.tooltipLabel;
const formatCapacityTooltipLabel = (datum: CapacityPoint) => datum.name;

export function DashboardTrendChart({
  data,
  config,
  ariaLabel,
  maxBarSize,
  maxBuckets = DASHBOARD_TREND_MAX_BUCKETS,
}: {
  data: TrendPoint[];
  config: ChartConfig;
  ariaLabel: string;
  maxBarSize: number;
  maxBuckets?: number;
}) {
  const seriesData = bucketDashboardTrend(data, maxBuckets);

  return (
    <ChartContainer config={config} className="h-56 w-full" role="group" aria-label={ariaLabel}>
      <BarChart
        data={seriesData}
        series={TREND_SERIES}
        categoryKey="day"
        ariaLabel={ariaLabel}
        maxBarSize={maxBarSize}
        yAxisWidth={TREND_Y_AXIS_WIDTH}
        xAxisLabelWidthPx={TREND_LABEL_WIDTH_PX}
        xAxisMaxTicks={TREND_MAX_TICKS}
        tooltipLabelFormatter={formatTrendTooltipLabel}
      />
    </ChartContainer>
  );
}

export function DashboardCapacityChart({
  data,
  config,
  ariaLabel,
}: {
  data: CapacityPoint[];
  config: ChartConfig;
  ariaLabel: string;
}) {
  const visibleData = selectTopCapacityTargets(data);

  return (
    <ChartContainer config={config} className="h-48 w-full" role="group" aria-label={ariaLabel}>
      <BarChart
        data={visibleData}
        series={CAPACITY_SERIES}
        categoryKey="name"
        layout="vertical"
        ariaLabel={ariaLabel}
        maxBarSize={40}
        yAxisWidth={CAPACITY_Y_AXIS_WIDTH}
        yAxisMaxTicks={CAPACITY_Y_AXIS_MAX_TICKS}
        valueDomain={CAPACITY_DOMAIN}
        valueTicks={selectCapacityPercentTicks}
        valueTickFormatter={formatPercentTick}
        tooltipLabelFormatter={formatCapacityTooltipLabel}
        tooltipValueFormatter={formatPercentTooltipValue}
      />
    </ChartContainer>
  );
}
