import { describe, expect, it } from "vite-plus/test";

import { detectLocale, LOCALE_STORAGE_KEY, matchLocale } from "~/i18n";

describe("matchLocale", () => {
  it.each([
    ["zh-CN", "zh-CN"],
    ["en-US", "en-US"],
    ["en", "en-US"],
    ["en-GB", "en-US"],
    ["zh-TW", "zh-CN"],
    ["fr-FR", undefined],
    [undefined, undefined],
  ])("%s", (lang, want) => {
    expect(matchLocale(lang)).toBe(want);
  });
});

describe("detectLocale", () => {
  it("prefers the user setting, then the tenant default, then the browser", () => {
    expect(detectLocale({ user: "en-US", tenant: "zh-CN" })).toBe("en-US");
    expect(detectLocale({ tenant: "en-US" })).toBe("en-US");
    localStorage.setItem(LOCALE_STORAGE_KEY, "en-US");
    expect(detectLocale({ tenant: "zh-CN" })).toBe("en-US");
  });

  it("falls back to zh-CN", () => {
    Object.defineProperty(navigator, "language", { value: "fr-FR", configurable: true });
    expect(detectLocale()).toBe("zh-CN");
  });
});
