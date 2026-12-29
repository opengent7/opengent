import { useQuery } from "@tanstack/react-query";
import { Link, useLocation } from "@tanstack/react-router";
import {
  BarChart3Icon,
  BotIcon,
  ChevronLeftIcon,
  KeyIcon,
  KeyRoundIcon,
  MonitorSmartphoneIcon,
  ShieldIcon,
} from "~/components/icons";
import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import { BrandMark } from "~/components/BrandMark";
import {
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupContent,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarMenuSub,
  SidebarMenuSubButton,
  SidebarMenuSubItem,
  SidebarRail,
  useSidebar,
} from "~/components/ui/sidebar";
import {
  can,
  isTenantAdmin,
  membershipHasAdminAccess,
  type TenantAccess,
} from "~/features/access/permissions";
import { meQuery, publicBrandingQuery } from "~/features/auth/api";
import { useCurrentAccess, useCurrentTenant, useIsPlatformArea } from "~/features/shell/context";
import { isNavItemActive, PLATFORM_NAV, TENANT_NAV, visibleNav } from "~/features/shell/nav";
import { usePlatformPendingCounts, useTenantPendingCounts } from "~/features/shell/pending";
import { parseStoredLocation, useShellStore } from "~/features/shell/store";
import { tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";

export const MAX_SIDEBAR_MANAGED_PROJECTS = 12;

const EMPTY_PROJECT_ID_SET: ReadonlySet<string> = new Set();
const managedProjectIdSetCache = new WeakMap<readonly string[], ReadonlySet<string>>();

function getManagedProjectIdSet(ids: readonly string[]): ReadonlySet<string> {
  if (ids.length === 0) return EMPTY_PROJECT_ID_SET;
  const cached = managedProjectIdSetCache.get(ids);
  if (cached) return cached;
  const set = new Set(ids);
  managedProjectIdSetCache.set(ids, set);
  return set;
}

function isStringArray(v: ReadonlySet<string> | readonly string[]): v is readonly string[] {
  return Array.isArray(v);
}

function normalizeLimit(limit: number | undefined, fallback: number): number {
  if (limit === Number.POSITIVE_INFINITY) return Number.POSITIVE_INFINITY;
  if (limit === Number.NEGATIVE_INFINITY) return 0;
  if (typeof limit === "number" && Number.isFinite(limit)) {
    return Math.max(0, Math.floor(limit));
  }
  return fallback;
}

export function selectSidebarManagedProjects<T extends { id: string }>(
  projects: readonly T[] | undefined,
  managedProjectIds: ReadonlySet<string> | readonly string[],
  activeProjectId?: string,
  limit = MAX_SIDEBAR_MANAGED_PROJECTS,
): { visible: T[]; total: number } {
  const allowed: ReadonlySet<string> = isStringArray(managedProjectIds)
    ? getManagedProjectIdSet(managedProjectIds)
    : managedProjectIds;
  if (!projects || projects.length === 0 || allowed.size === 0) {
    return { visible: [], total: 0 };
  }
  const cap = normalizeLimit(limit, MAX_SIDEBAR_MANAGED_PROJECTS);
  const visible: T[] = [];
  let active: T | undefined;
  let total = 0;
  for (let i = 0; i < projects.length; i++) {
    const project = projects[i]!;
    if (!allowed.has(project.id)) continue;
    total++;
    if (visible.length < cap) {
      visible.push(project);
    }
    if (activeProjectId && project.id === activeProjectId) {
      active = project;
    }
  }
  if (active && visible.length > 0 && !visible.some((p) => p.id === active.id)) {
    visible[visible.length - 1] = active;
  }
  return { visible, total };
}

type TenantNavProps = { access: TenantAccess };

export function AppSidebar() {
  const access = useCurrentAccess();
  const platform = useIsPlatformArea();
  const pathname = useLocation({ select: (location) => location.pathname });
  const { isMobile, setOpenMobile } = useSidebar();
  const account = pathname.startsWith("/account/");

  const prevPathnameRef = useRef(pathname);
  useEffect(() => {
    if (prevPathnameRef.current !== pathname) {
      prevPathnameRef.current = pathname;
      if (isMobile) setOpenMobile(false);
    }
  }, [pathname, isMobile, setOpenMobile]);

  return (
    <Sidebar collapsible="icon">
      <SidebarHeader className="gap-3 px-3 pt-3">
        {platform ? <PlatformHeader /> : <TenantHeader />}
      </SidebarHeader>
      <SidebarContent>
        {platform ? (
          <PlatformNav />
        ) : access ? (
          <TenantNav access={access} />
        ) : account ? (
          <AccountNav />
        ) : null}
      </SidebarContent>
      <SidebarRail />
    </Sidebar>
  );
}

function NavPendingBadge({ count }: { count: number }) {
  if (count <= 0) return null;
  return (
    <>
      <SidebarMenuBadge
        aria-hidden="true"
        className="top-1/2! right-2 -translate-y-1/2 rounded-full bg-warning/15 px-1.5 text-xs font-medium text-warning-foreground tabular-nums"
      >
        {count > 99 ? "99+" : count}
      </SidebarMenuBadge>
      <span
        aria-hidden="true"
        className="pointer-events-none absolute top-1.5 right-1.5 hidden size-2 rounded-full bg-warning-foreground group-data-[collapsible=icon]:block"
      />
    </>
  );
}

function TenantHeader() {
  const currentTenant = useCurrentTenant();
  const tenantDetail = useQuery({
    ...tenantQuery(currentTenant?.slug ?? ""),
    enabled: Boolean(currentTenant),
  });
  const tenant = tenantDetail.data ?? currentTenant;
  const needsFallbackBranding =
    !tenant ||
    (!tenant.branding.display_name && !tenant.name) ||
    !tenant.branding.logo_light_asset_id ||
    !tenant.branding.logo_dark_asset_id;
  const branding = useQuery({
    ...publicBrandingQuery(),
    enabled: needsFallbackBranding,
  });
  const activeBranding = tenant?.branding ?? branding.data?.branding;
  const lightAssetId =
    tenant?.branding.logo_light_asset_id ?? branding.data?.branding.logo_light_asset_id;
  const darkAssetId =
    tenant?.branding.logo_dark_asset_id ?? branding.data?.branding.logo_dark_asset_id;
  const name =
    activeBranding?.display_name ||
    tenant?.name ||
    branding.data?.branding.display_name ||
    "OpenGent";
  const content = (
    <>
      <BrandMark
        key={`${lightAssetId ?? ""}:${darkAssetId ?? ""}`}
        label={name}
        lightAssetId={lightAssetId}
        darkAssetId={darkAssetId}
      />
      <span className="truncate group-data-[collapsible=icon]:hidden">{name}</span>
    </>
  );
  const className =
    "flex h-9 items-center gap-2.5 rounded-md px-1.5 text-sm font-medium transition-colors hover:bg-sidebar-accent/70 active:bg-sidebar-accent focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:outline-none";
  return tenant ? (
    <Link to="/t/$tenantSlug" params={{ tenantSlug: tenant.slug }} className={className}>
      {content}
    </Link>
  ) : (
    <Link to="/" className={className}>
      {content}
    </Link>
  );
}

function PlatformHeader() {
  const { t } = useTranslation("shell");
  return (
    <Link
      to="/platform"
      className="flex h-9 items-center gap-2.5 rounded-md px-1.5 text-sm font-medium transition-colors hover:bg-sidebar-accent/70 active:bg-sidebar-accent focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:outline-none"
    >
      <span className="flex size-6 shrink-0 items-center justify-center rounded-md bg-sidebar-accent text-sidebar-foreground ring-1 ring-sidebar-border">
        <ShieldIcon className="size-3.5" />
      </span>
      <span className="truncate group-data-[collapsible=icon]:hidden">{t("platformBadge")}</span>
    </Link>
  );
}

function TenantNav({ access }: TenantNavProps) {
  const { t } = useTranslation(["nav", "shell"]);
  const pathname = useLocation({ select: (location) => location.pathname });
  const tenantDetail = useQuery(tenantQuery(access.tenant.slug));
  const gatewayEnabled = tenantDetail.data?.security_policy.instance_model_gateway ?? true;
  const params = { tenantSlug: access.tenant.slug };
  const showManaged = !isTenantAdmin(access) && access.managedProjectIds.length > 0;
  const projects = useQuery({ ...tenantProjectsQuery(access.tenant.slug), enabled: showManaged });
  const managedProjectIdSet = showManaged
    ? getManagedProjectIdSet(access.managedProjectIds)
    : EMPTY_PROJECT_ID_SET;
  const projectPrefix = `/t/${access.tenant.slug}/projects/`;
  const activeProjectId = pathname.startsWith(projectPrefix)
    ? pathname.slice(projectPrefix.length).split("/")[0] || undefined
    : undefined;
  const managed = showManaged
    ? selectSidebarManagedProjects(projects.data, managedProjectIdSet, activeProjectId)
    : { visible: [], total: 0 };
  const pending = useTenantPendingCounts(access);
  const pendingCounts: Record<string, number> = {
    egress: pending.egress,
    agents: pending.providerRequests,
    instanceTemplates: pending.customImages,
  };
  const pendingSearch: Record<string, Record<string, string>> = {
    egress: { tab: "requests", status: "pending" },
    agents: { tab: "requests" },
    instanceTemplates: { approval: "pending" },
  };

  return visibleNav(TENANT_NAV, (action) => !action || can(access, action), { gatewayEnabled }).map(
    (group, idx) => {
      const items = group.items;
      return (
        <SidebarGroup
          key={group.key}
          role="group"
          aria-label={t(`nav:groups.${group.key}` as never)}
          className={idx > 0 ? "border-t border-sidebar-border/60" : undefined}
        >
          <SidebarGroupContent>
            <SidebarMenu>
              {items.map((item) => {
                const labelKey = item.children?.length === 1 ? item.children[0]!.key : item.key;
                const label = t(`nav:items.${labelKey}` as never);
                const badgeCount = pendingCounts[item.key] ?? 0;
                const supportsBadge = item.key in pendingCounts;
                const tooltipText =
                  badgeCount > 0
                    ? t("shell:sidebar.pendingTooltip", { label, count: badgeCount })
                    : label;
                const actionableSearch = badgeCount > 0 ? pendingSearch[item.key] : undefined;
                return (
                  <SidebarMenuItem key={item.key}>
                    <SidebarMenuButton
                      tooltip={tooltipText}
                      aria-label={badgeCount > 0 ? tooltipText : undefined}
                      isActive={isNavItemActive(item, params, pathname)}
                      className={supportsBadge ? "pr-9" : undefined}
                      render={
                        <Link to={item.to} params={params} search={actionableSearch as never} />
                      }
                    >
                      <item.icon />
                      <span>{label}</span>
                    </SidebarMenuButton>
                    <NavPendingBadge count={badgeCount} />
                    {item.key === "projects" && showManaged && managed.visible.length > 0 ? (
                      <SidebarMenuSub aria-label={t("shell:sidebar.managedProjects")}>
                        {managed.visible.map((p) => (
                          <SidebarMenuSubItem key={p.id}>
                            <SidebarMenuSubButton
                              isActive={pathname === `/t/${access.tenant.slug}/projects/${p.id}`}
                              render={
                                <Link
                                  to="/t/$tenantSlug/projects/$projectId"
                                  params={{ ...params, projectId: p.id }}
                                />
                              }
                            >
                              <span>{p.name}</span>
                            </SidebarMenuSubButton>
                          </SidebarMenuSubItem>
                        ))}
                        {managed.total > managed.visible.length ? (
                          <SidebarMenuSubItem>
                            <SidebarMenuSubButton
                              className="text-muted-foreground"
                              render={<Link to="/t/$tenantSlug/projects" params={params} />}
                            >
                              <span>
                                {t("shell:sidebar.allManagedProjects", { count: managed.total })}
                              </span>
                            </SidebarMenuSubButton>
                          </SidebarMenuSubItem>
                        ) : null}
                      </SidebarMenuSub>
                    ) : null}
                  </SidebarMenuItem>
                );
              })}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      );
    },
  );
}

function PlatformNav() {
  const { t } = useTranslation(["nav", "shell"]);
  const pathname = useLocation({ select: (location) => location.pathname });
  const pending = usePlatformPendingCounts(true);
  const pendingCounts: Record<string, number> = {
    tenantManagement: pending.signupRequests,
  };
  return PLATFORM_NAV.map((group, idx) => (
    <SidebarGroup
      key={group.key}
      role="group"
      aria-label={t(`nav:groups.${group.key}` as never)}
      className={idx > 0 ? "border-t border-sidebar-border/60" : undefined}
    >
      <SidebarGroupContent>
        <SidebarMenu>
          {group.items.map((item) => {
            const label = t(`nav:items.${item.key}` as never);
            const badgeCount = pendingCounts[item.key] ?? 0;
            const supportsBadge = item.key in pendingCounts;
            const tooltipText =
              badgeCount > 0
                ? t("shell:sidebar.pendingTooltip", { label, count: badgeCount })
                : label;
            return (
              <SidebarMenuItem key={item.key}>
                <SidebarMenuButton
                  tooltip={tooltipText}
                  aria-label={badgeCount > 0 ? tooltipText : undefined}
                  isActive={isNavItemActive(item, {}, pathname)}
                  className={supportsBadge ? "pr-9" : undefined}
                  render={<Link to={item.to} />}
                >
                  <item.icon />
                  <span>{label}</span>
                </SidebarMenuButton>
                <NavPendingBadge count={badgeCount} />
              </SidebarMenuItem>
            );
          })}
        </SidebarMenu>
      </SidebarGroupContent>
    </SidebarGroup>
  ));
}

function AccountNav() {
  const { t } = useTranslation("shell");
  const me = useQuery({ ...meQuery(), retry: false }).data;
  const pathname = useLocation({ select: (location) => location.pathname });
  const normalized = pathname.length > 1 ? pathname.replace(/\/$/, "") : pathname;
  const lastConsolePath = useShellStore((s) => s.lastConsolePath);
  const back = parseStoredLocation(lastConsolePath, "/");
  const hasConsoleAccess =
    me !== undefined &&
    (me.user.is_super_admin ||
      me.tenants.some((m) => m.status === "active" && membershipHasAdminAccess(m)));
  return (
    <>
      {hasConsoleAccess ? (
        <SidebarGroup>
          <SidebarGroupContent>
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton
                  tooltip={t("sidebar.backToConsole")}
                  render={<Link to={back.to as never} search={back.search as never} />}
                >
                  <ChevronLeftIcon />
                  <span>{t("sidebar.backToConsole")}</span>
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      ) : null}
      <SidebarGroup
        role="group"
        aria-label={t("command.account")}
        className={hasConsoleAccess ? "border-t border-sidebar-border/60" : undefined}
      >
        <SidebarGroupContent>
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton
                tooltip={t("userMenu.apiTokens")}
                isActive={normalized === "/account/api-tokens"}
                render={<Link to="/account/api-tokens" />}
              >
                <KeyIcon />
                <span>{t("userMenu.apiTokens")}</span>
              </SidebarMenuButton>
            </SidebarMenuItem>
            <SidebarMenuItem>
              <SidebarMenuButton
                tooltip={t("userMenu.modelKeys")}
                isActive={normalized === "/account/model-keys"}
                render={<Link to="/account/model-keys" />}
              >
                <BotIcon />
                <span>{t("userMenu.modelKeys")}</span>
              </SidebarMenuButton>
            </SidebarMenuItem>
            <SidebarMenuItem>
              <SidebarMenuButton
                tooltip={t("userMenu.myLlmUsage")}
                isActive={normalized === "/account/llm-usage"}
                render={<Link to="/account/llm-usage" />}
              >
                <BarChart3Icon />
                <span>{t("userMenu.myLlmUsage")}</span>
              </SidebarMenuButton>
            </SidebarMenuItem>
            <SidebarMenuItem>
              <SidebarMenuButton
                tooltip={t("userMenu.sessions")}
                isActive={normalized === "/account/sessions"}
                render={<Link to="/account/sessions" />}
              >
                <MonitorSmartphoneIcon />
                <span>{t("userMenu.sessions")}</span>
              </SidebarMenuButton>
            </SidebarMenuItem>
            <SidebarMenuItem>
              <SidebarMenuButton
                tooltip={t("userMenu.changePassword")}
                isActive={normalized === "/account/password"}
                render={<Link to="/account/password" />}
              >
                <KeyRoundIcon />
                <span>{t("userMenu.changePassword")}</span>
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarGroupContent>
      </SidebarGroup>
    </>
  );
}
