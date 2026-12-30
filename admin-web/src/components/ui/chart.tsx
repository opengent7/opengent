import * as React from "react";
import { cn } from "~/lib/utils";
import * as RechartsPrimitive from "recharts";
import type { TooltipValueType } from "recharts";

const INITIAL_DIMENSION = { width: 320, height: 200 } as const;
const DEFAULT_AXIS_MAX_TICKS = 8;
const DEFAULT_AXIS_MIN_GAP_PX = 12;
const DEFAULT_RESIZE_DEBOUNCE_MS = 150;
const EMPTY_GRID_COORDINATES = (): number[] => [];
type TooltipNameType = number | string;

type AxisTickRenderProps = {
  x?: number | string;
  y?: number | string;
  index?: number;
  visibleTicksCount?: number;
  payload?: { value?: string | number };
  tickFormatter?: (value: string | number, index: number) => string;
  className?: string;
  fill?: string;
};

type AxisTickLayout = {
  maxTicks: number;
  ticks: number[];
  alignEdges: boolean;
};

function computeAxisTickLayout({
  count,
  containerWidth,
  reservedWidth,
  labelWidthPx,
  maxTicksCap = DEFAULT_AXIS_MAX_TICKS,
  minGapPx = DEFAULT_AXIS_MIN_GAP_PX,
}: {
  count: number;
  containerWidth: number;
  reservedWidth: number;
  labelWidthPx: number;
  maxTicksCap?: number;
  minGapPx?: number;
}): AxisTickLayout {
  if (!Number.isFinite(count) || count <= 0) {
    return { maxTicks: 0, ticks: [], alignEdges: false };
  }
  const total = Math.floor(count);
  const safeCap = Math.max(
    1,
    Math.floor(Number.isFinite(maxTicksCap) ? maxTicksCap : DEFAULT_AXIS_MAX_TICKS),
  );
  if (total === 1) {
    return { maxTicks: 1, ticks: [0], alignEdges: false };
  }
  if (!Number.isFinite(containerWidth) || containerWidth <= 0) {
    return { maxTicks: 1, ticks: [0], alignEdges: total > 2 };
  }
  const plotWidth = Math.max(0, containerWidth - Math.max(0, reservedWidth));
  const safeLabel = Math.max(1, Number.isFinite(labelWidthPx) ? labelWidthPx : 64);
  const safeGap = Math.max(0, Number.isFinite(minGapPx) ? minGapPx : DEFAULT_AXIS_MIN_GAP_PX);
  const bandWidth = plotWidth / total;
  const span = plotWidth * ((total - 1) / total);
  const alignEdges = bandWidth < safeLabel;

  let maxTicks: number;
  if (!alignEdges) {
    maxTicks =
      span < safeLabel + safeGap
        ? 1
        : Math.min(safeCap, Math.floor(span / (safeLabel + safeGap)) + 1);
  } else if (span < 2 * safeLabel + safeGap) {
    maxTicks = 1;
  } else {
    const maxByEdgeGap = Math.floor(span / (1.5 * safeLabel + safeGap)) + 1;
    maxTicks = Math.min(safeCap, Math.max(2, maxByEdgeGap));
  }

  return {
    maxTicks,
    ticks: sampleAxisTickIndices(total, maxTicks),
    alignEdges,
  };
}

function sampleAxisTickIndices(count: number, maxTicks = DEFAULT_AXIS_MAX_TICKS): number[] {
  if (!Number.isFinite(count) || count <= 0) return [];
  const total = Math.floor(count);
  const limit = Math.max(
    1,
    Math.floor(Number.isFinite(maxTicks) ? maxTicks : DEFAULT_AXIS_MAX_TICKS),
  );
  if (total <= limit) {
    return Array.from({ length: total }, (_, i) => i);
  }
  if (limit === 1) {
    return [0];
  }
  const step = (total - 1) / (limit - 1);
  const indices: number[] = [];
  for (let i = 0; i < limit; i++) {
    const idx = i === limit - 1 ? total - 1 : Math.round(i * step);
    if (indices.length === 0 || indices[indices.length - 1] !== idx) {
      indices.push(idx);
    }
  }
  return indices;
}

function renderAxisTick(props: AxisTickRenderProps, alignEdges: boolean) {
  const { x, y, index = 0, visibleTicksCount = 1, payload, tickFormatter, className, fill } = props;
  const raw = payload?.value;
  if (raw === undefined || x === undefined || y === undefined) return null;
  const label = tickFormatter ? tickFormatter(raw, index) : String(raw);
  let textAnchor: "start" | "middle" | "end" = "middle";
  if (alignEdges) {
    if (visibleTicksCount <= 1 || index === 0) {
      textAnchor = "start";
    } else if (index === visibleTicksCount - 1) {
      textAnchor = "end";
    }
  }
  return (
    <text
      x={x}
      y={y}
      dy="0.71em"
      textAnchor={textAnchor}
      fill={fill}
      className={cn("fill-muted-foreground", className)}
    >
      {label}
    </text>
  );
}

function EdgeAlignedAxisTick(props: AxisTickRenderProps) {
  return renderAxisTick(props, true);
}

function CenteredAxisTick(props: AxisTickRenderProps) {
  return renderAxisTick(props, false);
}

// external: Browsers block inline <style> tags under strict CSP, so chart colors must be applied via CSSOM style properties.
export type ChartConfig = Record<
  string,
  {
    label?: React.ReactNode;
    icon?: React.ComponentType;
    color?: string;
  }
>;

type ChartContextProps = {
  config: ChartConfig;
};

const ChartContext = React.createContext<ChartContextProps | null>(null);

function useChart() {
  const context = React.useContext(ChartContext);

  if (!context) {
    throw new Error("useChart must be used within a <ChartContainer />");
  }

  return context;
}

function ChartContainer({
  id,
  className,
  children,
  config,
  initialDimension = INITIAL_DIMENSION,
  debounce = DEFAULT_RESIZE_DEBOUNCE_MS,
  onResize,
  style,
  ...props
}: React.ComponentProps<"div"> & {
  config: ChartConfig;
  children: React.ComponentProps<typeof RechartsPrimitive.ResponsiveContainer>["children"];
  initialDimension?: {
    width: number;
    height: number;
  };
  debounce?: number;
  onResize?: (width: number, height: number) => void;
}) {
  const uniqueId = React.useId();
  const chartId = `chart-${id ?? uniqueId.replace(/:/g, "")}`;
  const containerRef = React.useRef<HTMLDivElement>(null);
  const measuredRef = React.useRef(false);
  const onResizeRef = React.useRef(onResize);
  const lastWidthRef = React.useRef<number | null>(null);
  const lastHeightRef = React.useRef<number | null>(null);
  const hasOnResize = Boolean(onResize);
  const contextValue = React.useMemo(() => ({ config }), [config]);
  const mergedStyle = React.useMemo(() => ({ ...chartColors(config), ...style }), [config, style]);

  React.useEffect(() => {
    onResizeRef.current = onResize;
  }, [onResize]);

  const notifyResize = React.useCallback((width: number, height: number) => {
    const callback = onResizeRef.current;
    if (!callback) return;
    const roundedWidth = Math.round(width);
    const roundedHeight = Math.round(height);
    if (roundedWidth <= 0 && roundedHeight <= 0) return;
    if (lastWidthRef.current === roundedWidth && lastHeightRef.current === roundedHeight) {
      return;
    }
    lastWidthRef.current = roundedWidth;
    lastHeightRef.current = roundedHeight;
    callback(roundedWidth, roundedHeight);
  }, []);

  React.useEffect(() => {
    if (!hasOnResize) {
      measuredRef.current = false;
      lastWidthRef.current = null;
      lastHeightRef.current = null;
      return;
    }
    if (measuredRef.current) return;
    const el = containerRef.current;
    if (!el) return;
    measuredRef.current = true;
    const { width, height } = el.getBoundingClientRect();
    notifyResize(width, height);
  }, [hasOnResize, notifyResize]);

  return (
    <ChartContext.Provider value={contextValue}>
      <div
        ref={containerRef}
        data-slot="chart"
        data-chart={chartId}
        className={cn(
          "flex aspect-video justify-center text-xs [&_.recharts-cartesian-axis-tick_text]:fill-muted-foreground [&_.recharts-cartesian-grid_line[stroke='#ccc']]:stroke-border/50 [&_.recharts-curve.recharts-tooltip-cursor]:stroke-border [&_.recharts-dot[stroke='#fff']]:stroke-transparent [&_.recharts-layer]:outline-hidden [&_.recharts-polar-grid_[stroke='#ccc']]:stroke-border [&_.recharts-radial-bar-background-sector]:fill-muted [&_.recharts-rectangle.recharts-tooltip-cursor]:fill-muted [&_.recharts-reference-line_[stroke='#ccc']]:stroke-border [&_.recharts-sector]:outline-hidden [&_.recharts-sector[stroke='#fff']]:stroke-transparent [&_.recharts-surface]:outline-hidden",
          className,
        )}
        style={mergedStyle}
        {...props}
      >
        <RechartsPrimitive.ResponsiveContainer
          initialDimension={initialDimension}
          debounce={debounce}
          onResize={hasOnResize ? notifyResize : undefined}
        >
          {children}
        </RechartsPrimitive.ResponsiveContainer>
      </div>
    </ChartContext.Provider>
  );
}

function chartColors(config: ChartConfig): React.CSSProperties {
  return Object.fromEntries(
    Object.entries(config)
      .filter(([, item]) => item.color)
      .map(([key, item]) => [`--color-${key}`, item.color]),
  ) as React.CSSProperties;
}

const ChartTooltip = RechartsPrimitive.Tooltip;

function ChartTooltipContent({
  active,
  payload,
  className,
  indicator = "dot",
  hideLabel = false,
  hideIndicator = false,
  label,
  labelFormatter,
  labelClassName,
  formatter,
  color,
  nameKey,
  labelKey,
}: React.ComponentProps<typeof RechartsPrimitive.Tooltip> &
  React.ComponentProps<"div"> & {
    hideLabel?: boolean;
    hideIndicator?: boolean;
    indicator?: "line" | "dot" | "dashed";
    nameKey?: string;
    labelKey?: string;
  } & Omit<
    RechartsPrimitive.DefaultTooltipContentProps<TooltipValueType, TooltipNameType>,
    "accessibilityLayer"
  >) {
  const { config } = useChart();

  const tooltipLabel = React.useMemo(() => {
    if (hideLabel || !payload?.length) {
      return null;
    }

    const [item] = payload;
    const key = `${labelKey ?? item?.dataKey ?? item?.name ?? "value"}`;
    const itemConfig = getPayloadConfigFromPayload(config, item, key);
    const value =
      !labelKey && typeof label === "string" ? (config[label]?.label ?? label) : itemConfig?.label;

    if (labelFormatter) {
      return (
        <div className={cn("font-medium", labelClassName)}>{labelFormatter(value, payload)}</div>
      );
    }

    if (!value) {
      return null;
    }

    return <div className={cn("font-medium", labelClassName)}>{value}</div>;
  }, [label, labelFormatter, payload, hideLabel, labelClassName, config, labelKey]);

  if (!active || !payload?.length) {
    return null;
  }

  const nestLabel = payload.length === 1 && indicator !== "dot";

  return (
    <div
      className={cn(
        "grid min-w-32 items-start gap-1.5 rounded-lg border border-border/70 bg-popover px-2.5 py-1.5 text-xs/relaxed text-popover-foreground shadow-md",
        className,
      )}
    >
      {!nestLabel ? tooltipLabel : null}
      <div className="grid gap-1.5">
        {payload
          .filter((item) => item.type !== "none")
          .map((item, index) => {
            const key = `${nameKey ?? item.name ?? item.dataKey ?? "value"}`;
            const itemConfig = getPayloadConfigFromPayload(config, item, key);
            const indicatorColor = color ?? item.payload?.fill ?? item.color;

            return (
              <div
                key={key}
                className={cn(
                  "flex w-full flex-wrap items-stretch gap-2 [&>svg]:h-2.5 [&>svg]:w-2.5 [&>svg]:text-muted-foreground",
                  indicator === "dot" && "items-center",
                )}
              >
                {formatter && item?.value !== undefined && item.name ? (
                  formatter(item.value, item.name, item, index, item.payload)
                ) : (
                  <>
                    {itemConfig?.icon ? (
                      <itemConfig.icon />
                    ) : (
                      !hideIndicator && (
                        <div
                          className={cn(
                            "shrink-0 rounded-[2px] border-(--color-border) bg-(--color-bg)",
                            {
                              "h-2.5 w-2.5": indicator === "dot",
                              "w-1": indicator === "line",
                              "w-0 border-[1.5px] border-dashed bg-transparent":
                                indicator === "dashed",
                              "my-0.5": nestLabel && indicator === "dashed",
                            },
                          )}
                          style={
                            {
                              "--color-bg": indicatorColor,
                              "--color-border": indicatorColor,
                            } as React.CSSProperties
                          }
                        />
                      )
                    )}
                    <div
                      className={cn(
                        "flex flex-1 justify-between leading-none",
                        nestLabel ? "items-end" : "items-center",
                      )}
                    >
                      <div className="grid gap-1.5">
                        {nestLabel ? tooltipLabel : null}
                        <span className="text-muted-foreground">
                          {itemConfig?.label ?? item.name}
                        </span>
                      </div>
                      {item.value != null && (
                        <span className="font-medium text-foreground tabular-nums">
                          {typeof item.value === "number"
                            ? item.value.toLocaleString()
                            : String(item.value)}
                        </span>
                      )}
                    </div>
                  </>
                )}
              </div>
            );
          })}
      </div>
    </div>
  );
}

const ChartLegend = RechartsPrimitive.Legend;

function ChartLegendContent({
  className,
  hideIcon = false,
  payload,
  verticalAlign = "bottom",
  nameKey,
}: React.ComponentProps<"div"> & {
  hideIcon?: boolean;
  nameKey?: string;
} & RechartsPrimitive.DefaultLegendContentProps) {
  const { config } = useChart();

  if (!payload?.length) {
    return null;
  }

  return (
    <div
      className={cn(
        "flex items-center justify-center gap-4",
        verticalAlign === "top" ? "pb-3" : "pt-3",
        className,
      )}
    >
      {payload
        .filter((item) => item.type !== "none")
        .map((item) => {
          const key = `${nameKey ?? item.dataKey ?? "value"}`;
          const itemConfig = getPayloadConfigFromPayload(config, item, key);

          return (
            <div
              key={key}
              className={cn(
                "flex items-center gap-1.5 [&>svg]:h-3 [&>svg]:w-3 [&>svg]:text-muted-foreground",
              )}
            >
              {itemConfig?.icon && !hideIcon ? (
                <itemConfig.icon />
              ) : (
                <div
                  className="h-2 w-2 shrink-0 rounded-[2px]"
                  style={{
                    backgroundColor: item.color,
                  }}
                />
              )}
              {itemConfig?.label}
            </div>
          );
        })}
    </div>
  );
}

function getPayloadConfigFromPayload(config: ChartConfig, payload: unknown, key: string) {
  if (typeof payload !== "object" || payload === null) {
    return undefined;
  }

  const payloadPayload =
    "payload" in payload && typeof payload.payload === "object" && payload.payload !== null
      ? payload.payload
      : undefined;

  let configLabelKey: string = key;

  if (key in payload && typeof payload[key as keyof typeof payload] === "string") {
    configLabelKey = payload[key as keyof typeof payload] as string;
  } else if (
    payloadPayload &&
    key in payloadPayload &&
    typeof payloadPayload[key as keyof typeof payloadPayload] === "string"
  ) {
    configLabelKey = payloadPayload[key as keyof typeof payloadPayload] as string;
  }

  return configLabelKey in config ? config[configLabelKey] : config[key];
}

export {
  CenteredAxisTick,
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
  ChartLegend,
  ChartLegendContent,
  computeAxisTickLayout,
  EdgeAlignedAxisTick,
  EMPTY_GRID_COORDINATES,
  sampleAxisTickIndices,
};
