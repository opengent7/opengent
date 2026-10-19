import { describe, expect, it } from "vite-plus/test";

import { downloadFilename } from "~/features/usage/download";

describe("CSV download filename", () => {
  it.each([
    [null, "fallback.csv"],
    ['attachment; filename="report.csv"', "report.csv"],
    ["attachment; filename=report.csv", "report.csv"],
    ["attachment; filename=report.csv; filename*=UTF-8''%E7%94%A8%E9%87%8F.csv", "用量.csv"],
    ["attachment; filename=report.csv; filename*=UTF-8''%ZZ", "report.csv"],
    ['attachment; filename="../report.csv"', "report.csv"],
  ])("reads %s", (header, expected) => {
    expect(downloadFilename(header, "fallback.csv")).toBe(expected);
  });
});
