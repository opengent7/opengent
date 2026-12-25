export type LogChunk = { seq: number; text: string };

export const MAX_LOG_CHUNKS = 5_000;
export const VIRTUALIZE_THRESHOLD = 120;
export const DEFAULT_LINE_HEIGHT = 19.5;
export const DEFAULT_VIEWPORT_HEIGHT = 448;
export const DEFAULT_CHARS_PER_ROW = 96;
export const OVERSCAN_ROWS = 24;

export type LogBufferState = {
  chunks: readonly LogChunk[];
  lines: readonly string[];
  truncated: boolean;
};

export const EMPTY_LOG_BUFFER: LogBufferState = {
  chunks: [],
  lines: [],
  truncated: false,
};

const EMPTY_OFFSETS = new Float64Array(0);

function appendTextToLines(lines: string[], text: string): void {
  if (text === "") return;
  const hasOpenLine =
    lines.length > 0 &&
    lines[lines.length - 1]!.charCodeAt(lines[lines.length - 1]!.length - 1) !== 10;
  let start = 0;
  if (hasOpenLine) {
    const nl = text.indexOf("\n");
    if (nl === -1) {
      lines[lines.length - 1] += text;
      return;
    }
    lines[lines.length - 1] += text.slice(0, nl + 1);
    start = nl + 1;
  }
  if (start === 0) {
    const firstNl = text.indexOf("\n");
    if (firstNl === -1 || firstNl === text.length - 1) {
      lines.push(text);
      return;
    }
  }
  while (start < text.length) {
    const nl = text.indexOf("\n", start);
    if (nl === -1) {
      lines.push(text.slice(start));
      break;
    }
    lines.push(text.slice(start, nl + 1));
    start = nl + 1;
  }
}

function normalizeIncoming(incoming: readonly LogChunk[], lastSeq: number): LogChunk[] {
  const fresh: LogChunk[] = [];
  let sorted = true;
  let prev = lastSeq;
  for (const chunk of incoming) {
    if (chunk.seq <= lastSeq) continue;
    if (chunk.seq <= prev) sorted = false;
    prev = chunk.seq;
    fresh.push(chunk);
  }
  if (sorted || fresh.length <= 1) return fresh;
  fresh.sort((a, b) => a.seq - b.seq);
  const deduped: LogChunk[] = [];
  let seen = lastSeq;
  for (const chunk of fresh) {
    if (chunk.seq <= seen) continue;
    seen = chunk.seq;
    deduped.push(chunk);
  }
  return deduped;
}

export function appendLogChunks(
  state: LogBufferState,
  incoming: readonly LogChunk[],
  maxChunks = MAX_LOG_CHUNKS,
): LogBufferState {
  if (incoming.length === 0) return state;
  const lastSeq = state.chunks.at(-1)?.seq ?? -1;
  const fresh = normalizeIncoming(incoming, lastSeq);
  if (fresh.length === 0) return state;

  const total = state.chunks.length + fresh.length;
  if (total <= maxChunks) {
    const nextChunks = state.chunks.concat(fresh);
    const nextLines = state.lines.slice();
    for (const chunk of fresh) appendTextToLines(nextLines, chunk.text);
    return { chunks: nextChunks, lines: nextLines, truncated: state.truncated };
  }

  const evictCount = total - maxChunks;
  if (evictCount >= state.chunks.length) {
    const kept = fresh.slice(fresh.length - maxChunks);
    const nextLines: string[] = [];
    for (const chunk of kept) appendTextToLines(nextLines, chunk.text);
    return { chunks: kept, lines: nextLines, truncated: true };
  }

  let dropLines = 0;
  let trimLeadingChars = 0;
  for (let i = 0; i < evictCount; i++) {
    const text = state.chunks[i]!.text;
    if (text === "") continue;
    let pos = 0;
    let lastNl = -1;
    for (;;) {
      const nl = text.indexOf("\n", pos);
      if (nl === -1) break;
      dropLines++;
      lastNl = nl;
      pos = nl + 1;
    }
    if (lastNl === -1) {
      trimLeadingChars += text.length;
    } else {
      trimLeadingChars = text.length - (lastNl + 1);
    }
  }

  const nextChunks = state.chunks.slice(evictCount).concat(fresh);
  const nextLines = state.lines.slice(dropLines);
  if (trimLeadingChars > 0 && nextLines.length > 0) {
    const remainder = nextLines[0]!.slice(trimLeadingChars);
    if (remainder === "") nextLines.shift();
    else nextLines[0] = remainder;
  }
  for (const chunk of fresh) appendTextToLines(nextLines, chunk.text);
  return { chunks: nextChunks, lines: nextLines, truncated: true };
}

export function buildLineOffsets(
  lines: readonly string[],
  lineHeight: number,
  charsPerRow: number,
): Float64Array {
  if (lines.length <= VIRTUALIZE_THRESHOLD) return EMPTY_OFFSETS;
  const offsets = new Float64Array(lines.length + 1);
  const safeChars = Math.max(16, charsPerRow);
  let y = 0;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]!;
    const rawLen = line.length;
    const len = rawLen > 0 && line.charCodeAt(rawLen - 1) === 10 ? rawLen - 1 : rawLen;
    const rows = len <= safeChars ? 1 : Math.ceil(len / safeChars);
    y += rows * lineHeight;
    offsets[i + 1] = y;
  }
  return offsets;
}

function findStartIndex(offsets: Float64Array, targetY: number, count: number): number {
  let lo = 0;
  let hi = count;
  while (lo < hi) {
    const mid = (lo + hi + 1) >>> 1;
    if (offsets[mid]! <= targetY) lo = mid;
    else hi = mid - 1;
  }
  return Math.min(lo, Math.max(0, count - 1));
}

function findEndIndex(offsets: Float64Array, targetY: number, count: number): number {
  let lo = 0;
  let hi = count;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (offsets[mid]! < targetY) lo = mid + 1;
    else hi = mid;
  }
  return Math.min(lo, count);
}

export type LogWindow = {
  virtualized: boolean;
  startIndex: number;
  endIndex: number;
  topHeight: number;
  bottomHeight: number;
  totalHeight: number;
  visibleText: string;
};

export function sliceLogWindow(
  lines: readonly string[],
  offsets: Float64Array,
  opts: {
    scrollTop: number;
    anchorBottom: boolean;
    viewportHeight: number;
    lineHeight: number;
  },
): LogWindow {
  const count = lines.length;
  if (count === 0) {
    return {
      virtualized: false,
      startIndex: 0,
      endIndex: 0,
      topHeight: 0,
      bottomHeight: 0,
      totalHeight: 0,
      visibleText: "",
    };
  }
  if (count <= VIRTUALIZE_THRESHOLD) {
    return {
      virtualized: false,
      startIndex: 0,
      endIndex: count,
      topHeight: 0,
      bottomHeight: 0,
      totalHeight: 0,
      visibleText: lines.join(""),
    };
  }

  const totalHeight = offsets[count] ?? 0;
  const effectiveScrollTop = opts.anchorBottom
    ? Math.max(0, totalHeight - opts.viewportHeight)
    : Math.max(0, opts.scrollTop);
  const overscanPx = OVERSCAN_ROWS * opts.lineHeight;
  const topTarget = Math.max(0, effectiveScrollTop - overscanPx);
  const bottomTarget = effectiveScrollTop + opts.viewportHeight + overscanPx;

  const startIndex = findStartIndex(offsets, topTarget, count);
  const endIndex = Math.max(startIndex + 1, findEndIndex(offsets, bottomTarget, count));
  const topHeight = offsets[startIndex] ?? 0;
  const bottomHeight = Math.max(0, totalHeight - (offsets[endIndex] ?? totalHeight));
  return {
    virtualized: true,
    startIndex,
    endIndex,
    topHeight,
    bottomHeight,
    totalHeight,
    visibleText: lines.slice(startIndex, endIndex).join(""),
  };
}
