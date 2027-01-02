import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vite-plus/test";

import { MeasuredHeightIndex, useMeasuredVirtualWindow } from "~/hooks/useMeasuredVirtualWindow";
import type { VirtualWindow } from "~/lib/virtualWindow";

function naiveComputeMeasuredWindow(
  scrollTop: number,
  viewportHeight: number,
  headerHeight: number,
  totalCount: number,
  estimatedRowHeight: number,
  overscan: number,
  measuredHeights: ReadonlyMap<number, number>,
  defaultViewportHeight = 640,
): VirtualWindow {
  if (totalCount <= 0) {
    return { startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 };
  }
  const safeViewport = viewportHeight > 0 ? viewportHeight : defaultViewportHeight;
  const bodyViewport = Math.max(estimatedRowHeight, safeViewport - Math.max(0, headerHeight));

  let totalHeight = totalCount * estimatedRowHeight;
  for (const [idx, h] of measuredHeights) {
    if (idx >= 0 && idx < totalCount) totalHeight += h - estimatedRowHeight;
  }
  const maxScroll = Math.max(0, totalHeight - bodyViewport);
  const clampedTop = Math.max(0, Math.min(scrollTop, maxScroll));
  const visibleBottom = clampedTop + bodyViewport;

  let rawStart = totalCount;
  let rawEnd = totalCount;
  let offset = 0;
  for (let i = 0; i < totalCount; i++) {
    const h = measuredHeights.get(i) ?? estimatedRowHeight;
    const nextOffset = offset + h;
    if (rawStart === totalCount && nextOffset > clampedTop) rawStart = i;
    if (rawStart !== totalCount && offset >= visibleBottom) {
      rawEnd = i;
      break;
    }
    offset = nextOffset;
  }
  if (rawStart === totalCount) rawStart = Math.max(0, totalCount - 1);
  const startIndex = Math.max(0, rawStart - overscan);
  const endIndex = Math.min(totalCount, Math.max(rawStart + 1, rawEnd) + overscan);

  let topSpacer = startIndex * estimatedRowHeight;
  let bottomSpacer = Math.max(0, (totalCount - endIndex) * estimatedRowHeight);
  for (const [idx, h] of measuredHeights) {
    if (idx < 0 || idx >= totalCount) continue;
    const delta = h - estimatedRowHeight;
    if (idx < startIndex) topSpacer += delta;
    else if (idx >= endIndex) bottomSpacer += delta;
  }
  return {
    startIndex,
    endIndex,
    topSpacer: Math.max(0, topSpacer),
    bottomSpacer: Math.max(0, bottomSpacer),
  };
}

describe("MeasuredHeightIndex (Fenwick tree)", () => {
  it("matches naive O(N) window calculation across boundary sizes, variable heights, updates, and scroll edges", () => {
    const cases = [
      { totalCount: 0, estimate: 60, viewport: 400, header: 40, overscan: 6 },
      { totalCount: 1, estimate: 60, viewport: 400, header: 40, overscan: 6 },
      { totalCount: 10, estimate: 52, viewport: 320, header: 0, overscan: 4 },
      { totalCount: 120, estimate: 72, viewport: 400, header: 44, overscan: 8 },
      { totalCount: 2000, estimate: 60, viewport: 640, header: 42, overscan: 8 },
    ];

    for (const c of cases) {
      const idx = new MeasuredHeightIndex(c.totalCount, c.estimate);
      const measured = new Map<number, number>();

      for (let i = 0; i < c.totalCount; i++) {
        if (i % 7 === 0 || i < 15 || i > c.totalCount - 10) {
          const h = i % 3 === 0 ? 150 : i % 3 === 1 ? 36 : 95;
          measured.set(i, h);
          expect(idx.setHeight(i, h)).toBe(true);
          expect(idx.setHeight(i, h)).toBe(false);
        }
      }

      if (c.totalCount > 5) {
        measured.set(0, c.estimate);
        expect(idx.setHeight(0, c.estimate)).toBe(true);
        measured.set(3, 500);
        expect(idx.setHeight(3, 500)).toBe(true);
      }

      expect(idx.setHeight(-1, 100)).toBe(false);
      expect(idx.setHeight(c.totalCount, 100)).toBe(false);
      expect(idx.setHeight(0, 0)).toBe(false);
      expect(idx.setHeight(0, -10)).toBe(false);
      expect(idx.setHeight(0, Number.NaN)).toBe(false);

      const scrollPositions = [
        -100,
        0,
        1,
        c.estimate - 1,
        c.estimate,
        c.estimate + 1,
        Math.floor(idx.totalHeight / 4),
        Math.floor(idx.totalHeight / 2),
        Math.max(0, idx.totalHeight - c.viewport),
        idx.totalHeight,
        idx.totalHeight + 10_000,
      ];

      for (const scrollTop of scrollPositions) {
        const fast = idx.computeWindow(scrollTop, c.viewport, c.header, c.overscan);
        const ref = naiveComputeMeasuredWindow(
          scrollTop,
          c.viewport,
          c.header,
          c.totalCount,
          c.estimate,
          c.overscan,
          measured,
        );
        expect(fast).toEqual(ref);
      }
    }
  });

  it("handles resetting to smaller/larger counts and reverting all measured rows back to estimate", () => {
    const idx = new MeasuredHeightIndex(200, 60);
    expect(idx.setHeight(10, 140)).toBe(true);
    expect(idx.totalHeight).toBe(200 * 60 + 80);
    expect(idx.setHeight(10, 60)).toBe(true);
    expect(idx.totalHeight).toBe(200 * 60);
    expect(idx.prefixHeight(11)).toBe(11 * 60);

    idx.reset(50, 48);
    expect(idx.totalHeight).toBe(50 * 48);
    expect(idx.getHeight(10)).toBe(48);

    idx.reset(500, 52);
    expect(idx.totalHeight).toBe(500 * 52);
    expect(idx.setHeight(499, 104)).toBe(true);
    expect(idx.totalHeight).toBe(500 * 52 + 52);
  });
});

function TableProbe({
  items,
  rowHeight = 60,
  viewportHeight = 360,
  threshold = 50,
  overscan = 6,
  subKey,
}: {
  items: readonly string[];
  rowHeight?: number;
  viewportHeight?: number;
  threshold?: number;
  overscan?: number;
  subKey?: string;
}) {
  const { scrollerRef, measureRow, isVirtualized, virtualWindow } =
    useMeasuredVirtualWindow<HTMLDivElement>({
      totalCount: items.length,
      estimatedRowHeight: rowHeight,
      defaultViewportHeight: viewportHeight,
      threshold,
      overscan,
      resetKey: items,
      subKey,
    });
  const start = virtualWindow?.startIndex ?? 0;
  const visible = virtualWindow
    ? items.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : items;
  return (
    <div ref={scrollerRef} data-testid="scroller" style={{ height: viewportHeight }}>
      <table>
        <thead>
          <tr>
            <th>Item</th>
          </tr>
        </thead>
        <tbody>
          {virtualWindow && virtualWindow.topSpacer > 0 ? (
            <tr data-slot="spacer-top">
              <td style={{ height: virtualWindow.topSpacer }} />
            </tr>
          ) : null}
          {visible.map((label, i) => (
            <tr
              key={label}
              ref={isVirtualized ? measureRow : undefined}
              data-virtual-index={isVirtualized ? start + i : undefined}
            >
              <td>{label}</td>
            </tr>
          ))}
          {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
            <tr data-slot="spacer-bottom">
              <td style={{ height: virtualWindow.bottomSpacer }} />
            </tr>
          ) : null}
        </tbody>
      </table>
    </div>
  );
}

describe("useMeasuredVirtualWindow hook", () => {
  it("measures rows and header purely via ResizeObserver with zero getBoundingClientRect calls, zero double-rAF storms, and full disconnect on unmount", () => {
    const origRO = globalThis.ResizeObserver;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;

    const observed = new Set<Element>();
    let roCallback: ResizeObserverCallback | null = null;
    let disconnectCount = 0;

    class MockRO {
      constructor(cb: ResizeObserverCallback) {
        roCallback = cb;
      }
      observe(el: Element) {
        observed.add(el);
      }
      unobserve(el: Element) {
        observed.delete(el);
      }
      disconnect() {
        disconnectCount += 1;
        observed.clear();
      }
    }

    const rafQueue = new Map<number, FrameRequestCallback>();
    let rafId = 1;
    vi.stubGlobal("ResizeObserver", MockRO);
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      const id = rafId++;
      rafQueue.set(id, cb);
      return id;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => {
      rafQueue.delete(id);
    });
    const flushRaf = () => {
      const entries = [...rafQueue.entries()];
      rafQueue.clear();
      for (const [, cb] of entries) cb(0);
    };

    const bcrSpy = vi.spyOn(Element.prototype, "getBoundingClientRect");

    try {
      const items = Array.from({ length: 200 }, (_, i) => `item-${String(i).padStart(3, "0")}`);
      const { rerender, unmount } = render(<TableProbe items={items} />);
      const scroller = screen.getByTestId("scroller");
      const thead = scroller.querySelector("thead") as HTMLElement;

      act(() => {
        flushRaf();
      });
      expect(bcrSpy).not.toHaveBeenCalled();

      const rowEls = [...scroller.querySelectorAll<HTMLElement>("[data-virtual-index]")];
      expect(observed.has(scroller)).toBe(true);
      expect(observed.has(thead)).toBe(true);
      for (const row of rowEls) expect(observed.has(row)).toBe(true);

      const initialRowCount = rowEls.length;
      act(() => {
        roCallback?.(
          [
            {
              target: scroller,
              contentBoxSize: [{ blockSize: 360, inlineSize: 600 }],
              borderBoxSize: [{ blockSize: 360, inlineSize: 600 }],
              contentRect: { height: 360 } as DOMRectReadOnly,
            } as unknown as ResizeObserverEntry,
            {
              target: thead,
              borderBoxSize: [{ blockSize: 40, inlineSize: 600 }],
              contentRect: { height: 40 } as DOMRectReadOnly,
            } as unknown as ResizeObserverEntry,
            ...rowEls.map(
              (el) =>
                ({
                  target: el,
                  borderBoxSize: [{ blockSize: 120, inlineSize: 600 }],
                  contentRect: { height: 120 } as DOMRectReadOnly,
                }) as unknown as ResizeObserverEntry,
            ),
          ],
          {} as ResizeObserver,
        );
        flushRaf();
      });

      expect(scroller.querySelectorAll("[data-virtual-index]").length).toBeLessThan(
        initialRowCount,
      );
      expect(rafQueue.size).toBe(0);

      for (let step = 1; step <= 10; step++) {
        act(() => {
          scroller.scrollTop = step * 300;
          fireEvent.scroll(scroller);
          flushRaf();
        });
        expect(rafQueue.size).toBe(0);
      }

      expect(bcrSpy).not.toHaveBeenCalled();

      const replacement = Array.from(
        { length: 200 },
        (_, i) => `next-${String(i).padStart(3, "0")}`,
      );
      rerender(<TableProbe items={replacement} />);
      expect(disconnectCount).toBeGreaterThanOrEqual(1);
      expect(screen.getByText("next-000")).toBeInTheDocument();

      const beforeUnmountDisconnects = disconnectCount;
      unmount();
      expect(disconnectCount).toBe(beforeUnmountDisconnects + 1);
      expect(observed.size).toBe(0);
      expect(bcrSpy).not.toHaveBeenCalled();
    } finally {
      bcrSpy.mockRestore();
      vi.stubGlobal("ResizeObserver", origRO);
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("falls back to contentRect.height when borderBoxSize is absent", () => {
    const origRO = globalThis.ResizeObserver;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;

    let roCallback: ResizeObserverCallback | null = null;
    class ContentRectOnlyRO {
      constructor(cb: ResizeObserverCallback) {
        roCallback = cb;
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    }

    vi.stubGlobal("ResizeObserver", ContentRectOnlyRO);
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      const items = Array.from({ length: 120 }, (_, i) => `row-${i}`);
      render(<TableProbe items={items} />);
      const scroller = screen.getByTestId("scroller");
      const rows = [...scroller.querySelectorAll<HTMLElement>("[data-virtual-index]")];
      const before = rows.length;

      act(() => {
        roCallback?.(
          rows.map(
            (target) =>
              ({
                target,
                borderBoxSize: [],
                contentRect: { height: 150 } as DOMRectReadOnly,
              }) as unknown as ResizeObserverEntry,
          ),
          {} as ResizeObserver,
        );
      });

      expect(scroller.querySelectorAll("[data-virtual-index]").length).toBeLessThan(before);
    } finally {
      vi.stubGlobal("ResizeObserver", origRO);
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("preserves measured heights in MeasuredHeightIndex.resize across grow, shrink, and zero transitions", () => {
    const idx = new MeasuredHeightIndex(10, 40);
    const measured = new Map<number, number>([
      [0, 100],
      [3, 120],
      [7, 90],
      [9, 150],
    ]);
    for (const [i, h] of measured) {
      idx.setHeight(i, h);
    }
    expect(idx.totalHeight).toBe(100 + 40 + 40 + 120 + 40 + 40 + 40 + 90 + 40 + 150);

    idx.resize(15);
    expect(idx.count).toBe(15);
    expect(idx.totalHeight).toBe(100 + 40 + 40 + 120 + 40 + 40 + 40 + 90 + 40 + 150 + 5 * 40);
    expect(idx.computeWindow(200, 300, 40, 2)).toEqual(
      naiveComputeMeasuredWindow(200, 300, 40, 15, 40, 2, measured),
    );

    idx.resize(5);
    const shrunkMeasured = new Map<number, number>([
      [0, 100],
      [3, 120],
    ]);
    expect(idx.count).toBe(5);
    expect(idx.totalHeight).toBe(100 + 40 + 40 + 120 + 40);
    expect(idx.computeWindow(50, 200, 0, 1)).toEqual(
      naiveComputeMeasuredWindow(50, 200, 0, 5, 40, 1, shrunkMeasured),
    );

    idx.resize(8);
    expect(idx.totalHeight).toBe(100 + 40 + 40 + 120 + 40 + 3 * 40);
    expect(idx.computeWindow(50, 200, 0, 1)).toEqual(
      naiveComputeMeasuredWindow(50, 200, 0, 8, 40, 1, shrunkMeasured),
    );

    idx.resize(0);
    expect(idx.count).toBe(0);
    expect(idx.totalHeight).toBe(0);

    const resetIdx = new MeasuredHeightIndex(6, 10);
    resetIdx.setHeight(1, 35);
    resetIdx.setHeight(4, 80);
    resetIdx.setHeight(5, 95);
    expect(resetIdx.getHeight(4)).toBe(80);

    resetIdx.reset(2, 10);
    resetIdx.resize(5);
    expect(resetIdx.getHeight(1)).toBe(10);
    expect(resetIdx.getHeight(4)).toBe(10);
    expect(resetIdx.totalHeight).toBe(50);

    resetIdx.setHeight(3, 70);
    resetIdx.reset(0, 10);
    resetIdx.resize(6);
    for (let i = 0; i < 6; i += 1) {
      expect(resetIdx.getHeight(i)).toBe(10);
    }
    expect(resetIdx.totalHeight).toBe(60);
  });

  it("keeps ResizeObserver and measured heights intact when only totalCount changes with a stable resetKey", () => {
    const origRO = globalThis.ResizeObserver;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;

    let roConstructs = 0;
    let roDisconnects = 0;
    let roCallback: ResizeObserverCallback | null = null;
    class StableCountRO {
      constructor(cb: ResizeObserverCallback) {
        roConstructs += 1;
        roCallback = cb;
      }
      observe() {}
      unobserve() {}
      disconnect() {
        roDisconnects += 1;
      }
    }

    vi.stubGlobal("ResizeObserver", StableCountRO);
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    function StableKeyProbe({ count }: { count: number }) {
      const { scrollerRef, measureRow, virtualWindow } = useMeasuredVirtualWindow<HTMLDivElement>({
        totalCount: count,
        threshold: 50,
        estimatedRowHeight: 40,
        defaultViewportHeight: 320,
        overscan: 2,
        resetKey: "stable-dataset",
      });
      const start = virtualWindow ? virtualWindow.startIndex : 0;
      const end = virtualWindow ? virtualWindow.endIndex : count;
      return (
        <div ref={scrollerRef} data-testid="stable-scroller" style={{ height: 320 }}>
          <table>
            <thead>
              <tr>
                <th>H</th>
              </tr>
            </thead>
            <tbody>
              {virtualWindow && virtualWindow.topSpacer > 0 ? (
                <tr data-testid="top-spacer">
                  <td style={{ height: virtualWindow.topSpacer }} />
                </tr>
              ) : null}
              {Array.from({ length: Math.max(0, end - start) }, (_, offset) => {
                const index = start + offset;
                return (
                  <tr key={index} ref={measureRow} data-virtual-index={index}>
                    <td>row-{index}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      );
    }

    try {
      const { rerender, unmount } = render(<StableKeyProbe count={200} />);
      const scroller = screen.getByTestId("stable-scroller");
      const addSpy = vi.spyOn(scroller, "addEventListener");
      const removeSpy = vi.spyOn(scroller, "removeEventListener");

      expect(roConstructs).toBe(1);
      expect(roDisconnects).toBe(0);

      const row0 = scroller.querySelector<HTMLElement>('[data-virtual-index="0"]')!;
      act(() => {
        roCallback?.(
          [
            {
              target: scroller,
              contentBoxSize: [{ blockSize: 320, inlineSize: 600 }],
              borderBoxSize: [{ blockSize: 320, inlineSize: 600 }],
              contentRect: { height: 320 } as DOMRectReadOnly,
            } as unknown as ResizeObserverEntry,
            {
              target: row0,
              borderBoxSize: [{ blockSize: 200, inlineSize: 600 }],
              contentRect: { height: 200 } as DOMRectReadOnly,
            } as unknown as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        );
      });

      const renderedAfterTallRow = scroller.querySelectorAll("[data-virtual-index]").length;
      for (const nextCount of [199, 195, 220, 180]) {
        rerender(<StableKeyProbe count={nextCount} />);
      }

      expect(roConstructs).toBe(1);
      expect(roDisconnects).toBe(0);
      expect(addSpy).not.toHaveBeenCalledWith("scroll", expect.anything(), expect.anything());
      expect(removeSpy).not.toHaveBeenCalledWith("scroll", expect.anything());
      expect(scroller.querySelectorAll("[data-virtual-index]").length).toBe(renderedAfterTallRow);

      unmount();
      expect(roDisconnects).toBe(1);
    } finally {
      vi.stubGlobal("ResizeObserver", origRO);
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });
});
