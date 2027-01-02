import { describe, expect, it } from "vite-plus/test";

import { NAMESPACES, routeNamespacesForPath } from "~/i18n";
import { readRawSources } from "~/test/rawSources";

const ALL_SOURCES = readRawSources(import.meta.url, {
  dir: "..",
  extensions: [".ts", ".tsx"],
  exclude: (rel) => /\.(?:test|spec)\.tsx?$/.test(rel) || rel === "../routeTree.gen.ts",
});

const VALID_NAMESPACES = new Set<string>(NAMESPACES);

const ALLOWED_DEFERRED_BY_ROUTE: Readonly<Record<string, readonly string[]>> = {
  "routes/_app/platform/audit.tsx": ["capabilities"],
  "routes/_app/t/$tenantSlug/audit.tsx": ["capabilities"],
  "routes/_app/t/$tenantSlug/config/model-gateway/index.tsx": [
    "gatewaySwitches",
    "projects",
    "settings",
  ],
  "routes/_app/t/$tenantSlug/config/model-gateway/$providerId.tsx": ["projects", "settings"],
  "routes/_app/t/$tenantSlug/config/model-virtual-keys.tsx": [
    "gatewaySwitches",
    "modelGateway",
    "settings",
  ],
  "routes/_app/t/$tenantSlug/index.tsx": ["audit"],
  "routes/_app/platform/runtimes.tsx": ["agents", "settings"],
  "routes/_app/platform/settings.tsx": [
    "agents",
    "gatewaySwitches",
    "machines",
    "modelGateway",
    "sandboxSwitches",
    "visibilitySwitches",
  ],
  "routes/_app/t/$tenantSlug/projects/$projectId.tsx": [
    "agents",
    "audit",
    "capabilities",
    "config",
    "customImages",
    "gatewaySwitches",
    "instances",
    "machines",
  ],
  "routes/_app/t/$tenantSlug/settings.tsx": ["sandboxSwitches", "users", "visibilitySwitches"],
  "routes/_app/t/$tenantSlug/targets/$targetId.tsx": ["platform"],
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

function extractFileDepsAndNamespaces(
  source: string,
  includeDynamic: boolean,
): {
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
  if (includeDynamic) {
    for (const match of code.matchAll(/\bimport\(\s*["']([^"']+)["']\s*\)/g)) {
      if (match[1]) imports.push(match[1]);
    }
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

function collectTransitiveNamespaces(entryRel: string, includeDynamic = true): Set<string> {
  const visited = new Set<string>();
  const namespaces = new Set<string>();
  const stack = [entryRel];
  while (stack.length > 0) {
    const current = stack.pop()!;
    if (visited.has(current)) continue;
    visited.add(current);
    const src = SOURCE_BY_REL.get(current);
    if (!src) continue;
    const { imports, namespaces: localNs } = extractFileDepsAndNamespaces(src, includeDynamic);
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
      const usedAll = collectTransitiveNamespaces(routeRel, true);
      const usedStatic = collectTransitiveNamespaces(routeRel, false);
      const allowed = new Set(ALLOWED_DEFERRED_BY_ROUTE[routeRel] ?? []);
      const routeLoaded = new Set<string>(routeNamespacesForPath(samplePath));

      const missingRoute = Array.from(usedAll)
        .filter((ns) => !allowed.has(ns) && !routeLoaded.has(ns))
        .sort();
      const missingStatic = Array.from(usedStatic)
        .filter((ns) => !allowed.has(ns) && !routeLoaded.has(ns))
        .sort();

      if (missingRoute.length > 0) {
        missing.push(
          `${routeRel} (${samplePath}) routeNamespacesForPath missing: ${missingRoute.join(", ")}`,
        );
      }
      if (missingStatic.length > 0) {
        missing.push(
          `${routeRel} (${samplePath}) static initial render missing: ${missingStatic.join(", ")}`,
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
    expect(dashboardFeeds).not.toContain('useDeferredNamespace("instances")');
    expect(dashboardFeeds).toContain('useDeferredNamespace("audit")');

    const loginPage = SOURCE_BY_REL.get("features/auth/components/LoginPage.tsx") ?? "";
    expect(loginPage).not.toContain('variant="line"');

    const projectDetail =
      SOURCE_BY_REL.get("features/projects/components/ProjectDetailPage.tsx") ?? "";
    expect(projectDetail).toContain("COMPUTE_TAB_NAMESPACES");
    expect(projectDetail).toContain("QUOTA_TAB_NAMESPACES");
    expect(projectDetail).toContain("CAPABILITIES_TAB_NAMESPACES");
    expect(projectDetail).toContain("ENVIRONMENT_TAB_NAMESPACES");
    expect(projectDetail).toContain('ensureNamespaces(["capabilities"])');

    const systemSettings =
      SOURCE_BY_REL.get("features/platform/components/SystemSettingsPage.tsx") ?? "";
    expect(systemSettings).toContain("SECURITY_TAB_NAMESPACES");
    expect(systemSettings).toContain("GATEWAY_TAB_NAMESPACES");
    expect(systemSettings).toContain("SANDBOX_TAB_NAMESPACES");

    const tenantSettings =
      SOURCE_BY_REL.get("features/settings/components/TenantSettingsPage.tsx") ?? "";
    expect(tenantSettings).toContain("SSO_TAB_NAMESPACES");
    expect(tenantSettings).toContain("SECURITY_TAB_NAMESPACES");

    const runtimesPage = SOURCE_BY_REL.get("features/platform/components/RuntimesPage.tsx") ?? "";
    expect(runtimesPage).toContain("POLICY_TAB_NAMESPACES");

    const auditPage = SOURCE_BY_REL.get("features/audit/components/AuditPage.tsx") ?? "";
    expect(auditPage).toContain("MCP_PROXY_TAB_NAMESPACES");

    const gatewayDrawer =
      SOURCE_BY_REL.get("features/model-gateway/components/GatewaySettingsDrawer.tsx") ?? "";
    expect(gatewayDrawer).toContain("GATEWAY_SETTINGS_NAMESPACES");
  });

  it("trims default routes to initial-render namespaces without inactive-tab over-fetching", () => {
    expect(routeNamespacesForPath("/admin/t/acme/projects")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "projects",
    ]);

    expect(routeNamespacesForPath("/admin/t/acme/projects/prj_1")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "projects",
      "gatewaySwitches",
    ]);
    expect(routeNamespacesForPath("/admin/t/acme/projects/prj_1")).not.toContain("modelGateway");

    expect(routeNamespacesForPath("/admin/t/acme/audit")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "audit",
    ]);
    expect(routeNamespacesForPath("/admin/platform/audit")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "audit",
    ]);
    expect(routeNamespacesForPath("/admin/t/acme/config/model-virtual-keys")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "modelKeys",
    ]);

    expect(routeNamespacesForPath("/admin/platform/settings")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "platform",
      "settings",
    ]);

    expect(routeNamespacesForPath("/admin/t/acme/settings")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "settings",
    ]);
    expect(routeNamespacesForPath("/admin/t/acme/settings")).not.toContain("modelGateway");

    expect(routeNamespacesForPath("/admin/t/acme/instances")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "instances",
      "machines",
      "customImages",
    ]);
    expect(routeNamespacesForPath("/admin/t/acme/instances")).not.toContain("sandboxSwitches");
    expect(routeNamespacesForPath("/admin/t/acme/instances")).not.toContain("visibilitySwitches");

    expect(routeNamespacesForPath("/admin/t/acme/config/model-gateway")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "modelGateway",
      "config",
    ]);
    expect(routeNamespacesForPath("/admin/t/acme/config/model-gateway?drawer=settings")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "modelGateway",
      "config",
      "gatewaySwitches",
      "settings",
    ]);
    expect(routeNamespacesForPath("/admin/t/acme/config/model-gateway/prv_1")).toEqual([
      "common",
      "nav",
      "shell",
      "status",
      "modelGateway",
      "config",
      "gatewaySwitches",
    ]);
  });

  it.each([
    ["/admin/t/acme/projects/prj_1?tab=members", ["common", "nav", "shell", "status", "projects"]],
    [
      "/admin/t/acme/projects/prj_1?tab=compute",
      ["common", "nav", "shell", "status", "projects", "instances", "machines", "customImages"],
    ],
    [
      "/admin/t/acme/projects/prj_1?tab=machines",
      ["common", "nav", "shell", "status", "projects", "instances", "machines", "customImages"],
    ],
    [
      "/admin/t/acme/projects/prj_1?tab=quota",
      ["common", "nav", "shell", "status", "projects", "config", "gatewaySwitches"],
    ],
    [
      "/admin/t/acme/projects/prj_1?tab=capabilities",
      ["common", "nav", "shell", "status", "projects", "capabilities", "agents", "audit", "config"],
    ],
    [
      "/admin/t/acme/projects/prj_1?tab=secrets",
      ["common", "nav", "shell", "status", "projects", "capabilities", "agents", "audit", "config"],
    ],
    [
      "/admin/t/acme/projects/prj_1?tab=environment",
      ["common", "nav", "shell", "status", "projects", "config", "customImages"],
    ],
    [
      "/admin/t/acme/projects/prj_1?tab=egress",
      ["common", "nav", "shell", "status", "projects", "config", "customImages"],
    ],
    [
      "/admin/t/acme/projects/prj_1?oauth=ok",
      ["common", "nav", "shell", "status", "projects", "capabilities", "gatewaySwitches"],
    ],
    [
      "/admin/t/acme/audit?tab=mcp_proxy",
      ["common", "nav", "shell", "status", "audit", "capabilities"],
    ],
    [
      "/admin/platform/settings?tab=security",
      ["common", "nav", "shell", "status", "platform", "agents", "settings", "visibilitySwitches"],
    ],
    [
      "/admin/platform/settings?tab=gateway#model-gateway-plugins",
      [
        "common",
        "nav",
        "shell",
        "status",
        "platform",
        "settings",
        "gatewaySwitches",
        "modelGateway",
      ],
    ],
    [
      "/admin/platform/settings?tab=sandbox",
      ["common", "nav", "shell", "status", "platform", "settings", "machines", "sandboxSwitches"],
    ],
    [
      "/admin/platform/settings?tab=desktop",
      ["common", "nav", "shell", "status", "platform", "settings"],
    ],
    ["/admin/t/acme/settings?tab=sso", ["common", "nav", "shell", "status", "settings", "users"]],
    [
      "/admin/t/acme/settings?tab=security",
      ["common", "nav", "shell", "status", "settings", "sandboxSwitches", "visibilitySwitches"],
    ],
    ["/admin/platform/runtimes?tab=versions", ["common", "nav", "shell", "status", "platform"]],
    [
      "/admin/platform/runtimes?tab=policy",
      ["common", "nav", "shell", "status", "platform", "agents", "settings"],
    ],
  ])("preloads tab-specific namespaces for deep-linked URL %s", (url, expected) => {
    expect(routeNamespacesForPath(url)).toEqual(expected);
  });

  it("preloads breakGlass and agents on instance detail routes", () => {
    const detailNs = routeNamespacesForPath("/admin/t/opengent/instances/ins_123");
    expect(detailNs).toContain("breakGlass");
    expect(detailNs).toContain("agents");

    expect(routeNamespacesForPath("/admin/t/opengent/instances")).not.toContain("breakGlass");
  });
});
