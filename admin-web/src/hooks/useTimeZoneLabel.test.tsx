import { act, renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vite-plus/test";

import { useTimeZoneLabel, useTimeZoneOptions } from "~/hooks/useTimeZoneLabel";
import { i18n } from "~/i18n";
import { describeTimeZone, getTimeZonesWithExtra } from "~/lib/timezones";

describe("time zone labels", () => {
  it("describes a zone in the requested language", () => {
    expect(describeTimeZone("Asia/Tokyo", "en-US")).toEqual({
      name: "Japan Standard Time",
      offset: "GMT+9",
    });
    expect(describeTimeZone("Asia/Tokyo", "zh-CN").offset).toBe("GMT+9");
  });

  it("keeps the IANA ID and adds the localized name", () => {
    const { result } = renderHook(() => useTimeZoneLabel());
    const { name, offset } = describeTimeZone("Asia/Tokyo", "zh-CN");
    expect(name).not.toBe("");
    expect(result.current("Asia/Tokyo")).toBe(
      i18n.t("common:timeZone.label", { zone: "Asia/Tokyo", name, offset }),
    );
  });

  it("falls back to the raw value for unknown zones", () => {
    const { result } = renderHook(() => useTimeZoneLabel());
    expect(result.current("Mars/Olympus")).toBe("Mars/Olympus");
  });

  it("skips formatting when disabled and caches options per (zones, locale)", async () => {
    const zones = ["Africa/Nairobi", "America/Chicago"];
    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    const prevLang = i18n.language;
    try {
      const disabled = renderHook(() => useTimeZoneOptions(zones, { enabled: false }));
      expect(disabled.result.current).toEqual([]);
      expect(dtfSpy).not.toHaveBeenCalled();

      const { result, rerender } = renderHook(() => useTimeZoneOptions(zones));
      const first = result.current;
      expect(first).toHaveLength(2);
      const callsAfterFirst = dtfSpy.mock.calls.length;
      rerender();
      expect(result.current).toBe(first);
      expect(dtfSpy.mock.calls.length).toBe(callsAfterFirst);

      const nextLang = prevLang === "en-US" ? "zh-CN" : "en-US";
      await act(async () => {
        await i18n.changeLanguage(nextLang);
      });
      const switched = result.current;
      expect(switched).not.toBe(first);
      expect(switched[0]?.value).toBe("Africa/Nairobi");
    } finally {
      dtfSpy.mockRestore();
      await act(async () => {
        await i18n.changeLanguage(prevLang);
      });
    }
  });

  it("caches alias zone lists stably and defers non-visible Intl formatting on cold open until full search", () => {
    const alias1 = getTimeZonesWithExtra("US/Eastern");
    const alias2 = getTimeZonesWithExtra("US/Eastern");
    expect(alias1).toBe(alias2);
    expect(alias1[0]).toBe("US/Eastern");

    const sampleZones = [
      "Atlantic/Azores",
      "Atlantic/Bermuda",
      "Atlantic/Canary",
      "Atlantic/Cape_Verde",
      "Atlantic/Faroe",
      "Atlantic/Madeira",
      "Atlantic/Reykjavik",
      "Atlantic/South_Georgia",
      "Atlantic/Stanley",
      "Indian/Maldives",
    ];
    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    try {
      const { result, rerender } = renderHook(
        ({
          eagerLimit,
          selectedValue,
        }: {
          eagerLimit: number | undefined;
          selectedValue?: string;
        }) => useTimeZoneOptions(sampleZones, { enabled: true, eagerLimit, selectedValue }),
        {
          initialProps: {
            eagerLimit: 3 as number | undefined,
            selectedValue: "Indian/Maldives",
          },
        },
      );

      expect(result.current).toHaveLength(sampleZones.length);
      expect(dtfSpy.mock.calls.length).toBeLessThanOrEqual(8);
      expect(result.current[0]?.label).toContain("Atlantic/Azores");
      expect(result.current[9]?.label).toContain("GMT+5");
      expect(result.current[5]).toEqual({ value: "Atlantic/Madeira", label: "Atlantic/Madeira" });

      const lazyFirst = result.current;
      const callsAfterLazy = dtfSpy.mock.calls.length;
      rerender({ eagerLimit: 3, selectedValue: "Indian/Maldives" });
      expect(result.current).toBe(lazyFirst);
      expect(dtfSpy.mock.calls.length).toBe(callsAfterLazy);

      rerender({ eagerLimit: undefined, selectedValue: "Indian/Maldives" });
      const hydrated = result.current;
      expect(hydrated[5]?.label).toContain("GMT");
      const callsAfterHydrate = dtfSpy.mock.calls.length;
      expect(callsAfterHydrate).toBeGreaterThan(callsAfterLazy);

      rerender({ eagerLimit: 3, selectedValue: "Indian/Maldives" });
      expect(result.current).toBe(hydrated);
      expect(dtfSpy.mock.calls.length).toBe(callsAfterHydrate);
    } finally {
      dtfSpy.mockRestore();
    }
  });
});
