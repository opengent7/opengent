import ICU from "i18next-icu";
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

function buildSampleVars(template: string): Record<string, unknown> {
  const vars: Record<string, unknown> = {};
  const re = /\{([A-Za-z_][A-Za-z0-9_]*)(?:,|\})/g;
  for (const match of template.matchAll(re)) {
    const name = match[1]!;
    if (!(name in vars)) {
      vars[name] =
        /count|num|max|min|total|days|hours|minutes|seconds|size|limit|port|len|page/i.test(name) ||
        name === "n"
          ? 3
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

describe("FastICU fast path, parity, and cache eviction", () => {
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

  it("matches i18next-icu exactly on edge-case escapes, missing/null/boolean/object values, and stray braces", () => {
    const fast = createFastICU() as TestIcu;
    const baseline = new ICU() as unknown as TestIcu;
    const cases: Array<[string, Record<string, unknown> | undefined]> = [
      ["It''s ready", undefined],
      ["Quote '{x}' literal", { x: "a" }],
      ["Quote '<tag>' literal", {}],
      ["Quote '#' literal", {}],
      ["Single quote end'", {}],
      ["Hello {name}", undefined],
      ["Hello {name}", {}],
      ["Hello {name}", { name: null }],
      ["Hello {name}", { name: undefined }],
      ["Flag {b}", { b: true }],
      ["Flag {b}", { b: false }],
      ["Obj {o}", { o: { a: 1 } }],
      ["Num {n}", { n: 0 }],
      ["Num {n}", { n: -0 }],
      ["Num {n}", { n: 1234567 }],
      ["Num {n}", { n: Number.NaN }],
      ["Proto {toString}", {}],
      ["Stray } close", {}],
      ["Stray } before {name}", { name: "x" }],
      ["Stray after {name} }", { name: "x" }],
      ["Unclosed {name", { name: "x" }],
      ["Spaced { name }", { name: "x" }],
    ];
    for (let i = 0; i < cases.length; i++) {
      const [res, opts] = cases[i]!;
      const got = fast.parse(res, opts, "en-US", "common", `edge_${i}`);
      const want = baseline.parse(res, opts, "en-US", "common", `edge_${i}`);
      expect(got, `edge case ${i}: ${res}`).toEqual(want);
    }
    expect(fast.parse("Hello {name}", { name: "world" }, "en_US", "common", "bad_locale")).toEqual(
      baseline.parse("Hello {name}", { name: "world" }, "en_US", "common", "bad_locale"),
    );
  });

  it("achieves 100% output equivalence across every key in en-US and zh-CN against i18next-icu", () => {
    const fast = createFastICU() as TestIcu;
    const baseline = new ICU() as unknown as TestIcu;
    let totalChecked = 0;

    for (const locale of LOCALES) {
      for (const ns of NAMESPACES) {
        const bundle = i18n.getResourceBundle(locale, ns) as Record<string, unknown>;
        const entries = collectAllLeafStrings(bundle);
        for (const { key, value } of entries) {
          const vars = buildSampleVars(value);
          const got = fast.parse(value, vars, locale, ns, key);
          const want = baseline.parse(value, vars, locale, ns, key);
          expect(got, `${locale}:${ns}:${key}`).toBe(want);
          totalChecked++;
        }
      }
    }

    expect(totalChecked).toBeGreaterThan(15_000);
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
