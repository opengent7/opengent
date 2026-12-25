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
  "/no-access",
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
  if (p === "/platform/image-build") return ["platform", "customImages"];
  if (p === "/platform/plans") return ["platform"];
  if (p === "/platform/pool" || p.startsWith("/platform/pool/")) {
    return ["platform", "machines", "sandboxSwitches"];
  }
  if (p === "/platform/projects") return ["platform", "projects"];
  if (p === "/platform/runtimes") return ["platform", "machines"];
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
    ];
  }
  if (p === "/platform/signup-requests" || p === "/platform/users") return ["platform", "users"];
  if (p === "/platform/tenants") return ["platform", "settings"];

  const tenantMatch = /^\/t\/[^/]+(\/.*)?$/.exec(p);
  if (tenantMatch) {
    const sub = tenantMatch[1] || "";
    if (sub === "" || sub === "/") return ["dashboard", "audit", "instances"];
    if (sub === "/agents") return ["agents", "visibilitySwitches"];
    if (sub === "/audit") return ["audit", "capabilities", "platform"];
    if (sub === "/capabilities") return ["capabilities", "agents"];
    if (sub === "/eval" || sub.startsWith("/eval/")) return ["agentEval", "instances"];
    if (sub === "/instances" || sub.startsWith("/instances/")) {
      return ["instances", "machines", "sandboxSwitches", "visibilitySwitches", "customImages"];
    }
    if (sub === "/nodes" || sub === "/targets" || sub.startsWith("/targets/")) {
      return ["machines", "platform", "sandboxSwitches"];
    }
    if (sub === "/operations" || sub.startsWith("/operations/")) return ["instances"];
    if (sub === "/projects" || sub.startsWith("/projects/")) {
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
    if (sub === "/service-accounts") return ["serviceAccounts"];
    if (sub === "/settings") {
      return ["settings", "gatewaySwitches", "sandboxSwitches", "users", "visibilitySwitches"];
    }
    if (sub === "/usage") return ["usage", "llmUsage"];
    if (sub === "/users") return ["users"];

    if (sub === "/config/custom-images" || sub.startsWith("/config/custom-images/")) {
      return ["customImages", "config", "instances", "settings"];
    }
    if (sub === "/config/egress" || sub === "/config/instance-classes") {
      return ["config", "machines"];
    }
    if (sub === "/config/lifecycle" || sub === "/config/quotas" || sub === "/config/secrets") {
      return ["config"];
    }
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
      return ["modelGateway", "config", "gatewaySwitches", "settings"];
    }
    if (sub === "/config/model-providers") {
      return ["config", "modelGateway", "visibilitySwitches"];
    }
    if (sub === "/config/model-virtual-keys") return ["modelKeys"];
  }

  return [];
}

export function bootNamespacesForPath(rawPathname: string): Namespace[] {
  const p = normalizeAppPath(rawPathname);
  if (AUTH_PATHS.has(p)) return ["common", "auth"];
  if (p.startsWith("/break-glass/")) return ["common", "breakGlass", "status"];
  const extras = appRouteExtras(p);
  if (extras[0] === "dashboard") {
    return uniqueNamespaces([...SHELL_NAMESPACES, "dashboard"]);
  }
  return uniqueNamespaces([...SHELL_NAMESPACES, ...extras]);
}

export function routeNamespacesForPath(rawPathname: string): Namespace[] {
  const p = normalizeAppPath(rawPathname);
  if (AUTH_PATHS.has(p)) return ["common", "auth"];
  if (p.startsWith("/break-glass/")) return ["common", "breakGlass", "status"];
  return uniqueNamespaces([...SHELL_NAMESPACES, ...appRouteExtras(p)]);
}
