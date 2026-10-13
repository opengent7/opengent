import { describe, expect, it } from "vite-plus/test";

import { sinceOf } from "~/features/audit/range";

describe("sinceOf", () => {
  const now = new Date("2026-10-13T12:00:00Z");
  it.each([
    ["24h", "2026-10-12T12:00:00.000Z"],
    ["7d", "2026-10-06T12:00:00.000Z"],
    ["all", undefined],
  ] as const)("%s", (range, want) => {
    expect(sinceOf(range, now)).toBe(want);
  });
});
