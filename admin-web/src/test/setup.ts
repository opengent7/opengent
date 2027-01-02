import "@testing-library/jest-dom/vitest";

import fs from "node:fs";
import path from "node:path";
import { ReadableStream as NodeReadableStream } from "node:stream/web";
import { fileURLToPath } from "node:url";

import { cleanup, configure } from "@testing-library/react";
import { afterEach } from "vite-plus/test";

import { i18n, initI18n, LOCALES, NAMESPACES, type Locale, type Namespace } from "~/i18n";

configure({ asyncUtilTimeout: 5000 });

if (typeof globalThis.ReadableStream === "undefined") {
  // external: Vitest vmThreads jsdom context omits Node's global ReadableStream needed by SSE stream tests.
  Object.defineProperty(globalThis, "ReadableStream", {
    value: NodeReadableStream,
    configurable: true,
    writable: true,
  });
}

type LocaleBundleCache = Record<Locale, Record<Namespace, Record<string, unknown>>>;
const LOCALE_CACHE_KEY = Symbol.for("opengent.adminWeb.testLocaleBundles");
const LOCALES_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../i18n/locales");

function getCachedLocaleBundles(): LocaleBundleCache {
  const host = process as typeof process & { [LOCALE_CACHE_KEY]?: LocaleBundleCache };
  const existing = host[LOCALE_CACHE_KEY];
  if (existing) return existing;

  const loaded = {} as LocaleBundleCache;
  for (const locale of LOCALES) {
    const nsMap = {} as Record<Namespace, Record<string, unknown>>;
    for (const ns of NAMESPACES) {
      const filePath = path.join(LOCALES_DIR, locale, `${ns}.json`);
      nsMap[ns] = JSON.parse(fs.readFileSync(filePath, "utf8")) as Record<string, unknown>;
    }
    loaded[locale] = nsMap;
  }
  host[LOCALE_CACHE_KEY] = loaded;
  return loaded;
}

await initI18n("zh-CN", ["common"]);
const cachedBundles = getCachedLocaleBundles();
for (const locale of LOCALES) {
  const nsMap = cachedBundles[locale];
  for (const ns of NAMESPACES) {
    if (!i18n.hasResourceBundle(locale, ns)) {
      i18n.addResourceBundle(locale, ns, nsMap[ns]);
    }
  }
}

afterEach(() => {
  cleanup();
  localStorage.clear();
});

if (!window.matchMedia) {
  window.matchMedia = (query: string) =>
    ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }) as MediaQueryList;
}
