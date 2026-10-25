import { describe, expect, it } from "vite-plus/test";

import { API_KEY_RE, validGatewayURL } from "~/features/model-gateway/api";

describe("gateway URLs", () => {
  it.each([
    ["https://api.example.com/v1", true],
    ["http://10.0.0.5:8317", true],
    [`https://a.example.com/${"p".repeat(512 - 22)}`, true],
    [`https://a.example.com/${"p".repeat(513 - 22)}`, false],
    ["https://api.example.com/v1?x=1", false],
    ["https://api.example.com/v1#frag", false],
    ["https://user:pw@api.example.com", false],
    ["ftp://api.example.com", false],
  ])("%s → %s", (url, want) => {
    expect(validGatewayURL(url)).toBe(want);
  });
});

describe("API keys", () => {
  it("rejects whitespace and control characters and keys over 4096 characters", () => {
    expect(API_KEY_RE.test("sk-abc_123")).toBe(true);
    expect(API_KEY_RE.test("k".repeat(4096))).toBe(true);
    expect(API_KEY_RE.test("k".repeat(4097))).toBe(false);
    expect(API_KEY_RE.test("sk abc")).toBe(false);
    expect(API_KEY_RE.test("sk\tabc")).toBe(false);
    expect(API_KEY_RE.test("")).toBe(false);
  });
});
