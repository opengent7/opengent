import { useState } from "react";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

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

const ANIMATION_POINT_LIMIT = 30;
const TREND_Y_AXIS_WIDTH = 32;
const TREND_RESERVED_WIDTH = TREND_Y_AXIS_WIDTH + 10;
const TREND_LABEL_WIDTH_PX = 58;
const TREND_MAX_TICKS = 8;
const CAPACITY_Y_AXIS_MAX_TICKS = 6;

export type TrendPoint = { day: string; hours: number };
export type CapacityPoint = { name: string; cpu: number; memory: number };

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
  const [maxTicks, setMaxTicks] = useState(2);
  const indexedData = data.map((point, idx) => ({ ...point, idx }));
  const xAxisTicks = sampleAxisTickIndices(data.length, maxTicks);
  const animationActive = data.length <= ANIMATION_POINT_LIMIT ? "auto" : false;

  return (
    <ChartContainer
      config={config}
      className="h-56 w-full"
      role="img"
      aria-label={ariaLabel}
      onResize={(width) => {
        const next = computeMaxAxisTicks(
          width,
          TREND_RESERVED_WIDTH,
          TREND_LABEL_WIDTH_PX,
          TREND_MAX_TICKS,
        );
        setMaxTicks((prev) => (prev === next ? prev : next));
      }}
    >
      <BarChart data={indexedData}>
        <CartesianGrid vertical={false} verticalCoordinatesGenerator={EMPTY_GRID_COORDINATES} />
        <XAxis
          dataKey="idx"
          ticks={xAxisTicks}
          interval={0}
          tickFormatter={(idx) => data[Number(idx)]?.day ?? ""}
          tick={EdgeAlignedAxisTick}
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
  const indexedData = data.map((point, idx) => ({ ...point, idx }));
  const yAxisTicks = sampleAxisTickIndices(data.length, CAPACITY_Y_AXIS_MAX_TICKS);
  const animationActive = data.length <= ANIMATION_POINT_LIMIT ? "auto" : false;

  return (
    <ChartContainer config={config} className="h-48 w-full" role="img" aria-label={ariaLabel}>
      <BarChart data={indexedData} layout="vertical">
        <CartesianGrid horizontal={false} horizontalCoordinatesGenerator={EMPTY_GRID_COORDINATES} />
        <XAxis
          type="number"
          domain={[0, 100]}
          unit="%"
          interval={0}
          tickLine={false}
          axisLine={false}
        />
        <YAxis
          type="category"
          dataKey="idx"
          ticks={yAxisTicks}
          interval={0}
          tickFormatter={(idx) => data[Number(idx)]?.name ?? ""}
          tickLine={false}
          axisLine={false}
          width={96}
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
