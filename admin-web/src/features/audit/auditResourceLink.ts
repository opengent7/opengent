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
      to: "/t/$tenantSlug/config/route-groups/$groupId";
      params: { tenantSlug: string; groupId: string };
    }
  | {
      to: "/t/$tenantSlug/operations/$operationId";
      params: { tenantSlug: string; operationId: string };
    };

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
            to: "/t/$tenantSlug/config/route-groups/$groupId",
            params: { tenantSlug, groupId: resourceId },
          }
        : null;
    case "operation":
      return can(access, "instances.view")
        ? {
            to: "/t/$tenantSlug/operations/$operationId",
            params: { tenantSlug, operationId: resourceId },
          }
        : null;
    default:
      return null;
  }
}
