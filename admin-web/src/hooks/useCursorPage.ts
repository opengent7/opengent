import { useState } from "react";

import type { CursorPagination } from "~/components/DataTable";

/**
 * 游标分页状态：当前页的 page_token 由页面放在 URL search params 中（可分享），这里只记录已经过的页，用于"上一页"。
 * 直接打开带 cursor 的链接时没有历史，"上一页"回到第一页。
 */
export function useCursorPage(
  cursor: string | undefined,
  setCursor: (cursor: string | undefined) => void,
  nextPageToken: string | undefined,
): CursorPagination {
  const [history, setHistory] = useState<(string | undefined)[]>([]);
  return {
    hasPrev: cursor !== undefined,
    hasNext: Boolean(nextPageToken),
    onNext: () => {
      setHistory((h) => [...h, cursor]);
      setCursor(nextPageToken);
    },
    onPrev: () => {
      const prev = history.at(-1);
      setHistory((h) => h.slice(0, -1));
      setCursor(prev);
    },
  };
}
