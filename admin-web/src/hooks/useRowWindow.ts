import { useRef, useState, useLayoutEffect } from "react";
import { computeVirtualWindow } from "~/lib/virtualWindow";

export function useRowWindow<T extends HTMLElement>(
  count: number,
  rowHeight: number,
  height = 400,
  threshold = 50,
) {
  const ref = useRef<T>(null);
  const [scrollTop, setScrollTop] = useState(0);
  const enabled = count > threshold;
  useLayoutEffect(() => {
    const node = ref.current;
    if (!node) return;
    if (!enabled) return;
    let frame: number | undefined;
    const scroll = () => {
      if (frame !== undefined) return;
      frame = requestAnimationFrame(() => {
        frame = undefined;
        setScrollTop(node.scrollTop);
      });
    };
    scroll();
    node.addEventListener("scroll", scroll, { passive: true });
    return () => {
      node.removeEventListener("scroll", scroll);
      if (frame !== undefined) cancelAnimationFrame(frame);
    };
  }, [enabled]);
  const range = enabled
    ? computeVirtualWindow(scrollTop, height, count, rowHeight)
    : { startIndex: 0, endIndex: count, topSpacer: 0, bottomSpacer: 0 };
  const scrollToRow = (index: number) => {
    const node = ref.current;
    if (!node) return;
    node.scrollTop = index * rowHeight;
    setScrollTop(node.scrollTop);
  };
  return { range, ref, enabled, scrollToRow };
}
