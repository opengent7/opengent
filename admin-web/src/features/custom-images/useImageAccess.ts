import { useQuery } from "@tanstack/react-query";

import { can, isTenantAdmin } from "~/features/access/permissions";
import type { CustomImage } from "~/features/custom-images/api";
import { imageBuildSettingsQuery } from "~/features/platform/api";
import { useCurrentAccess } from "~/features/shell/context";

export type ImageAccessStatus = "full" | "read_only" | "pending" | "error";

export const IMAGE_ACCESS_STALE_MS = 5 * 60_000;

export function useImageAccessStatus(enabled = true): ImageAccessStatus {
  const access = useCurrentAccess();
  const viaPlatform = access?.viaPlatform === true;
  const settings = useQuery({
    ...imageBuildSettingsQuery(),
    enabled: enabled && viaPlatform,
    retry: false,
    retryOnMount: false,
    refetchOnWindowFocus: false,
    staleTime: IMAGE_ACCESS_STALE_MS,
  });
  if (!viaPlatform) return "full";
  if (settings.isPending) return "pending";
  if (settings.isError) return "error";
  return settings.data?.super_admin_tenant_image_access === "read_only" ? "read_only" : "full";
}

export function useImageReadOnly(enabled = true): boolean {
  return useImageAccessStatus(enabled) === "read_only";
}

export function useImageWriteBlocked(enabled = true): boolean {
  return useImageAccessStatus(enabled) !== "full";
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
  const blocked = useImageWriteBlocked(canView);
  return canView && !blocked;
}

export function useCanApproveImages(enabled = true): boolean {
  const access = useCurrentAccess();
  const eligible = enabled && access !== null && can(access, "custom_image.approve");
  const blocked = useImageWriteBlocked(eligible);
  return eligible && !blocked;
}

export function useCanCreateImage(): boolean {
  const access = useCurrentAccess();
  const eligible =
    access !== null && (can(access, "custom_image.manage") || access.managedProjectIds.length > 0);
  const blocked = useImageWriteBlocked(eligible);
  return eligible && !blocked;
}

export function useCanReadImageRevisions(
  img: Pick<CustomImage, "scope" | "project_id" | "allowed_project_ids">,
): boolean {
  const access = useCurrentAccess();
  if (!access) return false;
  if (isTenantAdmin(access)) return true;
  if (img.scope === "project") {
    return Boolean(img.project_id && access.managedProjectIds.includes(img.project_id));
  }
  const allowed = img.allowed_project_ids ?? [];
  return allowed.length === 0
    ? access.managedProjectIds.length > 0
    : allowed.some((id) => access.managedProjectIds.includes(id));
}

export function useImageScopes(): { tenantScope: boolean; projectIds: readonly string[] | "all" } {
  const access = useCurrentAccess();
  const blocked = useImageWriteBlocked(access !== null);
  if (!access || blocked) return { tenantScope: false, projectIds: [] };
  if (isTenantAdmin(access)) return { tenantScope: true, projectIds: "all" };
  return { tenantScope: false, projectIds: access.managedProjectIds };
}
