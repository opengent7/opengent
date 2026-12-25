import { describe, expect, it } from "vite-plus/test";

import { secondsToHours } from "~/features/usage/format";
import { defaultUsageRange, validUsageRange } from "~/features/usage/search";

describe("usage hours", () => {
  it.each([
    [0, 0],
    [1800, 0.5],
    [3600, 1],
    [5400, 1.5],
    [90000, 25],
  ])("converts %s seconds to %s hours", (seconds, hours) => {
    expect(secondsToHours(seconds)).toBe(hours);
  });
});

describe("usage date range", () => {
  it("uses the user's date across midnight and DST", () => {
    expect(defaultUsageRange("Pacific/Honolulu", new Date("2026-03-10T04:00:00Z"))).toEqual({
      from: "2026-02-08",
      to: "2026-03-09",
    });
    expect(defaultUsageRange("America/New_York", new Date("2026-03-10T04:00:00Z"))).toEqual({
      from: "2026-02-09",
      to: "2026-03-10",
    });
  });

  it.each([
    ["2026-10-19", "2026-10-19", true],
    ["2024-01-01", "2024-12-31", true],
    ["2024-01-01", "2025-01-01", false],
    ["2026-10-19", "2026-10-18", false],
    ["2026-02-30", "2026-03-01", false],
    ["", "2026-03-01", false],
  ])("validates %s through %s", (from, to, valid) => {
    expect(validUsageRange(from, to)).toBe(valid);
  });
});
