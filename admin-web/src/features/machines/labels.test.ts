import { describe, expect, it } from "vite-plus/test";

import { formatLabels, parseLabels } from "~/features/machines/labels";

describe("labels", () => {
  it("parses comma or newline separated pairs", () => {
    expect(parseLabels(" env = prod, zone=a\nrole=\n")).toEqual({
      labels: { env: "prod", zone: "a", role: "" },
      invalid: [],
    });
  });

  it("reports items without a key", () => {
    expect(parseLabels("=x, novalue, ok=1").invalid).toEqual(["=x", "novalue"]);
  });

  it("applies the server limits on keys, values and count", () => {
    expect(parseLabels(`${"k".repeat(63)}=v`).invalid).toEqual([]);
    expect(parseLabels(`${"k".repeat(64)}=v`).invalid).toHaveLength(1);
    expect(parseLabels(`k=${"v".repeat(255)}`).invalid).toEqual([]);
    expect(parseLabels(`k=${"v".repeat(256)}`).invalid).toHaveLength(1);
    expect(parseLabels("my key=v").invalid).toEqual(["my key=v"]);
    const many = (n: number) => Array.from({ length: n }, (_, i) => `k${i}=v`).join(", ");
    expect(parseLabels(many(50)).invalid).toEqual([]);
    expect(parseLabels(many(51)).invalid).toEqual(["k50=v"]);
  });

  it("round-trips", () => {
    expect(formatLabels(parseLabels("a=1, b=2").labels)).toBe("a=1, b=2");
  });
});
