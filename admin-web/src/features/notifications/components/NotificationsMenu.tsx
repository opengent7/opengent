import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { BellIcon, ChevronRightIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Empty, EmptyDescription, EmptyHeader } from "~/components/ui/empty";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { ScrollArea } from "~/components/ui/scroll-area";
import { Skeleton } from "~/components/ui/skeleton";
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { meKeys, meQuery } from "~/features/auth/api";
import { notificationsQuery } from "~/features/notifications/api";
import { resolveNotificationLink } from "~/features/notifications/resolveNotificationLink";
import { useCurrentTenant } from "~/features/shell/context";
import { formatRelative } from "~/lib/format";
import { cn } from "~/lib/utils";

type Notification = components["schemas"]["Notification"];
type TenantMembership = components["schemas"]["TenantMembership"];
type TenantRef = { id: string; slug: string };

const EMPTY_TENANT_MAP: ReadonlyMap<string, TenantMembership> = new Map();
const EMPTY_NOTIFICATIONS: readonly Notification[] = [];
const tenantMembershipMapCache = new WeakMap<
  readonly TenantMembership[],
  ReadonlyMap<string, TenantMembership>
>();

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

function mergeVisibleNotifications(
  serverItems: readonly Notification[],
  unreadOnly: boolean,
  retainedUnread: ReadonlyMap<string, Notification>,
): readonly Notification[] {
  if (!unreadOnly || retainedUnread.size === 0) return serverItems;
  const present = new Set(serverItems.map((item) => item.id));
  const extras: Notification[] = [];
  for (const item of retainedUnread.values()) {
    if (!present.has(item.id)) {
      extras.push({ ...item, read_at: item.read_at ?? "read" });
    }
  }
  if (extras.length === 0) return serverItems;
  return [...serverItems, ...extras].sort(
    (a, b) => b.created_at.localeCompare(a.created_at) || b.id.localeCompare(a.id),
  );
}

export function NotificationsMenu() {
  const { t } = useTranslation("shell");
  const queryClient = useQueryClient();
  const currentTenant = useCurrentTenant();
  const me = useQuery(meQuery());
  const [open, setOpen] = useState(false);
  const [unreadOnly, setUnreadOnly] = useState(false);
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set());
  const [retainedUnread, setRetainedUnread] = useState<ReadonlyMap<string, Notification>>(
    () => new Map(),
  );
  const query = useQuery(notificationsQuery(unreadOnly));
  const invalidate = () => queryClient.invalidateQueries({ queryKey: meKeys.notifications() });
  const markRead = useMutation({
    mutationFn: (id: string) => api.me.markNotificationRead({ path: { notification: id } }),
    onSuccess: invalidate,
    onError: (err, id) => {
      setRetainedUnread((prev) => {
        if (!prev.has(id)) return prev;
        const next = new Map(prev);
        next.delete(id);
        return next;
      });
      toast.add({ type: "error", title: errorMessage(err) });
    },
  });
  const markAll = useMutation({
    mutationFn: () => api.me.markAllNotificationsRead(),
    onSuccess: () => {
      setRetainedUnread(new Map());
      return invalidate();
    },
    onError: (err) => toast.add({ type: "error", title: errorMessage(err) }),
  });
  const unread = query.data?.unread_count ?? 0;
  const serverItems = query.data?.items ?? EMPTY_NOTIFICATIONS;
  const visibleItems = open
    ? mergeVisibleNotifications(serverItems, unreadOnly, retainedUnread)
    : EMPTY_NOTIFICATIONS;
  const tenantsById = open ? buildTenantMembershipMap(me.data?.tenants) : EMPTY_TENANT_MAP;
  const isSuperAdmin = Boolean(me.data?.user.is_super_admin);
  const { resolveSlug, canManageTenant, canViewCustomImages } = createNotificationTenantResolvers(
    tenantsById,
    currentTenant,
    isSuperAdmin,
  );

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setRetainedUnread(new Map());
          setExpanded((prev) => (prev.size === 0 ? prev : new Set()));
        }
      }}
    >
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
          <>
            <div className="flex items-center justify-between border-b px-3 py-2">
              <span className="text-sm font-medium">{t("notifications.title")}</span>
              <Button
                variant="ghost"
                size="sm"
                disabled={unread === 0 || markAll.isPending}
                onClick={() => markAll.mutate()}
              >
                {t("notifications.markAllRead")}
              </Button>
            </div>
            <div className="flex items-center justify-between border-b px-3 py-1.5">
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("notifications.filterLabel")}
                value={[unreadOnly ? "unread" : "all"]}
                onValueChange={(v) => {
                  if (v[0] === "all") {
                    setUnreadOnly(false);
                    setRetainedUnread(new Map());
                  } else if (v[0] === "unread") {
                    setUnreadOnly(true);
                  }
                }}
              >
                <ToggleGroupItem value="all" className="h-6 px-2 text-xs">
                  {t("notifications.filterAll")}
                </ToggleGroupItem>
                <ToggleGroupItem value="unread" className="h-6 px-2 text-xs">
                  {t("notifications.filterUnread")}
                </ToggleGroupItem>
              </ToggleGroup>
            </div>
            {query.isPending ? (
              <div className="flex flex-col gap-2 p-3">
                <Skeleton className="h-10" />
                <Skeleton className="h-10" />
                <Skeleton className="h-10" />
              </div>
            ) : query.isError ? (
              <div className="p-3">
                <ErrorAlert
                  error={query.error}
                  title={t("notifications.error")}
                  onRetry={() => void query.refetch()}
                />
              </div>
            ) : visibleItems.length === 0 ? (
              <Empty className="py-8">
                <EmptyHeader>
                  <EmptyDescription>
                    {unreadOnly ? t("notifications.emptyUnread") : t("notifications.empty")}
                  </EmptyDescription>
                </EmptyHeader>
              </Empty>
            ) : (
              <ScrollArea className="max-h-96">
                <ul className="flex flex-col">
                  {visibleItems.map((n) => {
                    const dest = resolveNotificationLink(n, resolveSlug, {
                      isSuperAdmin,
                      canManageTenant,
                      canViewCustomImages,
                      canViewInstances: canViewCustomImages,
                    });
                    const isExpanded = expanded.has(n.id);
                    const rowClass = cn(
                      "flex w-full flex-col gap-0.5 border-b px-3 py-2 text-left last:border-b-0 hover:bg-muted",
                      !n.read_at && "bg-muted/50",
                    );
                    const content = (
                      <>
                        <span className="flex items-center gap-2 text-xs font-medium">
                          {!n.read_at ? (
                            <span
                              className="size-1.5 shrink-0 rounded-full bg-primary"
                              aria-hidden
                            />
                          ) : null}
                          <span className="flex-1 truncate">{n.title}</span>
                          <span className="shrink-0 font-normal text-muted-foreground">
                            {formatRelative(n.created_at)}
                          </span>
                          {dest ? (
                            <ChevronRightIcon
                              className="size-3.5 shrink-0 text-muted-foreground"
                              aria-hidden
                            />
                          ) : null}
                        </span>
                        <span
                          className={cn(
                            "text-xs text-muted-foreground",
                            !isExpanded && "line-clamp-2",
                          )}
                        >
                          {n.body}
                        </span>
                      </>
                    );
                    return (
                      <li key={n.id}>
                        {dest ? (
                          <Link
                            to={dest.to as never}
                            params={("params" in dest ? dest.params : undefined) as never}
                            search={("search" in dest ? dest.search : undefined) as never}
                            preload={false}
                            className={rowClass}
                            onClick={() => {
                              if (!n.read_at) markRead.mutate(n.id);
                              setOpen(false);
                              setRetainedUnread((prev) => (prev.size === 0 ? prev : new Map()));
                              setExpanded((prev) => (prev.size === 0 ? prev : new Set()));
                            }}
                          >
                            {content}
                          </Link>
                        ) : (
                          <button
                            type="button"
                            aria-expanded={isExpanded}
                            className={rowClass}
                            onClick={() => {
                              const nextExpanded = !isExpanded;
                              if (nextExpanded && !n.read_at) {
                                if (unreadOnly) {
                                  setRetainedUnread((prev) => new Map(prev).set(n.id, n));
                                }
                                markRead.mutate(n.id);
                              } else if (!nextExpanded) {
                                setRetainedUnread((prev) => {
                                  if (!prev.has(n.id)) return prev;
                                  const next = new Map(prev);
                                  next.delete(n.id);
                                  return next;
                                });
                              }
                              setExpanded((prev) => {
                                const next = new Set(prev);
                                if (nextExpanded) next.add(n.id);
                                else next.delete(n.id);
                                return next;
                              });
                            }}
                          >
                            {content}
                          </button>
                        )}
                      </li>
                    );
                  })}
                </ul>
              </ScrollArea>
            )}
          </>
        ) : null}
      </PopoverContent>
    </Popover>
  );
}
