import { describe, expect, it } from "vite-plus/test";

import { safeHttpsUrl } from "~/lib/safeUrl";

describe("safeHttpsUrl", () => {
  it("allows valid https URLs", () => {
    expect(safeHttpsUrl("https://example.com/path?a=1")).toBe("https://example.com/path?a=1");
    expect(safeHttpsUrl("  https://auth.provider.io/login  ")).toBe(
      "https://auth.provider.io/login",
    );
  });

  it("rejects non-https schemes, credentials, and malformed URLs", () => {
    expect(safeHttpsUrl("http://example.com")).toBeNull();
    expect(safeHttpsUrl("javascript:alert(1)")).toBeNull();
    expect(safeHttpsUrl("data:text/html,<script>alert(1)</script>")).toBeNull();
    expect(safeHttpsUrl("file:///etc/passwd")).toBeNull();
    expect(safeHttpsUrl("https://user:pass@example.com")).toBeNull();
    expect(safeHttpsUrl("")).toBeNull();
    expect(safeHttpsUrl(null)).toBeNull();
    expect(safeHttpsUrl(undefined)).toBeNull();
    expect(safeHttpsUrl("not a url")).toBeNull();
  });
});
