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
  VIRTUALIZE_THRESHOLD,
} from "~/features/custom-images/logBuffer";

function fullText(chunks: readonly LogChunk[]): string {
  return chunks.map((c) => c.text).join("");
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
    expect(evicted.chainKey).not.toBe(state.chainKey);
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
});
