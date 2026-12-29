import { describe, expect, it } from "vite-plus/test";

import { bootNamespacesForPath, NAMESPACES, routeNamespacesForPath } from "~/i18n";

const ALL_SOURCES = import.meta.glob<string>(
  [
    "../**/*.ts",
    "../**/*.tsx",
    "!../**/*.test.ts",
    "!../**/*.test.tsx",
    "!../**/*.spec.ts",
    "!../**/*.spec.tsx",
    "!../routeTree.gen.ts",
  ],
  { query: "?raw", import: "default", eager: true },
);

const VALID_NAMESPACES = new Set<string>(NAMESPACES);

const ALLOWED_DEFERRED_BY_ROUTE: Readonly<Record<string, readonly string[]>> = {
  "routes/_app/t/$tenantSlug/index.tsx": ["audit", "instances"],
  "routes/login.tsx": ["shell"],
};

function normalizeSrcKey(globKey: string): string {
  return globKey.replace(/^\.\.\//, "");
}

const SOURCE_BY_REL = new Map<string, string>(
  Object.entries(ALL_SOURCES).map(([k, v]) => [normalizeSrcKey(k), v]),
);

function dirnamePosix(relPath: string): string {
  const idx = relPath.lastIndexOf("/");
  return idx === -1 ? "" : relPath.slice(0, idx);
}

function joinPosix(baseDir: string, spec: string): string {
  const parts = (baseDir ? baseDir.split("/") : []).concat(spec.split("/"));
  const out: string[] = [];
  for (const part of parts) {
    if (!part || part === ".") continue;
    if (part === "..") out.pop();
    else out.push(part);
  }
  return out.join("/");
}

function resolveLocalImport(fromRel: string, spec: string): string | null {
  let base: string;
  if (spec.startsWith("~/")) {
    base = spec.slice(2);
  } else if (spec.startsWith("./") || spec.startsWith("../")) {
    base = joinPosix(dirnamePosix(fromRel), spec);
  } else {
    return null;
  }
  for (const candidate of [
    base,
    `${base}.ts`,
    `${base}.tsx`,
    `${base}/index.ts`,
    `${base}/index.tsx`,
  ]) {
    if (SOURCE_BY_REL.has(candidate)) return candidate;
  }
  return null;
}

function stripComments(source: string): string {
  return source.replace(/\/\*[\s\S]*?\*\//g, "").replace(/(^|[^:])\/\/.*$/gm, "$1");
}

function extractFileDepsAndNamespaces(source: string): {
  imports: string[];
  namespaces: Set<string>;
} {
  const code = stripComments(source);
  const imports: string[] = [];
  for (const match of code.matchAll(/(?:^|[\n;])\s*import\s+["']([^"']+)["']/g)) {
    if (match[1]) imports.push(match[1]);
  }
  for (const match of code.matchAll(
    /(?:^|[\n;])\s*(?:import|export)\s+(type\s+)?[^;]*?\bfrom\s+["']([^"']+)["']/g,
  )) {
    if (!match[1] && match[2]) imports.push(match[2]);
  }
  for (const match of code.matchAll(/\bimport\(\s*["']([^"']+)["']\s*\)/g)) {
    if (match[1]) imports.push(match[1]);
  }

  const namespaces = new Set<string>();
  const addIfValid = (ns: string | undefined) => {
    if (ns && VALID_NAMESPACES.has(ns)) namespaces.add(ns);
  };

  for (const match of code.matchAll(/useTranslation\(\s*["']([^"']+)["']/g)) {
    addIfValid(match[1]);
  }
  for (const match of code.matchAll(/useTranslation\(\s*\[([^\]]+)\]/g)) {
    for (const item of (match[1] ?? "").matchAll(/["']([^"']+)["']/g)) {
      addIfValid(item[1]);
    }
  }
  for (const match of code.matchAll(/(?:\bi18n\.t|\bt)\(\s*["'`]([A-Za-z0-9]+):/g)) {
    addIfValid(match[1]);
  }
  for (const match of code.matchAll(/<Trans\b[^>]*\bns=["']([^"']+)["']/g)) {
    addIfValid(match[1]);
  }

  return { imports, namespaces };
}

function collectTransitiveNamespaces(entryRel: string): Set<string> {
  const visited = new Set<string>();
  const namespaces = new Set<string>();
  const stack = [entryRel];
  while (stack.length > 0) {
    const current = stack.pop()!;
    if (visited.has(current)) continue;
    visited.add(current);
    const src = SOURCE_BY_REL.get(current);
    if (!src) continue;
    const { imports, namespaces: localNs } = extractFileDepsAndNamespaces(src);
    for (const ns of localNs) namespaces.add(ns);
    for (const spec of imports) {
      const target = resolveLocalImport(current, spec);
      if (target && !visited.has(target)) stack.push(target);
    }
  }
  return namespaces;
}

function routeFileToSamplePath(routeRel: string): string | null {
  const rel = routeRel.replace(/^routes\//, "");
  if (rel === "__root.tsx" || rel === "_app.tsx") return null;
  let path = rel.replace(/\.(ts|tsx)$/, "");
  path = path.replace(/^_app\//, "");
  path = path.replace(/\/index$/, "");
  if (path === "index") return "/admin";
  path = path.replace(/\./g, "/");
  path = path.replace(/\$[A-Za-z0-9_]+/g, "sample");
  return `/admin/${path}`;
}

describe("routeNamespaces coverage guard", () => {
  it("preloads every i18n namespace transitively used by each route on boot and navigation", () => {
    const routeFiles = Array.from(SOURCE_BY_REL.keys())
      .filter((rel) => rel.startsWith("routes/"))
      .sort();
    expect(routeFiles.length).toBeGreaterThan(30);

    const missing: string[] = [];
    for (const routeRel of routeFiles) {
      const samplePath = routeFileToSamplePath(routeRel);
      if (!samplePath) continue;
      const used = collectTransitiveNamespaces(routeRel);
      const allowed = new Set(ALLOWED_DEFERRED_BY_ROUTE[routeRel] ?? []);
      const routeLoaded = new Set<string>(routeNamespacesForPath(samplePath));
      const bootLoaded = new Set<string>(bootNamespacesForPath(samplePath));

      const missingRoute = Array.from(used)
        .filter((ns) => !allowed.has(ns) && !routeLoaded.has(ns))
        .sort();
      const missingBoot = Array.from(used)
        .filter((ns) => !allowed.has(ns) && !bootLoaded.has(ns))
        .sort();

      if (missingRoute.length > 0) {
        missing.push(
          `${routeRel} (${samplePath}) routeNamespacesForPath missing: ${missingRoute.join(", ")}`,
        );
      }
      if (missingBoot.length > 0) {
        missing.push(
          `${routeRel} (${samplePath}) bootNamespacesForPath missing: ${missingBoot.join(", ")}`,
        );
      }
    }

    expect(missing).toEqual([]);
  });

  it("keeps root and app shell layouts within their base preloaded namespaces", () => {
    expect(Array.from(collectTransitiveNamespaces("routes/__root.tsx")).sort()).toEqual(["common"]);
    expect(Array.from(collectTransitiveNamespaces("routes/_app.tsx")).sort()).toEqual([
      "common",
      "nav",
      "shell",
      "status",
    ]);
  });

  it("keeps documented deferred-namespace exceptions accurate", () => {
    const dashboardFeeds =
      SOURCE_BY_REL.get("features/dashboard/components/DashboardFeeds.tsx") ?? "";
    expect(dashboardFeeds).toContain('useDeferredNamespace("instances")');
    expect(dashboardFeeds).toContain('useDeferredNamespace("audit")');

    const loginPage = SOURCE_BY_REL.get("features/auth/components/LoginPage.tsx") ?? "";
    expect(loginPage).not.toContain('variant="line"');
  });

  it("preloads breakGlass and agents on instance detail routes", () => {
    const detailNs = routeNamespacesForPath("/admin/t/opengent/instances/ins_123");
    expect(detailNs).toContain("breakGlass");
    expect(detailNs).toContain("agents");
    expect(bootNamespacesForPath("/admin/t/opengent/instances/ins_123")).toEqual(detailNs);

    expect(routeNamespacesForPath("/admin/t/opengent/instances")).not.toContain("breakGlass");
  });
});
