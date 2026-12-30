import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { describeTimeZone, getTimeZones, isKnownTimeZone, isValidTimeZone } from "~/lib/timezones";

afterEach(() => {
  vi.restoreAllMocks();
});

describe("timezones", () => {
  it("fast-paths known IANA time zones in isValidTimeZone without constructing Intl.DateTimeFormat", () => {
    const zones = getTimeZones();
    expect(zones.length).toBeGreaterThan(100);
    expect(isKnownTimeZone("UTC")).toBe(true);
    expect(isKnownTimeZone("Asia/Shanghai")).toBe(true);

    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    expect(isValidTimeZone("UTC")).toBe(true);
    expect(isValidTimeZone("Asia/Shanghai")).toBe(true);
    expect(isValidTimeZone("America/New_York")).toBe(true);
    expect(isValidTimeZone("")).toBe(false);
    expect(isValidTimeZone(undefined)).toBe(false);
    expect(dtfSpy).not.toHaveBeenCalled();
  });

  it("validates non-canonical aliases and invalid zones via Intl.DateTimeFormat and caches the result", () => {
    expect(isKnownTimeZone("Etc/GMT+5")).toBe(false);
    expect(isKnownTimeZone("Mars/Olympus")).toBe(false);

    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    expect(isValidTimeZone("Etc/GMT+5")).toBe(true);
    expect(isValidTimeZone("US/Eastern")).toBe(true);
    expect(isValidTimeZone("Mars/Olympus")).toBe(false);
    const callsAfterCold = dtfSpy.mock.calls.length;
    expect(callsAfterCold).toBeGreaterThanOrEqual(2);

    expect(isValidTimeZone("Etc/GMT+5")).toBe(true);
    expect(isValidTimeZone("US/Eastern")).toBe(true);
    expect(isValidTimeZone("Mars/Olympus")).toBe(false);
    expect(dtfSpy.mock.calls.length).toBe(callsAfterCold);
  });

  it("reuses shortOffset cache between en-US and zh-CN while keeping exact parity for non-GMT locales", () => {
    const zone = "Pacific/Chatham";
    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");

    const enDesc = describeTimeZone(zone, "en-US");
    expect(enDesc.offset).toMatch(/^GMT/);
    const callsAfterEn = dtfSpy.mock.calls.length;
    expect(callsAfterEn).toBe(2);

    const zhDesc = describeTimeZone(zone, "zh-CN");
    expect(zhDesc.offset).toBe(enDesc.offset);
    expect(zhDesc.name).not.toBe("");
    expect(dtfSpy.mock.calls.length).toBe(callsAfterEn + 1);

    const frDesc = describeTimeZone("Asia/Tokyo", "fr-FR");
    const expectedFrOffset =
      new Intl.DateTimeFormat("fr-FR", {
        timeZone: "Asia/Tokyo",
        timeZoneName: "shortOffset",
      })
        .formatToParts(Date.now())
        .find((p) => p.type === "timeZoneName")?.value ?? "";
    expect(frDesc.offset).toBe(expectedFrOffset);
  });

  it("maintains identical shortOffset formatting between en-US and zh-CN across all known zones", () => {
    const now = Date.now();
    const diffs: string[] = [];
    for (const zone of getTimeZones()) {
      const en =
        new Intl.DateTimeFormat("en-US", { timeZone: zone, timeZoneName: "shortOffset" })
          .formatToParts(now)
          .find((p) => p.type === "timeZoneName")?.value ?? "";
      const zh =
        new Intl.DateTimeFormat("zh-CN", { timeZone: zone, timeZoneName: "shortOffset" })
          .formatToParts(now)
          .find((p) => p.type === "timeZoneName")?.value ?? "";
      if (en !== zh) diffs.push(`${zone}: ${en} vs ${zh}`);
    }
    expect(diffs).toEqual([]);
  });
});
