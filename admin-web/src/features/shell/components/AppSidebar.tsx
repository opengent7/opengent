import { useQuery } from "@tanstack/react-query";
import { Link, useLocation } from "@tanstack/react-router";
import { ArrowLeftIcon, BotIcon, KeyIcon, ShieldIcon } from "lucide-react";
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
} from "~/components/ui/sidebar";
import { can, isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { publicBrandingQuery } from "~/features/auth/api";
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
  const content = (
    <>
      <Mark label={name} />
      <span className="truncate group-data-[collapsible=icon]:hidden">{name}</span>
    </>
  );
  const className =
    "flex h-10 items-center gap-2.5 rounded-md px-1.5 text-sm font-semibold transition-colors hover:bg-sidebar-accent/60 focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:outline-none";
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
      className="flex h-10 items-center gap-2.5 rounded-md px-1.5 text-sm font-semibold transition-colors hover:bg-sidebar-accent/60 focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:outline-none"
    >
      <span className="flex size-6 shrink-0 items-center justify-center rounded-md bg-warning/15 text-warning-foreground ring-1 ring-warning/30">
        <ShieldIcon className="size-3.5" />
      </span>
      <span className="truncate group-data-[collapsible=icon]:hidden">{t("platformBadge")}</span>
    </Link>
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
    <>
      <SidebarGroup>
        <SidebarGroupContent>
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton tooltip={t("sidebar.backToConsole")} render={<Link to="/" />}>
                <ArrowLeftIcon />
                <span>{t("sidebar.backToConsole")}</span>
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarGroupContent>
      </SidebarGroup>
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
    </>
  );
}
