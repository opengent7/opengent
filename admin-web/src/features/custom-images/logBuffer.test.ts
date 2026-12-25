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
});
