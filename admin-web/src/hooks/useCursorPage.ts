import type { CursorPagination } from "~/components/DataTable";

const STORAGE_KEY = "opengent.cursorPrev";
const MAX_ENTRIES = 200;
const FIRST_PAGE = "";
const CURSOR_PARAMS = new Set([
  "cursor",
  "req_cursor",
  "bc_cursor",
  "llm_cursor",
  "mcp_cursor",
  "page_token",
]);

type PrevMap = Record<string, string>;

function stableStringify(value: unknown): string {
  if (value === null || typeof value !== "object") {
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) {
    return `[${value.map((item) => stableStringify(item ?? null)).join(",")}]`;
  }
  const entries = Object.entries(value as Record<string, unknown>)
    .filter(([, v]) => v !== undefined)
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  return `{${entries.map(([k, v]) => `${JSON.stringify(k)}:${stableStringify(v)}`).join(",")}}`;
}

function serializeScope(scope?: unknown): string {
  if (scope !== undefined) {
    return stableStringify(scope);
  }
  if (typeof window === "undefined") {
    return "";
  }
  const params = new URLSearchParams(window.location.search);
  const entries: [string, string][] = [];
  for (const [k, v] of params.entries()) {
    if (!CURSOR_PARAMS.has(k)) {
      entries.push([k, v]);
    }
  }
  entries.sort(([ak, av], [bk, bv]) =>
    ak < bk ? -1 : ak > bk ? 1 : av < bv ? -1 : av > bv ? 1 : 0,
  );
  const qs = new URLSearchParams(entries).toString();
  return qs ? `${window.location.pathname}?${qs}` : window.location.pathname;
}

function entryKey(token: string, scope?: unknown): string {
  return `${serializeScope(scope)}\0${token}`;
}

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

/** 记下在当前列表与筛选条件下“nextToken 的上一页是 cursor”。忽略自指（例如 keepPreviousData 尚未刷新时重复点击）。 */
export function rememberPrev(nextToken: string, cursor: string | undefined, scope?: unknown) {
  if (!nextToken || nextToken === cursor) return;
  const key = entryKey(nextToken, scope);
  const map = readMap();
  delete map[key];
  map[key] = cursor ?? FIRST_PAGE;
  writeMap(map);
}

/** 当前列表与筛选条件下 cursor 的上一页；没有记录或记录指向自身时为第一页（undefined）。 */
export function prevOf(cursor: string, scope?: unknown): string | undefined {
  const prev = readMap()[entryKey(cursor, scope)];
  return prev === undefined || prev === FIRST_PAGE || prev === cursor ? undefined : prev;
}

/**
 * 游标分页状态：当前页的 page_token 由页面放在 URL search params 中（可分享）。“上一页”关系按“列表路径 + 筛选参数 + 页 token”
 * 记在 sessionStorage 中，切换筛选条件不会覆盖同一页边界 token 在另一筛选视图下的上一页记录；直接打开别人分享的链接时回到第一页。
 */
export function useCursorPage(
  cursor: string | undefined,
  setCursor: (cursor: string | undefined) => void,
  nextPageToken: string | undefined,
  isPlaceholderData = false,
  scope?: unknown,
): CursorPagination {
  const effectiveNext =
    !isPlaceholderData && nextPageToken && nextPageToken !== cursor ? nextPageToken : undefined;
  return {
    hasPrev: cursor !== undefined,
    hasNext: Boolean(effectiveNext),
    onNext: () => {
      if (!effectiveNext) return;
      rememberPrev(effectiveNext, cursor, scope);
      setCursor(effectiveNext);
    },
    onPrev: () => setCursor(cursor === undefined ? undefined : prevOf(cursor, scope)),
  };
}
