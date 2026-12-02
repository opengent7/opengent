import { useQuery } from "@tanstack/react-query";
import { Link, useLocation } from "@tanstack/react-router";
import { BotIcon, KeyIcon, SearchIcon, ShieldIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import {
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarMenuSub,
  SidebarMenuSubButton,
  SidebarMenuSubItem,
  SidebarRail,
  useSidebar,
} from "~/components/ui/sidebar";
import { Tooltip, TooltipContent, TooltipTrigger } from "~/components/ui/tooltip";
import { can, isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { publicBrandingQuery } from "~/features/auth/api";
import { useShellStore } from "~/features/shell/store";
import { useCurrentAccess, useCurrentTenant, useIsPlatformArea } from "~/features/shell/context";
import {
  isNavActive,
  isNavItemActive,
  PLATFORM_NAV,
  TENANT_NAV,
  visibleNav,
} from "~/features/shell/nav";
import { tenantProjectsQuery } from "~/features/tenants/api";

type MarkProps = { label: string };
type TenantNavProps = { access: TenantAccess };

/** 侧边栏：租户区按角色过滤导航（需求文档 §10.1）；平台区用独立的导航与醒目的标识。 */
export function AppSidebar() {
  const access = useCurrentAccess();
  const platform = useIsPlatformArea();
  const { pathname } = useLocation();
  const account = pathname.startsWith("/account/");
  return (
    <Sidebar collapsible="icon">
      <SidebarHeader className="gap-3 px-3 pt-3">
        {platform ? <PlatformHeader /> : <TenantHeader />}
        <SidebarSearch />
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

function SidebarSearch() {
  const { t } = useTranslation("shell");
  const openCommand = useShellStore((s) => s.setCommandOpen);
  const { state, isMobile } = useSidebar();
  const label = t("command.open");
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <button
            type="button"
            aria-label={label}
            onClick={() => openCommand(true)}
            className="flex h-9 w-full items-center gap-2 rounded-md bg-sidebar-accent/60 px-2.5 text-left text-xs text-muted-foreground ring-sidebar-ring transition-colors outline-none hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:ring-2 group-data-[collapsible=icon]:size-8 group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:px-0"
          />
        }
      >
        <SearchIcon className="size-4 shrink-0" />
        <span className="truncate group-data-[collapsible=icon]:hidden">{label}</span>
      </TooltipTrigger>
      <TooltipContent side="right" align="center" hidden={state !== "collapsed" || isMobile}>
        {label}
      </TooltipContent>
    </Tooltip>
  );
}

function Mark({ label }: MarkProps) {
  return (
    <span className="flex size-6 shrink-0 items-center justify-center rounded-md bg-sidebar-primary text-xs font-semibold text-sidebar-primary-foreground">
      {label.slice(0, 1).toUpperCase()}
    </span>
  );
}

function TenantHeader() {
  const tenant = useCurrentTenant();
  const branding = useQuery(publicBrandingQuery());
  const name =
    tenant?.branding.display_name ||
    tenant?.name ||
    branding.data?.branding.display_name ||
    "OpenGent";
  return (
    <div className="flex h-10 items-center gap-2.5 px-1.5 text-sm font-semibold">
      <Mark label={name} />
      <span className="truncate group-data-[collapsible=icon]:hidden">{name}</span>
    </div>
  );
}

function PlatformHeader() {
  const { t } = useTranslation("shell");
  return (
    <div className="flex h-10 items-center gap-2.5 px-1.5 text-sm font-semibold">
      <span className="flex size-6 shrink-0 items-center justify-center rounded-md bg-warning/15 text-warning-foreground ring-1 ring-warning/30">
        <ShieldIcon className="size-3.5" />
      </span>
      <span className="truncate group-data-[collapsible=icon]:hidden">{t("platformBadge")}</span>
    </div>
  );
}

function TenantNav({ access }: TenantNavProps) {
  const { t } = useTranslation(["nav", "shell"]);
  const { pathname } = useLocation();
  const params = { tenantSlug: access.tenant.slug };
  // 项目管理员只看到自己管理的项目（需求文档 §10.1），在"项目"下列出。
  const showManaged = !isTenantAdmin(access) && access.managedProjectIds.length > 0;
  const projects = useQuery({ ...tenantProjectsQuery(access.tenant.slug), enabled: showManaged });
  const managed = (projects.data ?? []).filter((p) => access.managedProjectIds.includes(p.id));

  return visibleNav(TENANT_NAV, (action) => !action || can(access, action)).map((group) => {
    const items = group.items;
    return (
      <SidebarGroup key={group.key}>
        <SidebarGroupLabel>{t(`nav:groups.${group.key}` as never)}</SidebarGroupLabel>
        <SidebarGroupContent>
          <SidebarMenu>
            {items.map((item) => {
              const label = t(`nav:items.${item.key}` as never);
              return (
                <SidebarMenuItem key={item.key}>
                  <SidebarMenuButton
                    tooltip={label}
                    isActive={isNavItemActive(item, params, pathname)}
                    render={<Link to={item.to} params={params} />}
                  >
                    <item.icon />
                    <span>{label}</span>
                  </SidebarMenuButton>
                  {item.key === "projects" && showManaged && managed.length > 0 ? (
                    <SidebarMenuSub aria-label={t("shell:sidebar.managedProjects")}>
                      {managed.map((p) => (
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
                    </SidebarMenuSub>
                  ) : null}
                </SidebarMenuItem>
              );
            })}
          </SidebarMenu>
        </SidebarGroupContent>
      </SidebarGroup>
    );
  });
}

function PlatformNav() {
  const { t } = useTranslation("nav");
  const { pathname } = useLocation();
  return PLATFORM_NAV.map((group) => (
    <SidebarGroup key={group.key}>
      {group.hideLabel ? null : (
        <SidebarGroupLabel>{t(`groups.${group.key}` as never)}</SidebarGroupLabel>
      )}
      <SidebarGroupContent>
        <SidebarMenu>
          {group.items.map((item) => {
            const label = t(`items.${item.key}` as never);
            return (
              <SidebarMenuItem key={item.key}>
                <SidebarMenuButton
                  tooltip={label}
                  isActive={isNavActive(item.to, {}, pathname)}
                  render={<Link to={item.to} />}
                >
                  <item.icon />
                  <span>{label}</span>
                </SidebarMenuButton>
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
  const { pathname } = useLocation();
  return (
    <SidebarGroup>
      <SidebarGroupLabel>{t("command.account")}</SidebarGroupLabel>
      <SidebarGroupContent>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton
              tooltip={t("userMenu.apiTokens")}
              isActive={pathname === "/account/api-tokens"}
              render={<Link to="/account/api-tokens" />}
            >
              <KeyIcon />
              <span>{t("userMenu.apiTokens")}</span>
            </SidebarMenuButton>
          </SidebarMenuItem>
          <SidebarMenuItem>
            <SidebarMenuButton
              tooltip={t("userMenu.modelKeys")}
              isActive={pathname === "/account/model-keys"}
              render={<Link to="/account/model-keys" />}
            >
              <BotIcon />
              <span>{t("userMenu.modelKeys")}</span>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarGroupContent>
    </SidebarGroup>
  );
}
