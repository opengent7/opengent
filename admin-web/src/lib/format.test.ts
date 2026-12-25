import { describe, expect, it, vi } from "vite-plus/test";

import {
  formatBytes,
  formatCompactNumber,
  formatDate,
  formatDateTime,
  formatIsoDateParts,
  formatMonthDay,
  formatNumber,
  formatRelative,
  getCurrentTimeZone,
  initials,
  localDateTimeToRFC3339,
  rfc3339ToLocalDateTime,
  setCurrentTimeZone,
} from "~/lib/format";
import { getTimeZones, isKnownTimeZone, isValidTimeZone } from "~/lib/timezones";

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

describe("DST and extreme timezone conversion parity", () => {
  it("handles half-hour DST transitions and extreme UTC offsets accurately", () => {
    expect(localDateTimeToRFC3339("2026-10-04T02:15", "Australia/Lord_Howe")).toBeUndefined();
    expect(localDateTimeToRFC3339("2026-04-05T01:45", "Australia/Lord_Howe")).toBe(
      "2026-04-04T14:45:00.000Z",
    );
    expect(localDateTimeToRFC3339("2026-06-15T12:00", "Pacific/Kiritimati")).toBe(
      "2026-06-14T22:00:00.000Z",
    );
    expect(localDateTimeToRFC3339("2026-06-15T12:00", "Pacific/Niue")).toBe(
      "2026-06-15T23:00:00.000Z",
    );
    expect(localDateTimeToRFC3339("2026-10-20T09:30:12.45", "Asia/Shanghai")).toBe(
      "2026-10-20T01:30:12.450Z",
    );
  });
});

describe("cached Intl formatters and lazy timezone helpers", () => {
  it("reuses cached Intl formatters across repeated calls and respects locale/timezone changes", () => {
    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    const nfSpy = vi.spyOn(Intl, "NumberFormat");
    const rtfSpy = vi.spyOn(Intl, "RelativeTimeFormat");
    try {
      const firstDate = formatDate("2026-05-01T08:00:00Z", "fr-FR", "Europe/Paris");
      const dtfCountAfterFirst = dtfSpy.mock.calls.length;
      expect(formatDate("2026-05-02T08:00:00Z", "fr-FR", "Europe/Paris")).not.toBe(firstDate);
      expect(dtfSpy.mock.calls.length).toBe(dtfCountAfterFirst);

      expect(formatMonthDay("2026-05-01T00:00:00Z", "en-US", "UTC")).toBe("5/1");
      const dtfCountAfterMd = dtfSpy.mock.calls.length;
      expect(formatMonthDay("2026-05-02T00:00:00Z", "en-US", "UTC")).toBe("5/2");
      expect(dtfSpy.mock.calls.length).toBe(dtfCountAfterMd);

      expect(formatIsoDateParts(new Date("2026-05-01T01:00:00Z"), "America/Los_Angeles")).toEqual({
        year: 2026,
        month: 4,
        day: 30,
        iso: "2026-04-30",
      });
      const dtfCountAfterIso = dtfSpy.mock.calls.length;
      expect(formatIsoDateParts(new Date("2026-05-02T12:00:00Z"), "America/Los_Angeles").iso).toBe(
        "2026-05-02",
      );
      expect(dtfSpy.mock.calls.length).toBe(dtfCountAfterIso);

      expect(formatNumber(12345, "de-DE")).toBe("12.345");
      expect(formatCompactNumber(1500, "en-US")).toBe("1.5K");
      const nfCountAfterWarm = nfSpy.mock.calls.length;
      expect(formatNumber(67890, "de-DE")).toBe("67.890");
      expect(formatCompactNumber(2500, "en-US")).toBe("2.5K");
      expect(nfSpy.mock.calls.length).toBe(nfCountAfterWarm);

      const now = new Date("2026-10-13T12:00:00Z");
      formatRelative("2026-10-13T11:55:00Z", now, "es-ES");
      const rtfCountAfterWarm = rtfSpy.mock.calls.length;
      formatRelative("2026-10-13T11:50:00Z", now, "es-ES");
      expect(rtfSpy.mock.calls.length).toBe(rtfCountAfterWarm);
    } finally {
      dtfSpy.mockRestore();
      nfSpy.mockRestore();
      rtfSpy.mockRestore();
    }
  });

  it("caches isValidTimeZone results and bounds formatter caches cleanly", () => {
    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    try {
      expect(isValidTimeZone("Europe/Vienna")).toBe(true);
      expect(isValidTimeZone("Not/A_Zone_Cache_Test")).toBe(false);
      const countAfterFirst = dtfSpy.mock.calls.length;
      expect(isValidTimeZone("Europe/Vienna")).toBe(true);
      expect(isValidTimeZone("Not/A_Zone_Cache_Test")).toBe(false);
      expect(dtfSpy.mock.calls.length).toBe(countAfterFirst);

      const zones = getTimeZones();
      expect(getTimeZones()).toBe(zones);
      expect(zones).toContain("UTC");
      expect(isKnownTimeZone("UTC")).toBe(true);
      expect(isKnownTimeZone("Mars/Olympus")).toBe(false);

      for (const zone of zones.slice(0, 75)) {
        expect(formatDate("2026-06-15T12:00:00Z", "en-US", zone)).not.toBe("");
      }
      const afterEvictionCount = dtfSpy.mock.calls.length;
      expect(formatDate("2026-06-15T12:00:00Z", "en-US", zones[0])).not.toBe("");
      expect(dtfSpy.mock.calls.length).toBeGreaterThan(afterEvictionCount);
    } finally {
      dtfSpy.mockRestore();
    }
  });

  it("handles ISO strings, Date instances, epoch 0, and invalid dates consistently without Date wrapper drift", () => {
    const iso = "2026-05-01T08:30:00Z";
    const asDate = new Date(iso);
    expect(formatDateTime(iso, "en-US", "UTC")).toBe(formatDateTime(asDate, "en-US", "UTC"));
    expect(formatDate(iso, "en-US", "UTC")).toBe(formatDate(asDate, "en-US", "UTC"));
    expect(formatMonthDay(iso, "en-US", "UTC")).toBe(formatMonthDay(asDate, "en-US", "UTC"));

    const epochIso = "1970-01-01T00:00:00Z";
    expect(formatDateTime(epochIso, "en-US", "UTC")).toBe(
      formatDateTime(new Date(0), "en-US", "UTC"),
    );
    expect(formatDate(epochIso, "en-US", "UTC")).toBe(formatDate(new Date(0), "en-US", "UTC"));

    const now = new Date("2026-05-01T08:35:00Z");
    expect(formatRelative(iso, now, "en-US")).toBe(formatRelative(asDate, now, "en-US"));

    expect(formatDateTime(0 as unknown as Date, "en-US", "UTC")).toBe(
      formatDateTime(new Date(0), "en-US", "UTC"),
    );
    expect(formatDate(-1 as unknown as Date, "en-US", "UTC")).toBe(
      formatDate(new Date(-1), "en-US", "UTC"),
    );
    expect(formatMonthDay(0 as unknown as Date, "en-US", "UTC")).toBe(
      formatMonthDay(new Date(0), "en-US", "UTC"),
    );
    expect(formatRelative(0 as unknown as Date, new Date(0), "en-US")).toBe(
      formatRelative(new Date(0), new Date(0), "en-US"),
    );

    expect(() => formatDateTime("not-a-date", "en-US", "UTC")).toThrow(RangeError);
    expect(() => formatDate("not-a-date", "en-US", "UTC")).toThrow(RangeError);
    expect(() => formatMonthDay("not-a-date", "en-US", "UTC")).toThrow(RangeError);
    expect(() => formatRelative("not-a-date", now, "en-US")).toThrow(RangeError);
  });
});
