import ICU from "i18next-icu";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { z } from "zod";

import {
  chooseLocale,
  createFastICU,
  detectLocale,
  ensureNamespaces,
  ensureZodLocale,
  i18n,
  initI18n,
  loadLocale,
  LOCALE_STORAGE_KEY,
  LOCALES,
  matchLocale,
  NAMESPACES,
  routeNamespacesForPath,
  setLocale,
  setNamespaceLoaderForTest,
  setZodLocaleLoaderForTest,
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

afterEach(() => {
  setNamespaceLoaderForTest(null);
  setZodLocaleLoaderForTest(null);
  window.history.replaceState(null, "", "/");
});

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

  it("registers all namespaces on loadLocale and switches cleanly with zero raw-key fallback", async () => {
    try {
      for (const ns of NAMESPACES) {
        i18n.removeResourceBundle("en-US", ns);
      }
      expect(i18n.hasResourceBundle("en-US", "instances")).toBe(false);

      await loadLocale("en-US");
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

describe("zod messages follow the interface language without blocking boot or locale switch", () => {
  it("defers Zod locale loading on cold boot even when document.readyState is complete until user interaction", async () => {
    const loaderSpy = vi.fn(async () => ({}));
    setZodLocaleLoaderForTest(loaderSpy);

    try {
      expect(document.readyState).toBe("complete");
      await initI18n("zh-CN", ["common"]);
      expect(loaderSpy).not.toHaveBeenCalled();

      document.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      expect(loaderSpy).not.toHaveBeenCalled();

      document.dispatchEvent(new KeyboardEvent("keydown", { key: "a", bubbles: true }));
      await vi.waitFor(() => expect(loaderSpy).toHaveBeenCalledWith("zh-CN"));
    } finally {
      setZodLocaleLoaderForTest(null);
      await Promise.all(LOCALES.map(loadLocale));
      await setLocale("zh-CN", false);
    }
  });

  it("translates rules that have no explicit message once Zod locale is activated", async () => {
    const tooLong = () => z.string().max(2).safeParse("abcd").error?.issues[0]?.message ?? "";
    await setLocale("zh-CN", false);
    await ensureZodLocale("zh-CN");
    await vi.waitFor(() => expect(tooLong()).toMatch(/[\u4e00-\u9fff]/));
    await setLocale("en-US", false);
    await vi.waitFor(() => expect(tooLong()).toMatch(/^Too big/));
    await setLocale("zh-CN", false);
    await vi.waitFor(() => expect(tooLong()).toMatch(/[\u4e00-\u9fff]/));
  });

  it("keeps boot resilient when a secondary route namespace fails and recovers via ensureNamespaces", async () => {
    let failAuth = true;
    setNamespaceLoaderForTest(async (locale, ns) => {
      if (ns === "auth" && failAuth) {
        throw new Error("auth chunk offline");
      }
      return { ok: `${locale}:${ns}` };
    });

    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);
    try {
      await initI18n("zh-CN", ["common", "auth"]);
      expect(i18n.language).toBe("zh-CN");
      expect(i18n.hasResourceBundle("zh-CN", "common")).toBe(true);
      expect(i18n.hasResourceBundle("zh-CN", "auth")).toBe(false);

      await expect(ensureNamespaces(["auth"], "zh-CN")).rejects.toThrow("auth chunk offline");
      failAuth = false;
      await ensureNamespaces(["auth"], "zh-CN");
      expect(i18n.hasResourceBundle("zh-CN", "auth")).toBe(true);
      expect(unhandled).not.toHaveBeenCalled();
    } finally {
      process.off("unhandledRejection", unhandled);
      setNamespaceLoaderForTest(null);
      await initI18n("zh-CN", ["common"]);
      await Promise.all(LOCALES.map(loadLocale));
      await setLocale("zh-CN", false);
    }
  });

  it("does not block initI18n or non-interactive setLocale before user interaction", async () => {
    const loaderSpy = vi.fn(async () => ({}));
    setZodLocaleLoaderForTest(loaderSpy);

    try {
      await initI18n("zh-CN", ["common"]);
      expect(i18n.language).toBe("zh-CN");
      expect(loaderSpy).not.toHaveBeenCalled();

      window.history.replaceState(null, "", "/admin/login");
      const switched = await setLocale("en-US", false);
      expect(switched).toBe(true);
      expect(i18n.language).toBe("en-US");
      expect(loaderSpy).not.toHaveBeenCalled();
    } finally {
      setZodLocaleLoaderForTest(null);
      await Promise.all(LOCALES.map(loadLocale));
      await setLocale("zh-CN", false);
    }
  });

  it("awaits delayed Zod locale on interactive English -> Chinese switch so Chinese validation messages apply immediately", async () => {
    const [enMod, zhMod] = await Promise.all([
      import("zod/v4/locales/en.js"),
      import("zod/v4/locales/zh-CN.js"),
    ]);
    let releaseZh!: (cfg: Record<string, unknown>) => void;
    let zhRequested!: () => void;
    const zhRequestedPromise = new Promise<void>((resolve) => {
      zhRequested = resolve;
    });
    const loaderSpy = vi.fn((locale: "zh-CN" | "en-US") => {
      if (locale === "en-US") return Promise.resolve(enMod.default());
      zhRequested();
      return new Promise<Record<string, unknown>>((resolve) => {
        releaseZh = resolve;
      });
    });
    setZodLocaleLoaderForTest(loaderSpy);

    const tooLong = () => z.string().max(2).safeParse("abcd").error?.issues[0]?.message ?? "";
    try {
      await initI18n("en-US", ["common"]);
      await ensureZodLocale("en-US");
      expect(tooLong()).toMatch(/^Too big/);

      let switchDone = false;
      const switchPromise = chooseLocale("zh-CN").then(() => {
        switchDone = true;
      });
      await zhRequestedPromise;
      await Promise.resolve();
      expect(switchDone).toBe(false);

      releaseZh(zhMod.default());
      await switchPromise;
      expect(i18n.language).toBe("zh-CN");
      expect(tooLong()).toMatch(/[\u4e00-\u9fff]/);
    } finally {
      setZodLocaleLoaderForTest(null);
      await Promise.all(LOCALES.map(loadLocale));
      await setLocale("zh-CN", false);
    }
  });

  it("ignores stale out-of-order Zod locale loads and still switches locale when Zod chunk fails", async () => {
    const [enMod, zhMod] = await Promise.all([
      import("zod/v4/locales/en.js"),
      import("zod/v4/locales/zh-CN.js"),
    ]);
    let releaseSlowEn!: (cfg: Record<string, unknown>) => void;
    let failZh = false;
    setZodLocaleLoaderForTest((locale) => {
      if (locale === "en-US") {
        return new Promise<Record<string, unknown>>((resolve) => {
          releaseSlowEn = resolve;
        });
      }
      if (failZh) return Promise.reject(new Error("zod zh chunk offline"));
      return Promise.resolve(zhMod.default());
    });

    const tooLong = () => z.string().max(2).safeParse("abcd").error?.issues[0]?.message ?? "";
    try {
      await initI18n("en-US", ["common"]);
      document.dispatchEvent(new Event("pointerdown", { bubbles: true }));

      await chooseLocale("zh-CN");
      expect(tooLong()).toMatch(/[\u4e00-\u9fff]/);

      releaseSlowEn(enMod.default());
      await Promise.resolve();
      await Promise.resolve();
      expect(tooLong()).toMatch(/[\u4e00-\u9fff]/);

      setZodLocaleLoaderForTest(null);
      failZh = true;
      setZodLocaleLoaderForTest((locale) => {
        if (locale === "zh-CN" && failZh) {
          return Promise.reject(new Error("zod zh chunk offline"));
        }
        return Promise.resolve(locale === "zh-CN" ? zhMod.default() : enMod.default());
      });
      await initI18n("en-US", ["common"]);
      await chooseLocale("zh-CN");
      expect(i18n.language).toBe("zh-CN");
      failZh = false;
      await ensureZodLocale("zh-CN");
      expect(tooLong()).toMatch(/[\u4e00-\u9fff]/);
    } finally {
      setZodLocaleLoaderForTest(null);
      await Promise.all(LOCALES.map(loadLocale));
      await setLocale("zh-CN", false);
    }
  });
});

describe("namespace-split routing and selective locale switching", () => {
  it("maps auth and dashboard routes to minimal namespaces", () => {
    expect(routeNamespacesForPath("/admin/login")).toEqual(["common", "auth"]);
    expect(routeNamespacesForPath("/admin/sso/verify")).toEqual(["common", "auth"]);
    expect(routeNamespacesForPath("/admin/t/acme")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "dashboard",
    ]);
    expect(routeNamespacesForPath("/admin/t/acme/config/model-gateway")).toContain("modelGateway");
  });

  it("awaits only active route namespaces in applyLocale instead of all historically loaded namespaces", async () => {
    try {
      await loadLocale("zh-CN");
      await i18n.loadNamespaces(["usage", "llmUsage", "modelGateway", "capabilities", "audit"]);
      for (const ns of NAMESPACES) {
        i18n.removeResourceBundle("en-US", ns);
      }

      window.history.replaceState(null, "", "/admin/t/acme/instances");
      await setLocale("en-US", false);

      expect(i18n.hasResourceBundle("en-US", "common")).toBe(true);
      expect(i18n.hasResourceBundle("en-US", "nav")).toBe(true);
      expect(i18n.hasResourceBundle("en-US", "shell")).toBe(true);
      expect(i18n.hasResourceBundle("en-US", "status")).toBe(true);
      expect(i18n.hasResourceBundle("en-US", "instances")).toBe(true);
      expect(i18n.hasResourceBundle("en-US", "machines")).toBe(true);

      expect(i18n.hasResourceBundle("en-US", "usage")).toBe(false);
      expect(i18n.hasResourceBundle("en-US", "llmUsage")).toBe(false);
      expect(i18n.hasResourceBundle("en-US", "modelGateway")).toBe(false);
      expect(i18n.hasResourceBundle("en-US", "capabilities")).toBe(false);
      expect(i18n.hasResourceBundle("en-US", "audit")).toBe(false);

      for (const ns of NAMESPACES) {
        i18n.removeResourceBundle("en-US", ns);
      }
      window.history.replaceState(null, "", "/admin/login");
      await setLocale("en-US", false);
      expect(i18n.hasResourceBundle("en-US", "common")).toBe(true);
      expect(i18n.hasResourceBundle("en-US", "auth")).toBe(true);
      expect(i18n.hasResourceBundle("en-US", "instances")).toBe(false);
      expect(i18n.hasResourceBundle("en-US", "modelGateway")).toBe(false);
    } finally {
      window.history.replaceState(null, "", "/");
      await Promise.all(LOCALES.map(loadLocale));
      await setLocale("zh-CN", false);
    }
  });
});

function collectAllLeafStrings(
  obj: Record<string, unknown>,
  prefix = "",
  out: Array<{ key: string; value: string }> = [],
): Array<{ key: string; value: string }> {
  for (const [k, v] of Object.entries(obj)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (typeof v === "string") {
      out.push({ key, value: v });
    } else if (v && typeof v === "object") {
      collectAllLeafStrings(v as Record<string, unknown>, key, out);
    }
  }
  return out;
}

function buildSampleVars(
  template: string,
  countValue = 3,
  selectValue = "yes",
): Record<string, unknown> {
  const vars: Record<string, unknown> = {};
  const re = /\{([A-Za-z_][A-Za-z0-9_]*)(?:\s*,\s*(plural|select|number))?/g;
  for (const match of template.matchAll(re)) {
    const name = match[1]!;
    const kind = match[2];
    if (kind === "plural" || kind === "number") {
      vars[name] = countValue;
    } else if (kind === "select") {
      vars[name] = selectValue;
    } else if (!(name in vars)) {
      vars[name] =
        /count|num|max|min|total|days|hours|minutes|seconds|size|limit|port|len|page|value/i.test(
          name,
        ) || name === "n"
          ? countValue
          : `sample_${name}`;
    }
  }
  return vars;
}

type TestIcu = ReturnType<typeof createFastICU> & {
  parse: (
    res: string,
    options: Record<string, unknown> | undefined,
    lng: string,
    ns: string,
    key: string,
  ) => string;
  mem: Record<string, unknown>;
};

describe("Native FastICU parser, parity, and cache eviction", () => {
  it("handles plain strings, apostrophe contractions, and simple {var} without AST memoization", () => {
    const icu = createFastICU() as TestIcu;
    expect(icu.parse("OpenGent Admin", undefined, "en-US", "common", "plain")).toBe(
      "OpenGent Admin",
    );
    expect(icu.parse("Can't delete workspace", undefined, "en-US", "common", "apos")).toBe(
      "Can't delete workspace",
    );
    expect(
      icu.parse(
        "Can't delete {name} ({count})",
        { name: "prod", count: 42 },
        "en-US",
        "common",
        "simpleVar",
      ),
    ).toBe("Can't delete prod (42)");
    expect(Object.keys(icu.mem)).toHaveLength(0);

    expect(
      icu.parse(
        "{count, plural, one {# item} other {# items}}",
        { count: 3 },
        "en-US",
        "common",
        "plural",
      ),
    ).toBe("3 items");
    expect(icu.parse("It''s ready", undefined, "en-US", "common", "escaped")).toBe("It's ready");
    expect(Object.keys(icu.mem)).toHaveLength(1);
  });

  it("handles plural exact matches, offset, nested variables, select, number, and escapes", () => {
    const icu = createFastICU() as TestIcu;
    const baseline = new ICU() as unknown as TestIcu;

    const matrix: Array<[string, Record<string, unknown> | undefined, string]> = [
      ["{count, plural, =0 {none} one {# item} other {# items}}", { count: 0 }, "en-US"],
      ["{count, plural, =0 {none} one {# item} other {# items}}", { count: 1 }, "en-US"],
      ["{count, plural, =0 {none} one {# item} other {# items}}", { count: 1234 }, "en-US"],
      ["{count, plural, =0 {无} other {共 # 项}}", { count: 0 }, "zh-CN"],
      ["{count, plural, =0 {无} other {共 # 项}}", { count: 1234 }, "zh-CN"],
      [
        "{count, plural, offset:1 =0 {nobody} =1 {only {who}} one {{who} and # other} other {{who} and # others}}",
        { count: 3, who: "Alice" },
        "en-US",
      ],
      [
        "{count, plural, one {Build {id} has # issue and '#'} other {Build {id} has # issues and '#'}}",
        { count: 1, id: "bld_9" },
        "en-US",
      ],
      ["{stay, select, yes {allowed} no {denied} other {fallback}}", { stay: "yes" }, "en-US"],
      ["{stay, select, yes {allowed} no {denied} other {fallback}}", { stay: "unknown" }, "en-US"],
      ["{count, number} minutes", { count: 12345 }, "en-US"],
      ["{value, number}%", { value: 99.5 }, "zh-CN"],
      ["It''s ready", undefined, "en-US"],
      ["Quote '{x}' literal", { x: "a" }, "en-US"],
      ["Quote '<tag>' literal", {}, "en-US"],
      ["Quote '#' literal", {}, "en-US"],
      ["Single quote end'", {}, "en-US"],
      ["Hello {name}", undefined, "en-US"],
      ["Hello {name}", {}, "en-US"],
      ["Hello {name}", { name: null }, "en-US"],
      ["Hello {name}", { name: undefined }, "en-US"],
      ["Num {n}", { n: 0 }, "en-US"],
      ["Num {n}", { n: -0 }, "en-US"],
      ["Num {n}", { n: 1234567 }, "en-US"],
      ["Num {n}", { n: Number.NaN }, "en-US"],
      ["Stray } close", {}, "en-US"],
      ["Stray } before {name}", { name: "x" }, "en-US"],
      ["Stray after {name} }", { name: "x" }, "en-US"],
      ["Unclosed {name", { name: "x" }, "en-US"],
      ["Spaced { name }", { name: "x" }, "en-US"],
      ["Hello {name}", { name: "world" }, "en_US"],
      ['Use ${secret:secret-name} and {"access_key_id":"AKIA..."}', { secret: "nope" }, "en-US"],
    ];

    for (let i = 0; i < matrix.length; i++) {
      const [res, opts, lng] = matrix[i]!;
      const got = icu.parse(res, opts, lng, "common", `edge_${i}`);
      const want = baseline.parse(res, opts, lng, "common", `edge_${i}`);
      expect(got, `edge case ${i}: ${res}`).toBe(want);
    }

    expect(icu.parse("Proto {toString}", {}, "en-US", "common", "proto")).toBe("Proto {toString}");
    expect(icu.parse("Flag {b}", { b: true }, "en-US", "common", "bool_t")).toBe("Flag true");
    expect(icu.parse("Flag {b}", { b: false }, "en-US", "common", "bool_f")).toBe("Flag false");
  });

  it("achieves 100% output equivalence across every key in en-US and zh-CN against i18next-icu across boundary counts and select branches", () => {
    const fast = createFastICU() as TestIcu;
    const baseline = new ICU() as unknown as TestIcu;
    let totalChecked = 0;
    let icuBranchesChecked = 0;

    for (const locale of LOCALES) {
      for (const ns of NAMESPACES) {
        const bundle = i18n.getResourceBundle(locale, ns) as Record<string, unknown>;
        const entries = collectAllLeafStrings(bundle);
        for (const { key, value } of entries) {
          const isComplex = /\{[^}]+,\s*(?:plural|select|number)/.test(value);
          if (isComplex) {
            for (const count of [0, 1, 2, 1234]) {
              for (const sel of ["yes", "no"]) {
                const vars = buildSampleVars(value, count, sel);
                const got = fast.parse(value, vars, locale, ns, key);
                const want = baseline.parse(value, vars, locale, ns, key);
                expect(got, `${locale}:${ns}:${key} count=${count} sel=${sel}`).toBe(want);
                icuBranchesChecked++;
              }
            }
          } else {
            const vars = buildSampleVars(value);
            const got = fast.parse(value, vars, locale, ns, key);
            const want = baseline.parse(value, vars, locale, ns, key);
            expect(got, `${locale}:${ns}:${key}`).toBe(want);
          }
          totalChecked++;
        }
      }
    }

    expect(totalChecked).toBeGreaterThan(15_000);
    expect(icuBranchesChecked).toBeGreaterThan(800);
    const fastCachedCount = Object.values(fast.mem).reduce<number>((acc, nsMap) => {
      if (!nsMap || typeof nsMap !== "object") return acc;
      return (
        acc +
        Object.values(nsMap as Record<string, Record<string, unknown>>).reduce<number>(
          (nsAcc, keys) => nsAcc + Object.keys(keys).length,
          0,
        )
      );
    }, 0);
    expect(fastCachedCount).toBeLessThan(200);
  });

  it("evicts cached ICU ASTs on languageChanged", () => {
    const icu = createFastICU() as TestIcu;
    const listeners = new Map<string, Array<() => void>>();
    const fakeI18n = {
      options: {},
      on(event: string, fn: () => void) {
        const arr = listeners.get(event) ?? [];
        arr.push(fn);
        listeners.set(event, arr);
      },
      store: { on() {} },
    };
    icu.init(fakeI18n as never);

    expect(
      icu.parse(
        "{count, plural, one {# item} other {# items}}",
        { count: 2 },
        "en-US",
        "common",
        "items",
      ),
    ).toBe("2 items");
    expect(Object.keys(icu.mem)).toHaveLength(1);

    for (const fn of listeners.get("languageChanged") ?? []) fn();
    expect(Object.keys(icu.mem)).toHaveLength(0);
  });
});
