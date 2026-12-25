export type LogChunk = { seq: number; text: string };

export const MAX_LOG_CHUNKS = 5_000;
export const MAX_LOG_LINES = 25_000;
export const MAX_LOG_BYTES = 4 * 1024 * 1024;
export const VIRTUALIZE_THRESHOLD = 120;
export const DEFAULT_LINE_HEIGHT = 19.5;
export const DEFAULT_VIEWPORT_HEIGHT = 448;
export const DEFAULT_CHARS_PER_ROW = 96;
export const OVERSCAN_ROWS = 24;

export type LogBufferState = {
  chunks: readonly LogChunk[];
  lines: readonly string[];
  truncated: boolean;
  totalBytes?: number;
  chainKey?: object;
};

export const EMPTY_LOG_BUFFER: LogBufferState = {
  chunks: [],
  lines: [],
  truncated: false,
  totalBytes: 0,
};

const EMPTY_OFFSETS = new Float64Array(0);

type OffsetCacheEntry = {
  buffer: Float64Array;
  lines: readonly string[];
  lineCount: number;
  lastLineLength: number;
  lastLineRows: number;
  lastLineEndedWithNewline: boolean;
  lineHeight: number;
  charsPerRow: number;
};

const offsetCache = new WeakMap<object, OffsetCacheEntry>();

function lineRowCount(line: string, safeChars: number): number {
  const rawLen = line.length;
  const len = rawLen > 0 && line.charCodeAt(rawLen - 1) === 10 ? rawLen - 1 : rawLen;
  return len <= safeChars ? 1 : Math.ceil(len / safeChars);
}

function nextCapacity(needed: number): number {
  let cap = 256;
  while (cap < needed) cap *= 2;
  return cap;
}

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

function trimLeadingChunkChars(chunks: LogChunk[], dropChars: number): LogChunk[] {
  let remaining = dropChars;
  let startIdx = 0;
  while (startIdx < chunks.length - 1 && remaining >= chunks[startIdx]!.text.length) {
    remaining -= chunks[startIdx]!.text.length;
    startIdx++;
  }
  const sliced = startIdx > 0 ? chunks.slice(startIdx) : chunks;
  if (remaining > 0 && sliced.length > 0) {
    const first = sliced[0]!;
    sliced[0] = { seq: first.seq, text: first.text.slice(remaining) };
  }
  return sliced;
}

function enforceLineAndByteCaps(
  chunks: LogChunk[],
  lines: string[],
  totalBytes: number,
  maxLines: number,
  maxBytes: number,
): { chunks: LogChunk[]; lines: string[]; totalBytes: number; evicted: boolean } {
  let nextChunks = chunks;
  let nextLines = lines;
  let nextBytes = totalBytes;
  let evicted = false;

  if (nextLines.length > maxLines) {
    const dropLines = nextLines.length - maxLines;
    let dropChars = 0;
    for (let i = 0; i < dropLines; i++) {
      dropChars += nextLines[i]!.length;
    }
    nextLines = nextLines.slice(dropLines);
    nextChunks = trimLeadingChunkChars(nextChunks, dropChars);
    nextBytes -= dropChars;
    evicted = true;
  }

  if (nextBytes > maxBytes && nextLines.length > 0) {
    let dropLines = 0;
    let dropChars = 0;
    while (dropLines < nextLines.length - 1 && nextBytes - dropChars > maxBytes) {
      dropChars += nextLines[dropLines]!.length;
      dropLines++;
    }
    if (dropLines > 0) {
      nextLines = nextLines.slice(dropLines);
      nextChunks = trimLeadingChunkChars(nextChunks, dropChars);
      nextBytes -= dropChars;
      evicted = true;
    }
    if (nextBytes > maxBytes && nextLines.length > 0) {
      const excess = nextBytes - maxBytes;
      const head = nextLines[0]!;
      const trim = Math.min(excess, head.length);
      nextLines[0] = head.slice(trim);
      if (nextLines[0] === "") nextLines.shift();
      nextChunks = trimLeadingChunkChars(nextChunks, trim);
      nextBytes -= trim;
      evicted = true;
    }
  }

  return { chunks: nextChunks, lines: nextLines, totalBytes: nextBytes, evicted };
}

export function appendLogChunks(
  state: LogBufferState,
  incoming: readonly LogChunk[],
  maxChunks = MAX_LOG_CHUNKS,
  maxLines = MAX_LOG_LINES,
  maxBytes = MAX_LOG_BYTES,
): LogBufferState {
  if (incoming.length === 0) return state;
  const lastSeq = state.chunks.at(-1)?.seq ?? -1;
  const fresh = normalizeIncoming(incoming, lastSeq);
  if (fresh.length === 0) return state;

  let prevBytes = state.totalBytes;
  if (prevBytes === undefined) {
    prevBytes = 0;
    for (const c of state.chunks) prevBytes += c.text.length;
  }
  let freshBytes = 0;
  for (const c of fresh) freshBytes += c.text.length;

  const total = state.chunks.length + fresh.length;
  let nextChunks: LogChunk[];
  let nextLines: string[];
  let nextBytes = prevBytes + freshBytes;
  let evicted = false;

  if (total <= maxChunks) {
    nextChunks = state.chunks.concat(fresh);
    nextLines = state.lines.slice();
    for (const chunk of fresh) appendTextToLines(nextLines, chunk.text);
  } else {
    evicted = true;
    const evictCount = total - maxChunks;
    if (evictCount >= state.chunks.length) {
      nextChunks = fresh.slice(fresh.length - maxChunks);
      nextLines = [];
      nextBytes = 0;
      for (const chunk of nextChunks) {
        nextBytes += chunk.text.length;
        appendTextToLines(nextLines, chunk.text);
      }
    } else {
      let dropLines = 0;
      let trimLeadingChars = 0;
      let droppedBytes = 0;
      for (let i = 0; i < evictCount; i++) {
        const text = state.chunks[i]!.text;
        droppedBytes += text.length;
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

      nextChunks = state.chunks.slice(evictCount).concat(fresh);
      nextBytes -= droppedBytes;
      nextLines = state.lines.slice(dropLines);
      if (trimLeadingChars > 0 && nextLines.length > 0) {
        const remainder = nextLines[0]!.slice(trimLeadingChars);
        if (remainder === "") nextLines.shift();
        else nextLines[0] = remainder;
      }
      for (const chunk of fresh) appendTextToLines(nextLines, chunk.text);
    }
  }

  const capped = enforceLineAndByteCaps(nextChunks, nextLines, nextBytes, maxLines, maxBytes);
  const didEvict = evicted || capped.evicted;
  const chainKey = didEvict || !state.chainKey ? {} : state.chainKey;
  return {
    chunks: capped.chunks,
    lines: capped.lines,
    truncated: state.truncated || didEvict,
    totalBytes: capped.totalBytes,
    chainKey,
  };
}

export function buildLineOffsets(
  lines: readonly string[],
  lineHeight: number,
  charsPerRow: number,
  chainKey?: object,
): Float64Array {
  if (lines.length <= VIRTUALIZE_THRESHOLD) return EMPTY_OFFSETS;
  const safeChars = Math.max(16, charsPerRow);

  if (chainKey) {
    const entry = offsetCache.get(chainKey);
    if (
      entry &&
      entry.lineHeight === lineHeight &&
      entry.charsPerRow === safeChars &&
      lines.length >= entry.lineCount
    ) {
      if (entry.lines === lines) {
        return entry.buffer.subarray(0, entry.lineCount + 1);
      }

      const prevCount = entry.lineCount;
      const lastPrevLine = prevCount > 0 ? lines[prevCount - 1]! : "";
      const lastPrevChanged =
        !entry.lastLineEndedWithNewline && lastPrevLine.length !== entry.lastLineLength;

      let recomputeFrom = prevCount;
      let mustReallocate = false;
      if (lastPrevChanged) {
        const updatedRows = lineRowCount(lastPrevLine, safeChars);
        if (updatedRows !== entry.lastLineRows) {
          recomputeFrom = prevCount - 1;
          mustReallocate = true;
        }
      }

      const needed = lines.length + 1;
      let buffer = entry.buffer;
      if (mustReallocate || buffer.length < needed) {
        const nextBuffer = new Float64Array(Math.max(buffer.length, nextCapacity(needed)));
        nextBuffer.set(buffer.subarray(0, recomputeFrom + 1));
        buffer = nextBuffer;
      }

      let y = buffer[recomputeFrom]!;
      let lastRows = entry.lastLineRows;
      for (let i = recomputeFrom; i < lines.length; i++) {
        const rows = lineRowCount(lines[i]!, safeChars);
        y += rows * lineHeight;
        buffer[i + 1] = y;
        lastRows = rows;
      }

      const tail = lines[lines.length - 1]!;
      offsetCache.set(chainKey, {
        buffer,
        lines,
        lineCount: lines.length,
        lastLineLength: tail.length,
        lastLineRows: lastRows,
        lastLineEndedWithNewline: tail.length > 0 && tail.charCodeAt(tail.length - 1) === 10,
        lineHeight,
        charsPerRow: safeChars,
      });
      return buffer.subarray(0, needed);
    }
  }

  const needed = lines.length + 1;
  const buffer = new Float64Array(chainKey ? nextCapacity(needed) : needed);
  let y = 0;
  let lastRows = 1;
  for (let i = 0; i < lines.length; i++) {
    const rows = lineRowCount(lines[i]!, safeChars);
    y += rows * lineHeight;
    buffer[i + 1] = y;
    lastRows = rows;
  }

  if (chainKey) {
    const tail = lines[lines.length - 1]!;
    offsetCache.set(chainKey, {
      buffer,
      lines,
      lineCount: lines.length,
      lastLineLength: tail.length,
      lastLineRows: lastRows,
      lastLineEndedWithNewline: tail.length > 0 && tail.charCodeAt(tail.length - 1) === 10,
      lineHeight,
      charsPerRow: safeChars,
    });
    return buffer.subarray(0, needed);
  }
  return buffer;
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
