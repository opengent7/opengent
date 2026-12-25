import type { AppIcon } from "~/components/icons";
import type { ReactNode } from "react";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
} from "~/components/ui/chart";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { formatNumber } from "~/lib/format";
import { cn } from "~/lib/utils";

export type OverviewTrendDays = 7 | 30;
export const OVERVIEW_TREND_DAYS: readonly OverviewTrendDays[] = [7, 30];

export type WakeDaySample = {
  wake_duration_ms: number;
  wake_duration_count: number;
  wake_failed_count?: number;
};

export function summarizeWakeStats(days: readonly WakeDaySample[]) {
  const stats = days.reduce(
    (sum, day) => ({
      totalMs: sum.totalMs + day.wake_duration_ms,
      succeeded: sum.succeeded + day.wake_duration_count,
      failed: sum.failed + (day.wake_failed_count ?? 0),
    }),
    { totalMs: 0, succeeded: 0, failed: 0 },
  );
  const totalWakeAttempts = stats.succeeded + stats.failed;
  const wakeRate =
    totalWakeAttempts > 0
      ? `${formatNumber(Math.round((stats.succeeded / totalWakeAttempts) * 1000) / 10)}%`
      : "—";
  const avgWakeSeconds =
    stats.succeeded > 0
      ? formatNumber(Math.round(stats.totalMs / stats.succeeded / 100) / 10)
      : "—";
  return { totalWakeAttempts, wakeRate, avgWakeSeconds };
}

export type InstanceStateKey = "running" | "hibernated" | "stopped" | "failed" | "other";

export function buildInstanceStateItems(
  byState: Readonly<Record<string, number>>,
  total: number,
): { key: InstanceStateKey; count: number }[] {
  const runningCount = byState.running ?? 0;
  const hibernatedCount = byState.hibernated ?? 0;
  const stoppedCount = byState.stopped ?? 0;
  const failedCount = (byState.failed ?? 0) + (byState.unavailable ?? 0);
  const otherCount = Math.max(
    0,
    total - runningCount - hibernatedCount - stoppedCount - failedCount,
  );
  return (
    [
      { key: "running", count: runningCount },
      { key: "hibernated", count: hibernatedCount },
      { key: "stopped", count: stoppedCount },
      { key: "failed", count: failedCount },
      { key: "other", count: otherCount },
    ] as const
  ).filter((s) => s.count > 0);
}

export type OverviewMetricProps = {
  icon: AppIcon;
  label: string;
  value: string;
  hint: ReactNode;
  footer?: ReactNode;
  loading: boolean;
  bad?: boolean;
  className?: string;
  stackedOnNarrow?: boolean;
  renderLink?: (body: ReactNode, className: string) => ReactNode;
};

export function OverviewMetric({
  icon: Icon,
  label,
  value,
  hint,
  footer,
  loading,
  bad,
  className,
  stackedOnNarrow = false,
  renderLink,
}: OverviewMetricProps) {
  const body = (
    <div
      className={cn(
        "flex h-full flex-col justify-between bg-card p-4 @5xl:p-5",
        stackedOnNarrow ? "gap-3 @5xl:gap-5" : "gap-4",
        footer && "pb-2 @5xl:pb-2.5",
        renderLink &&
          "transition-colors hover:bg-muted/40 group-focus-visible/metric:ring-2 group-focus-visible/metric:ring-ring group-focus-visible/metric:ring-inset group-active/metric:bg-muted/70",
      )}
    >
      <div className="flex items-center gap-2 text-muted-foreground">
        <Icon className="size-4 shrink-0" />
        <span className="truncate text-sm font-medium text-foreground">{label}</span>
      </div>
      {loading ? (
        <div
          className={cn(
            stackedOnNarrow
              ? "flex flex-col gap-1 @6xl:flex-row @6xl:items-end @6xl:justify-between @6xl:gap-3"
              : "flex items-end justify-between gap-3",
          )}
        >
          <Skeleton className="h-7 w-20" />
          <Skeleton className="h-5 w-24" />
        </div>
      ) : (
        <div
          className={cn(
            stackedOnNarrow
              ? "flex flex-col gap-1 @6xl:flex-row @6xl:items-end @6xl:justify-between @6xl:gap-3"
              : "flex items-end justify-between gap-3",
          )}
        >
          <span className="truncate text-xl font-medium tracking-tight tabular-nums">{value}</span>
          {hint ? (
            <span
              title={typeof hint === "string" ? hint : undefined}
              className={cn(
                "min-h-5 truncate text-xs text-muted-foreground",
                stackedOnNarrow ? "@6xl:text-right" : "text-right",
                bad && "text-warning-foreground",
              )}
            >
              {hint}
            </span>
          ) : null}
        </div>
      )}
    </div>
  );
  if (footer) {
    return (
      <div className={cn("flex h-full flex-col bg-card", className)}>
        {renderLink ? (
          renderLink(body, "group/metric relative flex-1 bg-card outline-none")
        ) : (
          <div className="flex-1 bg-card">{body}</div>
        )}
        <div className="px-4 pb-4 @5xl:px-5 @5xl:pb-5">{footer}</div>
      </div>
    );
  }
  return renderLink ? (
    renderLink(body, cn("group/metric relative h-full bg-card outline-none", className))
  ) : (
    <div className={cn("h-full bg-card", className)}>{body}</div>
  );
}

export type SystemStatusItem = {
  key: string;
  status: string;
  ready_count?: number;
  total_count?: number;
};

type SystemStatusListProps = {
  ariaLabel: string;
  items: readonly SystemStatusItem[];
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
  skeletonCount: number;
  rowPaddingClassName: string;
  getLabel: (key: string) => string;
  getReadyCountLabel: (ready: number, total: number) => string;
};

export function SystemStatusList({
  ariaLabel,
  items,
  isPending,
  error,
  onRetry,
  skeletonCount,
  rowPaddingClassName,
  getLabel,
  getReadyCountLabel,
}: SystemStatusListProps) {
  if (isPending) {
    return (
      <div className="flex flex-col gap-3">
        {Array.from({ length: skeletonCount }, (_, i) => (
          <Skeleton key={i} className="h-7" />
        ))}
      </div>
    );
  }
  if (error) {
    return <ErrorAlert error={error} onRetry={onRetry} />;
  }
  return (
    <ul className="flex flex-col divide-y text-sm" aria-label={ariaLabel}>
      {items.map((item) => (
        <li
          key={item.key}
          className={cn(
            "flex items-center justify-between gap-3 first:pt-0 last:pb-0",
            rowPaddingClassName,
          )}
        >
          <div className="flex min-w-0 flex-col">
            <span className="truncate font-medium">{getLabel(item.key)}</span>
            {item.ready_count !== undefined && item.total_count !== undefined ? (
              <span className="text-xs text-muted-foreground tabular-nums">
                {getReadyCountLabel(item.ready_count, item.total_count)}
              </span>
            ) : null}
          </div>
          <StatusBadge kind="systemComponent" status={item.status} />
        </li>
      ))}
    </ul>
  );
}

type RunningHoursTrendCardProps = {
  title: string;
  rangeLabel: string;
  rangeItemLabel: (days: OverviewTrendDays) => string;
  days: OverviewTrendDays;
  onDaysChange: (days: OverviewTrendDays) => void;
  todaySummary?: string;
  hoursLabel: string;
  daily: readonly { date: string; instance_running_seconds: number }[];
  language: string;
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
};

export function RunningHoursTrendCard({
  title,
  rangeLabel,
  rangeItemLabel,
  days,
  onDaysChange,
  todaySummary,
  hoursLabel,
  daily,
  language,
  isPending,
  error,
  onRetry,
}: RunningHoursTrendCardProps) {
  const dayFormatter = new Intl.DateTimeFormat(language, { month: "numeric", day: "numeric" });
  const trend = daily.map((d) => ({
    day: dayFormatter.format(new Date(`${d.date}T00:00:00`)),
    hours: Math.round((d.instance_running_seconds / 3600) * 10) / 10,
  }));
  const trendConfig = {
    hours: { label: hoursLabel, color: "var(--chart-1)" },
  } satisfies ChartConfig;

  return (
    <Card className="lg:col-span-2">
      <CardHeader className="border-b">
        <CardTitle>{title}</CardTitle>
        <CardAction>
          <ToggleGroup
            variant="outline"
            size="sm"
            aria-label={rangeLabel}
            value={[String(days)]}
            onValueChange={(v) => {
              const next = Number(v[0]);
              if (next === 7 || next === 30) onDaysChange(next);
            }}
          >
            {OVERVIEW_TREND_DAYS.map((d) => (
              <ToggleGroupItem key={d} value={String(d)}>
                {rangeItemLabel(d)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <div className="flex min-h-5 items-center text-xs text-muted-foreground tabular-nums">
          {isPending ? (
            <Skeleton className="h-4 w-64" />
          ) : todaySummary ? (
            <span>{todaySummary}</span>
          ) : null}
        </div>
        {isPending ? (
          <Skeleton className="h-56 w-full" />
        ) : error ? (
          <div className="flex min-h-56 items-center">
            <ErrorAlert error={error} onRetry={onRetry} />
          </div>
        ) : (
          <ChartContainer
            config={trendConfig}
            className="h-56 w-full"
            role="img"
            aria-label={title}
          >
            <BarChart data={trend}>
              <CartesianGrid vertical={false} />
              <XAxis dataKey="day" tickLine={false} axisLine={false} />
              <YAxis tickLine={false} axisLine={false} width={32} />
              <ChartTooltip content={<ChartTooltipContent />} />
              <Bar
                dataKey="hours"
                fill="var(--color-hours)"
                radius={0}
                maxBarSize={days === 7 ? 40 : 18}
              />
            </BarChart>
          </ChartContainer>
        )}
      </CardContent>
    </Card>
  );
}
