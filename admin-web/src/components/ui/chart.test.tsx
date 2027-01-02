import { act, fireEvent, render } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import {
  BarChart,
  ChartContainer,
  computeAxisTickLayout,
  computeNiceTicks,
  computeTooltipPosition,
  sampleAxisTickIndices,
} from "~/components/ui/chart";
import {
  bucketDashboardTrend,
  DASHBOARD_TREND_MAX_BUCKETS,
  DashboardCapacityChart,
  DashboardTrendChart,
} from "~/features/dashboard/components/DashboardCharts";
import { LlmTrendChartsGrid } from "~/features/usage/components/LlmTrendChartsGrid";

const ORIG_GET_BCR = Element.prototype.getBoundingClientRect;

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  vi.restoreAllMocks();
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
  let rectMeasures = 0;
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
    rectMeasures += 1;
    if (this.getAttribute("data-slot") === "chart") {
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
    getRectMeasures: () => rectMeasures,
    resetRectMeasures: () => {
      rectMeasures = 0;
    },
  };
}

function assertFiniteSvgGeometry(root: ParentNode) {
  for (const el of Array.from(root.querySelectorAll("svg rect, svg line, svg text"))) {
    for (const attr of ["x", "y", "width", "height", "x1", "y1", "x2", "y2"]) {
      const raw = el.getAttribute(attr);
      if (raw === null) continue;
      const num = Number(raw);
      expect(Number.isFinite(num), `${el.tagName}[${attr}=${raw}] must be finite`).toBe(true);
      if (attr === "width" || attr === "height") {
        expect(num, `${el.tagName}[${attr}=${raw}] must be non-negative`).toBeGreaterThanOrEqual(0);
      }
    }
  }
}

describe("computeAxisTickLayout, sampleAxisTickIndices, computeNiceTicks & computeTooltipPosition", () => {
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

  it("computes nice scales for zero, positive, negative, mixed, fractional, huge, and non-finite ranges", () => {
    expect(computeNiceTicks(0, 0)).toEqual({ domain: [0, 4], ticks: [0, 1, 2, 3, 4] });
    expect(computeNiceTicks(Number.NaN, Number.POSITIVE_INFINITY)).toEqual({
      domain: [0, 4],
      ticks: [0, 1, 2, 3, 4],
    });

    const pos = computeNiceTicks(0, 7.2);
    expect(pos.domain[0]).toBe(0);
    expect(pos.domain[1]).toBeGreaterThanOrEqual(7.2);
    expect(pos.ticks[0]).toBe(0);
    expect(pos.ticks.at(-1)).toBe(pos.domain[1]);

    const neg = computeNiceTicks(-42, -5);
    expect(neg.domain[0]).toBeLessThanOrEqual(-42);
    expect(neg.domain[1]).toBe(0);
    expect(neg.ticks.at(-1)).toBe(0);

    const mixed = computeNiceTicks(-50, 120);
    expect(mixed.domain[0]).toBeLessThanOrEqual(-50);
    expect(mixed.domain[1]).toBeGreaterThanOrEqual(120);
    expect(mixed.ticks).toContain(0);

    const huge = computeNiceTicks(0, 2.5e12);
    expect(huge.domain[0]).toBe(0);
    expect(huge.domain[1]).toBeGreaterThanOrEqual(2.5e12);
    expect(huge.ticks.length).toBeGreaterThanOrEqual(3);
    expect(huge.ticks.length).toBeLessThanOrEqual(12);
  });

  it("clamps tooltip coordinates inside narrow and wide containers at every edge", () => {
    const containers = [
      { w: 120, h: 100 },
      { w: 236, h: 192 },
      { w: 640, h: 224 },
    ];
    for (const { w, h } of containers) {
      for (const anchorX of [0, 10, w / 2, w - 10, w]) {
        for (const anchorY of [0, 10, h / 2, h - 10, h]) {
          const pos = computeTooltipPosition({
            anchorX,
            anchorY,
            containerWidth: w,
            containerHeight: h,
          });
          expect(pos.left).toBeGreaterThanOrEqual(0);
          expect(pos.top).toBeGreaterThanOrEqual(0);
          expect(pos.left).toBeLessThanOrEqual(w);
          expect(pos.top).toBeLessThanOrEqual(h);
          expect(pos.maxWidth).toBeLessThanOrEqual(w);
        }
      }
    }
  });
});

describe("SVG BarChart width-aware ticks, bucketing, edge values, accessibility, and O(1) measurement guard", () => {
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
        .querySelectorAll('[data-chart-axis="x"] [data-chart-tick]'),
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
        .querySelectorAll('[data-chart-axis="x"] [data-chart-tick]'),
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
        .querySelectorAll('[data-chart-axis="x"] [data-chart-tick]'),
    );
    expect(shortLabels).toHaveLength(2);
    expect(shortLabels[0]).toHaveAttribute("text-anchor", "middle");
    expect(shortLabels[1]).toHaveAttribute("text-anchor", "middle");
    unmountShort();

    stubChartRect(236, 192);
    const { container: narrowCap, unmount: unmountCap } = render(
      <DashboardCapacityChart
        data={[{ name: "very-long-kubernetes-worker-pool-node-name-01", cpu: 45, memory: 60 }]}
        config={{
          cpu: { label: "CPU", color: "var(--chart-1)" },
          memory: { label: "Memory", color: "var(--chart-2)" },
        }}
        ariaLabel="Capacity"
      />,
    );
    const capXLabels = Array.from(
      narrowCap.querySelectorAll('[data-chart-axis="x"] [data-chart-tick]'),
    );
    expect(capXLabels.map((el) => el.textContent)).toEqual(["0%", "50%", "100%"]);
    expect(capXLabels[0]).toHaveAttribute("text-anchor", "start");
    expect(capXLabels.at(-1)).toHaveAttribute("text-anchor", "end");
    const capYLabel = narrowCap.querySelector('[data-chart-axis="y"] [data-chart-tick]');
    expect(capYLabel?.textContent).toContain("…");
    expect(capYLabel?.getAttribute("data-full-label")).toBe(
      "very-long-kubernetes-worker-pool-node-name-01",
    );
    expect(narrowCap.querySelector('[data-chart-axis="y"] title')?.textContent).toBe(
      "very-long-kubernetes-worker-pool-node-name-01",
    );
    assertFiniteSvgGeometry(narrowCap);
    unmountCap();
  });

  it("handles empty data, single datum, all-zero values, and negative/huge values without NaN geometry", () => {
    stubChartRect(420, 224);
    const chartConfig = { value: { label: "Value", color: "var(--chart-1)" } };

    const empty = render(
      <ChartContainer config={chartConfig}>
        <BarChart data={[]} series={[{ dataKey: "value" }]} categoryKey="label" ariaLabel="Empty" />
      </ChartContainer>,
    );
    expect(empty.container.querySelectorAll("[data-chart-bar]")).toHaveLength(0);
    expect(empty.container.querySelector("svg")).not.toHaveAttribute("tabindex");
    assertFiniteSvgGeometry(empty.container);
    empty.unmount();

    const single = render(
      <ChartContainer config={chartConfig}>
        <BarChart
          data={[{ label: "Only", value: 12 }]}
          series={[{ dataKey: "value" }]}
          categoryKey="label"
          ariaLabel="Single"
        />
      </ChartContainer>,
    );
    const singleBars = single.container.querySelectorAll("[data-chart-bar]");
    expect(singleBars).toHaveLength(1);
    expect(Number(singleBars[0]?.getAttribute("height"))).toBeGreaterThan(0);
    expect(
      single.container.querySelector('[data-chart-axis="x"] [data-chart-tick]'),
    ).toHaveAttribute("text-anchor", "middle");
    assertFiniteSvgGeometry(single.container);
    single.unmount();

    const zeros = render(
      <ChartContainer config={chartConfig}>
        <BarChart
          data={[
            { label: "D1", value: 0 },
            { label: "D2", value: 0 },
          ]}
          series={[{ dataKey: "value" }]}
          categoryKey="label"
          ariaLabel="Zeros"
        />
      </ChartContainer>,
    );
    for (const bar of Array.from(zeros.container.querySelectorAll("[data-chart-bar]"))) {
      expect(Number(bar.getAttribute("height"))).toBe(0);
    }
    assertFiniteSvgGeometry(zeros.container);
    zeros.unmount();

    const extreme = render(
      <ChartContainer config={chartConfig}>
        <BarChart
          data={[
            { label: "Neg", value: -500_000_000 },
            { label: "Zero", value: 0 },
            { label: "Huge", value: 2_500_000_000 },
          ]}
          series={[{ dataKey: "value" }]}
          categoryKey="label"
          ariaLabel="Extreme"
        />
      </ChartContainer>,
    );
    const extremeBars = Array.from(extreme.container.querySelectorAll("[data-chart-bar]"));
    expect(extremeBars).toHaveLength(3);
    expect(Number(extremeBars[0]?.getAttribute("height"))).toBeGreaterThan(0);
    expect(Number(extremeBars[1]?.getAttribute("height"))).toBe(0);
    expect(Number(extremeBars[2]?.getAttribute("height"))).toBeGreaterThan(0);
    expect(Number(extremeBars[0]?.getAttribute("y"))).toBeGreaterThan(
      Number(extremeBars[2]?.getAttribute("y")),
    );
    assertFiniteSvgGeometry(extreme.container);
    extreme.unmount();
  });

  it("buckets 366-point and 1,000-point DashboardTrendChart series to <= 90 bars while preserving exact totals", () => {
    stubChartRect(640, 224);
    for (const count of [366, 1000] as const) {
      const trendData = makeContinuousDates(count).map((day, i) => ({
        day,
        hours: (i % 12) + 1.5,
      }));
      const bucketed = bucketDashboardTrend(trendData);
      expect(bucketed).toHaveLength(DASHBOARD_TREND_MAX_BUCKETS);
      expect(bucketed.reduce((acc, b) => acc + b.bucketCount, 0)).toBe(count);
      expect(bucketed.reduce((acc, b) => acc + b.hours, 0)).toBeCloseTo(
        trendData.reduce((acc, p) => acc + p.hours, 0),
        8,
      );
      expect(bucketed[0]?.day).toBe(trendData[0]?.day);
      expect(bucketed.at(-1)?.day).toBe(trendData.at(-1)?.day);
      expect(bucketed[0]?.tooltipLabel).toContain(" – ");

      const { container, unmount } = render(
        <DashboardTrendChart
          data={trendData}
          config={{ hours: { label: "Hours", color: "var(--chart-1)" } }}
          ariaLabel="Trend"
          maxBarSize={18}
        />,
      );
      expect(container.querySelectorAll("[data-chart-bar]")).toHaveLength(
        DASHBOARD_TREND_MAX_BUCKETS,
      );
      const xLabels = Array.from(
        container.querySelectorAll('[data-chart-axis="x"] [data-chart-tick]'),
      ).map((el) => el.textContent);
      expect(xLabels[0]).toBe(trendData[0]?.day);
      expect(xLabels.at(-1)).toBe(trendData.at(-1)?.day);
      assertFiniteSvgGeometry(container);
      unmount();
    }
  });

  it("supports hover and keyboard tooltip navigation with container bounds clamping on narrow viewports", () => {
    stubChartRect(236, 200);
    const data = [
      { day: "10/1", hours: 4 },
      { day: "10/2", hours: 9 },
      { day: "10/3", hours: 6 },
    ];
    const { container, unmount } = render(
      <DashboardTrendChart
        data={data}
        config={{ hours: { label: "Hours", color: "var(--chart-1)" } }}
        ariaLabel="Trend"
        maxBarSize={40}
      />,
    );
    const svg = container.querySelector("svg")!;
    expect(svg).toHaveAttribute("tabindex", "0");

    fireEvent.focus(svg);
    let tooltip = container.querySelector("[data-chart-tooltip]") as HTMLElement | null;
    expect(tooltip).not.toBeNull();
    expect(tooltip?.textContent).toContain("10/1");
    expect(tooltip?.textContent).toContain("4");
    expect(Number.parseFloat(tooltip!.style.left)).toBeGreaterThanOrEqual(0);
    expect(Number.parseFloat(tooltip!.style.left)).toBeLessThanOrEqual(236);
    expect(Number.parseFloat(tooltip!.style.top)).toBeGreaterThanOrEqual(0);
    expect(Number.parseFloat(tooltip!.style.top)).toBeLessThanOrEqual(200);

    fireEvent.keyDown(svg, { key: "ArrowRight" });
    tooltip = container.querySelector("[data-chart-tooltip]") as HTMLElement | null;
    expect(tooltip?.textContent).toContain("10/2");
    expect(tooltip?.textContent).toContain("9");

    fireEvent.keyDown(svg, { key: "End" });
    tooltip = container.querySelector("[data-chart-tooltip]") as HTMLElement | null;
    expect(tooltip?.textContent).toContain("10/3");
    expect(Number.parseFloat(tooltip!.style.left)).toBeGreaterThanOrEqual(0);
    expect(Number.parseFloat(tooltip!.style.left)).toBeLessThanOrEqual(236);

    fireEvent.keyDown(svg, { key: "Home" });
    expect(container.querySelector("[data-chart-tooltip]")?.textContent).toContain("10/1");

    fireEvent.keyDown(svg, { key: "Escape" });
    expect(container.querySelector("[data-chart-tooltip]")).toBeNull();

    fireEvent.mouseMove(svg, { clientX: 190, clientY: 80 });
    tooltip = container.querySelector("[data-chart-tooltip]") as HTMLElement | null;
    expect(tooltip).not.toBeNull();
    expect(tooltip?.textContent).toContain("10/3");
    expect(Number.parseFloat(tooltip!.style.left)).toBeGreaterThanOrEqual(0);
    expect(Number.parseFloat(tooltip!.style.left)).toBeLessThanOrEqual(236);

    fireEvent.mouseLeave(svg);
    expect(container.querySelector("[data-chart-tooltip]")).toBeNull();
    unmount();
  });

  it("renders immediately without rAF animation and keeps layout measurements O(1) across 366-point and 1,000-point sets", () => {
    const tracker = stubChartRect(640, 224);
    const rafSpy = vi.spyOn(window, "requestAnimationFrame").mockImplementation(() => 1);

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
      return {
        trendSvg: t.container.querySelector("svg")!,
        unmount: () => {
          t.unmount();
          c.unmount();
          l.unmount();
        },
      };
    };

    tracker.resetRectMeasures();
    const set366 = renderFullSet(366);
    const measuresAt366 = tracker.getRectMeasures();
    set366.unmount();

    tracker.resetRectMeasures();
    const set1000 = renderFullSet(1000);
    const measuresAt1000 = tracker.getRectMeasures();

    for (let step = 0; step < 50; step++) {
      fireEvent.mouseMove(set1000.trendSvg, { clientX: 50 + step * 10, clientY: 100 });
    }
    const measuresAfterHoverSweep = tracker.getRectMeasures();
    set1000.unmount();

    expect(rafSpy).not.toHaveBeenCalled();
    expect(measuresAt366).toBe(5);
    expect(measuresAt1000).toBe(5);
    expect(measuresAfterHoverSweep).toBe(6);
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
      return ORIG_GET_BCR.call(this);
    });

    try {
      const firstOnResize = vi.fn();
      const secondOnResize = vi.fn();
      const chartConfig = { v: { label: "Value", color: "var(--chart-1)" } };
      const sample = [{ x: "A", v: 10 }];

      const { rerender, unmount } = render(
        <ChartContainer config={chartConfig} debounce={0} onResize={firstOnResize}>
          <BarChart data={sample} series={[{ dataKey: "v" }]} categoryKey="x" />
        </ChartContainer>,
      );

      expect(rectMeasures).toBe(1);
      expect(firstOnResize).toHaveBeenCalledTimes(1);
      expect(firstOnResize).toHaveBeenLastCalledWith(640, 224);

      rerender(
        <ChartContainer config={chartConfig} debounce={0} onResize={secondOnResize}>
          <BarChart data={sample} series={[{ dataKey: "v" }]} categoryKey="x" />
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
    stubChartRect(0, 0);

    try {
      const onResize = vi.fn();
      const chartConfig = { v: { label: "Value", color: "var(--chart-1)" } };
      const { container, unmount } = render(
        <ChartContainer config={chartConfig} debounce={0} onResize={onResize}>
          <BarChart data={[{ x: "A", v: 1 }]} series={[{ dataKey: "v" }]} categoryKey="x" />
        </ChartContainer>,
      );

      expect(onResize).not.toHaveBeenCalled();
      expect(Number(container.querySelector("svg")?.getAttribute("width"))).toBe(320);

      act(() => {
        observerCallback?.(
          [{ contentRect: { width: 512, height: 224 } } as ResizeObserverEntry],
          {} as ResizeObserver,
        );
      });
      expect(onResize).toHaveBeenCalledTimes(1);
      expect(onResize).toHaveBeenLastCalledWith(512, 224);
      expect(Number(container.querySelector("svg")?.getAttribute("width"))).toBe(512);
      unmount();
    } finally {
      vi.stubGlobal("ResizeObserver", origResizeObserver);
    }
  });
});
