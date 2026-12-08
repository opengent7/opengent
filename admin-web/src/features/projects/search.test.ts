import { describe, expect, it } from "vite-plus/test";

import { normalizeProjectTab, PROJECT_TABS } from "~/features/projects/search";

describe("normalizeProjectTab", () => {
  it("preserves every consolidated tab name", () => {
    for (const tab of PROJECT_TABS) {
      expect(normalizeProjectTab(tab)).toBe(tab);
    }
  });

  it.each([
    ["machines", "compute"],
    ["instances", "compute"],
    ["secrets", "capabilities"],
    ["egress", "environment"],
    ["lifecycle", "environment"],
    ["images", "environment"],
    ["unknown", "overview"],
    [undefined, "overview"],
  ] as const)("maps legacy %s -> %s", (raw, want) => {
    expect(normalizeProjectTab(raw)).toBe(want);
  });
});
