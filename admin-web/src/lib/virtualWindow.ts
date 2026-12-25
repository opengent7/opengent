export type VirtualWindow = {
  startIndex: number;
  endIndex: number;
  topSpacer: number;
  bottomSpacer: number;
};

export const DEFAULT_VIRTUAL_THRESHOLD = 80;
export const DEFAULT_ROW_HEIGHT = 52;
export const DEFAULT_OVERSCAN = 8;
export const DEFAULT_VIEWPORT_HEIGHT = 640;

export function computeVirtualWindow(
  scrollTop: number,
  viewportHeight: number,
  totalCount: number,
  rowHeight = DEFAULT_ROW_HEIGHT,
  overscan = DEFAULT_OVERSCAN,
): VirtualWindow {
  if (totalCount <= 0) {
    return { startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 };
  }
  const safeHeight = viewportHeight > 0 ? viewportHeight : DEFAULT_VIEWPORT_HEIGHT;
  const maxScrollTop = Math.max(0, totalCount * rowHeight - safeHeight);
  const clampedScrollTop = Math.max(0, Math.min(scrollTop, maxScrollTop));
  const rawStart = Math.floor(clampedScrollTop / rowHeight);
  const visibleCount = Math.ceil(safeHeight / rowHeight);
  const startIndex = Math.max(0, rawStart - overscan);
  const endIndex = Math.min(totalCount, rawStart + visibleCount + overscan);
  return {
    startIndex,
    endIndex,
    topSpacer: startIndex * rowHeight,
    bottomSpacer: Math.max(0, (totalCount - endIndex) * rowHeight),
  };
}
