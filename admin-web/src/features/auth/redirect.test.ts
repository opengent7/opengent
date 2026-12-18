import { describe, expect, it } from "vite-plus/test";

import { safeRedirect } from "~/features/auth/redirect";

describe("safeRedirect", () => {
  it.each([
    ["/t/acme/projects?x=1", "/t/acme/projects?x=1"],
    ["//evil.example.com", "/"],
    ["/\\evil.example.com", "/"],
    ["/x\nSet-Cookie:a=b", "/"],
    ["https://evil.example.com", "/"],
    ["/login?redirect=/x", "/"],
    [undefined, "/"],
    [42, "/"],
  ])("%s", (input, want) => {
    expect(safeRedirect(input)).toBe(want);
  });
});
