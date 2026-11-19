import type { CursorPagination } from "~/components/DataTable";

const STORAGE_KEY = "opengent.cursorPrev";
const MAX_ENTRIES = 200;
const FIRST_PAGE = "";

type PrevMap = Record<string, string>;

function readMap(): PrevMap {
  try {
    const raw = sessionStorage.getItem(STORAGE_KEY);
    const parsed: unknown = raw ? JSON.parse(raw) : {};
    return parsed && typeof parsed === "object" ? (parsed as PrevMap) : {};
  } catch {
    return {};
  }
}

function writeMap(map: PrevMap) {
  const entries = Object.entries(map);
  const trimmed = entries.length > MAX_ENTRIES ? entries.slice(-MAX_ENTRIES) : entries;
  try {
    sessionStorage.setItem(STORAGE_KEY, JSON.stringify(Object.fromEntries(trimmed)));
  } catch {
    // sessionStorage 不可用（隐私模式配额为 0 等）时只是丢失“上一页”记录，回到第一页。
  }
}

/** 记下“nextToken 的上一页是 cursor”。 */
export function rememberPrev(nextToken: string, cursor: string | undefined) {
  const map = readMap();
  delete map[nextToken];
  map[nextToken] = cursor ?? FIRST_PAGE;
  writeMap(map);
}

/** cursor 的上一页；没有记录时为第一页（undefined）。 */
export function prevOf(cursor: string): string | undefined {
  const prev = readMap()[cursor];
  return prev === undefined || prev === FIRST_PAGE ? undefined : prev;
}

/**
 * 游标分页状态：当前页的 page_token 由页面放在 URL search params 中（可分享）。“上一页”关系按页 token 记在
 * sessionStorage 中，刷新页面或从详情页返回后仍然可用；直接打开别人分享的带 cursor 的链接时没有记录，“上一页”回到第一页。
 */
export function useCursorPage(
  cursor: string | undefined,
  setCursor: (cursor: string | undefined) => void,
  nextPageToken: string | undefined,
): CursorPagination {
  return {
    hasPrev: cursor !== undefined,
    hasNext: Boolean(nextPageToken),
    onNext: () => {
      if (!nextPageToken) return;
      rememberPrev(nextPageToken, cursor);
      setCursor(nextPageToken);
    },
    onPrev: () => setCursor(cursor === undefined ? undefined : prevOf(cursor)),
  };
}
