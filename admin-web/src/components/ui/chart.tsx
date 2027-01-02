import * as React from "react";

import { cn } from "~/lib/utils";

const INITIAL_DIMENSION = { width: 320, height: 200 } as const;
const DEFAULT_AXIS_MAX_TICKS = 8;
const DEFAULT_AXIS_MIN_GAP_PX = 12;
const DEFAULT_RESIZE_DEBOUNCE_MS = 150;
const DEFAULT_Y_AXIS_WIDTH = 40;
const DEFAULT_X_AXIS_HEIGHT = 24;
const DEFAULT_MARGIN_TOP = 8;
const DEFAULT_MARGIN_RIGHT = 10;
const DEFAULT_MARGIN_BOTTOM = 4;
const DEFAULT_TOOLTIP_WIDTH = 168;
const DEFAULT_TOOLTIP_HEIGHT = 64;
const DEFAULT_TOOLTIP_OFFSET = 12;
const DEFAULT_TOOLTIP_PADDING = 4;
const DEFAULT_AXIS_FONT_SIZE = 12;
const AXIS_LABEL_EDGE_PADDING_PX = 12;
const ELLIPSIS_WIDTH_PX = 11.5;
const MAX_NICE_TICK_STEPS = 12;

type ChartSizeEntry = {
  width: number;
  height: number;
  listeners: Set<() => void>;
};

const chartSizeStore = new Map<string, ChartSizeEntry>();

function formatSizeKey(width: number, height: number): string {
  return `${width}x${height}`;
}

function parseSizeKey(key: string): { width: number; height: number } {
  const sep = key.indexOf("x");
  return {
    width: Number(key.slice(0, sep)),
    height: Number(key.slice(sep + 1)),
  };
}

function subscribeChartSize(id: string, listener: () => void): () => void {
  let entry = chartSizeStore.get(id);
  if (!entry) {
    entry = { width: 0, height: 0, listeners: new Set() };
    chartSizeStore.set(id, entry);
  }
  entry.listeners.add(listener);
  return () => {
    const current = chartSizeStore.get(id);
    if (!current) return;
    current.listeners.delete(listener);
  };
}

function readChartSize(id: string, fallbackWidth: number, fallbackHeight: number): string {
  const entry = chartSizeStore.get(id);
  if (entry && entry.width > 0 && entry.height > 0) {
    return formatSizeKey(entry.width, entry.height);
  }
  return formatSizeKey(fallbackWidth, fallbackHeight);
}

function updateChartSize(id: string, width: number, height: number): void {
  if (width <= 0 || height <= 0) return;
  let entry = chartSizeStore.get(id);
  if (!entry) {
    entry = { width, height, listeners: new Set() };
    chartSizeStore.set(id, entry);
    return;
  }
  if (entry.width === width && entry.height === height) return;
  entry.width = width;
  entry.height = height;
  for (const listener of entry.listeners) {
    listener();
  }
}

function deleteChartSize(id: string): void {
  chartSizeStore.delete(id);
}

const useIsomorphicLayoutEffect =
  typeof window !== "undefined" ? React.useLayoutEffect : React.useEffect;

export type AxisTickLayout = {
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

function cleanFloat(value: number): number {
  if (Object.is(value, -0) || Math.abs(value) < 1e-12) return 0;
  return Number(value.toPrecision(12));
}

function niceStep(range: number, targetIntervals: number): number {
  const safeIntervals = Math.max(1, targetIntervals);
  const rough = range / safeIntervals;
  if (!Number.isFinite(rough) || rough <= 0) return 1;
  const exponent = Math.floor(Math.log10(rough));
  const magnitude = 10 ** exponent;
  if (!Number.isFinite(magnitude) || magnitude <= 0) return 1;
  const fraction = rough / magnitude;
  let niceFraction: number;
  if (fraction <= 1) niceFraction = 1;
  else if (fraction <= 2) niceFraction = 2;
  else if (fraction <= 2.5) niceFraction = 2.5;
  else if (fraction <= 5) niceFraction = 5;
  else niceFraction = 10;
  return cleanFloat(niceFraction * magnitude);
}

function computeNiceTicks(
  minVal: number,
  maxVal: number,
  targetCount = 5,
): { domain: [number, number]; ticks: number[] } {
  const safeMin = Number.isFinite(minVal) ? minVal : 0;
  const safeMax = Number.isFinite(maxVal) ? maxVal : 0;
  const low = Math.min(0, safeMin, safeMax);
  const high = Math.max(0, safeMin, safeMax);

  if (low === 0 && high === 0) {
    return { domain: [0, 4], ticks: [0, 1, 2, 3, 4] };
  }

  const intervals = Math.max(2, Math.floor(Number.isFinite(targetCount) ? targetCount : 5) - 1);
  const span = high - low;
  let step = niceStep(span, intervals);
  let domainMin = cleanFloat(Math.floor(low / step) * step);
  let domainMax = cleanFloat(Math.ceil(high / step) * step);
  if (domainMin === domainMax) {
    domainMax = cleanFloat(domainMin + step);
  }

  let tickCount = Math.round((domainMax - domainMin) / step) + 1;
  if (tickCount > MAX_NICE_TICK_STEPS) {
    step = niceStep(domainMax - domainMin, intervals);
    domainMin = cleanFloat(Math.floor(low / step) * step);
    domainMax = cleanFloat(Math.ceil(high / step) * step);
    tickCount = Math.min(MAX_NICE_TICK_STEPS, Math.round((domainMax - domainMin) / step) + 1);
  }

  const ticks: number[] = [];
  for (let i = 0; i < tickCount && i < MAX_NICE_TICK_STEPS; i++) {
    const val = i === tickCount - 1 ? domainMax : cleanFloat(domainMin + i * step);
    if (ticks.length === 0 || ticks[ticks.length - 1] !== val) {
      ticks.push(val);
    }
  }
  return { domain: [domainMin, domainMax], ticks };
}

function formatDefaultAxisValue(value: number): string {
  if (!Number.isFinite(value)) return "0";
  const abs = Math.abs(value);
  if (abs >= 1e12) return `${cleanFloat(Number((value / 1e12).toFixed(1)))}T`;
  if (abs >= 1e9) return `${cleanFloat(Number((value / 1e9).toFixed(1)))}B`;
  if (abs >= 1e6) return `${cleanFloat(Number((value / 1e6).toFixed(1)))}M`;
  if (abs >= 1e4) return `${cleanFloat(Number((value / 1e3).toFixed(1)))}k`;
  return String(cleanFloat(value));
}

function estimateGlyphWidthPx(ch: string, fontSize = DEFAULT_AXIS_FONT_SIZE): number {
  const scale = fontSize / DEFAULT_AXIS_FONT_SIZE;
  const code = ch.codePointAt(0) ?? 0;
  if (code > 0x2e7f) return 12.6 * scale;
  if (ch === "W" || ch === "M" || ch === "@" || ch === "%" || ch === "#" || ch === "&") {
    return 12.5 * scale;
  }
  if (ch === "w" || ch === "m" || ch === "Q" || ch === "G" || ch === "O") {
    return 10.4 * scale;
  }
  if (ch === "I" || ch === "i" || ch === "l" || ch === "|" || ch === "!" || ch === "'") {
    return 4.5 * scale;
  }
  if (ch === "." || ch === "," || ch === ":" || ch === ";" || ch === "/" || ch === " ") {
    return 4.8 * scale;
  }
  if (ch === "f" || ch === "j" || ch === "r" || ch === "t" || ch === "1" || ch === "-") {
    return 5.8 * scale;
  }
  if (code >= 65 && code <= 90) {
    return 9.2 * scale;
  }
  return 7.6 * scale;
}

function estimateTextWidthPx(label: string, fontSize = DEFAULT_AXIS_FONT_SIZE): number {
  let total = 0;
  for (const ch of label) {
    total += estimateGlyphWidthPx(ch, fontSize);
  }
  return total;
}

function truncateCategoryLabel(
  label: string,
  maxWidthPx: number,
  fontSize = DEFAULT_AXIS_FONT_SIZE,
): {
  text: string;
  truncated: boolean;
} {
  const availablePx = Math.max(0, maxWidthPx - AXIS_LABEL_EDGE_PADDING_PX);
  if (estimateTextWidthPx(label, fontSize) <= availablePx) {
    return { text: label, truncated: false };
  }
  const ellipsisPx = ELLIPSIS_WIDTH_PX * (fontSize / DEFAULT_AXIS_FONT_SIZE);
  const prefixBudgetPx = Math.max(0, availablePx - ellipsisPx);
  let widthPx = 0;
  let cutoff = 0;
  for (const ch of label) {
    const chWidth = estimateGlyphWidthPx(ch, fontSize);
    if (widthPx + chWidth > prefixBudgetPx) {
      if (cutoff === 0) {
        return { text: "…", truncated: true };
      }
      const sliced = label.slice(0, cutoff).trimEnd();
      return { text: sliced.length > 0 ? `${sliced}…` : "…", truncated: true };
    }
    widthPx += chWidth;
    cutoff += ch.length;
  }
  return { text: label, truncated: false };
}

function clamp(value: number, min: number, max: number): number {
  if (max < min) return min;
  return Math.max(min, Math.min(max, value));
}

function computeTooltipPosition({
  anchorX,
  anchorY,
  containerWidth,
  containerHeight,
  tooltipWidth = DEFAULT_TOOLTIP_WIDTH,
  tooltipHeight = DEFAULT_TOOLTIP_HEIGHT,
  offset = DEFAULT_TOOLTIP_OFFSET,
  padding = DEFAULT_TOOLTIP_PADDING,
}: {
  anchorX: number;
  anchorY: number;
  containerWidth: number;
  containerHeight: number;
  tooltipWidth?: number;
  tooltipHeight?: number;
  offset?: number;
  padding?: number;
}): { left: number; top: number; maxWidth: number; maxHeight: number } {
  const safeW = Math.max(0, Number.isFinite(containerWidth) ? containerWidth : 0);
  const safeH = Math.max(0, Number.isFinite(containerHeight) ? containerHeight : 0);
  const maxWidth = Math.max(0, Math.floor(safeW - padding * 2));
  const maxHeight = Math.max(0, Math.floor(safeH - padding * 2));
  const effectiveW = Math.min(
    Number.isFinite(tooltipWidth) && tooltipWidth > 0
      ? Math.ceil(tooltipWidth)
      : DEFAULT_TOOLTIP_WIDTH,
    safeW,
  );
  const effectiveH = Math.min(
    Number.isFinite(tooltipHeight) && tooltipHeight > 0
      ? Math.ceil(tooltipHeight)
      : DEFAULT_TOOLTIP_HEIGHT,
    safeH,
  );

  const horizPad = safeW >= effectiveW + padding * 2 ? padding : 0;
  const maxLeft = Math.max(0, safeW - effectiveW - horizPad);
  let left: number;
  if (anchorX + offset + effectiveW <= safeW - horizPad) {
    left = anchorX + offset;
  } else if (anchorX - offset - effectiveW >= horizPad) {
    left = anchorX - offset - effectiveW;
  } else {
    left = clamp(anchorX - effectiveW / 2, horizPad, maxLeft);
  }
  left = clamp(Math.floor(left), 0, Math.max(0, Math.floor(safeW - effectiveW)));

  const vertPad = safeH >= effectiveH + padding * 2 ? padding : 0;
  const maxTop = Math.max(0, safeH - effectiveH - vertPad);
  const top = clamp(
    Math.floor(clamp(anchorY - effectiveH / 2, vertPad, maxTop)),
    0,
    Math.max(0, Math.floor(safeH - effectiveH)),
  );

  return {
    left,
    top,
    maxWidth,
    maxHeight,
  };
}

function toPlainText(node: React.ReactNode): string {
  if (typeof node === "string") return node;
  if (typeof node === "number") return String(node);
  return "";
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

export type ChartTooltipPayloadItem = {
  dataKey?: string;
  name?: string | number;
  value?: number | string | null;
  color?: string;
  type?: string;
  payload?: Record<string, unknown>;
};

export type ChartLegendPayloadItem = {
  dataKey?: string;
  value?: string;
  color?: string;
  type?: string;
};

type ChartContextProps = {
  config: ChartConfig;
  width: number;
  height: number;
};

const ChartContext = React.createContext<ChartContextProps | null>(null);

function useChart() {
  const context = React.useContext(ChartContext);

  if (!context) {
    throw new Error("useChart must be used within a <ChartContainer />");
  }

  return context;
}

function chartColors(config: ChartConfig): React.CSSProperties {
  return Object.fromEntries(
    Object.entries(config)
      .filter(([, item]) => item.color)
      .map(([key, item]) => [`--color-${key}`, item.color]),
  ) as React.CSSProperties;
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
  children: React.ReactNode;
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
  const onResizeRef = React.useRef(onResize);
  const lastWidthRef = React.useRef<number | null>(null);
  const lastHeightRef = React.useRef<number | null>(null);

  const subscribeSize = React.useCallback(
    (onStoreChange: () => void) => subscribeChartSize(uniqueId, onStoreChange),
    [uniqueId],
  );
  const sizeKey = React.useSyncExternalStore(
    subscribeSize,
    () => readChartSize(uniqueId, initialDimension.width, initialDimension.height),
    () => formatSizeKey(initialDimension.width, initialDimension.height),
  );
  const { width, height } = parseSizeKey(sizeKey);

  React.useEffect(() => {
    return () => {
      deleteChartSize(uniqueId);
    };
  }, [uniqueId]);

  useIsomorphicLayoutEffect(() => {
    onResizeRef.current = onResize;
  }, [onResize]);

  useIsomorphicLayoutEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    let timer: number | undefined;

    const commit = (rawWidth: number, rawHeight: number) => {
      const rw = Math.round(rawWidth);
      const rh = Math.round(rawHeight);
      if (rw <= 0 && rh <= 0) return;
      updateChartSize(uniqueId, rw, rh);
      if (lastWidthRef.current === rw && lastHeightRef.current === rh) return;
      lastWidthRef.current = rw;
      lastHeightRef.current = rh;
      onResizeRef.current?.(rw, rh);
    };

    const rect = el.getBoundingClientRect();
    const initialW = rect.width > 0 ? rect.width : el.clientWidth;
    const initialH = rect.height > 0 ? rect.height : el.clientHeight;
    commit(initialW, initialH);

    let observer: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      observer = new ResizeObserver((entries) => {
        const entry = entries[entries.length - 1];
        if (!entry) return;
        const nextW = entry.contentRect.width;
        const nextH = entry.contentRect.height;
        if (debounce > 0) {
          if (timer !== undefined) window.clearTimeout(timer);
          timer = window.setTimeout(() => {
            timer = undefined;
            commit(nextW, nextH);
          }, debounce);
        } else {
          commit(nextW, nextH);
        }
      });
      observer.observe(el);
    }

    return () => {
      if (timer !== undefined) window.clearTimeout(timer);
      observer?.disconnect();
      lastWidthRef.current = null;
      lastHeightRef.current = null;
    };
  }, [uniqueId, debounce]);

  const contextValue: ChartContextProps = { config, width, height };
  const mergedStyle: React.CSSProperties = { ...chartColors(config), ...style };

  return (
    <ChartContext.Provider value={contextValue}>
      <div
        ref={containerRef}
        data-slot="chart"
        data-chart={chartId}
        className={cn(
          "relative flex aspect-video min-w-0 justify-center overflow-hidden text-xs select-none",
          className,
        )}
        style={mergedStyle}
        {...props}
      >
        {children}
      </div>
    </ChartContext.Provider>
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
  valueFormatter,
  color,
  nameKey,
  labelKey,
}: Omit<React.ComponentProps<"div">, "content"> & {
  active?: boolean;
  payload?: readonly ChartTooltipPayloadItem[];
  hideLabel?: boolean;
  hideIndicator?: boolean;
  indicator?: "line" | "dot" | "dashed";
  label?: React.ReactNode;
  labelFormatter?: (
    value: React.ReactNode,
    payload: readonly ChartTooltipPayloadItem[],
  ) => React.ReactNode;
  labelClassName?: string;
  formatter?: (
    value: number | string,
    name: string | number,
    item: ChartTooltipPayloadItem,
    index: number,
    payload: Record<string, unknown> | undefined,
  ) => React.ReactNode;
  valueFormatter?: (value: number | string, item: ChartTooltipPayloadItem) => React.ReactNode;
  color?: string;
  nameKey?: string;
  labelKey?: string;
}) {
  const { config } = useChart();

  if (!active || !payload?.length) {
    return null;
  }

  let tooltipLabel: React.ReactNode = null;
  if (!hideLabel) {
    const [item] = payload;
    const key = `${labelKey ?? item?.dataKey ?? item?.name ?? "value"}`;
    const itemConfig = getPayloadConfigFromPayload(config, item, key);
    const value =
      !labelKey && typeof label === "string" ? (config[label]?.label ?? label) : itemConfig?.label;

    if (labelFormatter) {
      tooltipLabel = (
        <div className={cn("min-w-0 font-medium break-all", labelClassName)}>
          {labelFormatter(value, payload)}
        </div>
      );
    } else if (value) {
      tooltipLabel = (
        <div className={cn("min-w-0 font-medium break-all", labelClassName)}>{value}</div>
      );
    }
  }

  const visibleItems = payload.filter((item) => item.type !== "none");
  const nestLabel = visibleItems.length === 1 && indicator !== "dot";

  return (
    <div
      className={cn(
        "flex max-w-full min-w-0 flex-col gap-1.5 overflow-hidden rounded-lg border border-border/70 bg-popover px-2.5 py-1.5 text-xs/relaxed text-popover-foreground shadow-md",
        className,
      )}
    >
      {!nestLabel ? tooltipLabel : null}
      <div className="flex min-w-0 flex-col gap-1.5">
        {visibleItems.map((item, index) => {
          const key = `${nameKey ?? item.name ?? item.dataKey ?? "value"}`;
          const itemConfig = getPayloadConfigFromPayload(config, item, key);
          const indicatorColor =
            color ??
            (typeof item.payload?.fill === "string" ? item.payload.fill : undefined) ??
            item.color;

          return (
            <div
              key={key}
              className={cn(
                "flex w-full min-w-0 items-stretch gap-2 [&>svg]:h-2.5 [&>svg]:w-2.5 [&>svg]:text-muted-foreground",
                indicator === "dot" && "items-center",
              )}
            >
              {formatter && item.value !== undefined && item.value !== null && item.name ? (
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
                      "flex min-w-0 flex-1 justify-between gap-3 leading-none",
                      nestLabel ? "items-end" : "items-center",
                    )}
                  >
                    <div className="grid min-w-0 gap-1.5">
                      {nestLabel ? tooltipLabel : null}
                      <span className="min-w-0 break-words text-muted-foreground">
                        {itemConfig?.label ?? item.name}
                      </span>
                    </div>
                    {item.value != null && (
                      <span className="shrink-0 font-medium text-foreground tabular-nums">
                        {valueFormatter
                          ? valueFormatter(item.value, item)
                          : typeof item.value === "number"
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

function ChartLegendContent({
  className,
  hideIcon = false,
  payload,
  verticalAlign = "bottom",
  nameKey,
}: React.ComponentProps<"div"> & {
  hideIcon?: boolean;
  nameKey?: string;
  verticalAlign?: "top" | "bottom";
  payload?: readonly ChartLegendPayloadItem[];
}) {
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
          const key = `${nameKey ?? item.dataKey ?? item.value ?? "value"}`;
          const itemConfig = getPayloadConfigFromPayload(config, item, key);

          return (
            <div
              key={key}
              className="flex items-center gap-1.5 [&>svg]:h-3 [&>svg]:w-3 [&>svg]:text-muted-foreground"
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

export type BarChartSeries<TDatum extends Record<string, unknown>> = {
  dataKey: Extract<keyof TDatum, string>;
  color?: string;
  label?: React.ReactNode;
};

export type BarChartProps<TDatum extends Record<string, unknown>> = {
  data: readonly TDatum[];
  series: readonly BarChartSeries<TDatum>[];
  categoryKey: Extract<keyof TDatum, string>;
  layout?: "horizontal" | "vertical";
  ariaLabel?: string;
  maxBarSize?: number;
  yAxisWidth?: number;
  xAxisHeight?: number;
  xAxisLabelWidthPx?: number;
  xAxisMaxTicks?: number;
  xAxisMinGapPx?: number;
  yAxisMaxTicks?: number;
  valueDomain?: readonly [number, number];
  valueTicks?: readonly number[] | ((plotWidth: number) => readonly number[]);
  valueTickFormatter?: (value: number) => string;
  categoryTickFormatter?: (value: string, index: number, datum: TDatum) => string;
  tooltipLabelFormatter?: (datum: TDatum, index: number) => React.ReactNode;
  tooltipValueFormatter?: (
    value: number | string,
    item: ChartTooltipPayloadItem,
  ) => React.ReactNode;
  tooltipIndicator?: "dot" | "line" | "dashed";
  showGrid?: boolean;
  className?: string;
};

type ComputedBarRect = {
  key: string;
  seriesKey: string;
  datumIndex: number;
  x: number;
  y: number;
  width: number;
  height: number;
  fill: string;
};

type ComputedAxisTick = {
  key: string;
  x: number;
  y: number;
  anchor: "start" | "middle" | "end";
  label: string;
  fullLabel: string;
  truncated: boolean;
};

type ComputedGridLine = {
  key: string;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
};

type ComputedChartGeometry = {
  plotLeft: number;
  plotTop: number;
  plotRight: number;
  plotBottom: number;
  plotWidth: number;
  plotHeight: number;
  bandSize: number;
  bars: ComputedBarRect[];
  xTicks: ComputedAxisTick[];
  yTicks: ComputedAxisTick[];
  gridLines: ComputedGridLine[];
  anchorPoints: { x: number; y: number }[];
};

function readNumericValue(datum: Record<string, unknown>, key: string): number {
  const raw = datum[key];
  return typeof raw === "number" && Number.isFinite(raw) ? raw : 0;
}

function readCategoryValue(datum: Record<string, unknown>, key: string): string {
  const raw = datum[key];
  return raw == null ? "" : String(raw);
}

function computeBarChartGeometry<TDatum extends Record<string, unknown>>({
  data,
  series,
  categoryKey,
  layout,
  width,
  height,
  maxBarSize,
  yAxisWidth,
  xAxisHeight,
  xAxisLabelWidthPx,
  xAxisMaxTicks,
  xAxisMinGapPx,
  yAxisMaxTicks,
  valueDomain,
  valueTicks,
  valueTickFormatter,
  categoryTickFormatter,
  showGrid,
}: {
  data: readonly TDatum[];
  series: readonly BarChartSeries<TDatum>[];
  categoryKey: Extract<keyof TDatum, string>;
  layout: "horizontal" | "vertical";
  width: number;
  height: number;
  maxBarSize: number;
  yAxisWidth: number;
  xAxisHeight: number;
  xAxisLabelWidthPx: number;
  xAxisMaxTicks: number;
  xAxisMinGapPx: number;
  yAxisMaxTicks: number;
  valueDomain?: readonly [number, number];
  valueTicks?: readonly number[] | ((plotWidth: number) => readonly number[]);
  valueTickFormatter?: (value: number) => string;
  categoryTickFormatter?: (value: string, index: number, datum: TDatum) => string;
  showGrid: boolean;
}): ComputedChartGeometry {
  const safeW = Math.max(1, width);
  const safeH = Math.max(1, height);
  const plotTop = DEFAULT_MARGIN_TOP;
  const plotBottom = Math.max(plotTop + 1, safeH - xAxisHeight - DEFAULT_MARGIN_BOTTOM);
  const plotHeight = Math.max(1, plotBottom - plotTop);

  let dataMin = 0;
  let dataMax = 0;
  for (let i = 0; i < data.length; i++) {
    const row = data[i]!;
    for (let s = 0; s < series.length; s++) {
      const val = readNumericValue(row, series[s]!.dataKey);
      if (val < dataMin) dataMin = val;
      if (val > dataMax) dataMax = val;
    }
  }

  const autoScale = computeNiceTicks(dataMin, dataMax, 5);
  let domainMin = valueDomain ? valueDomain[0] : autoScale.domain[0];
  let domainMax = valueDomain ? valueDomain[1] : autoScale.domain[1];
  if (!Number.isFinite(domainMin) || !Number.isFinite(domainMax) || domainMax <= domainMin) {
    domainMin = 0;
    domainMax = 4;
  }
  const domainSpan = domainMax - domainMin;

  const formatVal = valueTickFormatter ?? formatDefaultAxisValue;
  const count = data.length;
  const seriesCount = Math.max(1, series.length);
  const bars: ComputedBarRect[] = [];
  const xTicks: ComputedAxisTick[] = [];
  const yTicks: ComputedAxisTick[] = [];
  const gridLines: ComputedGridLine[] = [];
  const anchorPoints: { x: number; y: number }[] = [];

  if (layout === "horizontal") {
    const tentativePlotWidth = Math.max(1, safeW - yAxisWidth - DEFAULT_MARGIN_RIGHT);
    const resolvedValueTicks: readonly number[] =
      typeof valueTicks === "function"
        ? valueTicks(tentativePlotWidth)
        : valueTicks && valueTicks.length > 0
          ? valueTicks
          : autoScale.ticks;

    let maxTickLabelWidth = 0;
    const formattedValueLabels: string[] = [];
    for (let t = 0; t < resolvedValueTicks.length; t++) {
      const label = formatVal(resolvedValueTicks[t]!);
      formattedValueLabels.push(label);
      const w = estimateTextWidthPx(label);
      if (w > maxTickLabelWidth) maxTickLabelWidth = w;
    }

    const maxAllowedYAxis = Math.max(yAxisWidth, Math.floor(safeW * 0.42));
    const effectiveYAxisWidth = Math.min(
      maxAllowedYAxis,
      Math.max(yAxisWidth, Math.ceil(maxTickLabelWidth + AXIS_LABEL_EDGE_PADDING_PX)),
    );
    const plotLeft = Math.min(effectiveYAxisWidth, Math.max(0, safeW - DEFAULT_MARGIN_RIGHT - 1));
    const plotRight = Math.max(plotLeft + 1, safeW - DEFAULT_MARGIN_RIGHT);
    const plotWidth = Math.max(1, plotRight - plotLeft);

    const bandWidth = count > 0 ? plotWidth / count : plotWidth;
    const yForValue = (val: number) => plotBottom - ((val - domainMin) / domainSpan) * plotHeight;
    const baselineY = yForValue(clamp(0, domainMin, domainMax));

    for (let t = 0; t < resolvedValueTicks.length; t++) {
      const val = resolvedValueTicks[t]!;
      const y = clamp(yForValue(val), plotTop, plotBottom);
      const fullLabel = formattedValueLabels[t]!;
      const { text, truncated } = truncateCategoryLabel(fullLabel, plotLeft);
      yTicks.push({
        key: `y-${val}`,
        x: Math.max(0, plotLeft - 8),
        y,
        anchor: "end",
        label: text,
        fullLabel,
        truncated,
      });
      if (showGrid) {
        gridLines.push({
          key: `grid-y-${val}`,
          x1: plotLeft,
          y1: y,
          x2: plotRight,
          y2: y,
        });
      }
    }

    if (count > 0) {
      const xLayout = computeAxisTickLayout({
        count,
        containerWidth: safeW,
        reservedWidth: effectiveYAxisWidth + DEFAULT_MARGIN_RIGHT,
        labelWidthPx: xAxisLabelWidthPx,
        maxTicksCap: xAxisMaxTicks,
        minGapPx: xAxisMinGapPx,
      });
      for (let i = 0; i < xLayout.ticks.length; i++) {
        const tickIdx = xLayout.ticks[i]!;
        const datum = data[tickIdx];
        if (!datum) continue;
        const rawLabel = readCategoryValue(datum, categoryKey);
        const label = categoryTickFormatter
          ? categoryTickFormatter(rawLabel, tickIdx, datum)
          : rawLabel;
        let anchor: "start" | "middle" | "end" = "middle";
        if (xLayout.alignEdges) {
          if (xLayout.ticks.length <= 1 || i === 0) anchor = "start";
          else if (i === xLayout.ticks.length - 1) anchor = "end";
        }
        xTicks.push({
          key: `x-${tickIdx}`,
          x: plotLeft + (tickIdx + 0.5) * bandWidth,
          y: plotBottom + 8,
          anchor,
          label,
          fullLabel: label,
          truncated: false,
        });
      }

      const innerPadding = count > 40 ? 0.1 : 0.2;
      const barGap = seriesCount > 1 ? Math.min(4, bandWidth * 0.08) : 0;
      const usableBand =
        bandWidth < 4 ? Math.max(1, bandWidth - 0.5) : bandWidth * (1 - innerPadding);
      const rawBarW = (usableBand - barGap * (seriesCount - 1)) / seriesCount;
      const barW = Math.min(maxBarSize, Math.max(1, rawBarW));
      const groupW = barW * seriesCount + barGap * (seriesCount - 1);

      for (let i = 0; i < count; i++) {
        const datum = data[i]!;
        const bandX = plotLeft + i * bandWidth;
        const groupStartX = bandX + (bandWidth - groupW) / 2;
        let topAnchorY = baselineY;

        for (let s = 0; s < series.length; s++) {
          const ser = series[s]!;
          const val = readNumericValue(datum, ser.dataKey);
          const targetY = clamp(yForValue(val), plotTop, plotBottom);
          let barY = Math.min(baselineY, targetY);
          let barH = Math.abs(baselineY - targetY);
          if (val !== 0 && barH < 1) {
            barH = 1;
            barY = val > 0 ? Math.max(plotTop, baselineY - 1) : Math.min(plotBottom - 1, baselineY);
          }
          if (barY < topAnchorY) topAnchorY = barY;
          bars.push({
            key: `${ser.dataKey}-${i}`,
            seriesKey: ser.dataKey,
            datumIndex: i,
            x: groupStartX + s * (barW + barGap),
            y: barY,
            width: barW,
            height: barH,
            fill: ser.color ?? `var(--color-${ser.dataKey})`,
          });
        }

        anchorPoints.push({
          x: bandX + bandWidth / 2,
          y: clamp(topAnchorY, plotTop, plotBottom),
        });
      }
    }

    return {
      plotLeft,
      plotTop,
      plotRight,
      plotBottom,
      plotWidth,
      plotHeight,
      bandSize: bandWidth,
      bars,
      xTicks,
      yTicks,
      gridLines,
      anchorPoints,
    };
  }

  const plotLeft = Math.min(yAxisWidth, Math.max(0, safeW - DEFAULT_MARGIN_RIGHT - 1));
  const plotRight = Math.max(plotLeft + 1, safeW - DEFAULT_MARGIN_RIGHT);
  const plotWidth = Math.max(1, plotRight - plotLeft);
  const resolvedValueTicks: readonly number[] =
    typeof valueTicks === "function"
      ? valueTicks(plotWidth)
      : valueTicks && valueTicks.length > 0
        ? valueTicks
        : autoScale.ticks;

  const bandHeight = count > 0 ? plotHeight / count : plotHeight;
  const xForValue = (val: number) => plotLeft + ((val - domainMin) / domainSpan) * plotWidth;
  const baselineX = xForValue(clamp(0, domainMin, domainMax));

  for (let i = 0; i < resolvedValueTicks.length; i++) {
    const val = resolvedValueTicks[i]!;
    const x = clamp(xForValue(val), plotLeft, plotRight);
    const label = formatVal(val);
    let anchor: "start" | "middle" | "end" = "middle";
    if (resolvedValueTicks.length <= 1 || i === 0) anchor = "start";
    else if (i === resolvedValueTicks.length - 1) anchor = "end";
    xTicks.push({
      key: `x-${val}`,
      x,
      y: plotBottom + 8,
      anchor,
      label,
      fullLabel: label,
      truncated: false,
    });
    if (showGrid) {
      gridLines.push({
        key: `grid-x-${val}`,
        x1: x,
        y1: plotTop,
        x2: x,
        y2: plotBottom,
      });
    }
  }

  if (count > 0) {
    const yTickIndices = sampleAxisTickIndices(count, yAxisMaxTicks);
    for (let i = 0; i < yTickIndices.length; i++) {
      const tickIdx = yTickIndices[i]!;
      const datum = data[tickIdx];
      if (!datum) continue;
      const rawLabel = readCategoryValue(datum, categoryKey);
      const fullLabel = categoryTickFormatter
        ? categoryTickFormatter(rawLabel, tickIdx, datum)
        : rawLabel;
      const { text, truncated } = truncateCategoryLabel(fullLabel, plotLeft);
      yTicks.push({
        key: `y-${tickIdx}`,
        x: Math.max(0, plotLeft - 8),
        y: plotTop + (tickIdx + 0.5) * bandHeight,
        anchor: "end",
        label: text,
        fullLabel,
        truncated,
      });
    }

    const innerPadding = count > 12 ? 0.14 : 0.24;
    const barGap = seriesCount > 1 ? Math.min(2, bandHeight * 0.08) : 0;
    const usableBand = Math.max(seriesCount, bandHeight * (1 - innerPadding));
    const rawBarH = (usableBand - barGap * (seriesCount - 1)) / seriesCount;
    const barH = Math.min(maxBarSize, Math.max(1, rawBarH));
    const groupH = barH * seriesCount + barGap * (seriesCount - 1);

    for (let i = 0; i < count; i++) {
      const datum = data[i]!;
      const bandY = plotTop + i * bandHeight;
      const groupStartY = bandY + (bandHeight - groupH) / 2;
      let rightAnchorX = baselineX;

      for (let s = 0; s < series.length; s++) {
        const ser = series[s]!;
        const val = readNumericValue(datum, ser.dataKey);
        const targetX = clamp(xForValue(val), plotLeft, plotRight);
        let barX = Math.min(baselineX, targetX);
        let barW = Math.abs(targetX - baselineX);
        if (val !== 0 && barW < 1) {
          barW = 1;
          barX = val > 0 ? Math.min(plotRight - 1, baselineX) : Math.max(plotLeft, baselineX - 1);
        }
        if (barX + barW > rightAnchorX) rightAnchorX = barX + barW;
        bars.push({
          key: `${ser.dataKey}-${i}`,
          seriesKey: ser.dataKey,
          datumIndex: i,
          x: barX,
          y: groupStartY + s * (barH + barGap),
          width: barW,
          height: barH,
          fill: ser.color ?? `var(--color-${ser.dataKey})`,
        });
      }

      anchorPoints.push({
        x: clamp(rightAnchorX, plotLeft, plotRight),
        y: bandY + bandHeight / 2,
      });
    }
  }

  return {
    plotLeft,
    plotTop,
    plotRight,
    plotBottom,
    plotWidth,
    plotHeight,
    bandSize: bandHeight,
    bars,
    xTicks,
    yTicks,
    gridLines,
    anchorPoints,
  };
}

function BarChart<TDatum extends Record<string, unknown>>({
  data,
  series,
  categoryKey,
  layout = "horizontal",
  ariaLabel,
  maxBarSize = 40,
  yAxisWidth = DEFAULT_Y_AXIS_WIDTH,
  xAxisHeight = DEFAULT_X_AXIS_HEIGHT,
  xAxisLabelWidthPx = 58,
  xAxisMaxTicks = DEFAULT_AXIS_MAX_TICKS,
  xAxisMinGapPx = DEFAULT_AXIS_MIN_GAP_PX,
  yAxisMaxTicks = 6,
  valueDomain,
  valueTicks,
  valueTickFormatter,
  categoryTickFormatter,
  tooltipLabelFormatter,
  tooltipValueFormatter,
  tooltipIndicator = "dot",
  showGrid = true,
  className,
}: BarChartProps<TDatum>) {
  const { config, width, height } = useChart();
  const statusId = React.useId();
  const [activeIndex, setActiveIndex] = React.useState<number | null>(null);
  const tooltipRef = React.useRef<HTMLDivElement>(null);
  const cachedRectRef = React.useRef<{
    left: number;
    top: number;
    width: number;
    height: number;
  } | null>(null);

  React.useEffect(() => {
    if (typeof window === "undefined") return;
    const invalidateRect = () => {
      cachedRectRef.current = null;
    };
    window.addEventListener("scroll", invalidateRect, { capture: true, passive: true });
    window.addEventListener("resize", invalidateRect, { passive: true });
    return () => {
      window.removeEventListener("scroll", invalidateRect, { capture: true });
      window.removeEventListener("resize", invalidateRect);
    };
  }, []);

  const geometry = computeBarChartGeometry({
    data,
    series,
    categoryKey,
    layout,
    width,
    height,
    maxBarSize,
    yAxisWidth,
    xAxisHeight,
    xAxisLabelWidthPx,
    xAxisMaxTicks,
    xAxisMinGapPx,
    yAxisMaxTicks,
    valueDomain,
    valueTicks,
    valueTickFormatter,
    categoryTickFormatter,
    showGrid,
  });

  const safeActiveIndex =
    activeIndex !== null && activeIndex >= 0 && activeIndex < data.length ? activeIndex : null;

  const activeDatum = safeActiveIndex !== null ? data[safeActiveIndex] : undefined;
  const activeAnchor =
    safeActiveIndex !== null ? geometry.anchorPoints[safeActiveIndex] : undefined;
  const activeAnchorX = activeAnchor?.x ?? 0;
  const activeAnchorY = activeAnchor?.y ?? 0;
  const hasActiveDatum =
    safeActiveIndex !== null && activeDatum !== undefined && activeAnchor !== undefined;

  const activePayload: ChartTooltipPayloadItem[] =
    activeDatum !== undefined
      ? series.map((ser) => ({
          dataKey: ser.dataKey,
          name: ser.dataKey,
          value: readNumericValue(activeDatum, ser.dataKey),
          color: ser.color ?? `var(--color-${ser.dataKey})`,
          payload: activeDatum,
        }))
      : [];

  const activeCategoryLabel =
    activeDatum !== undefined ? readCategoryValue(activeDatum, categoryKey) : "";

  const liveAnnouncement = (() => {
    if (!hasActiveDatum || activeDatum === undefined || safeActiveIndex === null) return "";
    const formattedHeading = tooltipLabelFormatter
      ? toPlainText(tooltipLabelFormatter(activeDatum, safeActiveIndex))
      : "";
    const heading = formattedHeading || activeCategoryLabel;
    const parts: string[] = [];
    for (let i = 0; i < series.length; i++) {
      const ser = series[i]!;
      const item = activePayload[i]!;
      const val = readNumericValue(activeDatum, ser.dataKey);
      const labelText =
        toPlainText(ser.label) || toPlainText(config[ser.dataKey]?.label) || ser.dataKey;
      const formattedVal = tooltipValueFormatter
        ? toPlainText(tooltipValueFormatter(val, item)) || val.toLocaleString()
        : val.toLocaleString();
      parts.push(`${labelText} ${formattedVal}`);
    }
    return heading ? `${heading}: ${parts.join(", ")}` : parts.join(", ");
  })();

  const tooltipPos = hasActiveDatum
    ? computeTooltipPosition({
        anchorX: activeAnchorX,
        anchorY: activeAnchorY,
        containerWidth: width,
        containerHeight: height,
      })
    : null;

  useIsomorphicLayoutEffect(() => {
    if (!hasActiveDatum) return;
    const tt = tooltipRef.current;
    if (!tt) return;
    const rect = tt.getBoundingClientRect();
    const measuredW = rect.width > 0 ? rect.width : tt.offsetWidth;
    const measuredH = rect.height > 0 ? rect.height : tt.offsetHeight;
    if (measuredW <= 0 && measuredH <= 0) return;
    const nextPos = computeTooltipPosition({
      anchorX: activeAnchorX,
      anchorY: activeAnchorY,
      containerWidth: width,
      containerHeight: height,
      tooltipWidth: measuredW,
      tooltipHeight: measuredH,
    });
    tt.style.transform = `translate3d(${nextPos.left}px, ${nextPos.top}px, 0)`;
    tt.style.maxWidth = `${nextPos.maxWidth}px`;
    tt.style.maxHeight = `${nextPos.maxHeight}px`;
    tt.dataset.tooltipLeft = String(nextPos.left);
    tt.dataset.tooltipTop = String(nextPos.top);
  });

  const resolveHostOrigin = (svg: SVGSVGElement) => {
    const cached = cachedRectRef.current;
    if (!cached || cached.width !== width || cached.height !== height) {
      const host = svg.closest('[data-slot="chart"]') ?? svg;
      const rect = host.getBoundingClientRect();
      const next = { left: rect.left, top: rect.top, width, height };
      cachedRectRef.current = next;
      return next;
    }
    return cached;
  };

  const updatePointerIndex = (clientX: number, clientY: number, svg: SVGSVGElement) => {
    if (data.length === 0) return;
    const origin = resolveHostOrigin(svg);
    const relX = clientX - origin.left;
    const relY = clientY - origin.top;

    if (layout === "horizontal") {
      if (
        relX < geometry.plotLeft ||
        relX > geometry.plotRight ||
        relY < 0 ||
        relY > geometry.plotBottom
      ) {
        setActiveIndex((prev) => (prev === null ? null : null));
        return;
      }
      const next = clamp(
        Math.floor(((relX - geometry.plotLeft) / geometry.plotWidth) * data.length),
        0,
        data.length - 1,
      );
      setActiveIndex((prev) => (prev === next ? prev : next));
      return;
    }

    if (
      relY < geometry.plotTop ||
      relY > geometry.plotBottom ||
      relX < 0 ||
      relX > geometry.plotRight
    ) {
      setActiveIndex((prev) => (prev === null ? null : null));
      return;
    }
    const next = clamp(
      Math.floor(((relY - geometry.plotTop) / geometry.plotHeight) * data.length),
      0,
      data.length - 1,
    );
    setActiveIndex((prev) => (prev === next ? prev : next));
  };

  const handlePointerEnter = (e: React.PointerEvent<SVGSVGElement>) => {
    const host = e.currentTarget.closest('[data-slot="chart"]') ?? e.currentTarget;
    const rect = host.getBoundingClientRect();
    cachedRectRef.current = { left: rect.left, top: rect.top, width, height };
    updatePointerIndex(e.clientX, e.clientY, e.currentTarget);
  };

  const handlePointerMove = (e: React.PointerEvent<SVGSVGElement>) => {
    updatePointerIndex(e.clientX, e.clientY, e.currentTarget);
  };

  const handleMouseMove = (e: React.MouseEvent<SVGSVGElement>) => {
    updatePointerIndex(e.clientX, e.clientY, e.currentTarget);
  };

  const handleLeave = () => {
    cachedRectRef.current = null;
    setActiveIndex(null);
  };

  const handleFocus = () => {
    if (data.length === 0) return;
    setActiveIndex((prev) => (prev === null ? 0 : clamp(prev, 0, data.length - 1)));
  };

  const handleBlur = () => {
    setActiveIndex(null);
  };

  const handleKeyDown = (e: React.KeyboardEvent<SVGSVGElement>) => {
    if (data.length === 0) return;
    if (e.key === "ArrowRight" || e.key === "ArrowDown") {
      e.preventDefault();
      setActiveIndex((prev) => (prev === null ? 0 : Math.min(data.length - 1, prev + 1)));
    } else if (e.key === "ArrowLeft" || e.key === "ArrowUp") {
      e.preventDefault();
      setActiveIndex((prev) => (prev === null ? data.length - 1 : Math.max(0, prev - 1)));
    } else if (e.key === "Home") {
      e.preventDefault();
      setActiveIndex(0);
    } else if (e.key === "End") {
      e.preventDefault();
      setActiveIndex(data.length - 1);
    } else if (e.key === "Escape") {
      setActiveIndex(null);
    }
  };

  const svgLayers = (
    <>
      {geometry.gridLines.length > 0 ? (
        <g data-chart-grid="" aria-hidden="true" pointerEvents="none">
          {geometry.gridLines.map((line) => (
            <line
              key={line.key}
              x1={line.x1}
              y1={line.y1}
              x2={line.x2}
              y2={line.y2}
              strokeDasharray="3 3"
              strokeWidth={1}
              className="stroke-border/50"
            />
          ))}
        </g>
      ) : null}

      {safeActiveIndex !== null ? (
        <rect
          data-chart-cursor=""
          aria-hidden="true"
          pointerEvents="none"
          className="fill-muted/70"
          x={
            layout === "horizontal"
              ? geometry.plotLeft + safeActiveIndex * geometry.bandSize
              : geometry.plotLeft
          }
          y={
            layout === "horizontal"
              ? geometry.plotTop
              : geometry.plotTop + safeActiveIndex * geometry.bandSize
          }
          width={layout === "horizontal" ? geometry.bandSize : geometry.plotWidth}
          height={layout === "horizontal" ? geometry.plotHeight : geometry.bandSize}
        />
      ) : null}

      <g data-chart-bars="" aria-hidden="true" pointerEvents="none">
        {geometry.bars.map((bar) => (
          <rect
            key={bar.key}
            data-chart-bar=""
            data-series={bar.seriesKey}
            data-index={bar.datumIndex}
            x={bar.x}
            y={bar.y}
            width={bar.width}
            height={bar.height}
            fill={bar.fill}
          />
        ))}
      </g>

      <g data-chart-axis="x" aria-hidden="true" pointerEvents="none">
        {geometry.xTicks.map((tick) => (
          <text
            key={tick.key}
            data-chart-tick=""
            x={tick.x}
            y={tick.y}
            dy="0.71em"
            textAnchor={tick.anchor}
            fontSize={DEFAULT_AXIS_FONT_SIZE}
            className="fill-muted-foreground"
          >
            {tick.label}
          </text>
        ))}
      </g>

      <g data-chart-axis="y" aria-hidden="true">
        {geometry.yTicks.map((tick) =>
          tick.truncated ? (
            <g key={tick.key}>
              <title>{tick.fullLabel}</title>
              <text
                data-chart-tick=""
                data-full-label={tick.fullLabel}
                x={tick.x}
                y={tick.y}
                dy="0.32em"
                textAnchor={tick.anchor}
                fontSize={DEFAULT_AXIS_FONT_SIZE}
                className="fill-muted-foreground"
              >
                {tick.label}
              </text>
            </g>
          ) : (
            <text
              key={tick.key}
              data-chart-tick=""
              x={tick.x}
              y={tick.y}
              dy="0.32em"
              textAnchor={tick.anchor}
              fontSize={DEFAULT_AXIS_FONT_SIZE}
              className="fill-muted-foreground"
            >
              {tick.label}
            </text>
          ),
        )}
      </g>
    </>
  );

  return (
    <div className={cn("relative h-full w-full min-w-0 overflow-hidden", className)}>
      {data.length > 0 ? (
        <svg
          width={width}
          height={height}
          viewBox={`0 0 ${width} ${height}`}
          className="block h-full w-full overflow-hidden rounded-sm focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none focus-visible:ring-inset"
          role="application"
          aria-roledescription="chart"
          aria-label={ariaLabel}
          aria-describedby={liveAnnouncement ? statusId : undefined}
          tabIndex={0}
          onPointerEnter={handlePointerEnter}
          onPointerMove={handlePointerMove}
          onPointerLeave={handleLeave}
          onMouseMove={handleMouseMove}
          onMouseLeave={handleLeave}
          onFocus={handleFocus}
          onBlur={handleBlur}
          onKeyDown={handleKeyDown}
        >
          {svgLayers}
        </svg>
      ) : (
        <svg
          width={width}
          height={height}
          viewBox={`0 0 ${width} ${height}`}
          className="block h-full w-full overflow-hidden rounded-sm"
          role="img"
          aria-label={ariaLabel}
        >
          {svgLayers}
        </svg>
      )}

      <div
        id={statusId}
        role="status"
        aria-live="polite"
        aria-atomic="true"
        className="sr-only text-xs font-normal"
      >
        {liveAnnouncement}
      </div>

      {hasActiveDatum && activeDatum !== undefined && tooltipPos !== null ? (
        <div
          ref={tooltipRef}
          role="tooltip"
          data-chart-tooltip=""
          data-tooltip-left={String(tooltipPos.left)}
          data-tooltip-top={String(tooltipPos.top)}
          className="pointer-events-none absolute top-0 left-0 z-20 w-max overflow-hidden"
          style={{
            transform: `translate3d(${tooltipPos.left}px, ${tooltipPos.top}px, 0)`,
            maxWidth: `${tooltipPos.maxWidth}px`,
            maxHeight: `${tooltipPos.maxHeight}px`,
          }}
        >
          <ChartTooltipContent
            active
            payload={activePayload}
            label={activeCategoryLabel}
            labelFormatter={
              tooltipLabelFormatter
                ? () => tooltipLabelFormatter(activeDatum, safeActiveIndex)
                : undefined
            }
            valueFormatter={tooltipValueFormatter}
            indicator={tooltipIndicator}
          />
        </div>
      ) : null}
    </div>
  );
}

export {
  BarChart,
  ChartContainer,
  ChartLegendContent,
  ChartTooltipContent,
  computeAxisTickLayout,
  computeNiceTicks,
  computeTooltipPosition,
  estimateTextWidthPx,
  sampleAxisTickIndices,
  truncateCategoryLabel,
};
