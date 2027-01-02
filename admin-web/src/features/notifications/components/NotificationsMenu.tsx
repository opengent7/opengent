import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { BellIcon } from "~/components/icons";
import { lazy, Suspense, useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";
import { notificationsQuery } from "~/features/notifications/api";

type TenantMembership = components["schemas"]["TenantMembership"];
type TenantRef = { id: string; slug: string };

const EMPTY_TENANT_MAP: ReadonlyMap<string, TenantMembership> = new Map();
const tenantMembershipMapCache = new WeakMap<
  readonly TenantMembership[],
  ReadonlyMap<string, TenantMembership>
>();

const LazyNotificationsMenuContent = lazy(() =>
  import("~/features/notifications/components/NotificationsMenuContent").then((m) => ({
    default: m.NotificationsMenuContent,
  })),
);

export function buildTenantMembershipMap(
  tenants: readonly TenantMembership[] | undefined,
): ReadonlyMap<string, TenantMembership> {
  if (!tenants || tenants.length === 0) return EMPTY_TENANT_MAP;
  const cached = tenantMembershipMapCache.get(tenants);
  if (cached) return cached;
  const map = new Map<string, TenantMembership>();
  for (let i = 0; i < tenants.length; i++) {
    const tenant = tenants[i]!;
    if (!map.has(tenant.id)) {
      map.set(tenant.id, tenant);
    }
  }
  tenantMembershipMapCache.set(tenants, map);
  return map;
}

export function createNotificationTenantResolvers(
  tenantsById: ReadonlyMap<string, TenantMembership>,
  currentTenant: TenantRef | null | undefined,
  isSuperAdmin: boolean,
) {
  const resolveSlug = (tenantId: string) =>
    tenantsById.get(tenantId)?.slug ??
    (currentTenant?.id === tenantId ? currentTenant.slug : undefined);
  const canManageTenant = (tenantId: string) =>
    isSuperAdmin || tenantsById.get(tenantId)?.role === "tenant_admin";
  const canViewCustomImages = (tenantId: string) => {
    if (isSuperAdmin) return true;
    const membership = tenantsById.get(tenantId);
    return (
      membership?.role === "tenant_admin" ||
      (membership?.role === "member" && membership.manages_projects === true)
    );
  };
  return { resolveSlug, canManageTenant, canViewCustomImages };
}

export function NotificationsMenu() {
  const { t } = useTranslation("shell");
  const [open, setOpen] = useState(false);
  const [unreadOnly, setUnreadOnly] = useState(false);
  const query = useQuery(notificationsQuery(unreadOnly));
  const unread = query.data?.unread_count ?? 0;

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <Button
            variant="ghost"
            size="icon"
            className="relative"
            aria-label={t("notifications.open", { count: unread })}
          />
        }
      >
        <BellIcon />
        {unread > 0 ? (
          <span className="absolute top-0.5 right-0.5 flex h-3.5 min-w-3.5 items-center justify-center rounded-full bg-primary px-0.5 text-xs font-medium text-primary-foreground tabular-nums">
            {unread > 99 ? "99+" : unread}
          </span>
        ) : null}
      </PopoverTrigger>
      <PopoverContent align="end" className="w-80 gap-0 p-0">
        {open ? (
          <Suspense
            fallback={
              <div className="flex items-center justify-center py-8">
                <Spinner />
              </div>
            }
          >
            <LazyNotificationsMenuContent
              unreadOnly={unreadOnly}
              onUnreadOnlyChange={setUnreadOnly}
              onClose={() => setOpen(false)}
            />
          </Suspense>
        ) : null}
      </PopoverContent>
    </Popover>
  );
}
