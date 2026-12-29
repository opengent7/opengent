import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { can, isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { providerRequestsPendingCountQuery } from "~/features/agents/api";
import { egressPendingCountQuery } from "~/features/config/api";
import { customImagesQuery } from "~/features/custom-images/api";
import { useCanApproveImages } from "~/features/custom-images/useImageAccess";
import { PENDING_COUNT_STALE_MS } from "~/features/dashboard/api";
import { signupRequestsQuery } from "~/features/platform/api";

export type PendingCountScope = "egress" | "providerRequests" | "customImages";

export const PENDING_DEFER_FALLBACK_MS = 150;

let deferPendingOverride: boolean | undefined;

export function setPendingDeferEnabledForTest(enabled: boolean | undefined): void {
  deferPendingOverride = enabled;
}

function isPendingDeferEnabled(): boolean {
  if (deferPendingOverride !== undefined) return deferPendingOverride;
  return import.meta.env.MODE !== "test";
}

function useDeferredPendingReady(active: boolean, scopeKey: string): boolean {
  const defer = isPendingDeferEnabled();
  const [readyKey, setReadyKey] = useState<string | null>(() =>
    !defer && active ? scopeKey : null,
  );
  const ready = !defer || (active && readyKey === scopeKey);

  useEffect(() => {
    if (!defer || !active || readyKey === scopeKey) return;
    let cancelled = false;
    let idleId: number | undefined;
    let timerId: ReturnType<typeof setTimeout> | undefined;
    const markReady = () => {
      if (!cancelled) setReadyKey(scopeKey);
    };
    if (typeof requestIdleCallback === "function") {
      idleId = requestIdleCallback(markReady, { timeout: PENDING_DEFER_FALLBACK_MS });
    } else {
      timerId = setTimeout(markReady, PENDING_DEFER_FALLBACK_MS);
    }
    return () => {
      cancelled = true;
      if (idleId !== undefined && typeof cancelIdleCallback === "function") {
        cancelIdleCallback(idleId);
      }
      if (timerId !== undefined) clearTimeout(timerId);
    };
  }, [active, defer, readyKey, scopeKey]);

  return active && ready;
}

export function useTenantPendingCounts(
  access: TenantAccess | null,
  options?: { scopes?: readonly PendingCountScope[] },
) {
  const tenant = access?.tenant.slug ?? "";
  const deletingRestricted = Boolean(
    access && access.tenant.status === "deleting" && !access.isSuperAdmin,
  );
  const scopes = options?.scopes;
  const includeEgress = !scopes || scopes.includes("egress");
  const includeProviderRequests = !scopes || scopes.includes("providerRequests");
  const includeCustomImages = !scopes || scopes.includes("customImages");

  const canEgress = Boolean(
    includeEgress && access && !deletingRestricted && can(access, "config.view"),
  );
  const canProviderRequests = Boolean(
    includeProviderRequests && access && !deletingRestricted && isTenantAdmin(access),
  );
  const canAttemptImageApprovals = Boolean(
    includeCustomImages && access && !deletingRestricted && can(access, "custom_image.approve"),
  );
  const ready = useDeferredPendingReady(
    Boolean(tenant) && (canEgress || canProviderRequests || canAttemptImageApprovals),
    tenant,
  );
  const canImageApprovals =
    useCanApproveImages(canAttemptImageApprovals && ready) && !deletingRestricted;

  const egressQuery = useQuery({
    ...egressPendingCountQuery(tenant),
    staleTime: PENDING_COUNT_STALE_MS,
    enabled: ready && canEgress && Boolean(tenant),
  });
  const providerRequestsQuery = useQuery({
    ...providerRequestsPendingCountQuery(tenant),
    enabled: ready && canProviderRequests && Boolean(tenant),
  });
  const imageApprovalsQuery = useQuery({
    ...customImagesQuery(tenant),
    staleTime: PENDING_COUNT_STALE_MS,
    refetchOnWindowFocus: false,
    enabled: ready && canImageApprovals && Boolean(tenant),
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

export function usePlatformPendingCounts(enabled: boolean) {
  const ready = useDeferredPendingReady(enabled, "platform");
  const signups = useQuery({
    ...signupRequestsQuery("pending_approval"),
    staleTime: PENDING_COUNT_STALE_MS,
    refetchOnWindowFocus: false,
    enabled: ready,
  });
  const count = signups.data
    ? signups.data.next_page_token
      ? Math.max(signups.data.items.length, 100)
      : signups.data.items.length
    : 0;
  return {
    signupRequests: enabled ? count : 0,
  };
}
