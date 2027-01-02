import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { BellIcon } from "~/components/icons";
import { type ComponentType, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";
import { notificationsQuery } from "~/features/notifications/api";

type TenantMembership = components["schemas"]["TenantMembership"];
type TenantRef = { id: string; slug: string };

type NotificationsMenuContentProps = {
  unreadOnly: boolean;
  onUnreadOnlyChange: (unreadOnly: boolean) => void;
  onClose: () => void;
};

type NotificationsMenuContentComponent = ComponentType<NotificationsMenuContentProps>;
type NotificationsMenuContentLoader = () => Promise<{
  default: NotificationsMenuContentComponent;
}>;

const EMPTY_TENANT_MAP: ReadonlyMap<string, TenantMembership> = new Map();
const tenantMembershipMapCache = new WeakMap<
  readonly TenantMembership[],
  ReadonlyMap<string, TenantMembership>
>();

const defaultNotificationsContentLoader: NotificationsMenuContentLoader = () =>
  import("~/features/notifications/components/NotificationsMenuContent").then((m) => ({
    default: m.NotificationsMenuContent,
  }));

let notificationsContentLoader: NotificationsMenuContentLoader = defaultNotificationsContentLoader;
let cachedNotificationsContent: NotificationsMenuContentComponent | null = null;
let inflightNotificationsContent: Promise<NotificationsMenuContentComponent> | null = null;

export function setNotificationsMenuContentLoaderForTest(
  loader: NotificationsMenuContentLoader | null,
): void {
  notificationsContentLoader = loader ?? defaultNotificationsContentLoader;
  cachedNotificationsContent = null;
  inflightNotificationsContent = null;
}

function loadNotificationsMenuContent(): Promise<NotificationsMenuContentComponent> {
  if (cachedNotificationsContent) return Promise.resolve(cachedNotificationsContent);
  if (inflightNotificationsContent) return inflightNotificationsContent;
  const activeLoader = notificationsContentLoader;
  let raw: Promise<{ default: NotificationsMenuContentComponent }>;
  try {
    raw = activeLoader();
  } catch (err) {
    raw = Promise.reject(err);
  }
  const request = Promise.resolve(raw)
    .then((mod) => {
      const comp = mod.default;
      if (notificationsContentLoader === activeLoader) {
        cachedNotificationsContent = comp;
      }
      return comp;
    })
    .finally(() => {
      if (inflightNotificationsContent === request) {
        inflightNotificationsContent = null;
      }
    });
  inflightNotificationsContent = request;
  return request;
}

function NotificationsPopoverBody(props: NotificationsMenuContentProps) {
  const [state, setState] = useState<{
    Comp: NotificationsMenuContentComponent | null;
    error: unknown | null;
    attempt: number;
  }>(() => ({
    Comp: cachedNotificationsContent,
    error: null,
    attempt: 0,
  }));

  const { Comp, error, attempt } = state;

  useEffect(() => {
    if (Comp || error) return;
    let cancelled = false;
    void loadNotificationsMenuContent().then(
      (loaded) => {
        if (!cancelled) {
          setState({ Comp: loaded, error: null, attempt });
        }
      },
      (err: unknown) => {
        if (!cancelled) {
          setState({
            Comp: null,
            error: err ?? new Error("Failed to load notifications"),
            attempt,
          });
        }
      },
    );
    return () => {
      cancelled = true;
    };
  }, [Comp, attempt, error]);

  const retry = () => {
    setState((prev) => ({
      Comp: cachedNotificationsContent,
      error: null,
      attempt: prev.attempt + 1,
    }));
  };

  if (error) {
    return (
      <div className="p-3">
        <ErrorAlert error={error} onRetry={retry} />
      </div>
    );
  }

  if (!Comp) {
    return (
      <div className="flex items-center justify-center py-8">
        <Spinner />
      </div>
    );
  }

  const Content = Comp;
  return <Content {...props} />;
}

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
          <NotificationsPopoverBody
            unreadOnly={unreadOnly}
            onUnreadOnlyChange={setUnreadOnly}
            onClose={() => setOpen(false)}
          />
        ) : null}
      </PopoverContent>
    </Popover>
  );
}
