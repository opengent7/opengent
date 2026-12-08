import type { components } from "@opengent/sdk";

type Notification = components["schemas"]["Notification"];

export type NotificationDestination =
  | { to: "/platform/signup-requests" }
  | { to: "/platform/runtimes" }
  | {
      to: "/t/$tenantSlug/instances/$instanceId";
      params: { tenantSlug: string; instanceId: string };
    }
  | { to: "/t/$tenantSlug/targets/$targetId"; params: { tenantSlug: string; targetId: string } }
  | {
      to: "/t/$tenantSlug/config/custom-images/builds/$buildId";
      params: { tenantSlug: string; buildId: string };
    }
  | {
      to: "/t/$tenantSlug/config/custom-images/$imageId";
      params: { tenantSlug: string; imageId: string };
    }
  | {
      to: "/t/$tenantSlug/config/egress";
      params: { tenantSlug: string };
      search: { tab: "requests" | "rules" };
    }
  | {
      to: "/t/$tenantSlug/agents";
      params: { tenantSlug: string };
      search: { tab: "requests" };
    }
  | { to: "/t/$tenantSlug/config/model-gateway"; params: { tenantSlug: string } }
  | { to: "/t/$tenantSlug/users"; params: { tenantSlug: string } }
  | { to: "/t/$tenantSlug/settings"; params: { tenantSlug: string } };

function dataString(data: Record<string, unknown> | undefined, key: string): string | undefined {
  const v = data?.[key];
  return typeof v === "string" && v.trim() !== "" ? v : undefined;
}

export function resolveNotificationLink(
  n: Notification,
  resolveTenantSlug: (tenantId: string) => string | undefined,
): NotificationDestination | null {
  if (n.type === "signup.pending") {
    return { to: "/platform/signup-requests" };
  }
  if (n.type === "runtime_rollout.paused") {
    return { to: "/platform/runtimes" };
  }
  if (!n.tenant_id) return null;
  const tenantSlug = resolveTenantSlug(n.tenant_id);
  if (!tenantSlug) return null;

  const data = n.data;
  const instanceId = dataString(data, "instance_id");
  const targetId = dataString(data, "target_id");
  const buildId = dataString(data, "build_id");
  const imageId = dataString(data, "custom_image_id");

  if (n.type === "custom_image.build_failed" && buildId) {
    return {
      to: "/t/$tenantSlug/config/custom-images/builds/$buildId",
      params: { tenantSlug, buildId },
    };
  }
  if (n.type === "custom_image.unavailable") {
    if (instanceId) {
      return { to: "/t/$tenantSlug/instances/$instanceId", params: { tenantSlug, instanceId } };
    }
    if (imageId) {
      return {
        to: "/t/$tenantSlug/config/custom-images/$imageId",
        params: { tenantSlug, imageId },
      };
    }
  }
  if (
    instanceId &&
    (n.type.startsWith("break_glass.") ||
      n.type.startsWith("instance.") ||
      n.type === "runtime.blocked")
  ) {
    return { to: "/t/$tenantSlug/instances/$instanceId", params: { tenantSlug, instanceId } };
  }
  if (targetId && (n.type === "node.firewall" || n.type.startsWith("k8s."))) {
    return { to: "/t/$tenantSlug/targets/$targetId", params: { tenantSlug, targetId } };
  }
  if (n.type.startsWith("egress.")) {
    return {
      to: "/t/$tenantSlug/config/egress",
      params: { tenantSlug },
      search: { tab: n.type.includes("request") ? "requests" : "rules" },
    };
  }
  if (n.type.startsWith("provider.request.")) {
    return {
      to: "/t/$tenantSlug/agents",
      params: { tenantSlug },
      search: { tab: "requests" },
    };
  }
  if (n.type.startsWith("model_gateway.")) {
    return { to: "/t/$tenantSlug/config/model-gateway", params: { tenantSlug } };
  }
  if (n.type === "member.joined") {
    return { to: "/t/$tenantSlug/users", params: { tenantSlug } };
  }
  if (n.type.startsWith("tenant.")) {
    return { to: "/t/$tenantSlug/settings", params: { tenantSlug } };
  }
  if (buildId) {
    return {
      to: "/t/$tenantSlug/config/custom-images/builds/$buildId",
      params: { tenantSlug, buildId },
    };
  }
  if (instanceId) {
    return { to: "/t/$tenantSlug/instances/$instanceId", params: { tenantSlug, instanceId } };
  }
  if (targetId) {
    return { to: "/t/$tenantSlug/targets/$targetId", params: { tenantSlug, targetId } };
  }
  if (imageId) {
    return {
      to: "/t/$tenantSlug/config/custom-images/$imageId",
      params: { tenantSlug, imageId },
    };
  }
  return null;
}
