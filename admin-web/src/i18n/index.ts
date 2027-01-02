import i18n, {
  type BackendModule,
  type I18nFormatModule,
  type i18n as I18nInstance,
} from "i18next";
import { initReactI18next } from "react-i18next";

import { type Namespace, NAMESPACES } from "./bundles/namespaces";
import { routeNamespacesForPath } from "./routeNamespaces";

export const LOCALES = ["zh-CN", "en-US"] as const;
export type Locale = (typeof LOCALES)[number];
const DEFAULT_LOCALE: Locale = "zh-CN";

export const LOCALE_STORAGE_KEY = "opengent:locale";

const NAMESPACE_SET: ReadonlySet<string> = new Set(NAMESPACES);

type NamespaceModule = { default: Record<string, unknown> };
const LOCALE_NAMESPACE_LOADERS = import.meta.glob<NamespaceModule>("./locales/*/*.json");

const fetchingNamespace = new Map<string, Promise<Record<string, unknown>>>();
let namespaceLoaderOverride:
  | ((locale: Locale, ns: Namespace) => Promise<Record<string, unknown>>)
  | null = null;

export function setNamespaceLoaderForTest(
  loader: ((locale: Locale, ns: Namespace) => Promise<Record<string, unknown>>) | null,
): void {
  namespaceLoaderOverride = loader;
  fetchingNamespace.clear();
}

function isNamespace(v: string): v is Namespace {
  return NAMESPACE_SET.has(v);
}

function fetchNamespaceMessages(locale: Locale, ns: Namespace): Promise<Record<string, unknown>> {
  const cacheKey = `${locale}:${ns}`;
  let pending = fetchingNamespace.get(cacheKey);
  if (!pending) {
    const rawRequest = namespaceLoaderOverride
      ? namespaceLoaderOverride(locale, ns)
      : (() => {
          const loader = LOCALE_NAMESPACE_LOADERS[`./locales/${locale}/${ns}.json`];
          if (!loader) {
            return Promise.resolve({});
          }
          return loader().then((mod) => mod.default);
        })();
    const request = rawRequest.finally(() => {
      if (fetchingNamespace.get(cacheKey) === request) {
        fetchingNamespace.delete(cacheKey);
      }
    });
    pending = request;
    fetchingNamespace.set(cacheKey, pending);
  }
  return pending;
}

async function loadNamespaceForLocale(locale: Locale, ns: Namespace): Promise<void> {
  if (i18n.hasResourceBundle(locale, ns)) return;
  const content = await fetchNamespaceMessages(locale, ns);
  if (!i18n.hasResourceBundle(locale, ns)) {
    i18n.addResourceBundle(locale, ns, content);
  }
}

export async function ensureNamespaces(
  namespaces: readonly Namespace[],
  locale?: Locale,
): Promise<void> {
  const target: Locale = locale ?? (isLocale(i18n.language) ? i18n.language : DEFAULT_LOCALE);
  const missing = namespaces.filter((ns) => !i18n.hasResourceBundle(target, ns));
  if (missing.length === 0) return;
  await Promise.all(missing.map((ns) => loadNamespaceForLocale(target, ns)));
}

export async function loadLocale(locale: Locale): Promise<void> {
  await Promise.all(NAMESPACES.map((ns) => loadNamespaceForLocale(locale, ns)));
}

type ZodLocaleLoader = () => Promise<{ default: () => Record<string, unknown> }>;
const ZOD_LOCALE_LOADERS: Record<Locale, ZodLocaleLoader> = {
  "zh-CN": () => import("zod/v4/locales/zh-CN.js"),
  "en-US": () => import("zod/v4/locales/en.js"),
};
const zodLocaleCache = new Map<Locale, Record<string, unknown>>();
const zodLocaleInflight = new Map<Locale, Promise<Record<string, unknown>>>();
let zodLocaleLoaderOverride: ((locale: Locale) => Promise<Record<string, unknown>>) | null = null;
let zodLocaleActivated = false;
let zodLocaleSeq = 0;
let applyingLocaleDepth = 0;
let pendingZodBootCleanup: (() => void) | null = null;
const ZOD_INTERACTION_EVENTS = ["pointerdown", "keydown", "input", "submit"] as const;

function loadZodLocale(locale: Locale): Promise<Record<string, unknown>> {
  const cached = zodLocaleCache.get(locale);
  if (cached) return Promise.resolve(cached);
  const existing = zodLocaleInflight.get(locale);
  if (existing) return existing;
  const loader = zodLocaleLoaderOverride;
  const raw = loader ? loader(locale) : ZOD_LOCALE_LOADERS[locale]().then((mod) => mod.default());
  const request = raw
    .then((cfg) => {
      if (zodLocaleLoaderOverride === loader) {
        zodLocaleCache.set(locale, cfg);
      }
      return cfg;
    })
    .finally(() => {
      if (zodLocaleInflight.get(locale) === request) {
        zodLocaleInflight.delete(locale);
      }
    });
  zodLocaleInflight.set(locale, request);
  return request;
}

export function setZodLocaleLoaderForTest(
  loader: ((locale: Locale) => Promise<Record<string, unknown>>) | null,
): void {
  zodLocaleLoaderOverride = loader;
  zodLocaleCache.clear();
  zodLocaleInflight.clear();
  zodLocaleActivated = false;
  zodLocaleSeq++;
  pendingZodBootCleanup?.();
}

function applyZodConfig(cfg: Record<string, unknown>) {
  const g = globalThis as typeof globalThis & { __zod_globalConfig?: Record<string, unknown> };
  g.__zod_globalConfig ??= {};
  Object.assign(g.__zod_globalConfig, cfg);
}

function loadAndApplyZodLocale(lng: Locale): Promise<void> {
  const seq = ++zodLocaleSeq;
  return loadZodLocale(lng)
    .then((cfg) => {
      if (seq === zodLocaleSeq && (!i18n.language || i18n.language === lng)) {
        applyZodConfig(cfg);
      }
    })
    .catch(() => undefined);
}

export function ensureZodLocale(lng?: Locale): Promise<void> {
  zodLocaleActivated = true;
  pendingZodBootCleanup?.();
  const target: Locale = lng ?? (isLocale(i18n.language) ? i18n.language : DEFAULT_LOCALE);
  const cached = zodLocaleCache.get(target);
  if (cached) {
    zodLocaleSeq++;
    applyZodConfig(cached);
    return Promise.resolve();
  }
  return loadAndApplyZodLocale(target);
}

function scheduleZodLocaleLoad(lng: Locale) {
  const cached = zodLocaleCache.get(lng);
  if (cached) {
    zodLocaleSeq++;
    applyZodConfig(cached);
    return;
  }
  if (zodLocaleActivated) {
    void loadAndApplyZodLocale(lng);
    return;
  }
  if (typeof window !== "undefined" && typeof document !== "undefined") {
    pendingZodBootCleanup?.();
    const onInteract = () => {
      zodLocaleActivated = true;
      cleanup();
      const active = isLocale(i18n.language) ? i18n.language : lng;
      void loadAndApplyZodLocale(active);
    };
    const cleanup = () => {
      for (const ev of ZOD_INTERACTION_EVENTS) {
        document.removeEventListener(ev, onInteract, true);
      }
      if (pendingZodBootCleanup === cleanup) {
        pendingZodBootCleanup = null;
      }
    };
    pendingZodBootCleanup = cleanup;
    for (const ev of ZOD_INTERACTION_EVENTS) {
      document.addEventListener(ev, onInteract, { capture: true, once: true, passive: true });
    }
    return;
  }
  void loadAndApplyZodLocale(lng);
}

function applyLocaleSideEffects(lng: string) {
  if (isLocale(lng) && applyingLocaleDepth === 0) {
    scheduleZodLocaleLoad(lng);
  }
  if (typeof document !== "undefined") document.documentElement.lang = lng;
}

const ICU_QUOTE_ESCAPE = /'['{}#<>]/;
const PLURAL_CATEGORIES = new Set(["zero", "one", "two", "few", "many", "other"]);

type IcuNode =
  | { readonly kind: "text"; readonly value: string }
  | { readonly kind: "arg"; readonly name: string }
  | { readonly kind: "number"; readonly name: string; readonly style?: string }
  | { readonly kind: "pound" }
  | {
      readonly kind: "plural";
      readonly name: string;
      readonly offset: number;
      readonly options: Record<string, readonly IcuNode[]>;
    }
  | {
      readonly kind: "select";
      readonly name: string;
      readonly options: Record<string, readonly IcuNode[]>;
    };

const canonicalLocaleCache = new Map<string, string | null>();
const pluralRulesCache = new Map<string, Intl.PluralRules>();
const numberFormatCache = new Map<string, Intl.NumberFormat>();

function getCanonicalLocale(lng: string): string | null {
  let cached = canonicalLocaleCache.get(lng);
  if (cached !== undefined) return cached;
  try {
    const list = Intl.getCanonicalLocales(lng);
    cached = list[0] ?? null;
  } catch {
    cached = null;
  }
  canonicalLocaleCache.set(lng, cached);
  return cached;
}

function getPluralRules(locale: string): Intl.PluralRules {
  let cached = pluralRulesCache.get(locale);
  if (!cached) {
    cached = new Intl.PluralRules(locale);
    pluralRulesCache.set(locale, cached);
  }
  return cached;
}

function getNumberFormat(locale: string, style?: string): Intl.NumberFormat {
  const key = style ? `${locale}:${style}` : locale;
  let cached = numberFormatCache.get(key);
  if (!cached) {
    if (style === "percent") {
      cached = new Intl.NumberFormat(locale, { style: "percent" });
    } else if (style === "integer") {
      cached = new Intl.NumberFormat(locale, { maximumFractionDigits: 0 });
    } else {
      cached = new Intl.NumberFormat(locale);
    }
    numberFormatCache.set(key, cached);
  }
  return cached;
}

function isWhitespace(code: number): boolean {
  return code === 32 || code === 9 || code === 10 || code === 13;
}

function skipWs(src: string, pos: number): number {
  let i = pos;
  while (i < src.length && isWhitespace(src.charCodeAt(i))) i++;
  return i;
}

function isSimpleIdent(str: string, start: number, end: number): boolean {
  if (start >= end) return false;
  const c0 = str.charCodeAt(start);
  if (!((c0 >= 65 && c0 <= 90) || (c0 >= 97 && c0 <= 122) || c0 === 95)) {
    return false;
  }
  for (let i = start + 1; i < end; i++) {
    const c = str.charCodeAt(i);
    if (!((c >= 65 && c <= 90) || (c >= 97 && c <= 122) || (c >= 48 && c <= 57) || c === 95)) {
      return false;
    }
  }
  return true;
}

function isInvalidArgNameChar(ch: string): boolean {
  return (
    ch === "{" ||
    ch === "}" ||
    ch === "," ||
    ch === ":" ||
    ch === '"' ||
    ch === "'" ||
    ch === "#" ||
    isWhitespace(ch.charCodeAt(0))
  );
}

function isIcuQuoteStart(next: string, inPlural: boolean): boolean {
  return next === "{" || next === "}" || next === "<" || next === ">" || (inPlural && next === "#");
}

function parseIcuSegment(
  src: string,
  startPos: number,
  stopAtCloseBrace: boolean,
  inPlural: boolean,
): { nodes: IcuNode[]; pos: number } {
  const nodes: IcuNode[] = [];
  let pos = startPos;
  let textBuf = "";

  const flushText = () => {
    if (textBuf.length > 0) {
      nodes.push({ kind: "text", value: textBuf });
      textBuf = "";
    }
  };

  while (pos < src.length) {
    const ch = src[pos]!;
    if (stopAtCloseBrace && ch === "}") {
      break;
    }
    if (inPlural && ch === "#") {
      flushText();
      nodes.push({ kind: "pound" });
      pos++;
      continue;
    }
    if (ch === "'") {
      const next = src[pos + 1];
      if (next === "'") {
        textBuf += "'";
        pos += 2;
        continue;
      }
      if (next !== undefined && isIcuQuoteStart(next, inPlural)) {
        pos++;
        while (pos < src.length) {
          if (src[pos] === "'") {
            if (src[pos + 1] === "'") {
              textBuf += "'";
              pos += 2;
            } else {
              pos++;
              break;
            }
          } else {
            textBuf += src[pos]!;
            pos++;
          }
        }
        continue;
      }
      textBuf += "'";
      pos++;
      continue;
    }
    if (ch === "{") {
      flushText();
      pos = skipWs(src, pos + 1);
      const nameStart = pos;
      while (pos < src.length && !isInvalidArgNameChar(src[pos]!)) pos++;
      if (pos === nameStart) throw new SyntaxError("Empty ICU argument name");
      const name = src.slice(nameStart, pos);
      pos = skipWs(src, pos);
      if (pos >= src.length) throw new SyntaxError("Unclosed ICU placeholder");

      if (src[pos] === "}") {
        pos++;
        nodes.push({ kind: "arg", name });
        continue;
      }
      if (src[pos] !== ",") throw new SyntaxError("Expected comma in ICU placeholder");
      pos = skipWs(src, pos + 1);

      const typeStart = pos;
      while (pos < src.length && !isInvalidArgNameChar(src[pos]!)) pos++;
      const argType = src.slice(typeStart, pos);
      pos = skipWs(src, pos);

      if (argType === "number") {
        let style: string | undefined;
        if (src[pos] === ",") {
          pos = skipWs(src, pos + 1);
          const styleStart = pos;
          while (pos < src.length && src[pos] !== "}" && !isWhitespace(src.charCodeAt(pos))) pos++;
          style = src.slice(styleStart, pos);
          if (style !== "integer" && style !== "percent") {
            throw new SyntaxError(`Unsupported number style: ${style}`);
          }
          pos = skipWs(src, pos);
        }
        if (src[pos] !== "}") throw new SyntaxError("Unclosed ICU number placeholder");
        pos++;
        nodes.push({ kind: "number", name, style });
        continue;
      }

      if (argType === "plural" || argType === "select") {
        if (src[pos] !== ",") throw new SyntaxError(`Expected comma after ${argType}`);
        pos = skipWs(src, pos + 1);

        let offset = 0;
        if (argType === "plural" && src.startsWith("offset:", pos)) {
          pos += "offset:".length;
          const offStart = pos;
          while (pos < src.length && src.charCodeAt(pos) >= 48 && src.charCodeAt(pos) <= 57) pos++;
          if (pos === offStart) throw new SyntaxError("Invalid plural offset");
          offset = Number(src.slice(offStart, pos));
          pos = skipWs(src, pos);
        }

        const options: Record<string, readonly IcuNode[]> = Object.create(null);
        let hasOther = false;
        while (pos < src.length && src[pos] !== "}") {
          const selStart = pos;
          while (
            pos < src.length &&
            src[pos] !== "{" &&
            src[pos] !== "}" &&
            !isWhitespace(src.charCodeAt(pos))
          ) {
            pos++;
          }
          if (pos === selStart) throw new SyntaxError("Expected ICU branch selector");
          const selector = src.slice(selStart, pos);
          if (argType === "plural") {
            const isExact = selector.startsWith("=") && /^=\d+$/.test(selector);
            if (!isExact && !PLURAL_CATEGORIES.has(selector)) {
              throw new SyntaxError(`Invalid plural selector: ${selector}`);
            }
          }
          if (selector === "other") hasOther = true;
          pos = skipWs(src, pos);
          if (src[pos] !== "{") throw new SyntaxError("Expected '{' for ICU branch body");
          pos++;
          const branch = parseIcuSegment(src, pos, true, argType === "plural");
          pos = branch.pos;
          if (src[pos] !== "}") throw new SyntaxError("Unclosed ICU branch body");
          pos++;
          options[selector] = branch.nodes;
          pos = skipWs(src, pos);
        }
        if (src[pos] !== "}") throw new SyntaxError(`Unclosed ICU ${argType} block`);
        if (!hasOther) throw new SyntaxError(`Missing 'other' branch in ICU ${argType}`);
        pos++;
        if (argType === "plural") {
          nodes.push({ kind: "plural", name, offset, options });
        } else {
          nodes.push({ kind: "select", name, options });
        }
        continue;
      }

      throw new SyntaxError(`Unsupported ICU directive: ${argType}`);
    }

    textBuf += ch;
    pos++;
  }

  flushText();
  return { nodes, pos };
}

function escapeHtml(value: string): string {
  return value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

function readOptionValue(options: Record<string, unknown> | undefined, name: string): unknown {
  if (!options || !Object.prototype.hasOwnProperty.call(options, name)) {
    throw new Error(`Missing ICU variable: ${name}`);
  }
  return options[name];
}

function formatIcuNodes(
  nodes: readonly IcuNode[],
  options: Record<string, unknown> | undefined,
  locale: string,
  escapeVariables: boolean,
  pluralValue?: number,
): string {
  let out = "";
  for (const node of nodes) {
    switch (node.kind) {
      case "text":
        out += node.value;
        break;
      case "arg": {
        const val = readOptionValue(options, node.name);
        if (val === null || val === undefined) {
          break;
        }
        if (typeof val === "number") {
          out += val === 0 ? "0" : String(val);
        } else if (typeof val === "string") {
          out += escapeVariables ? escapeHtml(val) : val;
        } else {
          const str = String(val);
          out += escapeVariables ? escapeHtml(str) : str;
        }
        break;
      }
      case "number": {
        const val = readOptionValue(options, node.name);
        const num = typeof val === "number" ? val : Number(val);
        out += getNumberFormat(locale, node.style).format(num);
        break;
      }
      case "pound": {
        if (pluralValue === undefined) {
          out += "#";
        } else {
          out += getNumberFormat(locale).format(pluralValue);
        }
        break;
      }
      case "plural": {
        const val = readOptionValue(options, node.name);
        const num = typeof val === "number" ? val : Number(val);
        if (Number.isNaN(num)) {
          throw new Error(`Invalid numeric value for plural variable: ${node.name}`);
        }
        const adjusted = num - node.offset;
        const exactKey = `=${num}`;
        const branch =
          node.options[exactKey] ??
          node.options[getPluralRules(locale).select(adjusted)] ??
          node.options.other!;
        out += formatIcuNodes(branch, options, locale, escapeVariables, adjusted);
        break;
      }
      case "select": {
        const val = readOptionValue(options, node.name);
        const key = String(val);
        const branch = node.options[key] ?? node.options.other!;
        out += formatIcuNodes(branch, options, locale, escapeVariables, pluralValue);
        break;
      }
    }
  }
  return out;
}

function tryFastFormat(
  res: string,
  options: Record<string, unknown> | undefined,
  lng: string,
): string | null {
  if (!isLocale(lng)) return null;
  if (res.includes("'") && ICU_QUOTE_ESCAPE.test(res)) return null;
  let open = res.indexOf("{");
  if (open === -1) {
    return res.includes("}") ? null : res;
  }
  if (!options) return null;
  let out = "";
  let cursor = 0;
  while (open !== -1) {
    const close = res.indexOf("}", open + 1);
    if (close === -1) return null;
    const strayClose = res.indexOf("}", cursor);
    if (strayClose !== -1 && strayClose < open) return null;
    if (!isSimpleIdent(res, open + 1, close)) return null;
    const key = res.slice(open + 1, close);
    if (!Object.prototype.hasOwnProperty.call(options, key)) return null;
    const val = options[key];
    if (typeof val !== "string" && typeof val !== "number") return null;
    out += res.slice(cursor, open) + (val === 0 ? "0" : String(val));
    cursor = close + 1;
    open = res.indexOf("{", cursor);
  }
  if (res.indexOf("}", cursor) !== -1) return null;
  return cursor < res.length ? out + res.slice(cursor) : out;
}

export interface NativeIcuFormat extends I18nFormatModule {
  type: "i18nFormat";
  options: { escapeVariables?: boolean; bindI18n?: string };
  mem: Record<string, Record<string, Record<string, readonly IcuNode[]>>>;
  init(
    i18next?: I18nInstance | null,
    options?: { escapeVariables?: boolean; bindI18n?: string },
  ): void;
  parse(
    res: string,
    options: Record<string, unknown> | undefined,
    lng: string,
    ns: string,
    key: string,
    info?: unknown,
  ): string;
  addLookupKeys(finalKeys: string[]): string[];
  clearCache(): void;
}

export function createFastICU(): NativeIcuFormat {
  const formatter: NativeIcuFormat = {
    type: "i18nFormat",
    options: { bindI18n: "languageChanged", escapeVariables: false },
    mem: Object.create(null) as Record<string, Record<string, Record<string, readonly IcuNode[]>>>,
    init(i18next, opts) {
      if (opts) {
        formatter.options = { ...formatter.options, ...opts };
      }
      if (i18next && formatter.options.bindI18n) {
        i18next.on(formatter.options.bindI18n, () => {
          formatter.clearCache();
        });
      }
    },
    clearCache() {
      formatter.mem = Object.create(null) as Record<
        string,
        Record<string, Record<string, readonly IcuNode[]>>
      >;
    },
    addLookupKeys(finalKeys) {
      return finalKeys;
    },
    parse(res, options, lng, ns, key) {
      if (typeof res !== "string") return res;
      const escapeVars = Boolean(formatter.options.escapeVariables);
      if (!escapeVars) {
        const fast = tryFastFormat(res, options, lng);
        if (fast !== null) return fast;
      }
      const canonicalLocale = getCanonicalLocale(lng);
      if (!canonicalLocale) return res;

      const cacheKey = key.replace(/\./g, "###");
      let ast = formatter.mem[canonicalLocale]?.[ns]?.[cacheKey];
      try {
        if (!ast) {
          ast = parseIcuSegment(res, 0, false, false).nodes;
          const byLng =
            formatter.mem[canonicalLocale] ??
            (formatter.mem[canonicalLocale] = Object.create(null) as Record<
              string,
              Record<string, readonly IcuNode[]>
            >);
          const byNs =
            byLng[ns] ?? (byLng[ns] = Object.create(null) as Record<string, readonly IcuNode[]>);
          byNs[cacheKey] = ast;
        }
        return formatIcuNodes(ast, options, canonicalLocale, escapeVars);
      } catch {
        return res;
      }
    },
  };
  return formatter;
}

const namespaceBackend: BackendModule = {
  type: "backend",
  init() {},
  read(language, namespace, callback) {
    if (!isLocale(language) || !isNamespace(namespace)) {
      callback(null, {});
      return;
    }
    fetchNamespaceMessages(language, namespace).then(
      (messages) => callback(null, messages),
      (err: unknown) => callback(err instanceof Error ? err : new Error(String(err)), null),
    );
  },
};

function getActiveRouteNamespaces(): Namespace[] {
  if (typeof window !== "undefined" && window.location?.pathname) {
    return Array.from(
      new Set<Namespace>(["common", ...routeNamespacesForPath(window.location.pathname)]),
    );
  }
  return ["common"];
}

export function isLocale(v: unknown): v is Locale {
  return LOCALES.includes(v as Locale);
}

export function matchLocale(lang: string | undefined): Locale | undefined {
  if (!lang) return undefined;
  if (isLocale(lang)) return lang;
  const base = lang.toLowerCase().split("-")[0];
  return LOCALES.find((l) => l.toLowerCase().startsWith(`${base}-`));
}

export function detectLocale(opts: { user?: string; tenant?: string } = {}): Locale {
  let stored: string | null = null;
  try {
    stored = localStorage.getItem(LOCALE_STORAGE_KEY);
  } catch {
    stored = null;
  }
  return (
    matchLocale(opts.user ?? stored ?? undefined) ??
    matchLocale(opts.tenant) ??
    matchLocale(typeof navigator === "undefined" ? undefined : navigator.language) ??
    DEFAULT_LOCALE
  );
}

let localeReqSeq = 0;
let pendingLocaleIsUser = false;
let cancelledTargetLocale: Locale | undefined;

const userLocaleListeners = new Set<(locale: Locale) => void>();

export function cancelPendingAutoLocale(expectedLocale?: Locale): void {
  if (!pendingLocaleIsUser) {
    localeReqSeq += 1;
    cancelledTargetLocale = expectedLocale;
  }
}

async function applyLocale(
  locale: Locale,
  remember: boolean,
  notifyUserListeners: boolean,
  signal?: AbortSignal,
): Promise<boolean> {
  if (signal?.aborted) return false;
  const seq = ++localeReqSeq;
  pendingLocaleIsUser = notifyUserListeners;
  cancelledTargetLocale = undefined;
  try {
    const activeNamespaces = getActiveRouteNamespaces();
    const shouldAwaitZod = zodLocaleActivated || notifyUserListeners;
    let zodSeq = 0;
    let zodCfg: Record<string, unknown> | null = null;
    if (shouldAwaitZod) {
      zodLocaleActivated = true;
      pendingZodBootCleanup?.();
      zodSeq = ++zodLocaleSeq;
      const [, loadedZod] = await Promise.all([
        ensureNamespaces(activeNamespaces, locale),
        loadZodLocale(locale).catch(() => null),
      ]);
      zodCfg = loadedZod;
    } else {
      await ensureNamespaces(activeNamespaces, locale);
    }
    if (seq !== localeReqSeq || signal?.aborted) return false;
    if (zodCfg && zodSeq === zodLocaleSeq) {
      applyZodConfig(zodCfg);
    }
    if (remember) {
      try {
        localStorage.setItem(LOCALE_STORAGE_KEY, locale);
      } catch {}
    }
    const previousLocale = isLocale(i18n.language) ? i18n.language : undefined;
    if (typeof document !== "undefined") document.documentElement.lang = locale;
    i18n.options.ns = activeNamespaces;
    if (shouldAwaitZod) {
      applyingLocaleDepth++;
      try {
        await i18n.changeLanguage(locale);
      } finally {
        applyingLocaleDepth--;
      }
    } else {
      await i18n.changeLanguage(locale);
    }
    if (seq !== localeReqSeq || signal?.aborted) {
      const restoreLocale = seq !== localeReqSeq ? cancelledTargetLocale : previousLocale;
      if (restoreLocale && i18n.language !== restoreLocale) {
        if (seq !== localeReqSeq) {
          cancelledTargetLocale = undefined;
        }
        if (typeof document !== "undefined") document.documentElement.lang = restoreLocale;
        await i18n.changeLanguage(restoreLocale);
      }
      return false;
    }
    if (notifyUserListeners) {
      for (const l of Array.from(userLocaleListeners)) {
        if (seq !== localeReqSeq || signal?.aborted) return false;
        l(locale);
      }
    }
    return true;
  } finally {
    if (seq === localeReqSeq) {
      pendingLocaleIsUser = false;
    }
  }
}

export function setLocale(locale: Locale, remember = true, signal?: AbortSignal): Promise<boolean> {
  return applyLocale(locale, remember, false, signal);
}

export async function chooseLocale(locale: Locale): Promise<void> {
  await applyLocale(locale, true, true);
}

export function onUserLocaleChange(listener: (locale: Locale) => void): () => void {
  userLocaleListeners.add(listener);
  return () => userLocaleListeners.delete(listener);
}

export async function initI18n(
  locale: Locale = detectLocale(),
  namespaces: readonly Namespace[] = typeof window !== "undefined"
    ? routeNamespacesForPath(window.location.pathname)
    : ["common"],
) {
  const bootNs = Array.from(new Set<Namespace>(["common", ...namespaces]));
  const settled = await Promise.allSettled(
    bootNs.map(async (ns) => [ns, await fetchNamespaceMessages(locale, ns)] as const),
  );
  const initialResources: Record<string, Record<string, unknown>> = {};
  const loadedNs: Namespace[] = [];
  for (const result of settled) {
    if (result.status === "fulfilled") {
      const [ns, messages] = result.value;
      initialResources[ns] = messages;
      loadedNs.push(ns);
    }
  }
  applyLocaleSideEffects(locale);
  i18n.off("languageChanged", applyLocaleSideEffects);
  i18n.on("languageChanged", applyLocaleSideEffects);
  await i18n
    .use(namespaceBackend)
    .use(createFastICU())
    .use(initReactI18next)
    .init({
      resources: loadedNs.length > 0 ? { [locale]: initialResources } : {},
      partialBundledLanguages: true,
      lng: locale,
      fallbackLng: false,
      supportedLngs: LOCALES,
      defaultNS: "common",
      ns: loadedNs,
      react: { useSuspense: false },
      interpolation: { escapeValue: false },
      returnNull: false,
    });
  return i18n;
}

export { i18n, NAMESPACES, routeNamespacesForPath };
export type { Namespace };
