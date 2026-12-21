import { describe, expect, it } from "vite-plus/test";

import { applyBrand, brandColors, contrast, parseHex } from "~/theme/brand";

describe("contrast", () => {
  it("matches the WCAG reference values", () => {
    expect(contrast([0, 0, 0], [255, 255, 255])).toBeCloseTo(21, 5);
    expect(contrast([255, 255, 255], [255, 255, 255])).toBeCloseTo(1, 5);
    expect(contrast(parseHex("#767676")!, [255, 255, 255])).toBeGreaterThanOrEqual(4.5);
  });
});

describe("brandColors", () => {
  it.each([
    ["#1d4ed8", false, { primary: "#1d4ed8", foreground: "#ffffff" }],
    ["#1e1b4b", true, null],
    ["#fde047", false, null],
    ["#fde047", true, { primary: "#fde047", foreground: "#000000" }],
    ["#7C3AED", false, { primary: "#7c3aed", foreground: "#ffffff" }],
    ["#7C3AED", true, { primary: "#7c3aed", foreground: "#ffffff" }],
    ["#fff", false, null],
    ["red", false, null],
    [undefined, false, null],
  ] as const)("%s dark=%s", (hex, dark, want) => {
    expect(brandColors(hex, dark)).toEqual(want);
  });
});

describe("applyBrand", () => {
  it("sets and clears both purpose tokens and compatibility aliases", () => {
    const root = document.createElement("html");
    applyBrand(root, { primary: "#7c3aed", foreground: "#ffffff" });
    expect(root.style.getPropertyValue("--action-primary")).toBe("#7c3aed");
    expect(root.style.getPropertyValue("--text-on-action")).toBe("#ffffff");
    expect(root.style.getPropertyValue("--border-focus")).toBe("#7c3aed");
    expect(root.style.getPropertyValue("--primary")).toBe("#7c3aed");
    expect(root.style.getPropertyValue("--ring")).toBe("#7c3aed");
    applyBrand(root, null);
    expect(root.style.getPropertyValue("--action-primary")).toBe("");
    expect(root.style.getPropertyValue("--text-on-action")).toBe("");
    expect(root.style.getPropertyValue("--primary")).toBe("");
  });
});
