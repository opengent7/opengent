import { describe, expect, it } from "vite-plus/test";

import {
  formatDuration,
  formatRequestTime,
  formatSpeed,
  secondsToHours,
  usageDisplayMetrics,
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

  it("preserves fractional hours and storage/count units", () => {
    expect(secondsToHours(1)).toBeCloseTo(1 / 3600);
    expect(
      usageDisplayMetrics({
        instance_running_seconds: 5400,
        vcpu_seconds: 10800,
        memory_gib_seconds: 21600,
        storage_gib_hours: 12.5,
        wake_count: 3,
        snapshot_storage_gib_hours: 4.25,
        image_build_seconds: 90,
        image_storage_gib_hours: 0.5,
      }),
    ).toEqual({
      running: 1.5,
      vcpu: 3,
      memory: 6,
      storage: 12.5,
      wakes: 3,
      snapshots: 4.25,
      imageBuild: 1.5,
      imageStorage: 0.5,
    });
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
});
