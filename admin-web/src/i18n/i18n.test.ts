import { describe, expect, it } from "vite-plus/test";
import { z } from "zod";

import {
  bootNamespacesForPath,
  createFastICU,
  detectLocale,
  i18n,
  loadLocale,
  LOCALE_STORAGE_KEY,
  LOCALES,
  matchLocale,
  NAMESPACES,
  routeNamespacesForPath,
  setLocale,
} from "~/i18n";

const LOCALE_JSON_FILES = Object.keys(import.meta.glob("./locales/*/*.json"));

function firstLeafKey(obj: Record<string, unknown>, prefix = ""): string | undefined {
  for (const [k, v] of Object.entries(obj)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (typeof v === "string") return key;
    if (v && typeof v === "object") {
      const nested = firstLeafKey(v as Record<string, unknown>, key);
      if (nested) return nested;
    }
  }
  return undefined;
}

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

describe("single-chunk locale bundles", () => {
  it("includes every JSON namespace file in both locale bundles", () => {
    for (const locale of LOCALES) {
      const prefix = `./locales/${locale}/`;
      const diskNamespaces = LOCALE_JSON_FILES.filter((p) => p.startsWith(prefix))
        .map((p) => p.slice(prefix.length, -".json".length))
        .sort();
      expect([...NAMESPACES].sort()).toEqual(diskNamespaces);
      for (const ns of diskNamespaces) {
        expect(i18n.hasResourceBundle(locale, ns)).toBe(true);
      }
    }
  });

  it("registers all namespaces immediately on locale load and switch with zero raw-key fallback", async () => {
    try {
      for (const ns of NAMESPACES) {
        i18n.removeResourceBundle("en-US", ns);
      }
      expect(i18n.hasResourceBundle("en-US", "instances")).toBe(false);

      await setLocale("en-US", false);
      for (const ns of NAMESPACES) {
        expect(i18n.hasResourceBundle("en-US", ns)).toBe(true);
        expect(i18n.hasLoadedNamespace(ns)).toBe(true);
        const bundle = i18n.getResourceBundle("en-US", ns) as Record<string, unknown>;
        const key = firstLeafKey(bundle);
        expect(key).toBeTruthy();
        const translated = i18n.t(`${ns}:${key}` as never);
        expect(translated).not.toBe(`${ns}:${key}`);
        expect(translated).not.toBe(key);
      }

      for (const ns of NAMESPACES) {
        i18n.removeResourceBundle("zh-CN", ns);
      }
      await loadLocale("zh-CN");
      await setLocale("zh-CN", false);
      for (const ns of NAMESPACES) {
        expect(i18n.hasResourceBundle("zh-CN", ns)).toBe(true);
        expect(i18n.hasLoadedNamespace(ns)).toBe(true);
        const bundle = i18n.getResourceBundle("zh-CN", ns) as Record<string, unknown>;
        const key = firstLeafKey(bundle);
        expect(key).toBeTruthy();
        const translated = i18n.t(`${ns}:${key}` as never);
        expect(translated).not.toBe(`${ns}:${key}`);
        expect(translated).not.toBe(key);
      }
    } finally {
      await Promise.all(LOCALES.map(loadLocale));
      await setLocale("zh-CN", false);
    }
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

describe("namespace-split routing and selective locale switching", () => {
  it("maps auth and dashboard routes to minimal boot namespaces", () => {
    expect(bootNamespacesForPath("/admin/login")).toEqual(["common", "auth"]);
    expect(bootNamespacesForPath("/admin/sso/verify")).toEqual(["common", "auth"]);
    expect(bootNamespacesForPath("/admin/t/acme")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "dashboard",
    ]);
    expect(routeNamespacesForPath("/admin/t/acme")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "dashboard",
      "audit",
      "instances",
    ]);
    expect(routeNamespacesForPath("/admin/t/acme/config/model-gateway")).toContain("modelGateway");
  });

  it("only fetches currently loaded namespaces when switching locales", async () => {
    try {
      for (const ns of NAMESPACES) {
        if (ns !== "common" && ns !== "auth") {
          i18n.removeResourceBundle("zh-CN", ns);
        }
        i18n.removeResourceBundle("en-US", ns);
      }
      await setLocale("en-US", false);
      expect(i18n.hasResourceBundle("en-US", "common")).toBe(true);
      expect(i18n.hasResourceBundle("en-US", "auth")).toBe(true);
      expect(i18n.hasResourceBundle("en-US", "modelGateway")).toBe(false);
    } finally {
      await Promise.all(LOCALES.map(loadLocale));
      await setLocale("zh-CN", false);
    }
  });
});

describe("FastICU plain-string fast path", () => {
  it("returns plain strings directly and delegates ICU placeholders/quotes to IntlMessageFormat", () => {
    const icu = createFastICU() as ReturnType<typeof createFastICU> & {
      parse: (
        res: string,
        options: Record<string, unknown> | undefined,
        lng: string,
        ns: string,
        key: string,
      ) => string;
      mem: Record<string, unknown>;
    };
    expect(icu.parse("OpenGent Admin", undefined, "en-US", "common", "plain")).toBe(
      "OpenGent Admin",
    );
    expect(Object.keys(icu.mem)).toHaveLength(0);
    expect(
      icu.parse(
        "{count, plural, one {# item} other {# items}}",
        { count: 3 },
        "en-US",
        "common",
        "n",
      ),
    ).toBe("3 items");
    expect(icu.parse("It''s ready", undefined, "en-US", "common", "q")).toBe("It's ready");
  });
});
