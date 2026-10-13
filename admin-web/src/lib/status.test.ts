import { describe, expect, it } from "vite-plus/test";

import { STATUS_STYLES, statusStyle } from "~/lib/status";
import zh from "~/i18n/locales/zh-CN/status.json";

describe("status styles", () => {
  it("falls back to neutral for unknown statuses", () => {
    expect(statusStyle("instance", "exploded").tone).toBe("neutral");
  });

  it("has a label for every registered status", () => {
    for (const [kind, statuses] of Object.entries(STATUS_STYLES)) {
      for (const status of Object.keys(statuses)) {
        expect(
          (zh as Record<string, Record<string, string>>)[kind]?.[status],
          `${kind}.${status}`,
        ).toBeTruthy();
      }
    }
  });
});
