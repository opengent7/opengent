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

let nextChainId = 0;
let nextSnapshotId = 0;

type ChainAnchor = {
  readonly chainId: number;
};

type TokenMeta = {
  readonly anchor: ChainAnchor;
  readonly lines: readonly string[];
  readonly lineOrigin: number;
  readonly headTrimLineOrigin: number;
  readonly headTrimSnapshotId: number;
};

type ExactOffsetEntry = {
  offsets: Float64Array;
  lines: readonly string[];
  lineHeight: number;
  charsPerRow: number;
};

type ChainTailEntry = {
  snapshotId: number;
  buffer: Float64Array;
  head: number;
  lineOrigin: number;
  lineCount: number;
  lastLine: string;
  lastLineRows: number;
  lineHeight: number;
  charsPerRow: number;
};

const exactSnapshotCache = new WeakMap<LogOffsetToken, ExactOffsetEntry>();
const extendedTokens = new WeakSet<LogOffsetToken>();
const tokenMetaCache = new WeakMap<LogOffsetToken, TokenMeta>();
const chainTailCache = new WeakMap<ChainAnchor, ChainTailEntry>();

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

function appendChunksIncremental(
  lines: string[],
  chunks: readonly LogChunk[],
  currentBytes: number,
): number {
  let nextBytes = currentBytes;
  let prevTailCode = -1;
  if (lines.length > 0) {
    const tailLine = lines[lines.length - 1]!;
    if (tailLine.length > 0) prevTailCode = tailLine.charCodeAt(tailLine.length - 1);
  }
  for (const chunk of chunks) {
    if (chunk.text.length === 0) continue;
    nextBytes += utf8ByteLength(chunk.text);
    if (isHighSurrogate(prevTailCode) && isLowSurrogate(chunk.text.charCodeAt(0))) {
      nextBytes -= 2;
    }
    prevTailCode = chunk.text.charCodeAt(chunk.text.length - 1);
    appendTextToLines(lines, chunk.text);
  }
  return nextBytes;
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
): {
  chunks: LogChunk[];
  lines: string[];
  totalBytes: number;
  evicted: boolean;
  droppedLines: number;
  headTrimmed: boolean;
} {
  let nextChunks = chunks;
  let nextLines = lines;
  let nextBytes = totalBytes;
  let evicted = false;
  let droppedLines = 0;
  let headTrimmed = false;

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
    droppedLines += dropLines;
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
      droppedLines += dropLines;
      headTrimmed = false;
      evicted = true;
    }
    if (nextBytes > maxBytes && nextLines.length > 0) {
      const excessBytes = nextBytes - maxBytes;
      const head = nextLines[0]!;
      const { cutIndex, droppedBytes } = findUtf8PrefixCut(head, excessBytes);
      if (cutIndex > 0) {
        const remainder = head.slice(cutIndex);
        if (remainder === "") {
          nextLines.shift();
          droppedLines += 1;
          headTrimmed = false;
        } else {
          nextLines[0] = remainder;
          headTrimmed = true;
        }
        nextChunks = trimLeadingChunkChars(nextChunks, cutIndex);
        nextBytes = Math.max(0, nextBytes - droppedBytes);
        evicted = true;
      }
    }
  }

  return {
    chunks: nextChunks,
    lines: nextLines,
    totalBytes: nextBytes,
    evicted,
    droppedLines,
    headTrimmed,
  };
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
  let evictDroppedLines = 0;
  let evictHeadTrimmed = false;
  let replacedAll = state.lines.length === 0;
  let pendingHighSurrogate = Boolean(state.evictedTrailingHighSurrogate);

  if (total <= maxChunks) {
    nextChunks = state.chunks.concat(fresh);
    nextLines = state.lines.slice();
    nextBytes = appendChunksIncremental(nextLines, fresh, nextBytes);
    if (pendingHighSurrogate && nextLines.length > 0) {
      const prevFirstLen = nextLines[0]!.length;
      if (trimLeadingLowSurrogate(nextChunks, nextLines)) {
        nextBytes -= 3;
        if (!replacedAll) {
          if (prevFirstLen === 1) evictDroppedLines += 1;
          else evictHeadTrimmed = true;
        }
      }
      pendingHighSurrogate = false;
    }
  } else {
    evicted = true;
    const evictCount = total - maxChunks;
    if (evictCount >= state.chunks.length) {
      replacedAll = true;
      const dropFromFresh = fresh.length - maxChunks;
      let evictedTailCode = lastNonEmptyCharCode(fresh, 0, dropFromFresh);
      if (evictedTailCode === -1) {
        evictedTailCode = lastNonEmptyCharCode(state.chunks, 0, state.chunks.length);
      }
      const evictedHigh =
        evictedTailCode === -1 ? pendingHighSurrogate : isHighSurrogate(evictedTailCode);
      nextChunks = fresh.slice(dropFromFresh);
      nextLines = [];
      nextBytes = appendChunksIncremental(nextLines, nextChunks, 0);
      if (evictedHigh) {
        if (nextLines.length > 0) {
          if (trimLeadingLowSurrogate(nextChunks, nextLines)) {
            nextBytes -= 3;
          }
          pendingHighSurrogate = false;
        } else {
          pendingHighSurrogate = true;
        }
      } else {
        pendingHighSurrogate = false;
      }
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

      for (let i = 0; i < dropLines; i++) {
        nextBytes -= utf8ByteLength(state.lines[i]!);
      }
      evictDroppedLines = dropLines;
      nextChunks = state.chunks.slice(evictCount);
      for (const chunk of fresh) nextChunks.push(chunk);
      nextLines = state.lines.slice(dropLines);
      if (trimLeadingChars > 0 && nextLines.length > 0) {
        const headLine = nextLines[0]!;
        nextBytes -= utf8ByteLength(headLine.slice(0, trimLeadingChars));
        if (
          trimLeadingChars < headLine.length &&
          isHighSurrogate(headLine.charCodeAt(trimLeadingChars - 1)) &&
          isLowSurrogate(headLine.charCodeAt(trimLeadingChars))
        ) {
          nextBytes += 2;
        }
        const remainder = headLine.slice(trimLeadingChars);
        if (remainder === "") {
          nextLines.shift();
          evictDroppedLines += 1;
        } else {
          nextLines[0] = remainder;
          evictHeadTrimmed = true;
        }
      }
      nextBytes = appendChunksIncremental(nextLines, fresh, nextBytes);
      if (evictedHigh) {
        if (nextLines.length > 0) {
          const prevFirstLen = nextLines[0]!.length;
          if (trimLeadingLowSurrogate(nextChunks, nextLines)) {
            nextBytes -= 3;
            if (evictDroppedLines < state.lines.length) {
              if (prevFirstLen === 1) {
                evictDroppedLines += 1;
                evictHeadTrimmed = false;
              } else {
                evictHeadTrimmed = true;
              }
            }
          }
          pendingHighSurrogate = false;
        } else {
          pendingHighSurrogate = true;
        }
      } else {
        pendingHighSurrogate = false;
      }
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
  const totalDroppedLines = evictDroppedLines + capped.droppedLines;
  const finalHeadTrimmed =
    capped.droppedLines > 0 ? capped.headTrimmed : evictHeadTrimmed || capped.headTrimmed;
  const allOldDropped =
    replacedAll || state.lines.length === 0 || totalDroppedLines >= state.lines.length;

  const prevToken = state.chainKey;
  const prevMeta = prevToken ? tokenMetaCache.get(prevToken) : undefined;
  const snapshotId = ++nextSnapshotId;
  let chainId: number;
  let anchor: ChainAnchor;
  let lineOrigin: number;
  let headTrimLineOrigin: number;
  let headTrimSnapshotId: number;

  if (allOldDropped || !prevToken || !prevMeta || extendedTokens.has(prevToken)) {
    chainId = ++nextChainId;
    anchor = { chainId };
    lineOrigin = 0;
    headTrimLineOrigin = -1;
    headTrimSnapshotId = 0;
  } else {
    extendedTokens.add(prevToken);
    chainId = prevToken.chainId;
    anchor = prevMeta.anchor;
    lineOrigin = prevMeta.lineOrigin + totalDroppedLines;
    headTrimLineOrigin = finalHeadTrimmed ? lineOrigin : prevMeta.headTrimLineOrigin;
    headTrimSnapshotId = finalHeadTrimmed ? snapshotId : prevMeta.headTrimSnapshotId;
  }

  const chainKey: LogOffsetToken = { chainId, snapshotId };
  tokenMetaCache.set(chainKey, {
    anchor,
    lines: capped.lines,
    lineOrigin,
    headTrimLineOrigin,
    headTrimSnapshotId,
  });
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

  const meta = chainKey ? tokenMetaCache.get(chainKey) : undefined;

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

    const tail = meta && meta.lines === lines ? chainTailCache.get(meta.anchor) : undefined;
    if (
      meta &&
      tail &&
      chainKey.snapshotId > tail.snapshotId &&
      tail.lineHeight === lineHeight &&
      tail.charsPerRow === safeChars
    ) {
      const deltaDrop = meta.lineOrigin - tail.lineOrigin;
      const survivingOldCount = tail.lineCount - deltaDrop;
      if (deltaDrop >= 0 && survivingOldCount >= 2 && lines.length >= survivingOldCount) {
        const oldHead = tail.head + deltaDrop;
        const headMayHaveChanged =
          meta.headTrimSnapshotId > tail.snapshotId && meta.headTrimLineOrigin === meta.lineOrigin;
        let headHeightChanged = false;
        let newHeadHeight = 0;
        if (headMayHaveChanged) {
          newHeadHeight = lineRowCount(lines[0]!, safeChars) * lineHeight;
          const cachedHeadHeight = tail.buffer[oldHead + 1]! - tail.buffer[oldHead]!;
          headHeightChanged = Math.abs(cachedHeadHeight - newHeadHeight) > 1e-6;
        }

        const prevTailIdx = survivingOldCount - 1;
        const prevTailLine = lines[prevTailIdx]!;
        const tailModified = prevTailLine !== tail.lastLine;

        let recomputeFrom = survivingOldCount;
        let mustReallocate = headHeightChanged;
        if (tailModified) {
          const updatedRows = lineRowCount(prevTailLine, safeChars);
          if (updatedRows !== tail.lastLineRows) {
            recomputeFrom = prevTailIdx;
            mustReallocate = true;
          }
        }

        const needed = lines.length + 1;
        let buffer = tail.buffer;
        let head = oldHead;
        if (mustReallocate || head + needed > buffer.length) {
          const targetCap =
            deltaDrop > 0 || head > 0
              ? nextCapacity(needed * 2)
              : Math.max(buffer.length, nextCapacity(needed));
          const nextBuffer = new Float64Array(targetCap);
          if (headHeightChanged) {
            const baseAfterHead = tail.buffer[oldHead + 1]!;
            nextBuffer[0] = 0;
            nextBuffer[1] = newHeadHeight;
            for (let k = 2; k <= recomputeFrom; k++) {
              nextBuffer[k] = tail.buffer[oldHead + k]! - baseAfterHead + newHeadHeight;
            }
          } else {
            const baseY = tail.buffer[oldHead]!;
            if (baseY === 0) {
              nextBuffer.set(tail.buffer.subarray(oldHead, oldHead + recomputeFrom + 1));
            } else {
              nextBuffer[0] = 0;
              for (let k = 1; k <= recomputeFrom; k++) {
                nextBuffer[k] = tail.buffer[oldHead + k]! - baseY;
              }
            }
          }
          buffer = nextBuffer;
          head = 0;
        }

        let y = buffer[head + recomputeFrom]!;
        let lastRows = tail.lastLineRows;
        for (let i = recomputeFrom; i < lines.length; i++) {
          const rows = lineRowCount(lines[i]!, safeChars);
          y += rows * lineHeight;
          buffer[head + i + 1] = y;
          lastRows = rows;
        }

        const offsets = buffer.subarray(head, head + needed);
        exactSnapshotCache.set(chainKey, {
          offsets,
          lines,
          lineHeight,
          charsPerRow: safeChars,
        });
        chainTailCache.set(meta.anchor, {
          snapshotId: chainKey.snapshotId,
          buffer,
          head,
          lineOrigin: meta.lineOrigin,
          lineCount: lines.length,
          lastLine: lines[lines.length - 1]!,
          lastLineRows: lastRows,
          lineHeight,
          charsPerRow: safeChars,
        });
        return offsets;
      }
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
    if (meta && meta.lines === lines) {
      const existingTail = chainTailCache.get(meta.anchor);
      if (!existingTail || chainKey.snapshotId > existingTail.snapshotId) {
        chainTailCache.set(meta.anchor, {
          snapshotId: chainKey.snapshotId,
          buffer,
          head: 0,
          lineOrigin: meta.lineOrigin,
          lineCount: lines.length,
          lastLine: lines[lines.length - 1]!,
          lastLineRows: lastRows,
          lineHeight,
          charsPerRow: safeChars,
        });
      }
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

  const baseOffset = offsets[0] ?? 0;
  const endOffset = offsets[count] ?? baseOffset;
  const totalHeight = Math.max(0, endOffset - baseOffset);
  const effectiveScrollTop = opts.anchorBottom
    ? Math.max(0, totalHeight - opts.viewportHeight)
    : Math.max(0, opts.scrollTop);
  const overscanPx = OVERSCAN_ROWS * opts.lineHeight;
  const topTarget = baseOffset + Math.max(0, effectiveScrollTop - overscanPx);
  const bottomTarget = baseOffset + effectiveScrollTop + opts.viewportHeight + overscanPx;

  const startIndex = findStartIndex(offsets, topTarget, count);
  const endIndex = Math.max(startIndex + 1, findEndIndex(offsets, bottomTarget, count));
  const topHeight = Math.max(0, (offsets[startIndex] ?? baseOffset) - baseOffset);
  const bottomHeight = Math.max(0, endOffset - (offsets[endIndex] ?? endOffset));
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
