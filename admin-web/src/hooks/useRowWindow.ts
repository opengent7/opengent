import { useLayoutEffect, useRef, useState } from "react";
import { computeVirtualWindow } from "~/lib/virtualWindow";

type WindowMetrics = {
  scrollTop: number;
  viewportHeight: number | null;
};

export function useRowWindow<T extends HTMLElement>(
  count: number,
  rowHeight: number,
  height = 400,
  threshold = 50,
) {
  const ref = useRef<T>(null);
  const [metrics, setMetrics] = useState<WindowMetrics>({
    scrollTop: 0,
    viewportHeight: null,
  });
  const lastMetricsRef = useRef<WindowMetrics>({ scrollTop: 0, viewportHeight: null });
  const lastWindowRef = useRef({ startIndex: -1, endIndex: -1 });
  const prevCountRef = useRef(0);
  const paramsRef = useRef({ count, rowHeight, height });
  const triggerSyncRef = useRef<((shrunk: boolean) => void) | null>(null);
  const enabled = count > threshold;

  useLayoutEffect(() => {
    paramsRef.current = { count, rowHeight, height };
    const shrunk = count < prevCountRef.current;
    prevCountRef.current = count;
    if (enabled) {
      triggerSyncRef.current?.(shrunk);
    }
  }, [enabled, count, rowHeight, height]);

  useLayoutEffect(() => {
    const node = ref.current;
    if (!node || !enabled) {
      triggerSyncRef.current = null;
      lastWindowRef.current = { startIndex: -1, endIndex: -1 };
      if (lastMetricsRef.current.scrollTop === 0) return;
      const resetFrame = requestAnimationFrame(() => {
        if (lastMetricsRef.current.scrollTop === 0) return;
        const updated = { ...lastMetricsRef.current, scrollTop: 0 };
        lastMetricsRef.current = updated;
        setMetrics(updated);
      });
      return () => cancelAnimationFrame(resetFrame);
    }
    let frame: number | null = null;
    let scheduled = false;
    let pendingShrinkClamp = false;
    const cancelScheduledFrame = () => {
      if (frame !== null) {
        cancelAnimationFrame(frame);
        frame = null;
      }
      scheduled = false;
    };
    const sync = () => {
      const { count: curCount, rowHeight: curRowHeight, height: curHeight } = paramsRef.current;
      const measuredHeight = node.clientHeight > 0 ? node.clientHeight : null;
      const viewportHeight = measuredHeight ?? curHeight;
      if (node.scrollHeight > 0) {
        const domMaxScrollTop = Math.max(0, node.scrollHeight - viewportHeight);
        if (node.scrollTop > domMaxScrollTop) {
          node.scrollTop = domMaxScrollTop;
        }
      } else if (pendingShrinkClamp) {
        const estimatedMaxScrollTop = Math.max(0, curCount * curRowHeight - viewportHeight);
        if (node.scrollTop > estimatedMaxScrollTop) {
          node.scrollTop = estimatedMaxScrollTop;
        }
      }
      pendingShrinkClamp = false;
      const nextScrollTop = node.scrollTop;
      const next = computeVirtualWindow(nextScrollTop, viewportHeight, curCount, curRowHeight);
      const prev = lastWindowRef.current;
      if (next.startIndex !== prev.startIndex || next.endIndex !== prev.endIndex) {
        lastWindowRef.current = { startIndex: next.startIndex, endIndex: next.endIndex };
        const cur = lastMetricsRef.current;
        if (
          cur.scrollTop !== nextScrollTop ||
          (cur.viewportHeight ?? curHeight) !== viewportHeight
        ) {
          const updated = { scrollTop: nextScrollTop, viewportHeight: measuredHeight };
          lastMetricsRef.current = updated;
          setMetrics(updated);
        }
      }
    };
    const scheduleSync = () => {
      if (scheduled) return;
      scheduled = true;
      const id = requestAnimationFrame(() => {
        scheduled = false;
        frame = null;
        sync();
      });
      if (scheduled) {
        frame = id;
      }
    };
    const onResize = () => {
      cancelScheduledFrame();
      sync();
    };
    triggerSyncRef.current = (shrunk: boolean) => {
      if (shrunk) pendingShrinkClamp = true;
      scheduleSync();
    };
    scheduleSync();
    node.addEventListener("scroll", scheduleSync, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(onResize) : null;
    observer?.observe(node);
    return () => {
      triggerSyncRef.current = null;
      node.removeEventListener("scroll", scheduleSync);
      observer?.disconnect();
      cancelScheduledFrame();
    };
  }, [enabled]);

  const effectiveHeight = metrics.viewportHeight ?? height;
  const range = enabled
    ? computeVirtualWindow(metrics.scrollTop, effectiveHeight, count, rowHeight)
    : { startIndex: 0, endIndex: count, topSpacer: 0, bottomSpacer: 0 };

  const scrollToRow = (index: number) => {
    const node = ref.current;
    if (!node) return;
    const measuredHeight = node.clientHeight > 0 ? node.clientHeight : null;
    const viewportHeight = measuredHeight ?? height;
    const target = Math.max(0, index * rowHeight);
    const clamped =
      node.scrollHeight > 0
        ? Math.min(target, Math.max(0, node.scrollHeight - viewportHeight))
        : target;
    node.scrollTop = clamped;
    const actualTop = node.scrollTop;
    if (!enabled) {
      lastWindowRef.current = { startIndex: -1, endIndex: -1 };
      if (lastMetricsRef.current.scrollTop !== 0) {
        const updated = { ...lastMetricsRef.current, scrollTop: 0 };
        lastMetricsRef.current = updated;
        setMetrics(updated);
      }
      return;
    }
    const next = computeVirtualWindow(actualTop, viewportHeight, count, rowHeight);
    lastWindowRef.current = { startIndex: next.startIndex, endIndex: next.endIndex };
    const cur = lastMetricsRef.current;
    if (cur.scrollTop !== actualTop || (cur.viewportHeight ?? height) !== viewportHeight) {
      const updated = { scrollTop: actualTop, viewportHeight: measuredHeight };
      lastMetricsRef.current = updated;
      setMetrics(updated);
    }
  };

  return { range, ref, enabled, scrollToRow };
}
