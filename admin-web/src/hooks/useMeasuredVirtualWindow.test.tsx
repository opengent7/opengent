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
});
