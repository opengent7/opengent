import v8 from "node:v8";
import vm from "node:vm";

import { describe, expect, it } from "vite-plus/test";

import {
  appendLogChunks,
  buildLineOffsets,
  DEFAULT_CHARS_PER_ROW,
  DEFAULT_LINE_HEIGHT,
  DEFAULT_VIEWPORT_HEIGHT,
  EMPTY_LOG_BUFFER,
  type LogChunk,
  MAX_LOG_CHUNKS,
  sliceLogWindow,
  utf8ByteLength,
  VIRTUALIZE_THRESHOLD,
} from "~/features/custom-images/logBuffer";

function normalizeOffsets(offsets: Float64Array): Float64Array {
  if (offsets.length === 0) return offsets;
  const base = offsets[0]!;
  if (base === 0) return offsets;
  const out = new Float64Array(offsets.length);
  for (let i = 0; i < offsets.length; i++) {
    out[i] = offsets[i]! - base;
  }
  return out;
}

function fullText(chunks: readonly LogChunk[]): string {
  return chunks.map((c) => c.text).join("");
}

function hasLoneSurrogate(str: string): boolean {
  for (let i = 0; i < str.length; i++) {
    const c = str.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff) {
      const next = i + 1 < str.length ? str.charCodeAt(i + 1) : 0;
      if (next >= 0xdc00 && next <= 0xdfff) {
        i += 1;
        continue;
      }
      return true;
    }
    if (c >= 0xdc00 && c <= 0xdfff) return true;
  }
  return false;
}

describe("logBuffer", () => {
  it("appends multi-line, partial-line, empty, out-of-order, and duplicate chunks incrementally", () => {
    let state = EMPTY_LOG_BUFFER;
    state = appendLogChunks(state, [
      { seq: 0, text: "hello " },
      { seq: 1, text: "world\nline 2\npartial" },
      { seq: 2, text: "" },
    ]);
    expect(state.lines).toEqual(["hello world\n", "line 2\n", "partial"]);
    expect(state.lines.join("")).toBe(fullText(state.chunks));

    state = appendLogChunks(state, [
      { seq: 1, text: "dup\n" },
      { seq: 4, text: "last\n" },
      { seq: 3, text: " end\n" },
      { seq: 4, text: "dup-in-batch\n" },
    ]);
    expect(state.chunks.map((c) => c.seq)).toEqual([0, 1, 2, 3, 4]);
    expect(state.lines).toEqual(["hello world\n", "line 2\n", "partial end\n", "last\n"]);
    expect(state.lines.join("")).toBe(fullText(state.chunks));
    expect(state.truncated).toBe(false);
  });

  it("maintains exact text parity across MAX_LOG_CHUNKS eviction with arbitrary chunk boundaries", () => {
    const patterns = [
      "line a\nline b\n",
      "part1-",
      "part2-",
      "part3\ntail",
      "",
      "\n",
      "no-newline-end",
    ];
    let state = EMPTY_LOG_BUFFER;
    for (let i = 0; i < 40; i++) {
      state = appendLogChunks(state, [{ seq: i, text: patterns[i % patterns.length]! }], 6);
      expect(state.chunks.length).toBeLessThanOrEqual(6);
      expect(state.lines.join("")).toBe(fullText(state.chunks));
    }
    expect(state.truncated).toBe(true);

    const bulk = Array.from({ length: 10 }, (_, i) => ({
      seq: 100 + i,
      text: i % 2 === 0 ? `bulk-${i}\n` : `frag-${i}`,
    }));
    const replaced = appendLogChunks(state, bulk, 4);
    expect(replaced.chunks.map((c) => c.seq)).toEqual([106, 107, 108, 109]);
    expect(replaced.lines.join("")).toBe(fullText(replaced.chunks));
    expect(replaced.truncated).toBe(true);
  });

  it("renders all lines below threshold and windows large logs with accurate offsets", () => {
    const smallLines = Array.from({ length: VIRTUALIZE_THRESHOLD }, (_, i) => `line ${i}\n`);
    const smallOffsets = buildLineOffsets(smallLines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW);
    const smallWin = sliceLogWindow(smallLines, smallOffsets, {
      scrollTop: 0,
      anchorBottom: true,
      viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
      lineHeight: DEFAULT_LINE_HEIGHT,
    });
    expect(smallWin.virtualized).toBe(false);
    expect(smallWin.startIndex).toBe(0);
    expect(smallWin.endIndex).toBe(VIRTUALIZE_THRESHOLD);
    expect(smallWin.visibleText).toBe(smallLines.join(""));

    const bigLines = Array.from({ length: 10_000 }, (_, i) =>
      i % 10 === 0 ? `${"x".repeat(220)} line ${i}\n` : `line ${i}\n`,
    );
    const bigOffsets = buildLineOffsets(bigLines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW);
    expect(bigOffsets[1]! - bigOffsets[0]!).toBeGreaterThan(DEFAULT_LINE_HEIGHT);

    const bottomWin = sliceLogWindow(bigLines, bigOffsets, {
      scrollTop: 0,
      anchorBottom: true,
      viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
      lineHeight: DEFAULT_LINE_HEIGHT,
    });
    expect(bottomWin.virtualized).toBe(true);
    expect(bottomWin.endIndex).toBe(10_000);
    expect(bottomWin.bottomHeight).toBe(0);
    expect(bottomWin.topHeight).toBeGreaterThan(0);
    expect(bottomWin.endIndex - bottomWin.startIndex).toBeLessThan(150);
    expect(bottomWin.visibleText).toContain("line 9999\n");
    expect(bottomWin.visibleText).not.toContain("line 0\n");

    const topWin = sliceLogWindow(bigLines, bigOffsets, {
      scrollTop: 0,
      anchorBottom: false,
      viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
      lineHeight: DEFAULT_LINE_HEIGHT,
    });
    expect(topWin.startIndex).toBe(0);
    expect(topWin.topHeight).toBe(0);
    expect(topWin.bottomHeight).toBeGreaterThan(0);
    expect(topWin.visibleText).toContain("line 0\n");
    expect(topWin.visibleText).not.toContain("line 9999\n");

    const midWin = sliceLogWindow(bigLines, bigOffsets, {
      scrollTop: bottomWin.totalHeight / 2,
      anchorBottom: false,
      viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
      lineHeight: DEFAULT_LINE_HEIGHT,
    });
    expect(midWin.startIndex).toBeGreaterThan(4000);
    expect(midWin.endIndex).toBeLessThan(6000);
    expect(midWin.topHeight).toBeGreaterThan(0);
    expect(midWin.bottomHeight).toBeGreaterThan(0);
  });

  it("enforces MAX_LOG_LINES and MAX_LOG_BYTES caps while preserving tail seq and chunk/line parity", () => {
    let state = EMPTY_LOG_BUFFER;
    for (let i = 0; i < 10; i++) {
      const text = Array.from({ length: 5 }, (_, j) => `c${i}-l${j}\n`).join("");
      state = appendLogChunks(state, [{ seq: i, text }], 100, 12, 100_000);
      expect(state.lines.length).toBeLessThanOrEqual(12);
      expect(state.lines.join("")).toBe(fullText(state.chunks));
      expect(state.chunks.at(-1)?.seq).toBe(i);
    }
    expect(state.truncated).toBe(true);
    expect(state.lines).toHaveLength(12);
    expect(state.lines.at(-1)).toBe("c9-l4\n");

    const giantLineChunk = Array.from({ length: 50 }, (_, i) => `row-${i}\n`).join("");
    const lineCapped = appendLogChunks(
      EMPTY_LOG_BUFFER,
      [{ seq: 7, text: giantLineChunk }],
      100,
      10,
      100_000,
    );
    expect(lineCapped.truncated).toBe(true);
    expect(lineCapped.lines).toHaveLength(10);
    expect(lineCapped.lines[0]).toBe("row-40\n");
    expect(lineCapped.lines.at(-1)).toBe("row-49\n");
    expect(lineCapped.lines.join("")).toBe(fullText(lineCapped.chunks));
    expect(lineCapped.chunks.at(-1)?.seq).toBe(7);

    let byteState = EMPTY_LOG_BUFFER;
    for (let i = 0; i < 10; i++) {
      byteState = appendLogChunks(
        byteState,
        [{ seq: i, text: `${String(i).repeat(19)}\n` }],
        100,
        100,
        65,
      );
      expect(byteState.totalBytes).toBeLessThanOrEqual(65);
      expect(byteState.lines.join("")).toBe(fullText(byteState.chunks));
      expect(byteState.chunks.at(-1)?.seq).toBe(i);
    }
    expect(byteState.truncated).toBe(true);
    expect(byteState.lines.at(-1)).toBe("9999999999999999999\n");

    const singleHugeLine = appendLogChunks(
      EMPTY_LOG_BUFFER,
      [{ seq: 99, text: `prefix-${"z".repeat(200)}-tail` }],
      100,
      100,
      50,
    );
    expect(singleHugeLine.truncated).toBe(true);
    expect(singleHugeLine.totalBytes).toBe(50);
    expect(singleHugeLine.lines.join("")).toBe(fullText(singleHugeLine.chunks));
    expect(singleHugeLine.lines[0]!.endsWith("-tail")).toBe(true);
    expect(singleHugeLine.chunks.at(-1)?.seq).toBe(99);
  });

  it("matches full buildLineOffsets identically across incremental appends, open-line wraps, eviction, and resize", () => {
    let state = EMPTY_LOG_BUFFER;
    const seed = Array.from({ length: 150 }, (_, i) => ({
      seq: i,
      text: `seed-${i}\n`,
    }));
    state = appendLogChunks(state, seed, 500, 1000, 1_000_000);
    const o1 = buildLineOffsets(
      state.lines,
      DEFAULT_LINE_HEIGHT,
      DEFAULT_CHARS_PER_ROW,
      state.chainKey,
    );
    const o1Snapshot = new Float64Array(o1);
    expect(o1).toEqual(buildLineOffsets(state.lines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW));

    state = appendLogChunks(state, [{ seq: 150, text: "open-part-" }], 500, 1000, 1_000_000);
    const o2 = buildLineOffsets(
      state.lines,
      DEFAULT_LINE_HEIGHT,
      DEFAULT_CHARS_PER_ROW,
      state.chainKey,
    );
    expect(o2).toEqual(buildLineOffsets(state.lines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW));
    expect(o1).toEqual(o1Snapshot);
    const o2Snapshot = new Float64Array(o2);

    state = appendLogChunks(
      state,
      [{ seq: 151, text: `${"w".repeat(240)}\nafter-wrap-1\nafter-wrap-2\n` }],
      500,
      1000,
      1_000_000,
    );
    const o3 = buildLineOffsets(
      state.lines,
      DEFAULT_LINE_HEIGHT,
      DEFAULT_CHARS_PER_ROW,
      state.chainKey,
    );
    expect(o3).toEqual(buildLineOffsets(state.lines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW));
    expect(o2).toEqual(o2Snapshot);

    const oResized = buildLineOffsets(state.lines, 24, 40, state.chainKey);
    expect(oResized).toEqual(buildLineOffsets(state.lines, 24, 40));

    const evicted = appendLogChunks(
      state,
      Array.from({ length: 40 }, (_, i) => ({ seq: 200 + i, text: `evict-${i}\n` })),
      500,
      160,
      1_000_000,
    );
    expect(evicted.truncated).toBe(true);
    expect(evicted.chainKey?.chainId).toBe(state.chainKey?.chainId);
    const oEvicted = buildLineOffsets(
      evicted.lines,
      DEFAULT_LINE_HEIGHT,
      DEFAULT_CHARS_PER_ROW,
      evicted.chainKey,
    );
    const naiveEvicted = buildLineOffsets(
      evicted.lines,
      DEFAULT_LINE_HEIGHT,
      DEFAULT_CHARS_PER_ROW,
    );
    expect(normalizeOffsets(oEvicted)).toEqual(naiveEvicted);
    expect(
      sliceLogWindow(evicted.lines, oEvicted, {
        scrollTop: 0,
        anchorBottom: true,
        viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
        lineHeight: DEFAULT_LINE_HEIGHT,
      }),
    ).toEqual(
      sliceLogWindow(evicted.lines, naiveEvicted, {
        scrollTop: 0,
        anchorBottom: true,
        viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
        lineHeight: DEFAULT_LINE_HEIGHT,
      }),
    );
  });

  it("counts true UTF-8 bytes and trims CJK, emoji surrogate pairs, and cross-chunk UTF-8 without lone surrogates", () => {
    const encoder = new TextEncoder();
    const samples = [
      "",
      "ascii-only\n",
      "café naïve\n",
      "中".repeat(100),
      "😀🚀🧪mixed中A",
      "\uD83D",
      "\uDE00",
    ];
    for (const s of samples) {
      expect(utf8ByteLength(s)).toBe(encoder.encode(s).byteLength);
    }

    const cjk = appendLogChunks(
      EMPTY_LOG_BUFFER,
      [{ seq: 0, text: "中".repeat(20) }],
      100,
      100,
      32,
    );
    expect(cjk.truncated).toBe(true);
    expect(cjk.totalBytes).toBe(30);
    expect(encoder.encode(cjk.lines.join("")).byteLength).toBe(30);
    expect(cjk.lines.join("")).toBe("中".repeat(10));
    expect(cjk.lines.join("")).toBe(fullText(cjk.chunks));

    const emoji = appendLogChunks(
      EMPTY_LOG_BUFFER,
      [{ seq: 0, text: `😀${"x".repeat(31)}` }],
      100,
      100,
      32,
    );
    expect(emoji.truncated).toBe(true);
    expect(emoji.totalBytes).toBe(31);
    expect(encoder.encode(emoji.lines.join("")).byteLength).toBe(31);
    expect(emoji.lines.join("")).toBe("x".repeat(31));
    expect(hasLoneSurrogate(emoji.lines.join(""))).toBe(false);
    expect(emoji.lines.join("")).toBe(fullText(emoji.chunks));

    const crossChunk = appendLogChunks(
      appendLogChunks(EMPTY_LOG_BUFFER, [{ seq: 0, text: "hi\uD83D" }], 10, 100, 100),
      [{ seq: 1, text: "\uDE00中\n" }],
      10,
      100,
      100,
    );
    expect(crossChunk.totalBytes).toBe(encoder.encode("hi😀中\n").byteLength);
    expect(crossChunk.lines.join("")).toBe("hi😀中\n");
    expect(hasLoneSurrogate(crossChunk.lines.join(""))).toBe(false);

    const chunkEvictMidSurrogate = appendLogChunks(
      appendLogChunks(
        EMPTY_LOG_BUFFER,
        [
          { seq: 0, text: "a\uD83D" },
          { seq: 1, text: "\uDE00b" },
        ],
        2,
        100,
        100,
      ),
      [{ seq: 2, text: "c\n" }],
      2,
      100,
      100,
    );
    expect(chunkEvictMidSurrogate.truncated).toBe(true);
    expect(chunkEvictMidSurrogate.lines.join("")).toBe("bc\n");
    expect(hasLoneSurrogate(chunkEvictMidSurrogate.lines.join(""))).toBe(false);
    expect(chunkEvictMidSurrogate.lines.join("")).toBe(fullText(chunkEvictMidSurrogate.chunks));
    expect(chunkEvictMidSurrogate.totalBytes).toBe(
      encoder.encode(chunkEvictMidSurrogate.lines.join("")).byteLength,
    );

    const afterEvict = appendLogChunks(emoji, [{ seq: 1, text: "\n中" }], 100, 100, 100);
    expect(afterEvict.lines.join("")).toBe(`${"x".repeat(31)}\n中`);
    expect(afterEvict.lines.join("")).toBe(fullText(afterEvict.chunks));
    expect(afterEvict.totalBytes).toBe(encoder.encode(afterEvict.lines.join("")).byteLength);

    const assertWellFormed = (s: string) => {
      expect(hasLoneSurrogate(s)).toBe(false);
      expect((s as unknown as { isWellFormed: () => boolean }).isWellFormed()).toBe(true);
    };

    const freshOverflowSplit = appendLogChunks(
      EMPTY_LOG_BUFFER,
      [
        { seq: 0, text: "a\uD83D" },
        { seq: 1, text: "\uDE00b" },
      ],
      1,
    );
    expect(freshOverflowSplit.truncated).toBe(true);
    expect(freshOverflowSplit.lines.join("")).toBe("b");
    expect(freshOverflowSplit.lines.join("")).toBe(fullText(freshOverflowSplit.chunks));
    expect(freshOverflowSplit.totalBytes).toBe(1);
    assertWellFormed(freshOverflowSplit.lines.join(""));

    const emptyGapOldToNew = appendLogChunks(
      appendLogChunks(
        EMPTY_LOG_BUFFER,
        [
          { seq: 0, text: "a\uD83D" },
          { seq: 1, text: "" },
        ],
        2,
      ),
      [{ seq: 2, text: "\uDE00b" }],
      2,
    );
    expect(emptyGapOldToNew.truncated).toBe(true);
    expect(emptyGapOldToNew.lines.join("")).toBe("b");
    expect(emptyGapOldToNew.lines.join("")).toBe(fullText(emptyGapOldToNew.chunks));
    expect(emptyGapOldToNew.totalBytes).toBe(1);
    assertWellFormed(emptyGapOldToNew.lines.join(""));

    const emptyGapFreshOverflow = appendLogChunks(
      appendLogChunks(EMPTY_LOG_BUFFER, [{ seq: 0, text: "a\uD83D" }], 1),
      [
        { seq: 1, text: "" },
        { seq: 2, text: "\uDE00b" },
      ],
      1,
    );
    expect(emptyGapFreshOverflow.truncated).toBe(true);
    expect(emptyGapFreshOverflow.lines.join("")).toBe("b");
    expect(emptyGapFreshOverflow.lines.join("")).toBe(fullText(emptyGapFreshOverflow.chunks));
    expect(emptyGapFreshOverflow.totalBytes).toBe(1);
    assertWellFormed(emptyGapFreshOverflow.lines.join(""));

    for (const maxChunks of [1, 2]) {
      let s = appendLogChunks(EMPTY_LOG_BUFFER, [{ seq: 0, text: "a\uD83D" }], maxChunks);
      for (let step = 1; step <= maxChunks; step++) {
        s = appendLogChunks(s, [{ seq: step, text: "" }], maxChunks);
      }
      expect(s.evictedTrailingHighSurrogate).toBe(true);
      s = appendLogChunks(s, [{ seq: maxChunks + 1, text: "\uDE00b" }], maxChunks);
      expect(s.truncated).toBe(true);
      expect(s.evictedTrailingHighSurrogate).toBe(false);
      expect(s.lines.join("")).toBe("b");
      expect(s.lines.join("")).toBe(fullText(s.chunks));
      expect(s.totalBytes).toBe(1);
      assertWellFormed(s.lines.join(""));
    }

    const evictedThenNoEvictAppend = appendLogChunks(
      appendLogChunks(
        appendLogChunks(EMPTY_LOG_BUFFER, [{ seq: 0, text: "a\uD83D" }], 1),
        [{ seq: 1, text: "" }],
        1,
      ),
      [{ seq: 2, text: "\uDE00b" }],
      2,
    );
    expect(evictedThenNoEvictAppend.lines.join("")).toBe("b");
    expect(evictedThenNoEvictAppend.lines.join("")).toBe(fullText(evictedThenNoEvictAppend.chunks));
    expect(evictedThenNoEvictAppend.totalBytes).toBe(1);
    expect(evictedThenNoEvictAppend.evictedTrailingHighSurrogate).toBe(false);
    assertWellFormed(evictedThenNoEvictAppend.lines.join(""));

    const evictedThenNormalText = appendLogChunks(
      appendLogChunks(
        appendLogChunks(EMPTY_LOG_BUFFER, [{ seq: 0, text: "a\uD83D" }], 1),
        [{ seq: 1, text: "" }],
        1,
      ),
      [{ seq: 2, text: "ok\n" }],
      1,
    );
    expect(evictedThenNormalText.lines.join("")).toBe("ok\n");
    expect(evictedThenNormalText.evictedTrailingHighSurrogate).toBe(false);
    assertWellFormed(evictedThenNormalText.lines.join(""));

    const byteEvictedThenLowSurrogate = appendLogChunks(
      appendLogChunks(EMPTY_LOG_BUFFER, [{ seq: 0, text: "a\uD83D" }], 10, 10, 2),
      [{ seq: 1, text: "\uDE00b" }],
      10,
      10,
      10,
    );
    expect(byteEvictedThenLowSurrogate.lines.join("")).toBe("b");
    expect(byteEvictedThenLowSurrogate.totalBytes).toBe(1);
    expect(byteEvictedThenLowSurrogate.evictedTrailingHighSurrogate).toBe(false);
    assertWellFormed(byteEvictedThenLowSurrogate.lines.join(""));
  });

  it("keeps incremental offsets exact across out-of-order snapshots, tail-line closes, wrap changes, and forked appends", () => {
    const oldState = appendLogChunks(EMPTY_LOG_BUFFER, [
      { seq: 0, text: `${"x\n".repeat(VIRTUALIZE_THRESHOLD)}x` },
    ]);
    const newerState = appendLogChunks(oldState, [{ seq: 1, text: `${"x".repeat(32)}\n` }]);

    const expectedOld = buildLineOffsets(oldState.lines, 20, 16);
    const expectedNew = buildLineOffsets(newerState.lines, 20, 16);
    expect(expectedOld[oldState.lines.length]).toBe(2420);
    expect(expectedNew[newerState.lines.length]).toBe(2460);

    const oOld1 = buildLineOffsets(oldState.lines, 20, 16, oldState.chainKey);
    const oNew1 = buildLineOffsets(newerState.lines, 20, 16, newerState.chainKey);
    const oOld2 = buildLineOffsets(oldState.lines, 20, 16, oldState.chainKey);
    const oNew2 = buildLineOffsets(newerState.lines, 20, 16, newerState.chainKey);
    expect(oOld1).toEqual(expectedOld);
    expect(oNew1).toEqual(expectedNew);
    expect(oOld2).toEqual(expectedOld);
    expect(oNew2).toEqual(expectedNew);

    const reverseOld = appendLogChunks(EMPTY_LOG_BUFFER, [
      { seq: 0, text: `${"a\n".repeat(VIRTUALIZE_THRESHOLD)}a` },
    ]);
    const reverseNew = appendLogChunks(reverseOld, [{ seq: 1, text: `${"a".repeat(32)}\n` }]);
    const rNew = buildLineOffsets(reverseNew.lines, 20, 16, reverseNew.chainKey);
    const rOld = buildLineOffsets(reverseOld.lines, 20, 16, reverseOld.chainKey);
    const rNewAgain = buildLineOffsets(reverseNew.lines, 20, 16, reverseNew.chainKey);
    expect(rNew).toEqual(buildLineOffsets(reverseNew.lines, 20, 16));
    expect(rOld).toEqual(buildLineOffsets(reverseOld.lines, 20, 16));
    expect(rNewAgain).toEqual(buildLineOffsets(reverseNew.lines, 20, 16));

    const openTail = appendLogChunks(EMPTY_LOG_BUFFER, [
      { seq: 0, text: `${"m\n".repeat(VIRTUALIZE_THRESHOLD)}hi` },
    ]);
    const closedSameRow = appendLogChunks(openTail, [{ seq: 1, text: "!\n" }]);
    const closedWrapped = appendLogChunks(closedSameRow, [{ seq: 2, text: `${"z".repeat(40)}\n` }]);
    expect(buildLineOffsets(openTail.lines, 20, 16, openTail.chainKey)).toEqual(
      buildLineOffsets(openTail.lines, 20, 16),
    );
    expect(buildLineOffsets(closedSameRow.lines, 20, 16, closedSameRow.chainKey)).toEqual(
      buildLineOffsets(closedSameRow.lines, 20, 16),
    );
    expect(buildLineOffsets(closedWrapped.lines, 20, 16, closedWrapped.chainKey)).toEqual(
      buildLineOffsets(closedWrapped.lines, 20, 16),
    );

    const base = appendLogChunks(EMPTY_LOG_BUFFER, [
      { seq: 0, text: `${"k\n".repeat(VIRTUALIZE_THRESHOLD + 5)}` },
    ]);
    const branchA = appendLogChunks(base, [{ seq: 1, text: `${"w".repeat(64)}\n` }]);
    const branchB = appendLogChunks(base, [{ seq: 1, text: "s\n" }]);
    expect(branchA.chainKey?.chainId).not.toBe(branchB.chainKey?.chainId);
    expect(buildLineOffsets(base.lines, 20, 16, base.chainKey)).toEqual(
      buildLineOffsets(base.lines, 20, 16),
    );
    expect(buildLineOffsets(branchA.lines, 20, 16, branchA.chainKey)).toEqual(
      buildLineOffsets(branchA.lines, 20, 16),
    );
    expect(buildLineOffsets(branchB.lines, 20, 16, branchB.chainKey)).toEqual(
      buildLineOffsets(branchB.lines, 20, 16),
    );
  });

  it.each([
    {
      name: "ASCII lines with partial merges",
      chunks: ["alpha ", "beta\ngamma\n", "delta", " epsilon\n", "zeta\n"],
      maxChunks: 3,
      maxBytes: 1024,
    },
    {
      name: "CJK multi-byte characters",
      chunks: ["构建开始\n", "安装依赖：", "postgresql-client\n", "扫描漏洞中\n", "完成\n"],
      maxChunks: 3,
      maxBytes: 1024,
    },
    {
      name: "4-byte emoji and mixed UTF-8",
      chunks: ["🚀 start\n", "🧪 test 😀 ", "done ✅\n", "中😀A\n", "🎉\n"],
      maxChunks: 3,
      maxBytes: 1024,
    },
    {
      name: "CRLF line endings including split CR/LF",
      chunks: ["line1\r\n", "line2\r", "\nline3\r\n", "part", "\r\nline4\r\n"],
      maxChunks: 3,
      maxBytes: 1024,
    },
    {
      name: "empty and whitespace-only chunks",
      chunks: ["", "   ", "\t\n", "", " \r\n", "", "tail"],
      maxChunks: 3,
      maxBytes: 1024,
    },
    {
      name: "split surrogate pairs across eviction boundaries",
      chunks: ["a\uD83D", "\uDE00b", "\uD83D", "\uDE80\nc\uD83D", "\uDE00\uDE00d\n", "e\n"],
      maxChunks: 2,
      maxBytes: 1024,
    },
    {
      name: "tight byte cap eviction with CJK and emoji",
      chunks: ["中".repeat(12) + "\n", "😀".repeat(10) + "\n", "abc\r\n", "🚀中文\n", "end\n"],
      maxChunks: 10,
      maxBytes: 36,
    },
  ])("preserves exact UTF-8 byte and text parity for $name", ({ chunks, maxChunks, maxBytes }) => {
    const encoder = new TextEncoder();
    let state = EMPTY_LOG_BUFFER;
    for (let i = 0; i < chunks.length; i++) {
      state = appendLogChunks(state, [{ seq: i, text: chunks[i]! }], maxChunks, 1000, maxBytes);
      const joined = state.lines.join("");
      expect(joined).toBe(fullText(state.chunks));
      expect(state.totalBytes).toBe(encoder.encode(joined).byteLength);
      expect(state.totalBytes).toBeLessThanOrEqual(maxBytes);
    }
  });

  it("maintains exact byte and line-offset parity across 0, 1, 5000, 5001, and 5500 chunks without steady-state buffer reallocation", () => {
    const encoder = new TextEncoder();
    const makeChunk = (seq: number): LogChunk => ({
      seq,
      text:
        seq % 17 === 0
          ? `[${seq}] ${"长".repeat(40)} 🚀 ${"x".repeat(80)}\r\n`
          : seq % 11 === 0
            ? `[${seq}] partial-head-`
            : `[${seq}] normal ascii line ${seq}\n`,
    });

    const assertParity = (
      state: ReturnType<typeof appendLogChunks>,
      offsets: Float64Array,
    ): void => {
      const joined = state.lines.join("");
      expect(joined).toBe(fullText(state.chunks));
      expect(state.totalBytes).toBe(encoder.encode(joined).byteLength);
      const naive = buildLineOffsets(state.lines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW);
      expect(normalizeOffsets(offsets)).toEqual(naive);
      for (const opts of [
        {
          scrollTop: 0,
          anchorBottom: true,
          viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
          lineHeight: DEFAULT_LINE_HEIGHT,
        },
        {
          scrollTop: 0,
          anchorBottom: false,
          viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
          lineHeight: DEFAULT_LINE_HEIGHT,
        },
        {
          scrollTop: (naive[state.lines.length] ?? 0) / 2,
          anchorBottom: false,
          viewportHeight: DEFAULT_VIEWPORT_HEIGHT,
          lineHeight: DEFAULT_LINE_HEIGHT,
        },
      ]) {
        expect(sliceLogWindow(state.lines, offsets, opts)).toEqual(
          sliceLogWindow(state.lines, naive, opts),
        );
      }
    };

    let state = EMPTY_LOG_BUFFER;
    assertParity(
      state,
      buildLineOffsets(state.lines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW, state.chainKey),
    );

    state = appendLogChunks(state, [makeChunk(0)]);
    assertParity(
      state,
      buildLineOffsets(state.lines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW, state.chainKey),
    );

    const restTo5000 = Array.from({ length: MAX_LOG_CHUNKS - 1 }, (_, i) => makeChunk(i + 1));
    state = appendLogChunks(state, restTo5000);
    expect(state.chunks).toHaveLength(MAX_LOG_CHUNKS);
    const chainAt5000 = state.chainKey?.chainId;
    const o5000 = buildLineOffsets(
      state.lines,
      DEFAULT_LINE_HEIGHT,
      DEFAULT_CHARS_PER_ROW,
      state.chainKey,
    );
    const o5000Copy = new Float64Array(o5000);
    assertParity(state, o5000);

    state = appendLogChunks(state, [makeChunk(MAX_LOG_CHUNKS)]);
    expect(state.truncated).toBe(true);
    expect(state.chunks).toHaveLength(MAX_LOG_CHUNKS);
    expect(state.chainKey?.chainId).toBe(chainAt5000);
    const o5001 = buildLineOffsets(
      state.lines,
      DEFAULT_LINE_HEIGHT,
      DEFAULT_CHARS_PER_ROW,
      state.chainKey,
    );
    expect(o5001.buffer).toBe(o5000.buffer);
    expect(o5000).toEqual(o5000Copy);
    assertParity(state, o5001);

    for (let seq = MAX_LOG_CHUNKS + 1; seq < MAX_LOG_CHUNKS + 500; seq += 5) {
      const batch = Array.from({ length: 5 }, (_, k) => makeChunk(seq + k));
      state = appendLogChunks(state, batch);
      expect(state.chainKey?.chainId).toBe(chainAt5000);
      const oBatch = buildLineOffsets(
        state.lines,
        DEFAULT_LINE_HEIGHT,
        DEFAULT_CHARS_PER_ROW,
        state.chainKey,
      );
      expect(oBatch.buffer).toBe(o5000.buffer);
    }
    expect(o5000).toEqual(o5000Copy);
    assertParity(
      state,
      buildLineOffsets(state.lines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW, state.chainKey),
    );
  });

  it("handles skipped snapshots, head-line wrap shrinkage, byte-cap shrink, and sliding buffer compaction", () => {
    let state = appendLogChunks(
      EMPTY_LOG_BUFFER,
      [
        { seq: 0, text: `${"h".repeat(80)}` },
        { seq: 1, text: `${"t".repeat(20)}\n` },
        ...Array.from({ length: VIRTUALIZE_THRESHOLD + 20 }, (_, i) => ({
          seq: i + 2,
          text: `line-${i}\n`,
        })),
      ],
      VIRTUALIZE_THRESHOLD + 22,
      1000,
      1_000_000,
    );
    const oInitial = buildLineOffsets(state.lines, 20, 32, state.chainKey);
    const oInitialCopy = new Float64Array(oInitial);
    expect(normalizeOffsets(oInitial)).toEqual(buildLineOffsets(state.lines, 20, 32));

    const trimmedHead = appendLogChunks(
      state,
      [{ seq: 500, text: "after-head-trim\n" }],
      VIRTUALIZE_THRESHOLD + 22,
      1000,
      1_000_000,
    );
    expect(trimmedHead.lines[0]).toBe(`${"t".repeat(20)}\n`);
    expect(trimmedHead.chainKey?.chainId).toBe(state.chainKey?.chainId);
    const oTrimmed = buildLineOffsets(trimmedHead.lines, 20, 32, trimmedHead.chainKey);
    expect(normalizeOffsets(oTrimmed)).toEqual(buildLineOffsets(trimmedHead.lines, 20, 32));
    expect(oInitial).toEqual(oInitialCopy);

    let skipped = trimmedHead;
    for (let i = 1; i <= 5; i++) {
      skipped = appendLogChunks(
        skipped,
        [{ seq: 500 + i, text: `skip-${i}\n` }],
        VIRTUALIZE_THRESHOLD + 22,
        1000,
        1_000_000,
      );
    }
    const oSkipped = buildLineOffsets(skipped.lines, 20, 32, skipped.chainKey);
    expect(normalizeOffsets(oSkipped)).toEqual(buildLineOffsets(skipped.lines, 20, 32));

    const byteShrunk = appendLogChunks(
      skipped,
      [{ seq: 600, text: "tiny\n" }],
      VIRTUALIZE_THRESHOLD + 22,
      1000,
      skipped.totalBytes! - 80,
    );
    expect(byteShrunk.lines.length).toBeLessThan(skipped.lines.length);
    expect(byteShrunk.chainKey?.chainId).toBe(skipped.chainKey?.chainId);
    const oShrunk = buildLineOffsets(byteShrunk.lines, 20, 32, byteShrunk.chainKey);
    expect(normalizeOffsets(oShrunk)).toEqual(buildLineOffsets(byteShrunk.lines, 20, 32));

    let compacting = byteShrunk;
    const preCompactOffsets = buildLineOffsets(compacting.lines, 20, 32, compacting.chainKey);
    const preCompactCopy = new Float64Array(preCompactOffsets);
    let sawCompaction = false;
    let lastBuf = preCompactOffsets.buffer;
    for (let i = 1; i <= 400; i++) {
      compacting = appendLogChunks(
        compacting,
        [{ seq: 700 + i, text: `c-${i}\n` }],
        VIRTUALIZE_THRESHOLD + 22,
        VIRTUALIZE_THRESHOLD + 10,
        1_000_000,
      );
      const oNext = buildLineOffsets(compacting.lines, 20, 32, compacting.chainKey);
      if (oNext.buffer !== lastBuf) {
        sawCompaction = true;
        lastBuf = oNext.buffer;
      }
      if (i % 50 === 0 || i === 400) {
        expect(normalizeOffsets(oNext)).toEqual(buildLineOffsets(compacting.lines, 20, 32));
      }
    }
    expect(sawCompaction).toBe(true);
    expect(preCompactOffsets).toEqual(preCompactCopy);
  });

  it("releases cached offset ArrayBuffers for GC once log buffer states are unreferenced", async () => {
    v8.setFlagsFromString("--expose-gc");
    const runGc = vm.runInNewContext("gc") as (() => void) | undefined;
    expect(typeof runGc).toBe("function");

    const refs: WeakRef<ArrayBufferLike>[] = [];
    const allocateAndDrop = () => {
      for (let session = 0; session < 8; session++) {
        let state = appendLogChunks(
          EMPTY_LOG_BUFFER,
          Array.from({ length: VIRTUALIZE_THRESHOLD + 50 }, (_, i) => ({
            seq: i,
            text: `session-${session}-line-${i}\n`,
          })),
        );
        const offsets = buildLineOffsets(
          state.lines,
          DEFAULT_LINE_HEIGHT,
          DEFAULT_CHARS_PER_ROW,
          state.chainKey,
        );
        refs.push(new WeakRef(offsets.buffer));
        state = appendLogChunks(state, [{ seq: VIRTUALIZE_THRESHOLD + 50, text: "tail\n" }]);
        buildLineOffsets(state.lines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW, state.chainKey);
      }
    };
    allocateAndDrop();

    for (let i = 0; i < 6; i++) {
      await new Promise((resolve) => setTimeout(resolve, 0));
      runGc!();
      if (refs.every((ref) => ref.deref() === undefined)) break;
    }
    expect(refs.filter((ref) => ref.deref() !== undefined)).toHaveLength(0);
  });
});
