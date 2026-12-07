import { useQuery } from "@tanstack/react-query";

import { can, isTenantAdmin } from "~/features/access/permissions";
import type { CustomImage } from "~/features/custom-images/api";
import { imageBuildSettingsQuery } from "~/features/platform/api";
import { useCurrentAccess } from "~/features/shell/context";

/** 非该租户管理员的超级管理员在平台开启只读策略时不可写；设置拉取失败时不拦截界面，以服务端为准。 */
export function useImageReadOnly(): boolean {
  const access = useCurrentAccess();
  const viaPlatform = access?.viaPlatform === true;
  const settings = useQuery({ ...imageBuildSettingsQuery(), enabled: viaPlatform });
  return viaPlatform && settings.data?.super_admin_tenant_image_access === "read_only";
}

export function useCanViewImageBuilds(img: Pick<CustomImage, "scope" | "project_id">): boolean {
  const access = useCurrentAccess();
  return (
    access !== null &&
    can(access, "custom_image.manage", {
      projectId: img.scope === "project" ? img.project_id : undefined,
    })
  );
}

export function useCanManageImage(img: Pick<CustomImage, "scope" | "project_id">): boolean {
  const canView = useCanViewImageBuilds(img);
  const readOnly = useImageReadOnly();
  return canView && !readOnly;
}

export function useCanApproveImages(): boolean {
  const access = useCurrentAccess();
  const readOnly = useImageReadOnly();
  return access !== null && !readOnly && can(access, "custom_image.approve");
}

export function useCanWaiveScan(): boolean {
  return useCanApproveImages();
}

export function useCanCreateImage(): boolean {
  const access = useCurrentAccess();
  const readOnly = useImageReadOnly();
  return (
    access !== null &&
    !readOnly &&
    (can(access, "custom_image.manage") || access.managedProjectIds.length > 0)
  );
}

export function useImageScopes(): { tenantScope: boolean; projectIds: readonly string[] | "all" } {
  const access = useCurrentAccess();
  const readOnly = useImageReadOnly();
  if (!access || readOnly) return { tenantScope: false, projectIds: [] };
  if (isTenantAdmin(access)) return { tenantScope: true, projectIds: "all" };
  return { tenantScope: false, projectIds: access.managedProjectIds };
}
