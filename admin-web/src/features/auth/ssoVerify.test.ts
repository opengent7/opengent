import { describe, expect, it } from "vite-plus/test";

import { safeOIDCReturnTo, tokenFromHash } from "~/features/auth/components/SSOVerifyPage";

describe("tokenFromHash", () => {
  it("reads the token without putting it in the query string", () => {
    expect(tokenFromHash("#token=ogv_a%2Bb")).toBe("ogv_a+b");
  });

  it("rejects missing and empty tokens", () => {
    expect(tokenFromHash("")).toBeUndefined();
    expect(tokenFromHash("#token=")).toBeUndefined();
  });
});

describe("safeOIDCReturnTo", () => {
  it("keeps an internal path with its query", () => {
    expect(safeOIDCReturnTo("/admin/t/acme/projects?view=mine")).toBe(
      "/admin/t/acme/projects?view=mine",
    );
  });

  it.each([
    "",
    "https://evil.example",
    "//evil.example",
    "/\\evil.example",
    "/safe\\still-unsafe",
    "/\t/evil.example",
    "/ok\u0000still-control",
    "/ok\u001fstill-control",
    "/ok\u007fstill-control",
  ])("rejects an unsafe destination %s", (destination) => {
    expect(safeOIDCReturnTo(destination)).toBe("/");
  });

  it("blocks a control-character path that the browser normalizes to an external origin", () => {
    const base = "https://platform.example";
    const bypass = "/\t/evil.example";

    expect(new URL(bypass, base).href).toBe("https://evil.example/");
    expect(new URL(safeOIDCReturnTo(bypass), base).origin).toBe(base);
  });
});
