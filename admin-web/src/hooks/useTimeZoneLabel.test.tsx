import { act, renderHook } from "@testing-library/react";
import * as reactI18next from "react-i18next";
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

  it("caps synchronous formatting on search-aware cold open and keystroke 1, then warms localized and offset matches in idle chunks", async () => {
    vi.useFakeTimers();
    const prevLang = i18n.language;
    const origRic = window.requestIdleCallback;
    const origCic = window.cancelIdleCallback;
    const queuedCallbacks = new Map<number, () => void>();
    let nextId = 1;
    window.requestIdleCallback = ((cb: IdleRequestCallback) => {
      const id = nextId++;
      queuedCallbacks.set(id, () =>
        cb({
          didTimeout: false,
          timeRemaining: () => 50,
        }),
      );
      return id;
    }) as typeof window.requestIdleCallback;
    window.cancelIdleCallback = ((id: number) => {
      queuedCallbacks.delete(id);
    }) as typeof window.cancelIdleCallback;

    const flushOneIdleChunk = () => {
      const first = queuedCallbacks.entries().next().value;
      if (!first) return false;
      const [id, fn] = first;
      queuedCallbacks.delete(id);
      fn();
      return true;
    };

    const flushAllIdleChunks = () => {
      let steps = 0;
      while (queuedCallbacks.size > 0 && steps < 100) {
        flushOneIdleChunk();
        steps += 1;
      }
    };

    const freshZones = [
      "Africa/Abidjan",
      "Africa/Accra",
      "Africa/Algiers",
      "Africa/Bissau",
      "Africa/Cairo",
      "Africa/Casablanca",
      "Africa/Ceuta",
      "Africa/El_Aaiun",
      "Africa/Johannesburg",
      "Africa/Juba",
      "Africa/Khartoum",
      "Africa/Lagos",
      "Africa/Maputo",
      "Africa/Monrovia",
      "Africa/Ndjamena",
      "Africa/Sao_Tome",
      "Africa/Tripoli",
      "Africa/Tunis",
      "Africa/Windhoek",
      "America/Adak",
      "America/Anchorage",
      "America/Araguaina",
      "America/Los_Angeles",
      "Asia/Shanghai",
      "Asia/Tokyo",
      "Europe/Berlin",
      "Pacific/Auckland",
      "US/Eastern",
    ];

    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    try {
      await act(async () => {
        await i18n.changeLanguage("en-US");
      });
      dtfSpy.mockClear();

      const { result, rerender, unmount } = renderHook(
        ({
          enabled,
          search,
          eagerLimit,
          selectedValue,
        }: {
          enabled: boolean;
          search: string;
          eagerLimit?: number;
          selectedValue?: string;
        }) =>
          useTimeZoneOptions(freshZones, {
            enabled,
            search,
            eagerLimit,
            selectedValue,
          }),
        {
          initialProps: {
            enabled: false,
            search: "",
            eagerLimit: 4,
            selectedValue: "US/Eastern",
          },
        },
      );

      expect(result.current).toEqual([]);
      expect(dtfSpy).not.toHaveBeenCalled();
      expect(queuedCallbacks.size).toBe(0);

      rerender({ enabled: true, search: "", eagerLimit: 4, selectedValue: "US/Eastern" });
      expect(result.current).toHaveLength(freshZones.length);
      expect(dtfSpy.mock.calls.length).toBeLessThanOrEqual(10);
      expect(result.current[0]?.label).toMatch(/GMT/);
      expect(result.current[27]?.label).toContain("US/Eastern");
      expect(result.current[10]).toEqual({ value: "Africa/Khartoum", label: "Africa/Khartoum" });
      expect(queuedCallbacks.size).toBe(1);

      const asciiCases = [
        { query: "a", expectZone: "Africa/Abidjan", maxNewDtf: 8 },
        { query: "tok", expectZone: "Asia/Tokyo", maxNewDtf: 4 },
        { query: "shanghai", expectZone: "Asia/Shanghai", maxNewDtf: 4 },
        { query: "us/eastern", expectZone: "US/Eastern", maxNewDtf: 4 },
      ] as const;

      for (const tc of asciiCases) {
        dtfSpy.mockClear();
        rerender({ enabled: true, search: tc.query, eagerLimit: 4, selectedValue: "US/Eastern" });
        expect(dtfSpy.mock.calls.length).toBeLessThanOrEqual(tc.maxNewDtf);
        const found = result.current.find((o) => o.value === tc.expectZone);
        expect(found).toBeDefined();
        expect(found?.label).toMatch(/GMT/);
      }

      const baselineMatches = (zones: readonly string[], query: string) => {
        const needle = query.trim().toLowerCase();
        const baselineHook = renderHook(() => useTimeZoneOptions(zones));
        const expected = baselineHook.result.current.filter(
          (o) => o.label.toLowerCase().includes(needle) || o.value.toLowerCase().includes(needle),
        );
        baselineHook.unmount();
        return expected;
      };

      rerender({ enabled: true, search: "Pacific", eagerLimit: 4, selectedValue: "US/Eastern" });
      expect(result.current.some((o) => o.value === "Pacific/Auckland")).toBe(true);
      expect(result.current.some((o) => o.value === "America/Los_Angeles")).toBe(false);
      act(() => {
        flushAllIdleChunks();
      });
      expect(result.current.some((o) => o.value === "America/Los_Angeles")).toBe(true);
      expect(result.current).toEqual(baselineMatches(freshZones, "Pacific"));

      rerender({ enabled: true, search: "GMT+8", eagerLimit: 4, selectedValue: "US/Eastern" });
      expect(result.current).toEqual(baselineMatches(freshZones, "GMT+8"));

      rerender({ enabled: true, search: "", eagerLimit: 4, selectedValue: "US/Eastern" });
      expect(result.current).toHaveLength(freshZones.length);

      const offsetWarmupZones = [
        "Europe/Dublin",
        "Europe/Lisbon",
        "Europe/Madrid",
        "Europe/Paris",
        "Asia/Hong_Kong",
        "Asia/Singapore",
        "Asia/Taipei",
      ];
      const offsetHook = renderHook(() =>
        useTimeZoneOptions(offsetWarmupZones, { enabled: true, search: "GMT+8", eagerLimit: 2 }),
      );
      expect(offsetHook.result.current).toEqual([]);
      act(() => {
        flushAllIdleChunks();
      });
      expect(offsetHook.result.current.map((o) => o.value)).toEqual([
        "Asia/Hong_Kong",
        "Asia/Singapore",
        "Asia/Taipei",
      ]);
      expect(offsetHook.result.current).toEqual(baselineMatches(offsetWarmupZones, "GMT+8"));
      offsetHook.unmount();

      dtfSpy.mockClear();
      await act(async () => {
        await i18n.changeLanguage("zh-CN");
      });
      expect(dtfSpy.mock.calls.length).toBeLessThanOrEqual(8);
      expect(queuedCallbacks.size).toBe(1);

      dtfSpy.mockClear();
      rerender({ enabled: true, search: "中国", eagerLimit: 4, selectedValue: "US/Eastern" });
      expect(dtfSpy.mock.calls.length).toBeLessThanOrEqual(8);
      expect(result.current).toEqual([]);
      act(() => {
        flushAllIdleChunks();
      });
      expect(result.current.map((o) => o.value)).toEqual(["Asia/Shanghai"]);
      expect(result.current).toEqual(baselineMatches(freshZones, "中国"));

      rerender({ enabled: true, search: "日本", eagerLimit: 4, selectedValue: "US/Eastern" });
      expect(result.current.map((o) => o.value)).toEqual(["Asia/Tokyo"]);
      expect(result.current).toEqual(baselineMatches(freshZones, "日本"));

      rerender({ enabled: false, search: "", eagerLimit: 4, selectedValue: "US/Eastern" });
      expect(result.current).toEqual([]);
      expect(queuedCallbacks.size).toBe(0);

      const secondZones = [
        "Antarctica/Casey",
        "Antarctica/Davis",
        "Antarctica/Macquarie",
        "Antarctica/Mawson",
        "Antarctica/Palmer",
        "Antarctica/Rothera",
        "Antarctica/Troll",
        "Antarctica/Vostok",
        "Arctic/Longyearbyen",
        "Asia/Almaty",
        "Asia/Amman",
        "Asia/Anadyr",
        "Asia/Aqtau",
        "Asia/Aqtobe",
        "Asia/Ashgabat",
        "Asia/Atyrau",
        "Asia/Baghdad",
        "Asia/Baku",
        "Asia/Bangkok",
        "Asia/Barnaul",
      ];
      const secondHook = renderHook(() =>
        useTimeZoneOptions(secondZones, { enabled: true, search: "", eagerLimit: 2 }),
      );
      expect(queuedCallbacks.size).toBe(1);
      dtfSpy.mockClear();
      secondHook.unmount();
      expect(queuedCallbacks.size).toBe(0);
      act(() => {
        flushAllIdleChunks();
      });
      expect(dtfSpy).not.toHaveBeenCalled();

      unmount();
    } finally {
      window.requestIdleCallback = origRic;
      window.cancelIdleCallback = origCic;
      dtfSpy.mockRestore();
      vi.useRealTimers();
      await act(async () => {
        await i18n.changeLanguage(prevLang);
      });
    }
  });

  it("warms localized zh-CN match for 日本 from a cold module cache to match full-cache baseline", async () => {
    const prevLang = i18n.language;
    const origRic = window.requestIdleCallback;
    const origCic = window.cancelIdleCallback;
    const queuedCallbacks = new Map<number, () => void>();
    let nextId = 1;
    window.requestIdleCallback = ((cb: IdleRequestCallback) => {
      const id = nextId++;
      queuedCallbacks.set(id, () =>
        cb({
          didTimeout: false,
          timeRemaining: () => 50,
        }),
      );
      return id;
    }) as typeof window.requestIdleCallback;
    window.cancelIdleCallback = ((id: number) => {
      queuedCallbacks.delete(id);
    }) as typeof window.cancelIdleCallback;

    const flushAllIdleChunks = () => {
      let steps = 0;
      while (queuedCallbacks.size > 0 && steps < 50) {
        const first = queuedCallbacks.entries().next().value;
        if (!first) break;
        const [id, fn] = first;
        queuedCallbacks.delete(id);
        fn();
        steps += 1;
      }
    };

    const dtfSpy = vi.spyOn(Intl, "DateTimeFormat");
    try {
      await act(async () => {
        await i18n.changeLanguage("zh-CN");
      });
      vi.resetModules();
      vi.doMock("react-i18next", () => reactI18next);
      const { useTimeZoneOptions: coldUseTimeZoneOptions } =
        await import("~/hooks/useTimeZoneLabel");

      const coldZones = [
        "Europe/Dublin",
        "Europe/Lisbon",
        "Europe/Madrid",
        "Europe/Paris",
        "Asia/Shanghai",
        "Asia/Tokyo",
      ];

      dtfSpy.mockClear();
      const { result, unmount } = renderHook(() =>
        coldUseTimeZoneOptions(coldZones, { enabled: true, search: "日本", eagerLimit: 2 }),
      );
      expect(result.current).toEqual([]);
      expect(dtfSpy).not.toHaveBeenCalled();
      expect(queuedCallbacks.size).toBe(1);

      act(() => {
        flushAllIdleChunks();
      });

      const baselineHook = renderHook(() => coldUseTimeZoneOptions(coldZones));
      const expected = baselineHook.result.current.filter(
        (o) => o.label.toLowerCase().includes("日本") || o.value.toLowerCase().includes("日本"),
      );
      baselineHook.unmount();

      expect(result.current.map((o) => o.value)).toEqual(["Asia/Tokyo"]);
      expect(result.current).toEqual(expected);
      unmount();
    } finally {
      vi.doUnmock("react-i18next");
      vi.resetModules();
      window.requestIdleCallback = origRic;
      window.cancelIdleCallback = origCic;
      dtfSpy.mockRestore();
      await act(async () => {
        await i18n.changeLanguage(prevLang);
      });
    }
  });
});
