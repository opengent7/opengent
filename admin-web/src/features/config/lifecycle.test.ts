import { describe, expect, it } from "vite-plus/test";

import { fieldError, LIFECYCLE_FIELDS, parseDays } from "~/features/config/lifecycle";

const field = (key: string) => LIFECYCLE_FIELDS.find((f) => f.key === key)!;

describe("lifecycle fields", () => {
  it.each([
    ["idle_timeout_minutes", 0, null],
    ["idle_timeout_minutes", 5, "range"],
    ["idle_timeout_minutes", 120, null],
    ["idle_timeout_minutes", 43_201, "range"],
    ["keep_awake_max_hours", 49, null],
    ["keep_awake_max_hours", 50, "range"],
    ["hibernate_grace_seconds", 5, "range"],
    ["hibernate_grace_seconds", 1.5, "range"],
    ["member_adjustable", true, null],
    ["deletion_grace_hours", 0, null],
    ["deletion_grace_hours", 720, null],
    ["deletion_grace_hours", 721, "range"],
    ["reclaim_after_days", 0, "range"],
    ["reclaim_after_days", 1, null],
    ["reclaim_after_days", 3650, null],
    ["reclaim_after_days", 3651, "range"],
    ["archive_retention_days", 0, "range"],
    ["archive_retention_days", 1, null],
    ["archive_retention_days", 3650, null],
  ])("%s = %s", (key, value, want) => {
    expect(fieldError(field(key), value)).toBe(want);
  });

  it("parses notice days", () => {
    expect(parseDays("7, 1")).toEqual([7, 1]);
    expect(parseDays("7，1")).toEqual([7, 1]);
    expect(parseDays("")).toEqual([]);
    expect(parseDays("a")).toBeNull();
    expect(parseDays("0")).toBeNull();
  });

  it("limits notice days to five values of 1–90 like the server", () => {
    expect(parseDays("90, 1")).toEqual([90, 1]);
    expect(parseDays("91")).toBeNull();
    expect(parseDays("30, 14, 7, 3, 1")).toEqual([30, 14, 7, 3, 1]);
    expect(parseDays("30, 14, 7, 3, 2, 1")).toBeNull();
  });
});

describe("snapshot fields", () => {
  it("accepts 0 (off) or 6–720 hours for the interval", () => {
    const interval = field("snapshot_interval_hours");
    expect(fieldError(interval, 0)).toBeNull();
    expect(fieldError(interval, 24)).toBeNull();
    expect(fieldError(interval, 3)).toBe("range");
    expect(fieldError(interval, 721)).toBe("range");
  });

  it("keeps 1–30 scheduled snapshots", () => {
    expect(fieldError(field("snapshot_retain"), 0)).toBe("range");
    expect(fieldError(field("snapshot_retain"), 7)).toBeNull();
  });
});
