import { describe, expect, it } from "vite-plus/test";

import {
  appendLogChunks,
  buildLineOffsets,
  DEFAULT_CHARS_PER_ROW,
  DEFAULT_LINE_HEIGHT,
  DEFAULT_VIEWPORT_HEIGHT,
  EMPTY_LOG_BUFFER,
  type LogChunk,
  sliceLogWindow,
  utf8ByteLength,
  VIRTUALIZE_THRESHOLD,
} from "~/features/custom-images/logBuffer";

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
    expect(evicted.chainKey?.chainId).not.toBe(state.chainKey?.chainId);
    const oEvicted = buildLineOffsets(
      evicted.lines,
      DEFAULT_LINE_HEIGHT,
      DEFAULT_CHARS_PER_ROW,
      evicted.chainKey,
    );
    expect(oEvicted).toEqual(
      buildLineOffsets(evicted.lines, DEFAULT_LINE_HEIGHT, DEFAULT_CHARS_PER_ROW),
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
});
