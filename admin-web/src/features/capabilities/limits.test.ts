import { describe, expect, it } from "vite-plus/test";

import { exceedsUtf8ByteLimit, valueRowsValid } from "~/features/capabilities/limits";

describe("MCP env and header rows", () => {
  it.each([
    ["an empty literal", [{ name: "GH_TOKEN", value: "" }], "env"],
    ["a lower-case env name", [{ name: "gh_token", value: "x" }], "env"],
    ["a header name with a space", [{ name: "X Token", value: "x" }], "header"],
    [
      "duplicate names",
      [
        { name: "X-A", value: "1" },
        { name: "x-a", value: "2" },
      ],
      "header",
    ],
    ["a literal over 1024 characters", [{ name: "A", value: "x".repeat(1025) }], "env"],
    ["a prefix over 32 characters", [{ name: "A", secret_id: "s", prefix: "x".repeat(33) }], "env"],
    ["a control character", [{ name: "A", value: "a\nb" }], "env"],
    ["a prefix on a literal", [{ name: "A", value: "x", prefix: "Bearer " }], "header"],
    ["a forbidden hop-by-hop header", [{ name: "Host", value: "evil.example" }], "header"],
    [
      "a forbidden Proxy-Authorization header",
      [{ name: "Proxy-Authorization", secret_id: "sec_1" }],
      "header",
    ],
    ["a reserved env name", [{ name: "PATH", value: "/tmp" }], "env"],
    ["a reserved T3CODE_ env prefix", [{ name: "T3CODE_CODEX_LAUNCH_ARGS", value: "x" }], "env"],
  ] as const)("rejects %s", (_, rows, kind) => {
    expect(valueRowsValid([...rows], kind)).toBe(false);
  });
});

describe("exceedsUtf8ByteLimit", () => {
  it.each([
    ["empty string", "", 10],
    ["ascii well below limit", "hello", 100],
    ["ascii exact boundary", "a".repeat(64), 64],
    ["ascii one over boundary", "a".repeat(65), 64],
    ["2-byte utf-8 exact boundary", "é".repeat(32), 64],
    ["2-byte utf-8 one over boundary", `${"é".repeat(32)}a`, 64],
    ["3-byte cjk exact boundary", "中".repeat(21), 63],
    ["3-byte cjk one over boundary", "中".repeat(22), 63],
    ["4-byte surrogate pair exact boundary", "🚀".repeat(16), 64],
    ["4-byte surrogate pair over boundary", "🚀".repeat(17), 64],
    ["lone high surrogate", `${"a".repeat(61)}\ud800`, 64],
    ["lone high surrogate over boundary", `${"a".repeat(62)}\ud800`, 64],
    ["lone low surrogate", `${"a".repeat(61)}\udc00`, 64],
    ["lone low surrogate over boundary", `${"a".repeat(62)}\udc00`, 64],
    ["large mixed payload in mid-band", `${"a".repeat(30_000)}${"中".repeat(10_000)}`, 65_536],
    ["large mixed payload over limit", `${"a".repeat(36_000)}${"中".repeat(10_000)}`, 65_536],
  ] as const)("matches TextEncoder byte length for %s", (_, text, maxBytes) => {
    const expected = new TextEncoder().encode(text).byteLength > maxBytes;
    expect(exceedsUtf8ByteLimit(text, maxBytes)).toBe(expected);
  });
});
