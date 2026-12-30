import { useState } from "react";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import {
  CenteredAxisTick,
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
  computeAxisTickLayout,
  EdgeAlignedAxisTick,
  EMPTY_GRID_COORDINATES,
  sampleAxisTickIndices,
} from "~/components/ui/chart";

const ANIMATION_POINT_LIMIT = 30;
const TREND_Y_AXIS_WIDTH = 32;
const TREND_RESERVED_WIDTH = TREND_Y_AXIS_WIDTH + 10;
const TREND_LABEL_WIDTH_PX = 58;
const TREND_MAX_TICKS = 8;
const CAPACITY_Y_AXIS_WIDTH = 96;
const CAPACITY_RESERVED_WIDTH = CAPACITY_Y_AXIS_WIDTH + 10;
const CAPACITY_Y_AXIS_MAX_TICKS = 6;
const CAPACITY_WIDE_TICKS = [0, 25, 50, 75, 100];
const CAPACITY_NARROW_TICKS = [0, 50, 100];
const CAPACITY_COMPACT_TICKS = [0, 100];

function selectCapacityPercentTicks(containerWidth: number): number[] {
  const plotWidth = Math.max(0, containerWidth - CAPACITY_RESERVED_WIDTH);
  if (plotWidth >= 260) return CAPACITY_WIDE_TICKS;
  if (plotWidth >= 100) return CAPACITY_NARROW_TICKS;
  return CAPACITY_COMPACT_TICKS;
}

export type TrendPoint = { day: string; hours: number };
export type CapacityPoint = { name: string; cpu: number; memory: number };

export const CAPACITY_MAX_TARGETS = 20;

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

export function DashboardTrendChart({
  data,
  config,
  ariaLabel,
  maxBarSize,
}: {
  data: TrendPoint[];
  config: ChartConfig;
  ariaLabel: string;
  maxBarSize: number;
}) {
  const [containerWidth, setContainerWidth] = useState(0);
  const indexedData = data.map((point, idx) => ({ ...point, idx }));
  const xAxisLayout = computeAxisTickLayout({
    count: data.length,
    containerWidth,
    reservedWidth: TREND_RESERVED_WIDTH,
    labelWidthPx: TREND_LABEL_WIDTH_PX,
    maxTicksCap: TREND_MAX_TICKS,
  });
  const animationActive = data.length <= ANIMATION_POINT_LIMIT ? "auto" : false;

  return (
    <ChartContainer
      config={config}
      className="h-56 w-full"
      role="img"
      aria-label={ariaLabel}
      onResize={(width) => {
        setContainerWidth((prev) => (prev === width ? prev : width));
      }}
    >
      <BarChart data={indexedData}>
        <CartesianGrid vertical={false} verticalCoordinatesGenerator={EMPTY_GRID_COORDINATES} />
        <XAxis
          dataKey="idx"
          ticks={xAxisLayout.ticks}
          interval={0}
          tickFormatter={(idx) => data[Number(idx)]?.day ?? ""}
          tick={xAxisLayout.alignEdges ? EdgeAlignedAxisTick : CenteredAxisTick}
          tickLine={false}
          axisLine={false}
        />
        <YAxis interval={0} tickLine={false} axisLine={false} width={TREND_Y_AXIS_WIDTH} />
        <ChartTooltip
          content={
            <ChartTooltipContent
              labelFormatter={(_value, payload) =>
                String((payload?.[0]?.payload as TrendPoint | undefined)?.day ?? "")
              }
            />
          }
        />
        <Bar
          dataKey="hours"
          fill="var(--color-hours)"
          radius={0}
          maxBarSize={maxBarSize}
          isAnimationActive={animationActive}
        />
      </BarChart>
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
  const [containerWidth, setContainerWidth] = useState(0);
  const visibleData = selectTopCapacityTargets(data);
  const indexedData = visibleData.map((point, idx) => ({ ...point, idx }));
  const xAxisTicks = selectCapacityPercentTicks(containerWidth);
  const yAxisTicks = sampleAxisTickIndices(visibleData.length, CAPACITY_Y_AXIS_MAX_TICKS);
  const animationActive = data.length <= ANIMATION_POINT_LIMIT ? "auto" : false;

  return (
    <ChartContainer
      config={config}
      className="h-48 w-full"
      role="img"
      aria-label={ariaLabel}
      onResize={(width) => {
        setContainerWidth((prev) => (prev === width ? prev : width));
      }}
    >
      <BarChart data={indexedData} layout="vertical">
        <CartesianGrid horizontal={false} horizontalCoordinatesGenerator={EMPTY_GRID_COORDINATES} />
        <XAxis
          type="number"
          domain={[0, 100]}
          ticks={xAxisTicks}
          interval={0}
          tickFormatter={(value) => `${value}%`}
          tick={EdgeAlignedAxisTick}
          tickLine={false}
          axisLine={false}
        />
        <YAxis
          type="category"
          dataKey="idx"
          ticks={yAxisTicks}
          interval={0}
          tickFormatter={(idx) => visibleData[Number(idx)]?.name ?? ""}
          tickLine={false}
          axisLine={false}
          width={CAPACITY_Y_AXIS_WIDTH}
        />
        <ChartTooltip
          content={
            <ChartTooltipContent
              labelFormatter={(_value, payload) =>
                String((payload?.[0]?.payload as CapacityPoint | undefined)?.name ?? "")
              }
            />
          }
        />
        <Bar
          dataKey="cpu"
          fill="var(--color-cpu)"
          radius={0}
          maxBarSize={40}
          isAnimationActive={animationActive}
        />
        <Bar
          dataKey="memory"
          fill="var(--color-memory)"
          radius={0}
          maxBarSize={40}
          isAnimationActive={animationActive}
        />
      </BarChart>
    </ChartContainer>
  );
}
