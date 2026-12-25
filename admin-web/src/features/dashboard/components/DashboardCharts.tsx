import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
  computeAxisTickInterval,
  EMPTY_GRID_COORDINATES,
} from "~/components/ui/chart";

const ANIMATION_POINT_LIMIT = 30;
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
  const xAxisInterval = computeAxisTickInterval(data.length);
  const animateBars = data.length <= ANIMATION_POINT_LIMIT;

  return (
    <ChartContainer config={config} className="h-56 w-full" role="img" aria-label={ariaLabel}>
      <BarChart data={data}>
        <CartesianGrid vertical={false} verticalCoordinatesGenerator={EMPTY_GRID_COORDINATES} />
        <XAxis dataKey="day" interval={xAxisInterval} tickLine={false} axisLine={false} />
        <YAxis interval={0} tickLine={false} axisLine={false} width={32} />
        <ChartTooltip content={<ChartTooltipContent />} />
        <Bar
          dataKey="hours"
          fill="var(--color-hours)"
          radius={0}
          maxBarSize={maxBarSize}
          isAnimationActive={animateBars}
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
  const yAxisInterval = computeAxisTickInterval(data.length, CAPACITY_Y_AXIS_MAX_TICKS);
  const animateBars = data.length <= ANIMATION_POINT_LIMIT;

  return (
    <ChartContainer config={config} className="h-48 w-full" role="img" aria-label={ariaLabel}>
      <BarChart data={data} layout="vertical">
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
          dataKey="name"
          interval={yAxisInterval}
          tickLine={false}
          axisLine={false}
          width={96}
        />
        <ChartTooltip content={<ChartTooltipContent />} />
        <Bar
          dataKey="cpu"
          fill="var(--color-cpu)"
          radius={0}
          maxBarSize={40}
          isAnimationActive={animateBars}
        />
        <Bar
          dataKey="memory"
          fill="var(--color-memory)"
          radius={0}
          maxBarSize={40}
          isAnimationActive={animateBars}
        />
      </BarChart>
    </ChartContainer>
  );
}
