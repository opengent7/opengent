import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vite-plus/test";

import { useRowWindow } from "~/hooks/useRowWindow";
import { computeVirtualWindow, type VirtualWindow } from "~/lib/virtualWindow";

type ProbeProps = {
  count: number;
  rowHeight?: number;
  height?: number;
  threshold?: number;
  onRender: (snapshot: {
    range: VirtualWindow;
    enabled: boolean;
    scrollToRow: (index: number) => void;
  }) => void;
};

function WindowProbe({
  count,
  rowHeight = 64,
  height = 400,
  threshold = 50,
  onRender,
}: ProbeProps) {
  const { range, ref, enabled, scrollToRow } = useRowWindow<HTMLDivElement>(
    count,
    rowHeight,
    height,
    threshold,
  );
  onRender({ range, enabled, scrollToRow });
  return (
    <div ref={ref} data-testid="row-window-scroller" style={{ height, overflowY: "auto" }}>
      <div style={{ paddingTop: range.topSpacer, paddingBottom: range.bottomSpacer }}>
        {range.startIndex}:{range.endIndex}
      </div>
    </div>
  );
}

describe("useRowWindow", () => {
  it("coalesces 60 small 8px scroll ticks into only the ~7 window transitions instead of 60 renders", () => {
    const callbacks = new Map<number, FrameRequestCallback>();
    let nextId = 1;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;

    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      const id = nextId++;
      callbacks.set(id, cb);
      return id;
    });
    vi.stubGlobal("cancelAnimationFrame", (id: number) => {
      callbacks.delete(id);
    });
    const flushAll = () => {
      const pending = [...callbacks.entries()];
      callbacks.clear();
      for (const [, cb] of pending) cb(0);
    };

    try {
      let renders = 0;
      let latestRange: VirtualWindow | null = null;
      render(
        <WindowProbe
          count={1_000}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={({ range }) => {
            renders += 1;
            latestRange = range;
          }}
        />,
      );
      const scroller = screen.getByTestId("row-window-scroller");
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 400 });

      act(() => {
        flushAll();
      });
      expect(renders).toBe(1);
      expect(latestRange).toEqual(computeVirtualWindow(0, 400, 1_000, 64));

      renders = 0;
      for (let frame = 1; frame <= 60; frame++) {
        act(() => {
          scroller.scrollTop = frame * 8;
          fireEvent.scroll(scroller);
          flushAll();
        });
      }

      expect(renders).toBe(7);
      expect(latestRange).toEqual(computeVirtualWindow(480, 400, 1_000, 64));
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("enforces threshold boundaries (0, threshold, threshold + 1) and cleans up on unmount", () => {
    let observed = 0;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;
    const callbacks = new Map<number, FrameRequestCallback>();
    let nextId = 1;
    const cancelSpy = vi.fn((id: number) => {
      callbacks.delete(id);
    });
    class TrackingRO {
      observe() {
        observed += 1;
      }
      unobserve() {}
      disconnect() {
        observed = Math.max(0, observed - 1);
      }
    }

    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      const id = nextId++;
      callbacks.set(id, cb);
      return id;
    });
    vi.stubGlobal("cancelAnimationFrame", cancelSpy);
    vi.stubGlobal("ResizeObserver", TrackingRO);

    try {
      let latest = {
        enabled: false,
        range: { startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 },
      };
      const { rerender, unmount } = render(
        <WindowProbe
          count={0}
          threshold={50}
          onRender={({ enabled, range }) => {
            latest = { enabled, range };
          }}
        />,
      );
      expect(latest.enabled).toBe(false);
      expect(latest.range).toEqual({ startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 });
      expect(observed).toBe(0);

      rerender(
        <WindowProbe
          count={50}
          threshold={50}
          onRender={({ enabled, range }) => {
            latest = { enabled, range };
          }}
        />,
      );
      expect(latest.enabled).toBe(false);
      expect(latest.range).toEqual({ startIndex: 0, endIndex: 50, topSpacer: 0, bottomSpacer: 0 });
      expect(observed).toBe(0);

      rerender(
        <WindowProbe
          count={51}
          threshold={50}
          onRender={({ enabled, range }) => {
            latest = { enabled, range };
          }}
        />,
      );
      expect(latest.enabled).toBe(true);
      expect(latest.range.endIndex).toBeLessThan(51);
      expect(observed).toBe(1);

      unmount();
      expect(observed).toBe(0);
      expect(cancelSpy).toHaveBeenCalled();
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("clamps scrollTop when itemCount shrinks and resets cleanly across non-virtualized transitions", () => {
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      let latestRange: VirtualWindow | null = null;
      const { rerender } = render(
        <WindowProbe
          count={1_000}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={({ range }) => {
            latestRange = range;
          }}
        />,
      );
      const scroller = screen.getByTestId("row-window-scroller");
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 400 });

      act(() => {
        scroller.scrollTop = 64_000;
        fireEvent.scroll(scroller);
      });
      expect(latestRange).toEqual(computeVirtualWindow(63_600, 400, 1_000, 64));

      rerender(
        <WindowProbe
          count={100}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={({ range }) => {
            latestRange = range;
          }}
        />,
      );
      expect(scroller.scrollTop).toBe(100 * 64 - 400);
      expect(latestRange).toEqual(computeVirtualWindow(6_000, 400, 100, 64));

      rerender(
        <WindowProbe
          count={20}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={({ range }) => {
            latestRange = range;
          }}
        />,
      );
      expect(latestRange).toEqual({ startIndex: 0, endIndex: 20, topSpacer: 0, bottomSpacer: 0 });

      scroller.scrollTop = 0;
      rerender(
        <WindowProbe
          count={200}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={({ range }) => {
            latestRange = range;
          }}
        />,
      );
      expect(latestRange).toEqual(computeVirtualWindow(0, 400, 200, 64));
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("updates virtual window on ResizeObserver viewport height changes and skips width-only resizes", () => {
    let resizeCb: ResizeObserverCallback | null = null;
    class ControllableRO {
      constructor(cb: ResizeObserverCallback) {
        resizeCb = cb;
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);
    vi.stubGlobal("ResizeObserver", ControllableRO);

    try {
      let renders = 0;
      let latestRange: VirtualWindow | null = null;
      let scrollToRowFn: ((index: number) => void) | null = null;
      render(
        <WindowProbe
          count={1_000}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={({ range, scrollToRow }) => {
            renders += 1;
            latestRange = range;
            scrollToRowFn = scrollToRow;
          }}
        />,
      );
      const scroller = screen.getByTestId("row-window-scroller");
      let clientHeightVal = 400;
      Object.defineProperty(scroller, "clientHeight", {
        configurable: true,
        get: () => clientHeightVal,
      });

      renders = 0;
      act(() => {
        resizeCb?.([], {} as ResizeObserver);
      });
      expect(renders).toBe(0);

      clientHeightVal = 800;
      act(() => {
        resizeCb?.([], {} as ResizeObserver);
      });
      expect(renders).toBe(1);
      expect(latestRange).toEqual(computeVirtualWindow(0, 800, 1_000, 64));

      clientHeightVal = 200;
      act(() => {
        resizeCb?.([], {} as ResizeObserver);
      });
      expect(renders).toBe(2);
      expect(latestRange).toEqual(computeVirtualWindow(0, 200, 1_000, 64));

      renders = 0;
      act(() => {
        scrollToRowFn?.(500);
      });
      expect(renders).toBe(1);
      expect(scroller.scrollTop).toBe(500 * 64);
      expect(latestRange).toEqual(computeVirtualWindow(500 * 64, 200, 1_000, 64));

      act(() => {
        fireEvent.scroll(scroller);
      });
      expect(renders).toBe(1);
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });

  it("preserves full bottom scroll and scrollToRow with a sticky thead offset without snapping back", () => {
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      let latestRange: VirtualWindow | null = null;
      let scrollToRowFn: ((index: number) => void) | null = null;
      const { rerender } = render(
        <WindowProbe
          count={100}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={({ range, scrollToRow }) => {
            latestRange = range;
            scrollToRowFn = scrollToRow;
          }}
        />,
      );
      const scroller = screen.getByTestId("row-window-scroller");
      let scrollHeightVal = 100 * 64 + 40;
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 400 });
      Object.defineProperty(scroller, "scrollHeight", {
        configurable: true,
        get: () => scrollHeightVal,
      });

      const bottomScrollTop = 100 * 64 + 40 - 400;
      act(() => {
        scroller.scrollTop = bottomScrollTop;
        fireEvent.scroll(scroller);
      });
      expect(scroller.scrollTop).toBe(bottomScrollTop);
      expect(latestRange).toEqual(computeVirtualWindow(bottomScrollTop, 400, 100, 64));
      expect(latestRange!.endIndex).toBe(100);
      expect(latestRange!.bottomSpacer).toBe(0);

      act(() => {
        scrollToRowFn?.(0);
      });
      expect(scroller.scrollTop).toBe(0);

      act(() => {
        scrollToRowFn?.(99);
      });
      expect(scroller.scrollTop).toBe(bottomScrollTop);
      expect(latestRange!.endIndex).toBe(100);

      scrollHeightVal = 60 * 64 + 40;
      rerender(
        <WindowProbe
          count={60}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={({ range, scrollToRow }) => {
            latestRange = range;
            scrollToRowFn = scrollToRow;
          }}
        />,
      );
      expect(scroller.scrollTop).toBe(60 * 64 + 40 - 400);
      expect(latestRange!.endIndex).toBe(60);
      expect(latestRange!.bottomSpacer).toBe(0);
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("handles empty and dynamic list transitions (0 -> 200 -> 0 -> 200 -> 30 -> 500) and scrollToRow on empty safely", () => {
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      let latest = {
        enabled: false,
        range: { startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 } as VirtualWindow,
        scrollToRow: (_index: number) => {},
      };
      const { rerender } = render(
        <WindowProbe
          count={0}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={(snap) => {
            latest = snap;
          }}
        />,
      );
      const scroller = screen.getByTestId("row-window-scroller");
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 400 });

      act(() => {
        latest.scrollToRow(10);
      });
      expect(latest.enabled).toBe(false);
      expect(latest.range).toEqual({ startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 });

      rerender(
        <WindowProbe
          count={200}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={(snap) => {
            latest = snap;
          }}
        />,
      );
      expect(latest.enabled).toBe(true);
      act(() => {
        scroller.scrollTop = 100 * 64;
        fireEvent.scroll(scroller);
      });
      expect(latest.range).toEqual(computeVirtualWindow(100 * 64, 400, 200, 64));

      rerender(
        <WindowProbe
          count={0}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={(snap) => {
            latest = snap;
          }}
        />,
      );
      expect(latest.enabled).toBe(false);
      expect(latest.range).toEqual({ startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 });

      scroller.scrollTop = 0;
      rerender(
        <WindowProbe
          count={200}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={(snap) => {
            latest = snap;
          }}
        />,
      );
      expect(latest.enabled).toBe(true);
      expect(latest.range).toEqual(computeVirtualWindow(0, 400, 200, 64));

      rerender(
        <WindowProbe
          count={30}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={(snap) => {
            latest = snap;
          }}
        />,
      );
      expect(latest.enabled).toBe(false);
      expect(latest.range).toEqual({ startIndex: 0, endIndex: 30, topSpacer: 0, bottomSpacer: 0 });

      rerender(
        <WindowProbe
          count={500}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={(snap) => {
            latest = snap;
          }}
        />,
      );
      expect(latest.enabled).toBe(true);
      expect(latest.range).toEqual(computeVirtualWindow(0, 400, 500, 64));
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });

  it("keeps ResizeObserver and scroll listeners attached across repeated count updates while enabled", () => {
    let roConstructs = 0;
    let roDisconnects = 0;
    class CountingRO {
      constructor() {
        roConstructs += 1;
      }
      observe() {}
      unobserve() {}
      disconnect() {
        roDisconnects += 1;
      }
    }
    const origRO = globalThis.ResizeObserver;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    vi.stubGlobal("ResizeObserver", CountingRO);
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
    vi.stubGlobal("cancelAnimationFrame", () => undefined);

    try {
      let latestRange: VirtualWindow | null = null;
      const { rerender, unmount } = render(
        <WindowProbe
          count={200}
          rowHeight={64}
          height={400}
          threshold={50}
          onRender={({ range }) => {
            latestRange = range;
          }}
        />,
      );
      const scroller = screen.getByTestId("row-window-scroller");
      Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 400 });
      const addSpy = vi.spyOn(scroller, "addEventListener");
      const removeSpy = vi.spyOn(scroller, "removeEventListener");

      expect(roConstructs).toBe(1);
      expect(roDisconnects).toBe(0);

      for (const nextCount of [199, 198, 250, 120, 80, 300, 150]) {
        rerender(
          <WindowProbe
            count={nextCount}
            rowHeight={64}
            height={400}
            threshold={50}
            onRender={({ range }) => {
              latestRange = range;
            }}
          />,
        );
      }

      expect(roConstructs).toBe(1);
      expect(roDisconnects).toBe(0);
      expect(addSpy).not.toHaveBeenCalledWith("scroll", expect.anything(), expect.anything());
      expect(removeSpy).not.toHaveBeenCalledWith("scroll", expect.anything());
      expect(latestRange).toEqual(computeVirtualWindow(0, 400, 150, 64));

      unmount();
      expect(roDisconnects).toBe(1);
    } finally {
      vi.stubGlobal("ResizeObserver", origRO);
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
    }
  });
});
