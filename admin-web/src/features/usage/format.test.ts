import { describe, expect, it, vi } from "vite-plus/test";

import {
  formatCurrency,
  formatDuration,
  formatHourBucket,
  formatPercent,
  formatRequestTime,
  formatSpeed,
  secondsToHours,
} from "~/features/usage/format";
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

describe("request log formats", () => {
  it("formats durations, speed and request times", () => {
    expect(formatDuration(820, "en-US")).toBe("820 ms");
    expect(formatDuration(9820, "en-US")).toBe("9.82 sec");
    expect(formatSpeed(71.111, "en-US")).toBe("71.1 tokens/s");
    expect(formatRequestTime("2026-10-23T02:15:04Z", "en-CA", "Asia/Shanghai")).toBe(
      "2026-10-23, 10:15:04",
    );
  });

  it("reuses cached formatters across repeated calls", () => {
    const nfSpy = vi.spyOn(Intl, "NumberFormat");
    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    try {
      expect(formatCurrency("1.25", "en-US")).toContain("1.25");
      expect(formatDuration(450, "en-US")).toBe("450 ms");
      expect(formatDuration(2500, "en-US")).toBe("2.5 sec");
      expect(formatSpeed(42.5, "en-US")).toBe("42.5 tokens/s");
      expect(formatPercent(0.753, "en-US")).toBe("75.3%");
      expect(formatRequestTime("2026-10-23T02:15:04Z", "en-US", "UTC")).not.toBe("");
      expect(formatHourBucket("2026-10-23T02:00:00Z", "en-US", "UTC")).not.toBe("");

      const nfCount = nfSpy.mock.calls.length;
      const dtfCount = dtfSpy.mock.calls.length;

      expect(formatCurrency("2.50", "en-US")).toContain("2.5");
      expect(formatDuration(900, "en-US")).toBe("900 ms");
      expect(formatDuration(3100, "en-US")).toBe("3.1 sec");
      expect(formatSpeed(88.2, "en-US")).toBe("88.2 tokens/s");
      expect(formatPercent(0.25, "en-US")).toBe("25%");
      expect(formatRequestTime("2026-10-24T05:15:04Z", "en-US", "UTC")).not.toBe("");
      expect(formatHourBucket("2026-10-24T05:00:00Z", "en-US", "UTC")).not.toBe("");

      expect(nfSpy.mock.calls.length).toBe(nfCount);
      expect(dtfSpy.mock.calls.length).toBe(dtfCount);
    } finally {
      nfSpy.mockRestore();
      dtfSpy.mockRestore();
    }
  });
});
