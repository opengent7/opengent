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

function normalizeAppPath(rawPathname: string): string {
  let p = rawPathname || "/";
  if (p === "/admin" || p === "/admin/") return "/";
  if (p.startsWith("/admin/")) p = p.slice("/admin".length);
  if (p.length > 1 && p.endsWith("/")) p = p.slice(0, -1);
  return p || "/";
}

function uniqueNamespaces(list: readonly Namespace[]): Namespace[] {
  return Array.from(new Set(list));
}

function appRouteExtras(p: string): readonly Namespace[] {
  if (p === "/account/api-tokens") return ["apiTokens"];
  if (p === "/account/llm-usage") return ["llmUsage", "usage"];
  if (p === "/account/model-keys") return ["modelKeys"];
  if (p === "/account/password" || p === "/account/sessions") return ["auth"];

  if (p === "/platform") return ["platform"];
  if (p === "/platform/agents") return ["platform", "agents", "visibilitySwitches"];
  if (p === "/platform/audit") return ["audit", "capabilities", "platform"];
  if (p === "/platform/image-build") return ["platform", "customImages", "settings"];
  if (p === "/platform/plans") return ["platform", "config"];
  if (p === "/platform/pool" || p.startsWith("/platform/pool/")) {
    return ["platform", "machines", "sandboxSwitches"];
  }
  if (p === "/platform/projects") return ["platform", "projects"];
  if (p === "/platform/runtimes") return ["platform", "machines", "agents", "settings"];
  if (p === "/platform/settings" || p === "/platform/model-gateway-plugins") {
    return [
      "platform",
      "settings",
      "gatewaySwitches",
      "sandboxSwitches",
      "visibilitySwitches",
      "modelGateway",
      "agents",
      "config",
      "customImages",
      "machines",
    ];
  }
  if (p === "/platform/signup-requests" || p === "/platform/users") return ["platform", "users"];
  if (p === "/platform/tenants") return ["platform", "settings"];

  const tenantMatch = /^\/t\/[^/]+(\/.*)?$/.exec(p);
  if (tenantMatch) {
    const sub = tenantMatch[1] || "";
    if (sub === "" || sub === "/") return ["dashboard"];
    if (sub === "/agents") return ["agents", "visibilitySwitches"];
    if (sub === "/audit") return ["audit", "capabilities", "platform"];
    if (sub === "/capabilities") return ["capabilities", "agents", "audit"];
    if (sub === "/eval" || sub.startsWith("/eval/")) return ["agentEval", "instances"];
    if (sub === "/instances") {
      return ["instances", "machines", "sandboxSwitches", "visibilitySwitches", "customImages"];
    }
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
    if (sub === "/nodes" || sub === "/targets" || sub.startsWith("/targets/")) {
      return ["machines", "platform", "sandboxSwitches"];
    }
    if (sub === "/operations" || sub.startsWith("/operations/")) return ["instances"];
    if (sub === "/projects") {
      return [
        "projects",
        "capabilities",
        "config",
        "customImages",
        "gatewaySwitches",
        "machines",
        "modelGateway",
        "instances",
      ];
    }
    if (sub.startsWith("/projects/")) {
      return [
        "projects",
        "capabilities",
        "config",
        "customImages",
        "gatewaySwitches",
        "machines",
        "modelGateway",
        "instances",
        "agents",
        "audit",
      ];
    }
    if (sub === "/service-accounts") return ["serviceAccounts", "apiTokens", "projects"];
    if (sub === "/settings") {
      return [
        "settings",
        "gatewaySwitches",
        "sandboxSwitches",
        "users",
        "visibilitySwitches",
        "modelGateway",
      ];
    }
    if (sub === "/usage") return ["usage", "llmUsage"];
    if (sub === "/users") return ["users", "projects"];

    if (sub === "/config/custom-images" || sub.startsWith("/config/custom-images/")) {
      return ["customImages", "config", "instances", "machines", "projects", "settings"];
    }
    if (sub === "/config/egress") return ["config", "machines"];
    if (sub === "/config/instance-classes") return ["config", "machines", "projects"];
    if (sub === "/config/lifecycle") return ["config"];
    if (sub === "/config/quotas") return ["config", "customImages", "settings"];
    if (sub === "/config/secrets") return ["config", "projects"];
    if (
      sub === "/config/model-gateway" ||
      sub.startsWith("/config/model-gateway/") ||
      sub === "/config/model-gateway-health" ||
      sub === "/config/model-gateway-pii" ||
      sub === "/config/model-gateway-plugins" ||
      sub === "/config/model-gateway-policies" ||
      sub === "/config/route-groups" ||
      sub.startsWith("/config/route-groups/")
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

function namespacesForNormalizedPath(p: string): Namespace[] {
  if (p === "/no-access") return ["common", "auth", "shell"];
  if (AUTH_PATHS.has(p)) return ["common", "auth"];
  if (p.startsWith("/break-glass/")) return ["common", "auth", "breakGlass", "status"];
  return uniqueNamespaces([...SHELL_NAMESPACES, ...appRouteExtras(p)]);
}

export function bootNamespacesForPath(rawPathname: string): Namespace[] {
  return namespacesForNormalizedPath(normalizeAppPath(rawPathname));
}

export function routeNamespacesForPath(rawPathname: string): Namespace[] {
  return namespacesForNormalizedPath(normalizeAppPath(rawPathname));
}
