import type { components } from "@opengent/sdk";

import { PLATFORM_POOL_TENANT_ID } from "~/features/audit/auditResourceLink";

type Notification = components["schemas"]["Notification"];

export type NotificationDestination =
  | { to: "/platform/signup-requests" }
  | { to: "/platform/runtimes"; search: { tab: "rollouts" } }
  | { to: "/platform/pool/$targetId"; params: { targetId: string } }
  | {
      to: "/break-glass/$grantId";
      params: { grantId: string };
      search: { tenant: string };
    }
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
      search: {
        tab: "requests" | "rules" | "blocks";
        status?: "pending" | "approved" | "rejected";
      };
    }
  | {
      to: "/t/$tenantSlug/agents";
      params: { tenantSlug: string };
      search: { tab: "requests" };
    }
  | {
      to: "/t/$tenantSlug/config/model-gateway/$providerId";
      params: { tenantSlug: string; providerId: string };
    }
  | { to: "/t/$tenantSlug/config/model-gateway"; params: { tenantSlug: string } }
  | { to: "/t/$tenantSlug/users"; params: { tenantSlug: string } }
  | {
      to: "/t/$tenantSlug/settings";
      params: { tenantSlug: string };
      search?: { tab?: "security" };
    };

function dataString(data: Record<string, unknown> | undefined, key: string): string | undefined {
  const v = data?.[key];
  return typeof v === "string" && v.trim() !== "" ? v : undefined;
}

export type ResolveNotificationOptions = {
  /** 是否为超级管理员（用于平台资源池等跨租户跳转）；缺省时默认 true 以兼容已有调用。 */
  isSuperAdmin?: boolean;
  /** 指定用户在对应租户是否为租户管理员（或超级管理员）；缺省时默认 true 以兼容已有调用。 */
  canManageTenant?: (tenantId: string) => boolean;
  /** 指定用户是否可查看自定义镜像与构建详情（租户管理员、超管或项目管理员）；缺省时回退到 canManageTenant。 */
  canViewCustomImages?: (tenantId: string) => boolean;
  /** 指定用户是否可进入管理台的实例详情页（租户管理员、超管或项目管理员）；缺省时回退到 canViewCustomImages。 */
  canViewInstances?: (tenantId: string) => boolean;
};

export function resolveNotificationLink(
  n: Notification,
  resolveTenantSlug: (tenantId: string) => string | undefined,
  options?: ResolveNotificationOptions,
): NotificationDestination | null {
  if (n.type === "signup.pending") {
    return { to: "/platform/signup-requests" };
  }
  if (n.type === "runtime_rollout.paused") {
    return { to: "/platform/runtimes", search: { tab: "rollouts" } };
  }
  if (!n.tenant_id) return null;

  const data = n.data;
  const grantId = dataString(data, "grant_id");
  const instanceId = dataString(data, "instance_id");
  const targetId = dataString(data, "target_id");
  const buildId = dataString(data, "build_id");
  const imageId = dataString(data, "custom_image_id");
  const providerId = dataString(data, "provider_id");

  // 平台共享资源池目标通知（节点防火墙 / K8s 等）不属于任何租户，跳往平台资源池目标详情页。
  if (n.tenant_id === PLATFORM_POOL_TENANT_ID && targetId) {
    return (options?.isSuperAdmin ?? true)
      ? { to: "/platform/pool/$targetId", params: { targetId } }
      : null;
  }

  // 紧急介入审批/授权通知跳往独立审批页（所有实例所有者均可访问，不依赖租户管理员权限）。
  if (n.type.startsWith("break_glass.") && grantId) {
    return {
      to: "/break-glass/$grantId",
      params: { grantId },
      search: { tenant: n.tenant_id },
    };
  }

  const tenantSlug = resolveTenantSlug(n.tenant_id);
  if (!tenantSlug) return null;
  const isAdmin = options?.canManageTenant ? options.canManageTenant(n.tenant_id) : true;
  const canViewImages = options?.canViewCustomImages
    ? options.canViewCustomImages(n.tenant_id)
    : isAdmin;
  const canViewInstances = options?.canViewInstances
    ? options.canViewInstances(n.tenant_id)
    : canViewImages;

  if (n.type === "break_glass.policy_changed" || n.type === "mcp_endpoint.policy_changed") {
    return isAdmin
      ? { to: "/t/$tenantSlug/settings", params: { tenantSlug }, search: { tab: "security" } }
      : null;
  }

  if (n.type === "custom_image.build_failed" && buildId) {
    return canViewImages
      ? {
          to: "/t/$tenantSlug/config/custom-images/builds/$buildId",
          params: { tenantSlug, buildId },
        }
      : null;
  }
  if (n.type === "custom_image.unavailable") {
    if (instanceId && canViewInstances) {
      return { to: "/t/$tenantSlug/instances/$instanceId", params: { tenantSlug, instanceId } };
    }
    if (imageId) {
      return canViewImages
        ? {
            to: "/t/$tenantSlug/config/custom-images/$imageId",
            params: { tenantSlug, imageId },
          }
        : null;
    }
    return null;
  }
  if (
    instanceId &&
    (n.type.startsWith("break_glass.") ||
      n.type.startsWith("instance.") ||
      n.type === "runtime.blocked")
  ) {
    return canViewInstances
      ? { to: "/t/$tenantSlug/instances/$instanceId", params: { tenantSlug, instanceId } }
      : null;
  }
  if (targetId && (n.type === "node.firewall" || n.type.startsWith("k8s."))) {
    return isAdmin
      ? { to: "/t/$tenantSlug/targets/$targetId", params: { tenantSlug, targetId } }
      : null;
  }
  if (n.type.startsWith("egress.")) {
    if (!isAdmin) return null;
    if (n.type.includes("blocked")) {
      return {
        to: "/t/$tenantSlug/config/egress",
        params: { tenantSlug },
        search: { tab: "blocks" },
      };
    }
    if (n.type.includes("request")) {
      return {
        to: "/t/$tenantSlug/config/egress",
        params: { tenantSlug },
        search: { tab: "requests" },
      };
    }
    return {
      to: "/t/$tenantSlug/config/egress",
      params: { tenantSlug },
      search: { tab: "rules" },
    };
  }
  if (n.type.startsWith("provider.request.")) {
    if (!isAdmin) return null;
    return {
      to: "/t/$tenantSlug/agents",
      params: { tenantSlug },
      search: { tab: "requests" },
    };
  }
  if (n.type.startsWith("model_gateway.")) {
    if (!isAdmin) return null;
    if (providerId) {
      return {
        to: "/t/$tenantSlug/config/model-gateway/$providerId",
        params: { tenantSlug, providerId },
      };
    }
    return { to: "/t/$tenantSlug/config/model-gateway", params: { tenantSlug } };
  }
  if (n.type === "member.joined") {
    return isAdmin ? { to: "/t/$tenantSlug/users", params: { tenantSlug } } : null;
  }
  if (n.type.startsWith("tenant.")) {
    return isAdmin ? { to: "/t/$tenantSlug/settings", params: { tenantSlug } } : null;
  }
  if (buildId) {
    return canViewImages
      ? {
          to: "/t/$tenantSlug/config/custom-images/builds/$buildId",
          params: { tenantSlug, buildId },
        }
      : null;
  }
  if (instanceId) {
    return canViewInstances
      ? { to: "/t/$tenantSlug/instances/$instanceId", params: { tenantSlug, instanceId } }
      : null;
  }
  if (targetId) {
    return isAdmin
      ? { to: "/t/$tenantSlug/targets/$targetId", params: { tenantSlug, targetId } }
      : null;
  }
  if (imageId) {
    return canViewImages
      ? {
          to: "/t/$tenantSlug/config/custom-images/$imageId",
          params: { tenantSlug, imageId },
        }
      : null;
  }
  return null;
}
