import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
} from "~/components/ui/chart";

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
  return (
    <ChartContainer config={config} className="h-56 w-full" role="img" aria-label={ariaLabel}>
      <BarChart data={data}>
        <CartesianGrid vertical={false} />
        <XAxis dataKey="day" tickLine={false} axisLine={false} />
        <YAxis tickLine={false} axisLine={false} width={32} />
        <ChartTooltip content={<ChartTooltipContent />} />
        <Bar dataKey="hours" fill="var(--color-hours)" radius={0} maxBarSize={maxBarSize} />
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
  return (
    <ChartContainer config={config} className="h-48 w-full" role="img" aria-label={ariaLabel}>
      <BarChart data={data} layout="vertical">
        <CartesianGrid horizontal={false} />
        <XAxis type="number" domain={[0, 100]} unit="%" tickLine={false} axisLine={false} />
        <YAxis type="category" dataKey="name" tickLine={false} axisLine={false} width={96} />
        <ChartTooltip content={<ChartTooltipContent />} />
        <Bar dataKey="cpu" fill="var(--color-cpu)" radius={0} maxBarSize={40} />
        <Bar dataKey="memory" fill="var(--color-memory)" radius={0} maxBarSize={40} />
      </BarChart>
    </ChartContainer>
  );
}
