import { describe, expect, it } from "vite-plus/test";

import { parseModelPatterns } from "~/features/model-keys/patterns";

describe("model patterns", () => {
  it("splits on commas and spaces and removes duplicates", () => {
    expect(parseModelPatterns("")).toEqual([]);
    expect(parseModelPatterns("claude-*, gpt-5 claude-*")).toEqual(["claude-*", "gpt-5"]);
    expect(parseModelPatterns("gpt-[45]*")).toEqual(["gpt-[45]*"]);
  });

  it("allows at most 20 patterns of at most 128 characters", () => {
    const many = (n: number) => Array.from({ length: n }, (_, i) => `m${i}`).join(",");
    expect(parseModelPatterns(many(20))).toHaveLength(20);
    expect(parseModelPatterns(many(21))).toBeNull();
    expect(parseModelPatterns("a".repeat(128))).toEqual(["a".repeat(128)]);
    expect(parseModelPatterns("a".repeat(129))).toBeNull();
  });

  it("accepts escapes, negated classes and ranges", () => {
    expect(parseModelPatterns("[^a-c]x \\* [a\\-]")).toEqual(["[^a-c]x", "\\*", "[a\\-]"]);
  });

  it.each(["gpt-[45", "claude-\\", "x[]", "[-a]", "[a-]", "[]a]"])(
    "rejects the malformed pattern %s",
    (p) => {
      expect(parseModelPatterns(p)).toBeNull();
    },
  );
});
