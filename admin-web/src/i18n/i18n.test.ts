import { describe, expect, it } from "vite-plus/test";

import { z } from "zod";

import { detectLocale, LOCALE_STORAGE_KEY, matchLocale, setLocale } from "~/i18n";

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

describe("zod messages follow the interface language", () => {
  it("translates rules that have no explicit message", async () => {
    const tooLong = () => z.string().max(2).safeParse("abcd").error?.issues[0]?.message ?? "";
    await setLocale("zh-CN", false);
    expect(tooLong()).toMatch(/[\u4e00-\u9fff]/);
    await setLocale("en-US", false);
    expect(tooLong()).toMatch(/^Too big/);
    await setLocale("zh-CN", false);
  });
});
