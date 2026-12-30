import { act, render } from "@testing-library/react";
import { Bar, BarChart } from "recharts";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import {
  ChartContainer,
  computeAxisTickLayout,
  sampleAxisTickIndices,
} from "~/components/ui/chart";
import {
  DashboardCapacityChart,
  DashboardTrendChart,
} from "~/features/dashboard/components/DashboardCharts";
import { LlmTrendChartsGrid } from "~/features/usage/components/LlmTrendChartsGrid";

const RECHARTS_DOM_UTILS_MODULE = "recharts/es6/util/DOMUtils";
const ORIG_GET_BCR = Element.prototype.getBoundingClientRect;
let clearStringCache: () => void = () => {};

beforeAll(async () => {
  const domUtils = (await import(RECHARTS_DOM_UTILS_MODULE)) as {
    clearStringCache: () => void;
  };
  clearStringCache = domUtils.clearStringCache;
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  vi.restoreAllMocks();
  clearStringCache();
});

function makeContinuousDates(count: number, startUtc = Date.UTC(2024, 0, 1)): string[] {
  return Array.from({ length: count }, (_, i) =>
    new Date(startUtc + i * 86_400_000).toISOString().slice(0, 10),
  );
}

function makeDailySeries(count: number, startUtc = Date.UTC(2024, 0, 1)) {
  return makeContinuousDates(count, startUtc).map((date, i) => ({
    date,
    metrics: {
      request_count: 10 + i,
      attempt_count: 10 + i,
      failed_count: 0,
      denied_count: 0,
      aborted_count: 0,
      usage_reported_count: 10 + i,
      input_tokens: 1000 + i,
      output_tokens: 500,
      cache_read_tokens: 200,
      cache_write_tokens: 100,
      avg_latency_ms: 100,
    },
    cost: {
      estimated: [{ currency: "USD" as const, amount: "1.25", request_count: 10 }],
      unpriced_request_count: 0,
    },
  }));
}

function makeHourlySeries(count: number) {
  const base = Date.UTC(2026, 9, 15, 0, 0, 0);
  return Array.from({ length: count }, (_, i) => ({
    hour: new Date(base + i * 3_600_000).toISOString(),
    metrics: {
      request_count: 10 + i,
      attempt_count: 10 + i,
      failed_count: 0,
      denied_count: 0,
      aborted_count: 0,
      usage_reported_count: 10 + i,
      input_tokens: 1000 + i,
      output_tokens: 500,
      cache_read_tokens: 200,
      cache_write_tokens: 100,
      avg_latency_ms: 100,
    },
    cost: {
      estimated: [{ currency: "USD" as const, amount: "0.75", request_count: 10 }],
      unpriced_request_count: 0,
    },
  }));
}

function stubChartRect(width: number, height = 224) {
  let spanMeasures = 0;
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
    if (this.id === "recharts_measurement_span") {
      spanMeasures += 1;
    }
    if (
      this.getAttribute("data-slot") === "chart" ||
      this.classList.contains("recharts-responsive-container")
    ) {
      return {
        width,
        height,
        top: 0,
        left: 0,
        right: width,
        bottom: height,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      } as DOMRect;
    }
    return ORIG_GET_BCR.call(this);
  });
  return {
    getSpanMeasures: () => spanMeasures,
    resetSpanMeasures: () => {
      spanMeasures = 0;
    },
  };
}

describe("computeAxisTickLayout & sampleAxisTickIndices", () => {
  it("guarantees zero overlap and zero edge clipping across the full width x count x label matrix", () => {
    const widths = [236, 246, 260, 342, 640];
    const counts = [1, 2, 3, 24, 336, 366];
    const profiles = [
      { reserved: 66, label: 84, cap: 5 },
      { reserved: 66, label: 58, cap: 7 },
      { reserved: 42, label: 58, cap: 8 },
    ];
    const minGap = 12;

    for (const width of widths) {
      for (const count of counts) {
        for (const { reserved, label, cap } of profiles) {
          const layout = computeAxisTickLayout({
            count,
            containerWidth: width,
            reservedWidth: reserved,
            labelWidthPx: label,
            maxTicksCap: cap,
            minGapPx: minGap,
          });
          expect(layout.ticks.length).toBeGreaterThanOrEqual(1);
          expect(layout.ticks.length).toBeLessThanOrEqual(Math.min(count, cap));

          const plotWidth = width - reserved;
          const bandWidth = plotWidth / count;
          const boxes = layout.ticks.map((tickIdx, i) => {
            const cx = (tickIdx + 0.5) * bandWidth;
            let anchor: "start" | "middle" | "end" = "middle";
            if (layout.alignEdges) {
              if (layout.ticks.length <= 1 || i === 0) anchor = "start";
              else if (i === layout.ticks.length - 1) anchor = "end";
            }
            if (anchor === "start") return { left: cx, right: cx + label };
            if (anchor === "end") return { left: cx - label, right: cx };
            return { left: cx - label / 2, right: cx + label / 2 };
          });

          for (const box of boxes) {
            expect(box.left).toBeGreaterThanOrEqual(-0.01);
            expect(box.right).toBeLessThanOrEqual(plotWidth + 0.01);
          }
          for (let i = 1; i < boxes.length; i++) {
            expect(boxes[i]!.left - boxes[i - 1]!.right).toBeGreaterThanOrEqual(minGap - 0.5);
          }
        }
      }
    }
  });

  it("handles invalid count and width inputs safely", () => {
    expect(
      computeAxisTickLayout({ count: 0, containerWidth: 640, reservedWidth: 66, labelWidthPx: 58 }),
    ).toEqual({ maxTicks: 0, ticks: [], alignEdges: false });
    expect(
      computeAxisTickLayout({
        count: -5,
        containerWidth: 640,
        reservedWidth: 66,
        labelWidthPx: 58,
      }),
    ).toEqual({ maxTicks: 0, ticks: [], alignEdges: false });
    expect(
      computeAxisTickLayout({
        count: 10,
        containerWidth: 0,
        reservedWidth: 66,
        labelWidthPx: 58,
      }),
    ).toEqual({ maxTicks: 1, ticks: [0], alignEdges: true });
    expect(
      computeAxisTickLayout({
        count: 10,
        containerWidth: Number.NaN,
        reservedWidth: 66,
        labelWidthPx: 58,
      }),
    ).toEqual({ maxTicks: 1, ticks: [0], alignEdges: true });
  });

  it.each([
    [0, 7, []],
    [1, 7, [0]],
    [2, 7, [0, 1]],
    [7, 7, [0, 1, 2, 3, 4, 5, 6]],
    [7, 2, [0, 6]],
    [24, 1, [0]],
    [24, 2, [0, 23]],
    [366, 7, [0, 61, 122, 183, 243, 304, 365]],
    [1000, 8, [0, 143, 285, 428, 571, 714, 856, 999]],
  ] as const)(
    "samples start and end indices for count=%i maxTicks=%i",
    (count, maxTicks, expected) => {
      const indices = sampleAxisTickIndices(count, maxTicks);
      expect(indices).toEqual([...expected]);
      if (count >= 2 && maxTicks >= 2) {
        expect(indices[0]).toBe(0);
        expect(indices.at(-1)).toBe(count - 1);
      }
    },
  );
});

describe("Recharts width-aware ticks, reduced motion, and O(1) measurement guard", () => {
  it("renders range start and end dates on 366-day series, uses centered ticks for short hourly series, and aligns Capacity 100% end tick", () => {
    stubChartRect(640, 224);
    const daily366 = makeDailySeries(366);
    const { container: wideLlm, unmount: unmountWide } = render(
      <LlmTrendChartsGrid
        daily={daily366}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={false}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );
    const wideLabels = Array.from(
      wideLlm
        .querySelector('[data-slot="chart"]')!
        .querySelectorAll(".recharts-xAxis-tick-labels .recharts-cartesian-axis-tick-value"),
    ).map((el) => el.textContent);
    expect(wideLabels.length).toBeLessThanOrEqual(7);
    expect(wideLabels.length).toBeGreaterThanOrEqual(2);
    expect(wideLabels[0]).toBe("1/1");
    expect(wideLabels.at(-1)).toBe("12/31");
    unmountWide();

    const duplicateEndDaily = makeDailySeries(366, Date.UTC(2025, 0, 1));
    const { container: dupLlm, unmount: unmountDup } = render(
      <LlmTrendChartsGrid
        daily={duplicateEndDaily}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={false}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );
    const dupNodes = Array.from(
      dupLlm
        .querySelector('[data-slot="chart"]')!
        .querySelectorAll(".recharts-xAxis-tick-labels .recharts-cartesian-axis-tick-value"),
    );
    expect(dupNodes.length).toBeGreaterThanOrEqual(2);
    expect(dupNodes[0]?.textContent).toBe("1/1");
    expect(dupNodes.at(-1)?.textContent).toBe("1/1");
    expect(Number(dupNodes.at(-1)?.getAttribute("x"))).toBeGreaterThan(
      Number(dupNodes[0]?.getAttribute("x")),
    );
    unmountDup();

    stubChartRect(260, 224);
    const { container: shortHourly, unmount: unmountShort } = render(
      <LlmTrendChartsGrid
        daily={undefined}
        hourly={makeHourlySeries(2)}
        effectiveGranularity="hour"
        costVisible={false}
        isPending={false}
        locale="zh-CN"
        tz="UTC"
      />,
    );
    const shortLabels = Array.from(
      shortHourly
        .querySelector('[data-slot="chart"]')!
        .querySelectorAll(".recharts-xAxis-tick-labels .recharts-cartesian-axis-tick-value"),
    );
    expect(shortLabels).toHaveLength(2);
    expect(shortLabels[0]).toHaveAttribute("text-anchor", "middle");
    expect(shortLabels[1]).toHaveAttribute("text-anchor", "middle");
    unmountShort();

    stubChartRect(236, 192);
    const { container: narrowCap, unmount: unmountCap } = render(
      <DashboardCapacityChart
        data={[{ name: "node-1", cpu: 45, memory: 60 }]}
        config={{
          cpu: { label: "CPU", color: "var(--chart-1)" },
          memory: { label: "Memory", color: "var(--chart-2)" },
        }}
        ariaLabel="Capacity"
      />,
    );
    const capXLabels = Array.from(
      narrowCap.querySelectorAll(".recharts-xAxis-tick-labels .recharts-cartesian-axis-tick-value"),
    );
    expect(capXLabels.map((el) => el.textContent)).toEqual(["0%", "50%", "100%"]);
    expect(capXLabels[0]).toHaveAttribute("text-anchor", "start");
    expect(capXLabels.at(-1)).toHaveAttribute("text-anchor", "end");
    unmountCap();
  });

  it("respects prefers-reduced-motion via Recharts auto animation mode on small series", () => {
    stubChartRect(640, 224);
    const matchMediaSpy = vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
      matches: query.includes("prefers-reduced-motion"),
      media: query,
      onchange: null,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }));

    const smallTrend = makeContinuousDates(7).map((day, i) => ({ day, hours: i + 1 }));
    const { unmount: unmountTrend } = render(
      <DashboardTrendChart
        data={smallTrend}
        config={{ hours: { label: "Hours", color: "var(--chart-1)" } }}
        ariaLabel="Trend"
        maxBarSize={40}
      />,
    );
    const { unmount: unmountLlm } = render(
      <LlmTrendChartsGrid
        daily={makeDailySeries(7)}
        hourly={undefined}
        effectiveGranularity="day"
        costVisible={false}
        isPending={false}
        locale="en-US"
        tz="UTC"
      />,
    );

    expect(
      matchMediaSpy.mock.calls.some(([query]) => String(query).includes("prefers-reduced-motion")),
    ).toBe(true);
    unmountTrend();
    unmountLlm();
  });

  it("keeps recharts_measurement_span measurements O(1) across isolated 366-point and 1,000-point chart sets", () => {
    const tracker = stubChartRect(640, 224);

    const renderFullSet = (count: number) => {
      const dates = makeContinuousDates(count);
      const trendData = dates.map((day, i) => ({ day, hours: (i % 12) + 1 }));
      const capacityData = Array.from({ length: count }, (_, i) => ({
        name: `node-${i + 1}`,
        cpu: (i * 5) % 100,
        memory: (i * 7) % 100,
      }));
      const dailyData = makeDailySeries(count);

      const t = render(
        <DashboardTrendChart
          data={trendData}
          config={{ hours: { label: "Hours", color: "var(--chart-1)" } }}
          ariaLabel="Trend"
          maxBarSize={18}
        />,
      );
      const c = render(
        <DashboardCapacityChart
          data={capacityData}
          config={{
            cpu: { label: "CPU", color: "var(--chart-1)" },
            memory: { label: "Memory", color: "var(--chart-2)" },
          }}
          ariaLabel="Capacity"
        />,
      );
      const l = render(
        <LlmTrendChartsGrid
          daily={dailyData}
          hourly={undefined}
          effectiveGranularity="day"
          costVisible={true}
          isPending={false}
          locale="en-US"
          tz="UTC"
        />,
      );
      return () => {
        t.unmount();
        c.unmount();
        l.unmount();
      };
    };

    clearStringCache();
    tracker.resetSpanMeasures();
    const unmount366 = renderFullSet(366);
    const measuresAt366 = tracker.getSpanMeasures();
    unmount366();

    clearStringCache();
    tracker.resetSpanMeasures();
    const unmount1000 = renderFullSet(1000);
    const measuresAt1000 = tracker.getSpanMeasures();
    unmount1000();

    expect(measuresAt366).toBeLessThan(80);
    expect(measuresAt1000).toBeLessThan(80);
    expect(Math.abs(measuresAt1000 - measuresAt366)).toBeLessThanOrEqual(10);
  });
});

describe("ChartContainer resize stabilization and deduplication", () => {
  it("stabilizes onResize across re-renders, deduplicates identical rounded sizes, and invokes latest callback on real resize", () => {
    let observerCallback: ResizeObserverCallback | null = null;
    const origResizeObserver = globalThis.ResizeObserver;
    class ControlledResizeObserver {
      constructor(cb: ResizeObserverCallback) {
        observerCallback = cb;
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal("ResizeObserver", ControlledResizeObserver);

    let rectMeasures = 0;
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element,
    ) {
      if (this.getAttribute("data-slot") === "chart") {
        rectMeasures += 1;
        return {
          width: 640.4,
          height: 224.2,
          top: 0,
          left: 0,
          right: 640.4,
          bottom: 224.2,
          x: 0,
          y: 0,
          toJSON: () => ({}),
        } as DOMRect;
      }
      if (this.classList.contains("recharts-responsive-container")) {
        return {
          width: 640.4,
          height: 224.2,
          top: 0,
          left: 0,
          right: 640.4,
          bottom: 224.2,
          x: 0,
          y: 0,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return ORIG_GET_BCR.call(this);
    });

    try {
      const firstOnResize = vi.fn();
      const secondOnResize = vi.fn();
      const chartConfig = { v: { label: "Value", color: "var(--chart-1)" } };
      const sample = [{ x: 0, v: 10 }];

      const { rerender, unmount } = render(
        <ChartContainer config={chartConfig} debounce={0} onResize={firstOnResize}>
          <BarChart data={sample}>
            <Bar dataKey="v" isAnimationActive={false} />
          </BarChart>
        </ChartContainer>,
      );

      expect(rectMeasures).toBe(1);
      expect(firstOnResize).toHaveBeenCalledTimes(1);
      expect(firstOnResize).toHaveBeenLastCalledWith(640, 224);

      rerender(
        <ChartContainer config={chartConfig} debounce={0} onResize={secondOnResize}>
          <BarChart data={sample}>
            <Bar dataKey="v" isAnimationActive={false} />
          </BarChart>
        </ChartContainer>,
      );

      expect(rectMeasures).toBe(1);
      expect(firstOnResize).toHaveBeenCalledTimes(1);
      expect(secondOnResize).toHaveBeenCalledTimes(0);

      act(() => {
        observerCallback?.(
          [{ contentRect: { width: 640.3, height: 223.8 } } as ResizeObserverEntry],
          {} as ResizeObserver,
        );
      });
      expect(secondOnResize).toHaveBeenCalledTimes(0);

      act(() => {
        observerCallback?.(
          [{ contentRect: { width: 480.2, height: 224 } } as ResizeObserverEntry],
          {} as ResizeObserver,
        );
      });
      expect(firstOnResize).toHaveBeenCalledTimes(1);
      expect(secondOnResize).toHaveBeenCalledTimes(1);
      expect(secondOnResize).toHaveBeenLastCalledWith(480, 224);

      act(() => {
        observerCallback?.(
          [{ contentRect: { width: 480.1, height: 224.4 } } as ResizeObserverEntry],
          {} as ResizeObserver,
        );
      });
      expect(secondOnResize).toHaveBeenCalledTimes(1);

      act(() => {
        observerCallback?.(
          [{ contentRect: { width: 480, height: 300 } } as ResizeObserverEntry],
          {} as ResizeObserver,
        );
      });
      expect(secondOnResize).toHaveBeenCalledTimes(2);
      expect(secondOnResize).toHaveBeenLastCalledWith(480, 300);

      unmount();
    } finally {
      vi.stubGlobal("ResizeObserver", origResizeObserver);
    }
  });

  it("ignores non-positive initial dimensions until a real positive resize arrives", () => {
    let observerCallback: ResizeObserverCallback | null = null;
    const origResizeObserver = globalThis.ResizeObserver;
    class ControlledResizeObserver {
      constructor(cb: ResizeObserverCallback) {
        observerCallback = cb;
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal("ResizeObserver", ControlledResizeObserver);
    vi.spyOn(console, "warn").mockImplementation(() => {});
    stubChartRect(0, 0);

    try {
      const onResize = vi.fn();
      const chartConfig = { v: { label: "Value", color: "var(--chart-1)" } };
      const { unmount } = render(
        <ChartContainer config={chartConfig} debounce={0} onResize={onResize}>
          <BarChart data={[{ x: 0, v: 1 }]}>
            <Bar dataKey="v" isAnimationActive={false} />
          </BarChart>
        </ChartContainer>,
      );

      expect(onResize).not.toHaveBeenCalled();

      act(() => {
        observerCallback?.(
          [{ contentRect: { width: 512, height: 224 } } as ResizeObserverEntry],
          {} as ResizeObserver,
        );
      });
      expect(onResize).toHaveBeenCalledTimes(1);
      expect(onResize).toHaveBeenLastCalledWith(512, 224);
      unmount();
    } finally {
      vi.stubGlobal("ResizeObserver", origResizeObserver);
    }
  });
});
