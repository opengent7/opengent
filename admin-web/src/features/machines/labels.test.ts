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

  it("round-trips", () => {
    expect(formatLabels(parseLabels("a=1, b=2").labels)).toBe("a=1, b=2");
  });
});
