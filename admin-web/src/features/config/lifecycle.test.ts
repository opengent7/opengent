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
});
