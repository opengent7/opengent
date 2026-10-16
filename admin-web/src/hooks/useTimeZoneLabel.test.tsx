import { renderHook } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";

import { useTimeZoneLabel } from "~/hooks/useTimeZoneLabel";
import { i18n } from "~/i18n";
import { describeTimeZone } from "~/lib/timezones";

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
    // ICU 插值在 jsdom 测试环境中不生效，这里只核对传给文案的参数。
    expect(result.current("Asia/Tokyo")).toBe(
      i18n.t("common:timeZone.label", { zone: "Asia/Tokyo", name, offset }),
    );
  });

  it("falls back to the raw value for unknown zones", () => {
    const { result } = renderHook(() => useTimeZoneLabel());
    expect(result.current("Mars/Olympus")).toBe("Mars/Olympus");
  });
});
