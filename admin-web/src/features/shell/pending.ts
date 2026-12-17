import { useQuery } from "@tanstack/react-query";

import { can, isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { providerRequestsPendingCountQuery } from "~/features/agents/api";
import { egressPendingCountQuery } from "~/features/config/api";
import { customImagesQuery } from "~/features/custom-images/api";
import { useCanApproveImages } from "~/features/custom-images/useImageAccess";
import { PENDING_COUNT_STALE_MS } from "~/features/dashboard/api";
import { platformOverviewQuery } from "~/features/platform/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

/**
 * 统一读取租户侧待审批计数，供侧边栏角标、SectionTabs 角标与仪表盘待办卡片共享同一缓存。
 */
export function useTenantPendingCounts(access: TenantAccess | null) {
  const tenant = access?.tenant.slug ?? "";
  const deletingRestricted = Boolean(
    access && access.tenant.status === "deleting" && !access.isSuperAdmin,
  );
  const canEgress = Boolean(access && !deletingRestricted && can(access, "config.view"));
  const canProviderRequests = Boolean(access && !deletingRestricted && isTenantAdmin(access));
  const canImageApprovals = useCanApproveImages() && !deletingRestricted;

  const egressQuery = useQuery({
    ...egressPendingCountQuery(tenant),
    staleTime: PENDING_COUNT_STALE_MS,
    enabled: canEgress && Boolean(tenant),
  });
  const providerRequestsQuery = useQuery({
    ...providerRequestsPendingCountQuery(tenant),
    enabled: canProviderRequests && Boolean(tenant),
  });
  const imageApprovalsQuery = useQuery({
    ...customImagesQuery(tenant),
    staleTime: PENDING_COUNT_STALE_MS,
    refetchOnWindowFocus: false,
    enabled: canImageApprovals && Boolean(tenant),
    select: (data) => data.items.filter((img) => img.pending_revisions > 0).length,
  });

  const egress = canEgress ? (egressQuery.data ?? 0) : 0;
  const providerRequests = canProviderRequests ? (providerRequestsQuery.data ?? 0) : 0;
  const customImages = canImageApprovals ? (imageApprovalsQuery.data ?? 0) : 0;
  const total = egress + providerRequests + customImages;
  const isPending =
    (canEgress && egressQuery.isPending) ||
    (canProviderRequests && providerRequestsQuery.isPending) ||
    (canImageApprovals && imageApprovalsQuery.isPending);
  const error =
    (canEgress ? egressQuery.error : null) ??
    (canProviderRequests ? providerRequestsQuery.error : null) ??
    (canImageApprovals ? imageApprovalsQuery.error : null) ??
    null;

  return {
    hasScope: canEgress || canProviderRequests || canImageApprovals,
    egress,
    providerRequests,
    customImages,
    total,
    isPending,
    error,
    refetchAll: () => {
      if (canEgress) void egressQuery.refetch();
      if (canProviderRequests) void providerRequestsQuery.refetch();
      if (canImageApprovals) void imageApprovalsQuery.refetch();
    },
  };
}

/**
 * 复用平台概览聚合查询（30s 刷新且不触发跨租户列表审计），供平台侧边栏与 SectionTabs 展示注册待审角标。
 */
export function usePlatformPendingCounts(enabled: boolean) {
  const { timeZone } = useTimeZoneFormats();
  const overview = useQuery({
    ...platformOverviewQuery(timeZone, 7),
    staleTime: PENDING_COUNT_STALE_MS,
    refetchInterval: false,
    refetchOnWindowFocus: false,
    enabled,
  });
  return {
    signupRequests: enabled ? (overview.data?.counts.signup_requests_pending ?? 0) : 0,
  };
}
