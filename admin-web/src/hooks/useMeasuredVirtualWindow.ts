import { type RefObject, useLayoutEffect, useRef, useState } from "react";

import {
  DEFAULT_OVERSCAN,
  DEFAULT_VIEWPORT_HEIGHT,
  DEFAULT_VIRTUAL_THRESHOLD,
  type VirtualWindow,
} from "~/lib/virtualWindow";

export class MeasuredHeightIndex {
  count = 0;
  estimatedHeight = 1;
  private deltas = new Float64Array(0);
  private tree = new Float64Array(1);
  private maxBit = 1;
  private totalDelta = 0;
  private nonZeroCount = 0;

  constructor(count: number, estimatedHeight: number) {
    this.reset(count, estimatedHeight);
  }

  reset(count: number, estimatedHeight: number): void {
    const safeCount = Number.isFinite(count) && count > 0 ? Math.floor(count) : 0;
    const safeEstimate =
      Number.isFinite(estimatedHeight) && estimatedHeight > 0 ? estimatedHeight : 1;
    this.count = safeCount;
    this.estimatedHeight = safeEstimate;
    this.totalDelta = 0;
    this.nonZeroCount = 0;
    if (this.deltas.length < safeCount) {
      this.deltas = new Float64Array(safeCount);
      this.tree = new Float64Array(safeCount + 1);
    } else {
      this.deltas.fill(0);
      this.tree.fill(0);
    }
    let bit = 1;
    while (bit << 1 > 0 && bit << 1 <= safeCount) {
      bit <<= 1;
    }
    this.maxBit = safeCount > 0 ? bit : 0;
  }

  resize(newCount: number): void {
    const safeCount = Number.isFinite(newCount) && newCount > 0 ? Math.floor(newCount) : 0;
    const oldCount = this.count;
    if (safeCount === oldCount) return;

    const preserved = Math.min(oldCount, safeCount);
    if (this.deltas.length < safeCount) {
      const nextDeltas = new Float64Array(safeCount);
      if (preserved > 0) {
        nextDeltas.set(this.deltas.subarray(0, preserved), 0);
      }
      this.deltas = nextDeltas;
      this.tree = new Float64Array(safeCount + 1);
    } else {
      if (safeCount < oldCount) {
        this.deltas.fill(0, safeCount, oldCount);
      } else if (safeCount > oldCount) {
        this.deltas.fill(0, oldCount, safeCount);
      }
      if (safeCount > 0) {
        this.tree.fill(0, 0, safeCount + 1);
      }
    }

    this.count = safeCount;
    let bit = 1;
    while (bit << 1 > 0 && bit << 1 <= safeCount) {
      bit <<= 1;
    }
    this.maxBit = safeCount > 0 ? bit : 0;

    let totalDelta = 0;
    let nonZeroCount = 0;
    for (let i = 0; i < safeCount; i++) {
      const delta = this.deltas[i]!;
      if (delta !== 0) {
        totalDelta += delta;
        nonZeroCount += 1;
      }
      const idx = i + 1;
      this.tree[idx] = this.tree[idx]! + delta;
      const parent = idx + (idx & -idx);
      if (parent <= safeCount) {
        this.tree[parent] = this.tree[parent]! + this.tree[idx]!;
      }
    }
    this.totalDelta = totalDelta;
    this.nonZeroCount = nonZeroCount;
  }

  get totalHeight(): number {
    return this.count * this.estimatedHeight + this.totalDelta;
  }

  getHeight(index: number): number {
    if (!Number.isInteger(index) || index < 0 || index >= this.count) {
      return this.estimatedHeight;
    }
    return this.estimatedHeight + this.deltas[index]!;
  }

  setHeight(index: number, height: number): boolean {
    if (!Number.isInteger(index) || index < 0 || index >= this.count) {
      return false;
    }
    const rounded = Math.round(height);
    if (!Number.isFinite(rounded) || rounded <= 0) {
      return false;
    }
    const oldDelta = this.deltas[index]!;
    const newDelta = rounded - this.estimatedHeight;
    if (oldDelta === newDelta) {
      return false;
    }
    const diff = newDelta - oldDelta;
    this.deltas[index] = newDelta;
    this.totalDelta += diff;
    if (oldDelta === 0 && newDelta !== 0) {
      this.nonZeroCount += 1;
    } else if (oldDelta !== 0 && newDelta === 0) {
      this.nonZeroCount -= 1;
    }
    for (let i = index + 1; i <= this.count; i += i & -i) {
      this.tree[i] = this.tree[i]! + diff;
    }
    return true;
  }

  prefixHeight(exclusiveEnd: number): number {
    if (this.count <= 0 || exclusiveEnd <= 0) return 0;
    const clamped = Math.min(Math.floor(exclusiveEnd), this.count);
    if (this.nonZeroCount === 0) {
      return clamped * this.estimatedHeight;
    }
    let deltaSum = 0;
    for (let i = clamped; i > 0; i -= i & -i) {
      deltaSum += this.tree[i]!;
    }
    return clamped * this.estimatedHeight + deltaSum;
  }

  findIndexAtOffset(offset: number): number {
    if (this.count <= 0 || offset <= 0) return 0;
    if (this.nonZeroCount === 0) {
      return Math.min(this.count, Math.floor(offset / this.estimatedHeight));
    }
    let pos = 0;
    let acc = 0;
    for (let step = this.maxBit; step > 0; step >>= 1) {
      const next = pos + step;
      if (next <= this.count) {
        const blockSum = step * this.estimatedHeight + this.tree[next]!;
        if (acc + blockSum <= offset) {
          pos = next;
          acc += blockSum;
        }
      }
    }
    return pos;
  }

  findFirstIndexAtOrAfter(offset: number): number {
    if (this.count <= 0 || offset <= 0) return 0;
    if (this.nonZeroCount === 0) {
      return Math.min(this.count, Math.ceil(offset / this.estimatedHeight));
    }
    let pos = 0;
    let acc = 0;
    for (let step = this.maxBit; step > 0; step >>= 1) {
      const next = pos + step;
      if (next <= this.count) {
        const blockSum = step * this.estimatedHeight + this.tree[next]!;
        if (acc + blockSum < offset) {
          pos = next;
          acc += blockSum;
        }
      }
    }
    return Math.min(this.count, pos + 1);
  }

  computeWindow(
    scrollTop: number,
    viewportHeight: number,
    headerHeight: number,
    overscan: number,
    defaultViewportHeight = DEFAULT_VIEWPORT_HEIGHT,
  ): VirtualWindow {
    if (this.count <= 0) {
      return { startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 };
    }
    const safeViewport = viewportHeight > 0 ? viewportHeight : defaultViewportHeight;
    const bodyViewport = Math.max(this.estimatedHeight, safeViewport - Math.max(0, headerHeight));
    const totalHeight = this.totalHeight;
    const maxScroll = Math.max(0, totalHeight - bodyViewport);
    const clampedTop = Math.max(0, Math.min(scrollTop, maxScroll));
    const visibleBottom = clampedTop + bodyViewport;

    const rawStart = Math.min(this.count - 1, this.findIndexAtOffset(clampedTop));
    const rawEnd = this.findFirstIndexAtOrAfter(visibleBottom);

    const startIndex = Math.max(0, rawStart - overscan);
    const endIndex = Math.min(this.count, Math.max(rawStart + 1, rawEnd) + overscan);
    const topSpacer = Math.max(0, this.prefixHeight(startIndex));
    const bottomSpacer = Math.max(0, totalHeight - this.prefixHeight(endIndex));

    return { startIndex, endIndex, topSpacer, bottomSpacer };
  }
}

function computeInitialEstimatedWindow(
  totalCount: number,
  estimatedRowHeight: number,
  defaultViewportHeight: number,
  overscan: number,
): VirtualWindow {
  if (totalCount <= 0) {
    return { startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 };
  }
  const safeViewport = defaultViewportHeight > 0 ? defaultViewportHeight : DEFAULT_VIEWPORT_HEIGHT;
  const bodyViewport = Math.max(estimatedRowHeight, safeViewport);
  const visibleCount = Math.ceil(bodyViewport / estimatedRowHeight);
  const endIndex = Math.min(totalCount, visibleCount + overscan);
  return {
    startIndex: 0,
    endIndex,
    topSpacer: 0,
    bottomSpacer: Math.max(0, (totalCount - endIndex) * estimatedRowHeight),
  };
}

function readBoxBlockSize(
  boxes: readonly ResizeObserverSize[] | ResizeObserverSize | undefined,
): number {
  const first = Array.isArray(boxes) ? boxes[0] : (boxes as ResizeObserverSize | undefined);
  return first && Number.isFinite(first.blockSize) ? first.blockSize : 0;
}

function extractBorderBoxHeight(entry: ResizeObserverEntry): number {
  const borderBlock = readBoxBlockSize(entry.borderBoxSize);
  if (borderBlock > 0) return Math.round(borderBlock);
  const rectHeight = entry.contentRect?.height ?? 0;
  return rectHeight > 0 ? Math.round(rectHeight) : 0;
}

function extractViewportHeight(entry: ResizeObserverEntry): number {
  const contentBlock = readBoxBlockSize(entry.contentBoxSize);
  if (contentBlock > 0) return Math.round(contentBlock);
  const rectHeight = entry.contentRect?.height ?? 0;
  if (rectHeight > 0) return Math.round(rectHeight);
  const borderBlock = readBoxBlockSize(entry.borderBoxSize);
  return borderBlock > 0 ? Math.round(borderBlock) : 0;
}

export type MeasuredVirtualWindowOptions = {
  totalCount: number;
  estimatedRowHeight: number;
  defaultViewportHeight?: number;
  threshold?: number;
  overscan?: number;
  resetKey?: unknown;
  subKey?: unknown;
  hasHeader?: boolean;
};

export type MeasuredVirtualWindowResult<T extends HTMLElement> = {
  scrollerRef: RefObject<T | null>;
  measureRow: (el: HTMLElement | null) => (() => void) | undefined;
  isVirtualized: boolean;
  virtualWindow: VirtualWindow | null;
  resetScroll: () => void;
};

type WindowState = {
  resetKey: unknown;
  subKey: unknown;
  totalCount: number;
  estimatedRowHeight: number;
  window: VirtualWindow;
};

export function useMeasuredVirtualWindow<T extends HTMLElement>({
  totalCount,
  estimatedRowHeight,
  defaultViewportHeight = DEFAULT_VIEWPORT_HEIGHT,
  threshold = DEFAULT_VIRTUAL_THRESHOLD,
  overscan = DEFAULT_OVERSCAN,
  resetKey,
  subKey,
  hasHeader = true,
}: MeasuredVirtualWindowOptions): MeasuredVirtualWindowResult<T> {
  const scrollerRef = useRef<T | null>(null);
  const treeRef = useRef<MeasuredHeightIndex | null>(null);
  const observerRef = useRef<ResizeObserver | null>(null);
  const observedRowsRef = useRef<Set<HTMLElement> | null>(null);
  const lastWindowRef = useRef<VirtualWindow | null>(null);
  const paramsRef = useRef({
    totalCount,
    defaultViewportHeight,
    overscan,
  });
  const triggerSyncRef = useRef<(() => void) | null>(null);
  const [windowState, setWindowState] = useState<WindowState | null>(null);

  const isVirtualized = totalCount > threshold;

  const [measureRow] = useState(() => (el: HTMLElement | null): (() => void) | undefined => {
    if (!el) return undefined;
    let rows = observedRowsRef.current;
    if (!rows) {
      rows = new Set();
      observedRowsRef.current = rows;
    }
    rows.add(el);
    observerRef.current?.observe(el);
    return () => {
      observedRowsRef.current?.delete(el);
      observerRef.current?.unobserve(el);
    };
  });

  const matchesCoreState =
    windowState !== null &&
    windowState.resetKey === resetKey &&
    windowState.subKey === subKey &&
    windowState.estimatedRowHeight === estimatedRowHeight;

  let virtualWindow: VirtualWindow | null = null;
  if (isVirtualized) {
    if (matchesCoreState) {
      if (windowState.totalCount === totalCount) {
        virtualWindow = windowState.window;
      } else {
        const clampedEnd = Math.min(windowState.window.endIndex, totalCount);
        const clampedStart = Math.min(windowState.window.startIndex, clampedEnd);
        const countDelta = totalCount - windowState.totalCount;
        virtualWindow = {
          startIndex: clampedStart,
          endIndex: clampedEnd,
          topSpacer: windowState.window.topSpacer,
          bottomSpacer: Math.max(
            0,
            windowState.window.bottomSpacer + countDelta * estimatedRowHeight,
          ),
        };
      }
    } else {
      virtualWindow = computeInitialEstimatedWindow(
        totalCount,
        estimatedRowHeight,
        defaultViewportHeight,
        overscan,
      );
    }
  }

  useLayoutEffect(() => {
    paramsRef.current = {
      totalCount,
      defaultViewportHeight,
      overscan,
    };
    if (!isVirtualized) return;
    const tree = treeRef.current;
    if (tree && tree.estimatedHeight === estimatedRowHeight && tree.count !== totalCount) {
      tree.resize(totalCount);
    }
    triggerSyncRef.current?.();
  }, [isVirtualized, totalCount, estimatedRowHeight, defaultViewportHeight, overscan]);

  useLayoutEffect(() => {
    if (!isVirtualized) {
      triggerSyncRef.current = null;
      lastWindowRef.current = null;
      return;
    }
    const scroller = scrollerRef.current;
    if (!scroller) return;

    const initialTotalCount = paramsRef.current.totalCount;
    let tree = treeRef.current;
    if (!tree) {
      tree = new MeasuredHeightIndex(initialTotalCount, estimatedRowHeight);
      treeRef.current = tree;
    } else {
      tree.reset(initialTotalCount, estimatedRowHeight);
    }
    lastWindowRef.current = null;

    const thead = hasHeader ? scroller.querySelector<HTMLElement>("thead") : null;
    const hasResizeObserver = typeof ResizeObserver === "function";
    let observedViewportHeight = 0;
    let observedHeaderHeight = 0;
    let rafId: number | null = null;
    let scheduled = false;

    const sync = () => {
      const {
        totalCount: curTotalCount,
        defaultViewportHeight: curDefaultViewportHeight,
        overscan: curOverscan,
      } = paramsRef.current;
      if (tree.count !== curTotalCount) {
        tree.resize(curTotalCount);
      }
      if (!hasResizeObserver) {
        if (thead) {
          const measuredHeader = Math.round(
            thead.getBoundingClientRect().height || thead.offsetHeight,
          );
          if (measuredHeader >= 0) observedHeaderHeight = measuredHeader;
        }
        const rows = observedRowsRef.current;
        if (rows) {
          for (const el of rows) {
            const idx = Number(el.dataset.virtualIndex);
            const measured = Math.round(el.getBoundingClientRect().height || el.offsetHeight);
            if (measured > 0) tree.setHeight(idx, measured);
          }
        }
      }
      const viewportHeight =
        observedViewportHeight > 0
          ? observedViewportHeight
          : scroller.clientHeight || curDefaultViewportHeight;
      const next = tree.computeWindow(
        scroller.scrollTop,
        viewportHeight,
        observedHeaderHeight,
        curOverscan,
        curDefaultViewportHeight,
      );
      const prev = lastWindowRef.current;
      if (
        !prev ||
        next.startIndex !== prev.startIndex ||
        next.endIndex !== prev.endIndex ||
        next.topSpacer !== prev.topSpacer ||
        next.bottomSpacer !== prev.bottomSpacer
      ) {
        lastWindowRef.current = next;
        setWindowState({
          resetKey,
          subKey,
          totalCount: curTotalCount,
          estimatedRowHeight,
          window: next,
        });
      }
    };

    const scheduleSync = () => {
      if (scheduled) return;
      scheduled = true;
      const id = requestAnimationFrame(() => {
        scheduled = false;
        rafId = null;
        sync();
      });
      if (scheduled) {
        rafId = id;
      }
    };

    let observer: ResizeObserver | null = null;
    if (hasResizeObserver) {
      observer = new ResizeObserver((entries) => {
        let changed = false;
        for (const entry of entries) {
          const target = entry.target;
          if (target === scroller) {
            const h = extractViewportHeight(entry);
            if (h > 0 && h !== observedViewportHeight) {
              observedViewportHeight = h;
              changed = true;
            }
          } else if (thead && target === thead) {
            const h = extractBorderBoxHeight(entry);
            if (h >= 0 && h !== observedHeaderHeight) {
              observedHeaderHeight = h;
              changed = true;
            }
          } else if (target instanceof HTMLElement) {
            const idx = Number(target.dataset.virtualIndex);
            const h = extractBorderBoxHeight(entry);
            if (h > 0 && tree.setHeight(idx, h)) {
              changed = true;
            }
          }
        }
        if (changed) scheduleSync();
      });
      observerRef.current = observer;
      observer.observe(scroller);
      if (thead) observer.observe(thead);
      const rows = observedRowsRef.current;
      if (rows) {
        for (const el of rows) {
          observer.observe(el);
        }
      }
    }

    triggerSyncRef.current = scheduleSync;
    scheduleSync();
    scroller.addEventListener("scroll", scheduleSync, { passive: true });
    return () => {
      triggerSyncRef.current = null;
      if (rafId !== null) cancelAnimationFrame(rafId);
      scroller.removeEventListener("scroll", scheduleSync);
      observer?.disconnect();
      if (observerRef.current === observer) {
        observerRef.current = null;
      }
    };
  }, [isVirtualized, estimatedRowHeight, resetKey, subKey, hasHeader]);

  const resetScroll = () => {
    if (scrollerRef.current) scrollerRef.current.scrollTop = 0;
    lastWindowRef.current = null;
    setWindowState(null);
  };

  return { scrollerRef, measureRow, isVirtualized, virtualWindow, resetScroll };
}
