import { can, isTenantAdmin } from "~/features/access/permissions";
import type { CustomImage } from "~/features/custom-images/api";
import { useCurrentAccess } from "~/features/shell/context";

/**
 * 自定义镜像的界面权限（plan-custom-images.md 3.1，只控制显隐，鉴权在后端）：租户管理员管理全部镜像并审批修订；
 * 项目管理员只管理所管理项目的项目自用镜像，租户公用镜像只读。
 */
export function useCanManageImage(img: Pick<CustomImage, "scope" | "project_id">): boolean {
  const access = useCurrentAccess();
  return (
    access !== null &&
    can(access, "custom_image.manage", {
      projectId: img.scope === "project" ? img.project_id : undefined,
    })
  );
}

export function useCanApproveImages(): boolean {
  const access = useCurrentAccess();
  return access !== null && can(access, "custom_image.approve");
}

/** 豁免扫描阻断只限租户管理员（与审批相同的角色，plan-custom-images.md 6.1）。 */
export function useCanWaiveScan(): boolean {
  return useCanApproveImages();
}

/** 是否可以新建镜像：租户管理员（租户公用或任意项目），或至少管理一个项目的项目管理员（项目自用）。 */
export function useCanCreateImage(): boolean {
  const access = useCurrentAccess();
  return (
    access !== null && (can(access, "custom_image.manage") || access.managedProjectIds.length > 0)
  );
}

/** 新建镜像时可选的范围：租户管理员可以建租户公用镜像与任意项目的项目自用镜像；项目管理员只能选所管理的项目。 */
export function useImageScopes(): { tenantScope: boolean; projectIds: readonly string[] | "all" } {
  const access = useCurrentAccess();
  if (!access) return { tenantScope: false, projectIds: [] };
  if (isTenantAdmin(access)) return { tenantScope: true, projectIds: "all" };
  return { tenantScope: false, projectIds: access.managedProjectIds };
}
