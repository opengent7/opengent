import { describe, expect, it } from "vite-plus/test";

import {
  formatBytes,
  formatDateTime,
  formatRelative,
  getCurrentTimeZone,
  initials,
  localDateTimeToRFC3339,
  maskSecretLast4,
  rfc3339ToLocalDateTime,
  setCurrentTimeZone,
} from "~/lib/format";

describe("formatRelative", () => {
  const now = new Date("2026-10-13T12:00:00Z");
  it.each([
    ["2026-10-13T11:57:00Z", "en-US", "3 minutes ago"],
    ["2026-10-13T09:00:00Z", "en-US", "3 hours ago"],
    ["2026-10-12T12:00:00Z", "en-US", "yesterday"],
    ["2026-10-13T12:00:00Z", "en-US", "now"],
    ["2026-10-13T11:57:00Z", "zh-CN", "3分钟前"],
  ])("%s in %s", (date, locale, want) => {
    expect(formatRelative(date, now, locale)).toBe(want);
  });
});

describe("configured time zone", () => {
  it("uses the user time zone before the tenant time zone", () => {
    setCurrentTimeZone("America/New_York", "Asia/Shanghai");
    expect(formatDateTime("2026-01-01T02:00:00Z", "en-US")).toContain("Dec 31, 2025");
  });

  it("falls back to the tenant time zone", () => {
    setCurrentTimeZone(undefined, "Asia/Shanghai");
    expect(formatDateTime("2026-01-01T02:00:00Z", "en-US")).toContain("Jan 1, 2026");
  });

  it("skips invalid user and tenant zones instead of throwing RangeError", () => {
    setCurrentTimeZone("Mars/Olympus", "Asia/Shanghai");
    expect(getCurrentTimeZone()).toBe("Asia/Shanghai");
    expect(() => formatDateTime("2026-01-01T02:00:00Z", "en-US")).not.toThrow();

    setCurrentTimeZone("Mars/Olympus", "Moon/SeaOfTranquility");
    expect(() => formatDateTime("2026-01-01T02:00:00Z", "en-US")).not.toThrow();
  });

  it("falls back to the active zone when an explicit conversion zone is invalid", () => {
    setCurrentTimeZone(undefined, "Asia/Shanghai");
    expect(localDateTimeToRFC3339("2026-10-20T09:30", "Mars/Olympus")).toBe(
      "2026-10-20T01:30:00.000Z",
    );
    expect(formatDateTime("2026-01-01T02:00:00Z", "en-US", "Mars/Olympus")).toContain(
      "Jan 1, 2026",
    );
  });

  it("rejects skipped DST wall times and chooses the earlier repeated instant", () => {
    expect(localDateTimeToRFC3339("2026-03-08T02:30", "America/New_York")).toBeUndefined();
    expect(localDateTimeToRFC3339("2026-11-01T01:30", "America/New_York")).toBe(
      "2026-11-01T05:30:00.000Z",
    );
  });

  it("formats RFC3339 timestamps into datetime-local strings in the given time zone", () => {
    expect(rfc3339ToLocalDateTime("2026-10-20T01:30:00Z", "Asia/Shanghai")).toBe(
      "2026-10-20T09:30",
    );
    expect(rfc3339ToLocalDateTime("2026-01-01T02:05:00Z", "America/New_York")).toBe(
      "2025-12-31T21:05",
    );
    expect(rfc3339ToLocalDateTime("2026-10-20T01:30:00Z", "UTC")).toBe("2026-10-20T01:30");
    expect(rfc3339ToLocalDateTime(undefined, "UTC")).toBe("");
    expect(rfc3339ToLocalDateTime("not-a-date", "UTC")).toBe("");
    const roundTripped = localDateTimeToRFC3339(
      rfc3339ToLocalDateTime("2026-10-20T01:30:00Z", "Asia/Shanghai"),
      "Asia/Shanghai",
    );
    expect(roundTripped).toBe("2026-10-20T01:30:00.000Z");
  });
});

describe("initials", () => {
  it.each([
    ["Alice Zhang", "a@example.com", "AZ"],
    ["Alice", "a@example.com", "AL"],
    ["", "bob@example.com", "BO"],
    ["张三", "z@example.com", "张三"],
  ])("%s / %s", (name, email, want) => {
    expect(initials(name, email)).toBe(want);
  });
});

describe("formatBytes", () => {
  it.each([
    [0, "0 B"],
    [1023, "1,023 B"],
    [1536, "1.5 KiB"],
    [20 * 1024 ** 3, "20 GiB"],
    [150 * 1024 ** 2, "150 MiB"],
  ])("%d", (n, want) => {
    expect(formatBytes(n, "en-US")).toBe(want);
  });
});

describe("maskSecretLast4", () => {
  it("masks secret suffixes with asterisks instead of bullet dots", () => {
    expect(maskSecretLast4("9f3c")).toBe("****9f3c");
  });
});
