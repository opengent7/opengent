import { describe, expect, it } from "vite-plus/test";

import { valueRowsValid } from "~/features/capabilities/limits";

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
