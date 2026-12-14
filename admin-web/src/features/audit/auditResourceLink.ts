import { can, type TenantAccess } from "~/features/access/permissions";

export type AuditResourceTarget =
  | {
      to: "/t/$tenantSlug/instances/$instanceId";
      params: { tenantSlug: string; instanceId: string };
    }
  | { to: "/t/$tenantSlug/projects/$projectId"; params: { tenantSlug: string; projectId: string } }
  | { to: "/t/$tenantSlug/targets/$targetId"; params: { tenantSlug: string; targetId: string } }
  | {
      to: "/t/$tenantSlug/config/custom-images/$imageId";
      params: { tenantSlug: string; imageId: string };
    }
  | {
      to: "/t/$tenantSlug/config/custom-images/builds/$buildId";
      params: { tenantSlug: string; buildId: string };
    }
  | {
      to: "/t/$tenantSlug/config/model-gateway/$providerId";
      params: { tenantSlug: string; providerId: string };
    }
  | {
      to: "/t/$tenantSlug/config/route-groups/$routeGroupId";
      params: { tenantSlug: string; routeGroupId: string };
    }
  | {
      to: "/t/$tenantSlug/operations/$operationId";
      params: { tenantSlug: string; operationId: string };
    }
  | {
      to: "/t/$tenantSlug/service-accounts";
      params: { tenantSlug: string };
      search: { account: string };
    }
  | {
      to: "/t/$tenantSlug/settings";
      params: { tenantSlug: string };
      search?: { tab: "general" | "sso" | "integrations" };
    }
  | {
      to: "/t/$tenantSlug/users";
      params: { tenantSlug: string };
      search: { tab: "members" | "invitations" };
    }
  | {
      to: "/t/$tenantSlug/config/egress";
      params: { tenantSlug: string };
      search: { tab: "rules" | "requests" };
    }
  | {
      to: "/t/$tenantSlug/eval/suites/$suiteId";
      params: { tenantSlug: string; suiteId: string };
    }
  | {
      to: "/t/$tenantSlug/eval/runs/$runId";
      params: { tenantSlug: string; runId: string };
    }
  | { to: "/t/$tenantSlug"; params: { tenantSlug: string } }
  | { to: "/platform/pool/$targetId"; params: { targetId: string } }
  | { to: "/platform/runtimes"; search?: { tab: "rollouts" } }
  | { to: "/platform/plans" }
  | { to: "/platform/signup-requests" };

export const PLATFORM_POOL_TENANT_ID = "tnt_0000000000000000000000000p";

/**
 * 将租户审计日志中的 `(resource_type, resource_id)` 映射为站内深链；
 * 严格按当前访问上下文权限裁剪（例如 auditor 无权查看实例/项目详情时返回 null）。
 */
export function auditResourceLink(
  resourceType: string,
  resourceId: string | undefined,
  tenantSlug: string | undefined,
  access: TenantAccess | null,
): AuditResourceTarget | null {
  if (!resourceId || !tenantSlug || !access) return null;
  switch (resourceType) {
    case "instance":
      return can(access, "instances.view")
        ? {
            to: "/t/$tenantSlug/instances/$instanceId",
            params: { tenantSlug, instanceId: resourceId },
          }
        : null;
    case "project":
      return can(access, "project.manage", { projectId: resourceId })
        ? {
            to: "/t/$tenantSlug/projects/$projectId",
            params: { tenantSlug, projectId: resourceId },
          }
        : null;
    case "target":
      return can(access, "machines.view")
        ? {
            to: "/t/$tenantSlug/targets/$targetId",
            params: { tenantSlug, targetId: resourceId },
          }
        : null;
    case "custom_image":
      return can(access, "custom_images.view")
        ? {
            to: "/t/$tenantSlug/config/custom-images/$imageId",
            params: { tenantSlug, imageId: resourceId },
          }
        : null;
    case "custom_image_build":
      return can(access, "custom_images.view")
        ? {
            to: "/t/$tenantSlug/config/custom-images/builds/$buildId",
            params: { tenantSlug, buildId: resourceId },
          }
        : null;
    case "model_gateway_provider":
      return can(access, "model_gateway.manage")
        ? {
            to: "/t/$tenantSlug/config/model-gateway/$providerId",
            params: { tenantSlug, providerId: resourceId },
          }
        : null;
    case "model_route_group":
      return can(access, "model_gateway.manage")
        ? {
            to: "/t/$tenantSlug/config/route-groups/$routeGroupId",
            params: { tenantSlug, routeGroupId: resourceId },
          }
        : null;
    case "operation":
      return can(access, "instances.view")
        ? {
            to: "/t/$tenantSlug/operations/$operationId",
            params: { tenantSlug, operationId: resourceId },
          }
        : null;
    case "service_account":
      return can(access, "service_accounts.view")
        ? {
            to: "/t/$tenantSlug/service-accounts",
            params: { tenantSlug },
            search: { account: resourceId },
          }
        : null;
    case "tenant_domain":
      return can(access, "settings.view")
        ? {
            to: "/t/$tenantSlug/settings",
            params: { tenantSlug },
            search: { tab: "sso" },
          }
        : null;
    case "alert_channel":
    case "otlp_exporter":
      return can(access, "settings.view")
        ? {
            to: "/t/$tenantSlug/settings",
            params: { tenantSlug },
            search: { tab: "integrations" },
          }
        : null;
    case "tenant":
      return can(access, "settings.view")
        ? {
            to: "/t/$tenantSlug/settings",
            params: { tenantSlug },
          }
        : null;
    case "user":
    case "member":
      return can(access, "users.view")
        ? {
            to: "/t/$tenantSlug/users",
            params: { tenantSlug },
            search: { tab: "members" },
          }
        : null;
    case "invitation":
      return can(access, "users.view")
        ? {
            to: "/t/$tenantSlug/users",
            params: { tenantSlug },
            search: { tab: "invitations" },
          }
        : null;
    case "egress_rule":
      return can(access, "config.view")
        ? {
            to: "/t/$tenantSlug/config/egress",
            params: { tenantSlug },
            search: { tab: "rules" },
          }
        : null;
    case "egress_rule_request":
      return can(access, "config.view")
        ? {
            to: "/t/$tenantSlug/config/egress",
            params: { tenantSlug },
            search: { tab: "requests" },
          }
        : null;
    case "eval_suite":
      return can(access, "eval.manage")
        ? {
            to: "/t/$tenantSlug/eval/suites/$suiteId",
            params: { tenantSlug, suiteId: resourceId },
          }
        : null;
    case "eval_run":
      return can(access, "eval.manage")
        ? {
            to: "/t/$tenantSlug/eval/runs/$runId",
            params: { tenantSlug, runId: resourceId },
          }
        : null;
    default:
      return null;
  }
}

/**
 * 平台跨租户审计日志（仅超管可见）的资源深链解析：
 * 支持平台级资源、资源池目标，以及已知租户 slug 对应的租户内资源深链。
 */
export function platformAuditResourceLink(
  resourceType: string,
  resourceId: string | undefined,
  tenantId: string | undefined,
  tenantSlug: string | undefined,
): AuditResourceTarget | null {
  if (!resourceId) return null;
  if (tenantId === PLATFORM_POOL_TENANT_ID && resourceType === "target") {
    return { to: "/platform/pool/$targetId", params: { targetId: resourceId } };
  }
  switch (resourceType) {
    case "runtime_version":
      return { to: "/platform/runtimes" };
    case "runtime_rollout":
      return { to: "/platform/runtimes", search: { tab: "rollouts" } };
    case "plan":
      return { to: "/platform/plans" };
    case "signup_request":
      return { to: "/platform/signup-requests" };
    default:
      break;
  }
  if (!tenantSlug) return null;
  if (resourceType === "tenant") {
    return { to: "/t/$tenantSlug", params: { tenantSlug } };
  }
  const superAccess: TenantAccess = {
    tenant: {
      id: tenantId ?? "",
      slug: tenantSlug,
      name: tenantSlug,
      status: "active",
    },
    isSuperAdmin: true,
    tenantRole: "tenant_admin",
    viaPlatform: true,
    managedProjectIds: [],
  };
  return auditResourceLink(resourceType, resourceId, tenantSlug, superAccess);
}
