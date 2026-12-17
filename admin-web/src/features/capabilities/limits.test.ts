import { describe, expect, it } from "vite-plus/test";

import { CAPABILITY_NAME_RE, valueRowsValid } from "~/features/capabilities/limits";

describe("capability names", () => {
  it("accepts 1–64 lowercase letters, digits or hyphens like the server", () => {
    expect(CAPABILITY_NAME_RE.test("a")).toBe(true);
    expect(CAPABILITY_NAME_RE.test("a".repeat(64))).toBe(true);
    expect(CAPABILITY_NAME_RE.test("a".repeat(65))).toBe(false);
    expect(CAPABILITY_NAME_RE.test("-a")).toBe(false);
    expect(CAPABILITY_NAME_RE.test("Code")).toBe(false);
  });
});

describe("MCP env and header rows", () => {
  it("accepts a literal or a secret reference", () => {
    expect(valueRowsValid([{ name: "GH_TOKEN", value: "x" }], "env")).toBe(true);
    expect(
      valueRowsValid([{ name: "Authorization", secret_id: "sec_1", prefix: "Bearer " }], "header"),
    ).toBe(true);
  });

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

  it("caps the number of rows (50 env, 20 headers)", () => {
    const rows = (n: number) =>
      Array.from({ length: n }, (_, i) => ({ name: `V${i}`, value: "x" }));
    expect(valueRowsValid(rows(50), "env")).toBe(true);
    expect(valueRowsValid(rows(51), "env")).toBe(false);
    expect(valueRowsValid(rows(20), "header")).toBe(true);
    expect(valueRowsValid(rows(21), "header")).toBe(false);
  });
});
