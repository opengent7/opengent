import type { Namespace } from "./bundles/namespaces";

const AUTH_PATHS = new Set([
  "/login",
  "/native-login",
  "/signup",
  "/signup/verify",
  "/invite",
  "/sso/complete",
  "/sso/verify",
  "/change-password",
]);

const SHELL_NAMESPACES: readonly Namespace[] = ["common", "nav", "shell", "status"];

const PROJECT_LEGACY_TAB_MAP: Readonly<Record<string, string>> = {
  machines: "compute",
  instances: "compute",
  secrets: "capabilities",
  egress: "environment",
  lifecycle: "environment",
  images: "environment",
};

function splitPathAndSearch(
  rawPathname: string,
  rawSearch?: string,
): { pathname: string; search: string } {
  const hashIdx = rawPathname.indexOf("#");
  const withoutHash = hashIdx === -1 ? rawPathname : rawPathname.slice(0, hashIdx);
  const queryIdx = withoutHash.indexOf("?");
  if (queryIdx !== -1) {
    return {
      pathname: withoutHash.slice(0, queryIdx),
      search: rawSearch ?? withoutHash.slice(queryIdx),
    };
  }
  return { pathname: withoutHash, search: rawSearch ?? "" };
}

function normalizeAppPath(rawPathname: string): string {
  let p = rawPathname || "/";
  if (p === "/admin" || p === "/admin/") return "/";
  if (p.startsWith("/admin/")) p = p.slice("/admin".length);
  if (p.length > 1 && p.endsWith("/")) p = p.slice(0, -1);
  return p || "/";
}

function resolveSearchParams(rawPathname: string, rawSearch?: string): URLSearchParams {
  const { pathname, search } = splitPathAndSearch(rawPathname, rawSearch);
  if (search) return new URLSearchParams(search);
  if (rawSearch === undefined && typeof window !== "undefined") {
    const normalized = normalizeAppPath(pathname);
    if (normalizeAppPath(window.location.pathname) === normalized && window.location.search) {
      return new URLSearchParams(window.location.search);
    }
  }
  return new URLSearchParams();
}

function uniqueNamespaces(list: readonly Namespace[]): Namespace[] {
  return Array.from(new Set(list));
}

function normalizeProjectTabParam(raw: string | null): string {
  if (!raw) return "overview";
  return PROJECT_LEGACY_TAB_MAP[raw] ?? raw;
}

function projectDetailNamespaces(params: URLSearchParams): Namespace[] {
  const tab = normalizeProjectTabParam(params.get("tab"));
  const list: Namespace[] = ["projects"];
  if (params.get("oauth")) {
    list.push("capabilities");
  }
  switch (tab) {
    case "members":
      return list;
    case "compute":
      list.push("instances", "machines", "customImages");
      return list;
    case "quota":
      list.push("config", "gatewaySwitches");
      return list;
    case "capabilities":
      list.push("capabilities", "agents", "audit", "config");
      return list;
    case "environment":
      list.push("config", "customImages");
      return list;
    default:
      list.push("modelGateway");
      return list;
  }
}

function platformSettingsNamespaces(params: URLSearchParams): Namespace[] {
  const tab = params.get("tab") || "general";
  switch (tab) {
    case "security":
      return ["platform", "settings", "visibilitySwitches"];
    case "gateway":
      return ["platform", "settings", "gatewaySwitches", "modelGateway"];
    case "sandbox":
      return ["platform", "settings", "machines", "sandboxSwitches"];
    default:
      return ["platform", "settings"];
  }
}

function tenantSettingsNamespaces(params: URLSearchParams): Namespace[] {
  const tab = params.get("tab") || "general";
  switch (tab) {
    case "sso":
      return ["settings", "users"];
    case "security":
      return [
        "settings",
        "gatewaySwitches",
        "modelGateway",
        "sandboxSwitches",
        "visibilitySwitches",
      ];
    default:
      return ["settings"];
  }
}

function platformRuntimesNamespaces(params: URLSearchParams): Namespace[] {
  const tab = params.get("tab") || "versions";
  if (tab === "policy") return ["platform", "agents", "settings"];
  return ["platform"];
}

function appRouteExtras(p: string, params: URLSearchParams): readonly Namespace[] {
  if (p === "/account/api-tokens") return ["apiTokens"];
  if (p === "/account/llm-usage") return ["llmUsage"];
  if (p === "/account/model-keys") return ["modelKeys"];
  if (p === "/account/password" || p === "/account/sessions") return ["auth"];

  if (p === "/platform") return ["platform"];
  if (p === "/platform/agents") return ["platform", "agents"];
  if (p === "/platform/audit") return ["audit", "capabilities", "platform"];
  if (p === "/platform/image-build") return ["platform", "customImages", "settings"];
  if (p === "/platform/plans") return ["platform", "config"];
  if (p === "/platform/pool") return ["platform", "machines"];
  if (p.startsWith("/platform/pool/")) return ["platform", "machines", "sandboxSwitches"];
  if (p === "/platform/projects") return ["platform"];
  if (p === "/platform/runtimes") return platformRuntimesNamespaces(params);
  if (p === "/platform/model-gateway-plugins") {
    return ["platform", "settings", "gatewaySwitches", "modelGateway"];
  }
  if (p === "/platform/settings") return platformSettingsNamespaces(params);
  if (p === "/platform/signup-requests") return ["platform"];
  if (p === "/platform/users") return ["platform", "users"];
  if (p === "/platform/tenants") return ["platform"];

  const tenantMatch = /^\/t\/[^/]+(\/.*)?$/.exec(p);
  if (tenantMatch) {
    const sub = tenantMatch[1] || "";
    if (sub === "" || sub === "/") return ["dashboard"];
    if (sub === "/agents") return ["agents"];
    if (sub === "/audit") return ["audit", "capabilities", "platform"];
    if (sub === "/capabilities") return ["capabilities", "agents", "audit"];
    if (sub === "/eval") return ["agentEval", "instances"];
    if (sub.startsWith("/eval/")) return ["agentEval"];
    if (sub === "/instances") return ["instances", "machines", "customImages"];
    if (sub.startsWith("/instances/")) {
      return [
        "instances",
        "machines",
        "sandboxSwitches",
        "visibilitySwitches",
        "customImages",
        "agents",
        "breakGlass",
      ];
    }
    if (sub === "/nodes" || sub === "/targets") return ["machines"];
    if (sub.startsWith("/targets/")) return ["machines", "sandboxSwitches"];
    if (sub === "/operations" || sub.startsWith("/operations/")) return ["instances"];
    if (sub === "/projects") return ["projects"];
    if (sub.startsWith("/projects/")) return projectDetailNamespaces(params);
    if (sub === "/service-accounts") return ["serviceAccounts", "apiTokens", "projects"];
    if (sub === "/settings") return tenantSettingsNamespaces(params);
    if (sub === "/usage") return ["usage", "llmUsage"];
    if (sub === "/users") return ["users", "projects"];

    if (sub === "/config/custom-images") return ["customImages", "settings"];
    if (sub === "/config/custom-images/new") return ["customImages", "projects"];
    if (sub.startsWith("/config/custom-images/builds/")) return ["customImages"];
    if (sub.startsWith("/config/custom-images/")) return ["customImages", "instances", "projects"];
    if (sub === "/config/egress") return ["config"];
    if (sub === "/config/instance-classes") return ["config", "machines", "projects"];
    if (sub === "/config/lifecycle") return ["config"];
    if (sub === "/config/quotas") return ["config", "customImages", "settings"];
    if (sub === "/config/secrets") return ["config", "projects"];
    if (sub === "/config/model-gateway-policies") {
      return ["modelGateway", "gatewaySwitches", "settings"];
    }
    if (sub === "/config/route-groups") {
      return ["modelGateway", "gatewaySwitches", "projects", "settings"];
    }
    if (sub.startsWith("/config/route-groups/")) return ["modelGateway", "projects"];
    if (
      sub === "/config/model-gateway" ||
      sub.startsWith("/config/model-gateway/") ||
      sub === "/config/model-gateway-health" ||
      sub === "/config/model-gateway-pii" ||
      sub === "/config/model-gateway-plugins"
    ) {
      return ["modelGateway", "config", "gatewaySwitches", "projects", "settings"];
    }
    if (sub === "/config/model-providers") {
      return ["config", "modelGateway", "projects", "settings", "visibilitySwitches"];
    }
    if (sub === "/config/model-virtual-keys") {
      return ["modelKeys", "gatewaySwitches", "modelGateway", "settings"];
    }
  }

  return [];
}

function namespacesForNormalizedPath(p: string, params: URLSearchParams): Namespace[] {
  if (p === "/no-access") return ["common", "auth", "shell"];
  if (AUTH_PATHS.has(p)) return ["common", "auth"];
  if (p.startsWith("/break-glass/")) return ["common", "auth", "breakGlass", "status"];
  return uniqueNamespaces([...SHELL_NAMESPACES, ...appRouteExtras(p, params)]);
}

export function bootNamespacesForPath(rawPathname: string, rawSearch?: string): Namespace[] {
  const { pathname } = splitPathAndSearch(rawPathname, rawSearch);
  return namespacesForNormalizedPath(
    normalizeAppPath(pathname),
    resolveSearchParams(rawPathname, rawSearch),
  );
}

export function routeNamespacesForPath(rawPathname: string, rawSearch?: string): Namespace[] {
  const { pathname } = splitPathAndSearch(rawPathname, rawSearch);
  return namespacesForNormalizedPath(
    normalizeAppPath(pathname),
    resolveSearchParams(rawPathname, rawSearch),
  );
}
