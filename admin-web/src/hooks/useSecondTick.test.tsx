import { act, renderHook } from "@testing-library/react";
import { StrictMode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { useCountdownTick, useSecondTick } from "~/hooks/useSecondTick";

function setDocumentHidden(hidden: boolean): void {
  Object.defineProperty(document, "hidden", { value: hidden, configurable: true });
  Object.defineProperty(document, "visibilityState", {
    value: hidden ? "hidden" : "visible",
    configurable: true,
  });
  document.dispatchEvent(new Event("visibilitychange"));
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-25T12:00:00Z"));
  setDocumentHidden(false);
});

afterEach(() => {
  setDocumentHidden(false);
  vi.useRealTimers();
});

describe("useSecondTick", () => {
  it("pauses timer while document is hidden and fires an immediate catch-up tick when visible", () => {
    const renders: number[] = [];
    const { result, unmount } = renderHook(() => {
      const now = useSecondTick();
      renders.push(now);
      return now;
    });

    const initial = result.current;
    act(() => {
      vi.advanceTimersByTime(3_000);
    });
    expect(result.current).toBe(initial + 3_000);
    const rendersBeforeHide = renders.length;

    act(() => {
      setDocumentHidden(true);
      vi.advanceTimersByTime(10_000);
    });
    expect(renders.length).toBe(rendersBeforeHide);
    expect(result.current).toBe(initial + 3_000);

    act(() => {
      setDocumentHidden(false);
    });
    expect(result.current).toBe(initial + 13_000);
    expect(renders.length).toBe(rendersBeforeHide + 1);

    act(() => {
      vi.advanceTimersByTime(2_000);
    });
    expect(result.current).toBe(initial + 15_000);
    unmount();
  });
});

describe("useCountdownTick", () => {
  it("runs at 0Hz when target is null or already expired", () => {
    const renders: number[] = [];
    const expiredTarget = Date.now() - 5_000;
    const { unmount } = renderHook(() => {
      const now = useCountdownTick(expiredTarget);
      renders.push(now);
      return now;
    });

    const countAfterMount = renders.length;
    act(() => {
      vi.advanceTimersByTime(120_000);
    });
    expect(renders.length).toBe(countAfterMount);
    unmount();
  });

  it("ticks every 60s when remaining >= 3600s and stops at 0Hz once countdown hits zero", () => {
    const longTarget = Date.now() + 9_000_000;
    const longRenders: number[] = [];
    const longHook = renderHook(() => {
      const now = useCountdownTick(longTarget);
      longRenders.push(now);
      return now;
    });

    const afterMountLong = longRenders.length;
    act(() => {
      vi.advanceTimersByTime(59_000);
    });
    expect(longRenders.length).toBe(afterMountLong);

    act(() => {
      vi.advanceTimersByTime(1_000);
    });
    expect(longRenders.length).toBe(afterMountLong + 1);
    longHook.unmount();

    const shortTarget = Date.now() + 3_000;
    const shortRenders: number[] = [];
    const shortHook = renderHook(() => {
      const now = useCountdownTick(shortTarget);
      shortRenders.push(now);
      return now;
    });

    act(() => {
      vi.advanceTimersByTime(3_000);
    });
    const atExpiryCount = shortRenders.length;
    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    expect(shortRenders.length).toBe(atExpiryCount);
    shortHook.unmount();
  });

  it("keeps snapshots bucket-local so active 1s ticks never leak into disabled or 60s countdown hooks", () => {
    const start = Date.now();
    const longTarget = start + 3_605_000;
    const activeHook = renderHook(() => useSecondTick(1_000));
    const disabledHook = renderHook(() => useSecondTick(false));
    const longCountdown = renderHook(() => useCountdownTick(longTarget));

    expect(disabledHook.result.current).toBe(start);
    expect(longCountdown.result.current).toBe(start);

    act(() => {
      vi.advanceTimersByTime(4_000);
    });
    expect(activeHook.result.current).toBe(start + 4_000);
    expect(disabledHook.result.current).toBe(start);
    expect(longCountdown.result.current).toBe(start);

    disabledHook.rerender();
    expect(disabledHook.result.current).toBe(start);

    act(() => {
      vi.advanceTimersByTime(56_000);
    });
    expect(longCountdown.result.current).toBe(start + 60_000);

    act(() => {
      vi.advanceTimersByTime(1_000);
    });
    expect(longCountdown.result.current).toBe(start + 61_000);

    activeHook.unmount();
    disabledHook.unmount();
    longCountdown.unmount();
  });

  it("freezes at the last ticked timestamp when useSecondTick transitions to false and ignores NaN countdown targets", () => {
    const start = Date.now();
    const { result, rerender, unmount } = renderHook(
      ({ interval }: { interval: number | false }) => useSecondTick(interval),
      { initialProps: { interval: 1_000 as number | false } },
    );

    act(() => {
      vi.advanceTimersByTime(5_000);
    });
    expect(result.current).toBe(start + 5_000);

    rerender({ interval: false });
    expect(result.current).toBe(start + 5_000);

    act(() => {
      vi.advanceTimersByTime(5_000);
    });
    expect(result.current).toBe(start + 5_000);
    unmount();

    const nanHook = renderHook(() => useCountdownTick(Number.NaN));
    expect(Number.isFinite(nanHook.result.current)).toBe(true);
    act(() => {
      vi.advanceTimersByTime(5_000);
    });
    nanHook.unmount();
  });

  it("resumes ticking cleanly after document hide/show under React StrictMode with multiple subscribers", () => {
    const start = Date.now();
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <StrictMode>{children}</StrictMode>
    );
    const first = renderHook(() => useSecondTick(1_000), { wrapper });
    const second = renderHook(() => useSecondTick(1_000), { wrapper });

    expect(first.result.current).toBe(start);
    expect(second.result.current).toBe(start);

    act(() => {
      vi.advanceTimersByTime(2_000);
    });
    expect(first.result.current).toBe(start + 2_000);
    expect(second.result.current).toBe(start + 2_000);

    act(() => {
      setDocumentHidden(true);
      vi.advanceTimersByTime(10_000);
    });
    expect(first.result.current).toBe(start + 2_000);
    expect(second.result.current).toBe(start + 2_000);

    act(() => {
      setDocumentHidden(false);
    });
    expect(first.result.current).toBe(start + 12_000);
    expect(second.result.current).toBe(start + 12_000);

    act(() => {
      vi.advanceTimersByTime(3_000);
    });
    expect(first.result.current).toBe(start + 15_000);
    expect(second.result.current).toBe(start + 15_000);

    first.unmount();
    act(() => {
      vi.advanceTimersByTime(2_000);
    });
    expect(second.result.current).toBe(start + 17_000);
    second.unmount();
  });
});
