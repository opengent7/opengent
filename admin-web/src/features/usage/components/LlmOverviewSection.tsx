import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  type ChartConfig,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
} from "~/components/ui/chart";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  cacheHitRate,
  formatCurrency,
  formatDuration,
  formatHourBucket,
  formatPercent,
} from "~/features/usage/format";
import {
  type LlmGranularity,
  type UsageDatePreset,
  usagePresetRange,
} from "~/features/usage/search";
import { formatNumber } from "~/lib/format";

type LlmMetrics = components["schemas"]["LlmUsageMetrics"];
type LlmCost = components["schemas"]["LlmUsageCost"];
type LlmUsageOverview = components["schemas"]["LlmUsageOverview"];

export const DATE_PRESETS: readonly UsageDatePreset[] = [
  "today",
  "7d",
  "30d",
  "this_month",
  "last_month",
];
export const HOURLY_MAX_DAYS = 14;

export function tokenTotal(m: LlmMetrics): number {
  return m.input_tokens + m.output_tokens + m.cache_read_tokens + m.cache_write_tokens;
}

export function estimatedUSD(cost: LlmCost | undefined) {
  return cost?.estimated.find((item) => item.currency === "USD");
}

type UsageRangeToolbarProps = {
  from: string;
  to: string;
  presetTz: string;
  onRangeChange: (range: { from: string; to: string }) => void;
  showGranularity: boolean;
  effectiveGranularity: LlmGranularity;
  hourlyAllowed: boolean;
  onGranularityChange: (next: LlmGranularity) => void;
};

export function UsageRangeToolbar({
  from,
  to,
  presetTz,
  onRangeChange,
  showGranularity,
  effectiveGranularity,
  hourlyAllowed,
  onGranularityChange,
}: UsageRangeToolbarProps) {
  const { t } = useTranslation("llmUsage");

  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div
        className="flex flex-wrap items-center gap-1.5"
        role="group"
        aria-label={t("filters.presets.label")}
      >
        {DATE_PRESETS.map((preset) => {
          const range = usagePresetRange(preset, presetTz);
          const active = from === range.from && to === range.to;
          return (
            <Button
              key={preset}
              type="button"
              variant={active ? "secondary" : "outline"}
              size="xs"
              onClick={() => onRangeChange(range)}
            >
              {t(`filters.presets.${preset}`)}
            </Button>
          );
        })}
      </div>
      {showGranularity ? (
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("filters.granularity")}
          value={[effectiveGranularity]}
          onValueChange={(v) => {
            const next = v[0];
            if (next === "day") onGranularityChange("day");
            else if (next === "hour" && hourlyAllowed) onGranularityChange("hour");
          }}
        >
          <ToggleGroupItem value="day">{t("filters.granularityDay")}</ToggleGroupItem>
          <ToggleGroupItem
            value="hour"
            disabled={!hourlyAllowed}
            title={!hourlyAllowed ? t("filters.hourlyLimitHint") : undefined}
          >
            {t("filters.granularityHour")}
          </ToggleGroupItem>
        </ToggleGroup>
      ) : null}
    </div>
  );
}

type LlmOverviewSectionProps = {
  overview: LlmUsageOverview | undefined;
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
  effectiveGranularity: LlmGranularity;
  tz: string;
  locale: string;
  skeletonCount?: number;
  showTenantBreakdown?: boolean;
};

export function LlmOverviewSection({
  overview,
  isPending,
  error,
  onRetry,
  effectiveGranularity,
  tz,
  locale,
  skeletonCount = 3,
  showTenantBreakdown = false,
}: LlmOverviewSectionProps) {
  const { t } = useTranslation("llmUsage");

  const costVisible = overview?.cost_visible === true;
  const totalCost = costVisible ? overview?.total_cost : undefined;
  const metrics = overview?.totals;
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
  const useHourlySeries = effectiveGranularity === "hour" && (overview?.hourly?.length ?? 0) > 0;
  const trend = useHourlySeries
    ? (overview?.hourly ?? []).map((bucket) => ({
        date: formatHourBucket(bucket.hour, locale, tz),
        requests: bucket.metrics.request_count,
        tokens: tokenTotal(bucket.metrics),
        cost: Number(estimatedUSD(bucket.cost)?.amount ?? 0),
      }))
    : (overview?.daily ?? []).map((day) => ({
        date: shortDate.format(new Date(`${day.date}T00:00:00Z`)),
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

  const cards: { key: string; label: string; value: string; hint?: string; estimate?: boolean }[] =
    metrics
      ? [
          {
            key: "requests",
            label: t("metrics.requests"),
            value: formatNumber(metrics.request_count, locale),
            hint:
              showTenantBreakdown && (metrics.denied_count > 0 || metrics.aborted_count > 0)
                ? t("metrics.deniedAborted", {
                    denied: formatNumber(metrics.denied_count, locale),
                    aborted: formatNumber(metrics.aborted_count, locale),
                  })
                : undefined,
          },
          {
            key: "failed",
            label: t("metrics.failed"),
            value: formatNumber(metrics.failed_count, locale),
            hint:
              totalFailRate !== null && metrics.failed_count > 0
                ? t("metrics.failureRate", { rate: formatPercent(totalFailRate, locale) })
                : undefined,
          },
          {
            key: "tokens",
            label: t("metrics.tokens"),
            value: formatNumber(tokenTotal(metrics), locale),
            hint:
              (metrics.reasoning_tokens ?? 0) > 0
                ? t("metrics.reasoningSub", {
                    tokens: formatNumber(metrics.reasoning_tokens ?? 0, locale),
                  })
                : undefined,
          },
          {
            key: "cache_hit_rate",
            label: t("metrics.cacheHitRate"),
            value: totalCacheHit !== null ? formatPercent(totalCacheHit, locale) : "—",
            hint:
              metrics.cache_write_tokens > 0
                ? t("metrics.cacheWriteSub", {
                    tokens: formatNumber(metrics.cache_write_tokens, locale),
                  })
                : undefined,
          },
          {
            key: "avg_latency",
            label: t("metrics.avgLatency"),
            value: metrics.request_count > 0 ? formatDuration(metrics.avg_latency_ms, locale) : "—",
            hint:
              showTenantBreakdown && (metrics.web_search_requests ?? 0) > 0
                ? t("metrics.webSearchSub", {
                    count: formatNumber(metrics.web_search_requests ?? 0, locale),
                  })
                : undefined,
          },
          ...(estimatedUSD(totalCost)
            ? [
                {
                  key: "cost_usd",
                  label: t("cost.estimated"),
                  value: formatCurrency(estimatedUSD(totalCost)!.amount, locale),
                  estimate: true,
                },
              ]
            : []),
          ...(totalCost && (totalCost.subscription_request_count ?? 0) > 0
            ? [
                {
                  key: "subscription",
                  label: t("cost.subscription"),
                  value: formatNumber(totalCost.subscription_request_count ?? 0, locale),
                },
              ]
            : []),
          ...(showTenantBreakdown && totalCost
            ? [
                {
                  key: "unpriced",
                  label: t("cost.unpriced"),
                  value: formatNumber(totalCost.unpriced_request_count, locale),
                },
              ]
            : []),
        ]
      : [];

  return (
    <>
      {error ? (
        <ErrorAlert error={error} onRetry={onRetry} />
      ) : (
        <section aria-label={t("totals")} className="flex flex-col gap-2">
          <div className="grid grid-cols-[repeat(auto-fit,minmax(11rem,1fr))] gap-3">
            {isPending
              ? Array.from({ length: skeletonCount }, (_, i) => (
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
                      <CardDescription className="flex items-center gap-1.5">
                        <span>{card.label}</span>
                        {card.estimate && totalCost ? <HelpTip content={t("cost.note")} /> : null}
                      </CardDescription>
                    </CardHeader>
                    <CardContent className="flex flex-col gap-0.5">
                      <span className="text-xl font-medium tabular-nums">{card.value}</span>
                      {card.hint ? (
                        <span className="text-xs text-muted-foreground tabular-nums">
                          {card.hint}
                        </span>
                      ) : null}
                    </CardContent>
                  </Card>
                ))}
          </div>
        </section>
      )}
      {error ? null : (
        <div
          className={
            chartKeys.length === 3 ? "grid gap-4 lg:grid-cols-3" : "grid gap-4 lg:grid-cols-2"
          }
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
                    >
                      <BarChart data={trend} accessibilityLayer>
                        <CartesianGrid vertical={false} />
                        <XAxis dataKey="date" tickLine={false} axisLine={false} minTickGap={16} />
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
                          radius={0}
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
    </>
  );
}
