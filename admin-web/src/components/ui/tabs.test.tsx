import { act, fireEvent, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { Tabs, TabsList, TabsTrigger } from "~/components/ui/tabs";

afterEach(() => {
  vi.restoreAllMocks();
});

describe("LineTabsList scroll fade rAF coalescing", () => {
  it("coalesces burst scroll events into one rAF, skips unchanged dataset.fade writes, and cancels pending rAF on unmount", () => {
    const callbacks = new Map<number, FrameRequestCallback>();
    let nextId = 1;
    const origRaf = globalThis.requestAnimationFrame;
    const origCancelRaf = globalThis.cancelAnimationFrame;
    const origRO = globalThis.ResizeObserver;

    const rafSpy = vi.fn((cb: FrameRequestCallback) => {
      const id = nextId++;
      callbacks.set(id, cb);
      return id;
    });
    const cancelRafSpy = vi.fn((id: number) => {
      callbacks.delete(id);
    });
    const flushAll = () => {
      const pending = [...callbacks.entries()];
      callbacks.clear();
      for (const [, cb] of pending) cb(0);
    };

    class FakeResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    }

    vi.stubGlobal("requestAnimationFrame", rafSpy);
    vi.stubGlobal("cancelAnimationFrame", cancelRafSpy);
    vi.stubGlobal("ResizeObserver", FakeResizeObserver);

    try {
      const { container, unmount } = render(
        <Tabs defaultValue="a">
          <TabsList variant="line">
            <TabsTrigger value="a">Alpha</TabsTrigger>
            <TabsTrigger value="b">Beta</TabsTrigger>
            <TabsTrigger value="c">Gamma</TabsTrigger>
          </TabsList>
        </Tabs>,
      );

      const list = container.querySelector<HTMLElement>('[data-slot="tabs-list"]')!;
      expect(list.dataset.fade).toBe("none");

      let scrollLeftVal = 0;
      Object.defineProperty(list, "clientWidth", { configurable: true, value: 200 });
      Object.defineProperty(list, "scrollWidth", { configurable: true, value: 500 });
      Object.defineProperty(list, "scrollLeft", {
        configurable: true,
        get: () => scrollLeftVal,
        set: (v: number) => {
          scrollLeftVal = v;
        },
      });

      const mutations: MutationRecord[] = [];
      const mo = new MutationObserver((records) => mutations.push(...records));
      mo.observe(list, { attributes: true, attributeFilter: ["data-fade"] });
      rafSpy.mockClear();

      scrollLeftVal = 50;
      for (let i = 0; i < 10; i++) {
        fireEvent.scroll(list);
      }
      expect(rafSpy).toHaveBeenCalledTimes(1);

      act(() => {
        flushAll();
      });
      mutations.push(...mo.takeRecords());
      expect(list.dataset.fade).toBe("both");
      expect(mutations).toHaveLength(1);

      scrollLeftVal = 60;
      fireEvent.scroll(list);
      act(() => {
        flushAll();
      });
      mutations.push(...mo.takeRecords());
      expect(list.dataset.fade).toBe("both");
      expect(mutations).toHaveLength(1);

      scrollLeftVal = 300;
      fireEvent.scroll(list);
      act(() => {
        flushAll();
      });
      mutations.push(...mo.takeRecords());
      expect(list.dataset.fade).toBe("start");
      expect(mutations).toHaveLength(2);

      scrollLeftVal = 100;
      fireEvent.scroll(list);
      const pendingId = rafSpy.mock.results.at(-1)?.value as number;
      mo.disconnect();
      unmount();
      expect(cancelRafSpy).toHaveBeenCalledWith(pendingId);
      expect(callbacks.size).toBe(0);
    } finally {
      vi.stubGlobal("requestAnimationFrame", origRaf);
      vi.stubGlobal("cancelAnimationFrame", origCancelRaf);
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });
});
