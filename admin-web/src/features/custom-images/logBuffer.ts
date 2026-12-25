export type LogChunk = { seq: number; text: string };

export const MAX_LOG_CHUNKS = 5_000;
export const MAX_LOG_LINES = 25_000;
export const MAX_LOG_BYTES = 4 * 1024 * 1024;
export const VIRTUALIZE_THRESHOLD = 120;
export const DEFAULT_LINE_HEIGHT = 19.5;
export const DEFAULT_VIEWPORT_HEIGHT = 448;
export const DEFAULT_CHARS_PER_ROW = 96;
export const OVERSCAN_ROWS = 24;

export type LogOffsetToken = {
  readonly chainId: number;
  readonly snapshotId: number;
};

export type LogBufferState = {
  chunks: readonly LogChunk[];
  lines: readonly string[];
  truncated: boolean;
  totalBytes?: number;
  chainKey?: LogOffsetToken;
  evictedTrailingHighSurrogate?: boolean;
};

export const EMPTY_LOG_BUFFER: LogBufferState = {
  chunks: [],
  lines: [],
  truncated: false,
  totalBytes: 0,
  evictedTrailingHighSurrogate: false,
};

const EMPTY_OFFSETS = new Float64Array(0);
const MAX_CHAIN_TAIL_CACHE = 16;

let nextChainId = 0;
let nextSnapshotId = 0;

type ExactOffsetEntry = {
  offsets: Float64Array;
  lines: readonly string[];
  lineHeight: number;
  charsPerRow: number;
};

type ChainTailEntry = {
  snapshotId: number;
  buffer: Float64Array;
  lineCount: number;
  lastLine: string;
  lastLineRows: number;
  lineHeight: number;
  charsPerRow: number;
};

const exactSnapshotCache = new WeakMap<LogOffsetToken, ExactOffsetEntry>();
const extendedTokens = new WeakSet<LogOffsetToken>();
const chainTailCache = new Map<number, ChainTailEntry>();

function isHighSurrogate(code: number): boolean {
  return code >= 0xd800 && code <= 0xdbff;
}

function isLowSurrogate(code: number): boolean {
  return code >= 0xdc00 && code <= 0xdfff;
}

export function utf8ByteLength(str: string): number {
  const len = str.length;
  let bytes = 0;
  for (let i = 0; i < len; i++) {
    const code = str.charCodeAt(i);
    if (code < 0x80) {
      bytes += 1;
    } else if (code < 0x800) {
      bytes += 2;
    } else if (isHighSurrogate(code)) {
      if (i + 1 < len && isLowSurrogate(str.charCodeAt(i + 1))) {
        bytes += 4;
        i += 1;
        continue;
      }
      bytes += 3;
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

function findUtf8PrefixCut(
  str: string,
  minDropBytes: number,
): { cutIndex: number; droppedBytes: number } {
  const len = str.length;
  let droppedBytes = 0;
  let i = 0;
  while (i < len && droppedBytes < minDropBytes) {
    const code = str.charCodeAt(i);
    if (code < 0x80) {
      droppedBytes += 1;
      i += 1;
    } else if (code < 0x800) {
      droppedBytes += 2;
      i += 1;
    } else if (isHighSurrogate(code) && i + 1 < len && isLowSurrogate(str.charCodeAt(i + 1))) {
      droppedBytes += 4;
      i += 2;
    } else {
      droppedBytes += 3;
      i += 1;
    }
  }
  return { cutIndex: i, droppedBytes };
}

function lastNonEmptyCharCode(chunks: readonly LogChunk[], start: number, end: number): number {
  for (let i = end - 1; i >= start; i--) {
    const text = chunks[i]!.text;
    if (text.length > 0) return text.charCodeAt(text.length - 1);
  }
  return -1;
}

function trimLeadingLowSurrogate(chunks: LogChunk[], lines: string[]): boolean {
  if (lines.length === 0 || lines[0]!.length === 0 || !isLowSurrogate(lines[0]!.charCodeAt(0))) {
    return false;
  }
  const remainder = lines[0]!.slice(1);
  if (remainder === "") lines.shift();
  else lines[0] = remainder;
  for (let i = 0; i < chunks.length; i++) {
    if (chunks[i]!.text.length > 0) {
      chunks[i] = { seq: chunks[i]!.seq, text: chunks[i]!.text.slice(1) };
      break;
    }
  }
  return true;
}

function linesUtf8ByteLength(lines: readonly string[]): number {
  let bytes = 0;
  for (const line of lines) bytes += utf8ByteLength(line);
  return bytes;
}

function setChainTail(chainId: number, entry: ChainTailEntry): void {
  if (!chainTailCache.has(chainId) && chainTailCache.size >= MAX_CHAIN_TAIL_CACHE) {
    const oldest = chainTailCache.keys().next().value;
    if (oldest !== undefined) chainTailCache.delete(oldest);
  }
  chainTailCache.set(chainId, entry);
}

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
    let dropBytes = 0;
    for (let i = 0; i < dropLines; i++) {
      const line = nextLines[i]!;
      dropChars += line.length;
      dropBytes += utf8ByteLength(line);
    }
    nextLines = nextLines.slice(dropLines);
    nextChunks = trimLeadingChunkChars(nextChunks, dropChars);
    nextBytes -= dropBytes;
    evicted = true;
  }

  if (nextBytes > maxBytes && nextLines.length > 0) {
    let dropLines = 0;
    let dropChars = 0;
    let dropBytes = 0;
    while (dropLines < nextLines.length - 1 && nextBytes - dropBytes > maxBytes) {
      const line = nextLines[dropLines]!;
      dropChars += line.length;
      dropBytes += utf8ByteLength(line);
      dropLines++;
    }
    if (dropLines > 0) {
      nextLines = nextLines.slice(dropLines);
      nextChunks = trimLeadingChunkChars(nextChunks, dropChars);
      nextBytes -= dropBytes;
      evicted = true;
    }
    if (nextBytes > maxBytes && nextLines.length > 0) {
      const excessBytes = nextBytes - maxBytes;
      const head = nextLines[0]!;
      const { cutIndex, droppedBytes } = findUtf8PrefixCut(head, excessBytes);
      if (cutIndex > 0) {
        nextLines[0] = head.slice(cutIndex);
        if (nextLines[0] === "") nextLines.shift();
        nextChunks = trimLeadingChunkChars(nextChunks, cutIndex);
        nextBytes = Math.max(0, nextBytes - droppedBytes);
        evicted = true;
      }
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

  const prevBytes = state.totalBytes ?? linesUtf8ByteLength(state.lines);
  const total = state.chunks.length + fresh.length;
  let nextChunks: LogChunk[];
  let nextLines: string[];
  let nextBytes = prevBytes;
  let evicted = false;
  let pendingHighSurrogate = Boolean(state.evictedTrailingHighSurrogate);

  if (total <= maxChunks) {
    let prevTailCode = -1;
    if (state.lines.length > 0) {
      const tailLine = state.lines[state.lines.length - 1]!;
      if (tailLine.length > 0) prevTailCode = tailLine.charCodeAt(tailLine.length - 1);
    }
    for (const chunk of fresh) {
      if (chunk.text.length === 0) continue;
      nextBytes += utf8ByteLength(chunk.text);
      if (isHighSurrogate(prevTailCode) && isLowSurrogate(chunk.text.charCodeAt(0))) {
        nextBytes -= 2;
      }
      prevTailCode = chunk.text.charCodeAt(chunk.text.length - 1);
    }
    nextChunks = state.chunks.concat(fresh);
    nextLines = state.lines.slice();
    for (const chunk of fresh) appendTextToLines(nextLines, chunk.text);
    if (pendingHighSurrogate && nextLines.length > 0) {
      if (trimLeadingLowSurrogate(nextChunks, nextLines)) {
        nextBytes = linesUtf8ByteLength(nextLines);
      }
      pendingHighSurrogate = false;
    }
  } else {
    evicted = true;
    const evictCount = total - maxChunks;
    if (evictCount >= state.chunks.length) {
      const dropFromFresh = fresh.length - maxChunks;
      let evictedTailCode = lastNonEmptyCharCode(fresh, 0, dropFromFresh);
      if (evictedTailCode === -1) {
        evictedTailCode = lastNonEmptyCharCode(state.chunks, 0, state.chunks.length);
      }
      const evictedHigh =
        evictedTailCode === -1 ? pendingHighSurrogate : isHighSurrogate(evictedTailCode);
      nextChunks = fresh.slice(dropFromFresh);
      nextLines = [];
      for (const chunk of nextChunks) {
        appendTextToLines(nextLines, chunk.text);
      }
      if (evictedHigh) {
        if (nextLines.length > 0) {
          trimLeadingLowSurrogate(nextChunks, nextLines);
          pendingHighSurrogate = false;
        } else {
          pendingHighSurrogate = true;
        }
      } else {
        pendingHighSurrogate = false;
      }
      nextBytes = linesUtf8ByteLength(nextLines);
    } else {
      const evictedTailCode = lastNonEmptyCharCode(state.chunks, 0, evictCount);
      const evictedHigh =
        evictedTailCode === -1 ? pendingHighSurrogate : isHighSurrogate(evictedTailCode);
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

      nextChunks = state.chunks.slice(evictCount).concat(fresh);
      nextLines = state.lines.slice(dropLines);
      if (trimLeadingChars > 0 && nextLines.length > 0) {
        const remainder = nextLines[0]!.slice(trimLeadingChars);
        if (remainder === "") nextLines.shift();
        else nextLines[0] = remainder;
      }
      for (const chunk of fresh) appendTextToLines(nextLines, chunk.text);
      if (evictedHigh) {
        if (nextLines.length > 0) {
          trimLeadingLowSurrogate(nextChunks, nextLines);
          pendingHighSurrogate = false;
        } else {
          pendingHighSurrogate = true;
        }
      } else {
        pendingHighSurrogate = false;
      }
      nextBytes = linesUtf8ByteLength(nextLines);
    }
  }

  const preCapTailCode =
    nextLines.length > 0
      ? nextLines[nextLines.length - 1]!.charCodeAt(nextLines[nextLines.length - 1]!.length - 1)
      : -1;
  const capped = enforceLineAndByteCaps(nextChunks, nextLines, nextBytes, maxLines, maxBytes);
  if (capped.evicted) {
    pendingHighSurrogate = capped.lines.length === 0 && isHighSurrogate(preCapTailCode);
  }
  const didEvict = evicted || capped.evicted;
  const prevToken = state.chainKey;
  let chainId: number;
  if (didEvict || !prevToken || extendedTokens.has(prevToken)) {
    chainId = ++nextChainId;
  } else {
    extendedTokens.add(prevToken);
    chainId = prevToken.chainId;
  }
  const chainKey: LogOffsetToken = { chainId, snapshotId: ++nextSnapshotId };
  return {
    chunks: capped.chunks,
    lines: capped.lines,
    truncated: state.truncated || didEvict,
    totalBytes: capped.totalBytes,
    chainKey,
    evictedTrailingHighSurrogate: pendingHighSurrogate,
  };
}

export function buildLineOffsets(
  lines: readonly string[],
  lineHeight: number,
  charsPerRow: number,
  chainKey?: LogOffsetToken,
): Float64Array {
  if (lines.length <= VIRTUALIZE_THRESHOLD) return EMPTY_OFFSETS;
  const safeChars = Math.max(16, charsPerRow);

  if (chainKey) {
    const exact = exactSnapshotCache.get(chainKey);
    if (
      exact &&
      exact.lines === lines &&
      exact.lineHeight === lineHeight &&
      exact.charsPerRow === safeChars
    ) {
      return exact.offsets;
    }

    const tail = chainTailCache.get(chainKey.chainId);
    if (
      tail &&
      chainKey.snapshotId > tail.snapshotId &&
      tail.lineHeight === lineHeight &&
      tail.charsPerRow === safeChars &&
      lines.length >= tail.lineCount
    ) {
      const prevCount = tail.lineCount;
      const prevTailLine = prevCount > 0 ? lines[prevCount - 1]! : "";
      const tailModified = prevCount > 0 && prevTailLine !== tail.lastLine;

      let recomputeFrom = prevCount;
      let mustReallocate = false;
      if (tailModified) {
        const updatedRows = lineRowCount(prevTailLine, safeChars);
        if (updatedRows !== tail.lastLineRows) {
          recomputeFrom = prevCount - 1;
          mustReallocate = true;
        }
      }

      const needed = lines.length + 1;
      let buffer = tail.buffer;
      if (mustReallocate || buffer.length < needed) {
        const nextBuffer = new Float64Array(Math.max(buffer.length, nextCapacity(needed)));
        nextBuffer.set(buffer.subarray(0, recomputeFrom + 1));
        buffer = nextBuffer;
      }

      let y = buffer[recomputeFrom]!;
      let lastRows = tail.lastLineRows;
      for (let i = recomputeFrom; i < lines.length; i++) {
        const rows = lineRowCount(lines[i]!, safeChars);
        y += rows * lineHeight;
        buffer[i + 1] = y;
        lastRows = rows;
      }

      const offsets = buffer.subarray(0, needed);
      exactSnapshotCache.set(chainKey, {
        offsets,
        lines,
        lineHeight,
        charsPerRow: safeChars,
      });
      setChainTail(chainKey.chainId, {
        snapshotId: chainKey.snapshotId,
        buffer,
        lineCount: lines.length,
        lastLine: lines[lines.length - 1]!,
        lastLineRows: lastRows,
        lineHeight,
        charsPerRow: safeChars,
      });
      return offsets;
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
    const offsets = buffer.subarray(0, needed);
    exactSnapshotCache.set(chainKey, {
      offsets,
      lines,
      lineHeight,
      charsPerRow: safeChars,
    });
    const existingTail = chainTailCache.get(chainKey.chainId);
    if (!existingTail || chainKey.snapshotId > existingTail.snapshotId) {
      setChainTail(chainKey.chainId, {
        snapshotId: chainKey.snapshotId,
        buffer,
        lineCount: lines.length,
        lastLine: lines[lines.length - 1]!,
        lastLineRows: lastRows,
        lineHeight,
        charsPerRow: safeChars,
      });
    }
    return offsets;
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
