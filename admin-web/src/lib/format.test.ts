import { describe, expect, it } from "vite-plus/test";

import { formatRelative, initials } from "~/lib/format";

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
