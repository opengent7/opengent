import { describe, expect, it } from "vite-plus/test";

import { applyBrand, brandColors, contrast, parseHex } from "~/theme/brand";

describe("contrast", () => {
  it("matches the WCAG reference values", () => {
    expect(contrast([0, 0, 0], [255, 255, 255])).toBeCloseTo(21, 5);
    expect(contrast([255, 255, 255], [255, 255, 255])).toBeCloseTo(1, 5);
    // #767676 是白底上刚好达到 4.5:1 的灰色。
    expect(contrast(parseHex("#767676")!, [255, 255, 255])).toBeGreaterThanOrEqual(4.5);
  });
});

describe("brandColors", () => {
  it.each([
    // 深蓝：浅色背景下可用、白字；深色背景下对比度不足，回退。
    ["#1d4ed8", false, { primary: "#1d4ed8", foreground: "#ffffff" }],
    ["#1e1b4b", true, null],
    // 浅黄：浅色背景下对比度不足；深色背景下可用、黑字。
    ["#fde047", false, null],
    ["#fde047", true, { primary: "#fde047", foreground: "#000000" }],
    // 中等对比度的颜色两种模式都可用。
    ["#7C3AED", false, { primary: "#7c3aed", foreground: "#ffffff" }],
    ["#7C3AED", true, { primary: "#7c3aed", foreground: "#ffffff" }],
    // 格式不合法或未设置。
    ["#fff", false, null],
    ["red", false, null],
    [undefined, false, null],
  ] as const)("%s dark=%s", (hex, dark, want) => {
    expect(brandColors(hex, dark)).toEqual(want);
  });
});

describe("applyBrand", () => {
  it("sets and clears the inline overrides", () => {
    const root = document.createElement("html");
    applyBrand(root, { primary: "#7c3aed", foreground: "#ffffff" });
    expect(root.style.getPropertyValue("--primary")).toBe("#7c3aed");
    expect(root.style.getPropertyValue("--ring")).toBe("#7c3aed");
    applyBrand(root, null);
    expect(root.style.getPropertyValue("--primary")).toBe("");
  });
});
