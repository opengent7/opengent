import { useQuery } from "@tanstack/react-query";
import { Link, useLocation, useNavigate } from "@tanstack/react-router";
import {
  ArrowLeftIcon,
  BarChart3Icon,
  BotIcon,
  KeyIcon,
  KeyRoundIcon,
  ShieldIcon,
} from "lucide-react";
import { useTranslation } from "react-i18next";

import { BrandMark } from "~/components/BrandMark";
import {
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarMenuSub,
  SidebarMenuSubButton,
  SidebarMenuSubItem,
  SidebarRail,
} from "~/components/ui/sidebar";
import { can, isTenantAdmin, type TenantAccess } from "~/features/access/permissions";
import { providerRequestsPendingCountQuery } from "~/features/agents/api";
import { publicBrandingQuery } from "~/features/auth/api";
import { egressPendingCountQuery } from "~/features/config/api";
import { customImagesQuery } from "~/features/custom-images/api";
import { useCanApproveImages } from "~/features/custom-images/useImageAccess";
import { PENDING_COUNT_STALE_MS } from "~/features/dashboard/api";
import { useCurrentAccess, useCurrentTenant, useIsPlatformArea } from "~/features/shell/context";
import { isNavItemActive, PLATFORM_NAV, TENANT_NAV, visibleNav } from "~/features/shell/nav";
import { useShellStore } from "~/features/shell/store";
import { tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";

type TenantNavProps = { access: TenantAccess };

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

function TenantHeader() {
  const tenant = useCurrentTenant();
  const branding = useQuery(publicBrandingQuery());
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
  const currentTenant = useCurrentTenant();
  const tenantDetail = useQuery({
    ...tenantQuery(access.tenant.slug),
    initialData: currentTenant ?? undefined,
  });
  const gatewayEnabled = tenantDetail.data?.security_policy.instance_model_gateway ?? true;
  const params = { tenantSlug: access.tenant.slug };
  const showManaged = !isTenantAdmin(access) && access.managedProjectIds.length > 0;
  const projects = useQuery({ ...tenantProjectsQuery(access.tenant.slug), enabled: showManaged });
  const managed = (projects.data ?? []).filter((p) => access.managedProjectIds.includes(p.id));
  const canEgress = can(access, "config.view");
  const canProviderRequests = isTenantAdmin(access);
  const canImageApprovals = useCanApproveImages();
  const egressPending = useQuery({
    ...egressPendingCountQuery(access.tenant.slug),
    staleTime: PENDING_COUNT_STALE_MS,
    enabled: canEgress,
  });
  const providerRequestsPending = useQuery({
    ...providerRequestsPendingCountQuery(access.tenant.slug),
    enabled: canProviderRequests,
  });
  const imageApprovalsPending = useQuery({
    ...customImagesQuery(access.tenant.slug),
    staleTime: PENDING_COUNT_STALE_MS,
    enabled: canImageApprovals,
    select: (data) => data.items.filter((img) => img.pending_revisions > 0).length,
  });
  const pendingCounts: Record<string, number> = {
    egress: canEgress ? (egressPending.data ?? 0) : 0,
    agents: canProviderRequests ? (providerRequestsPending.data ?? 0) : 0,
    instanceTemplates: canImageApprovals ? (imageApprovalsPending.data ?? 0) : 0,
  };

  return visibleNav(TENANT_NAV, (action) => !action || can(access, action), { gatewayEnabled }).map(
    (group) => {
      const items = group.items;
      return (
        <SidebarGroup key={group.key}>
          <SidebarGroupLabel>{t(`nav:groups.${group.key}` as never)}</SidebarGroupLabel>
          <SidebarGroupContent>
            <SidebarMenu>
              {items.map((item) => {
                const labelKey = item.children?.length === 1 ? item.children[0]!.key : item.key;
                const label = t(`nav:items.${labelKey}` as never);
                const badgeCount = pendingCounts[item.key] ?? 0;
                const tooltipText =
                  badgeCount > 0
                    ? t("shell:sidebar.pendingTooltip", { label, count: badgeCount })
                    : label;
                return (
                  <SidebarMenuItem key={item.key}>
                    <SidebarMenuButton
                      tooltip={tooltipText}
                      aria-label={badgeCount > 0 ? tooltipText : undefined}
                      isActive={isNavItemActive(item, params, pathname)}
                      className={badgeCount > 0 ? "pr-9" : undefined}
                      render={<Link to={item.to} params={params} />}
                    >
                      <item.icon />
                      <span>{label}</span>
                    </SidebarMenuButton>
                    {badgeCount > 0 ? (
                      <>
                        <SidebarMenuBadge
                          aria-hidden="true"
                          className="top-1/2! right-2 -translate-y-1/2 rounded-full bg-warning/15 px-1.5 text-[11px] font-semibold text-warning-foreground"
                        >
                          {badgeCount > 99 ? "99+" : badgeCount}
                        </SidebarMenuBadge>
                        <span
                          aria-hidden="true"
                          className="pointer-events-none absolute top-1.5 right-1.5 hidden size-2 rounded-full bg-warning-foreground group-data-[collapsible=icon]:block"
                        />
                      </>
                    ) : null}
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
    },
  );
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
                  isActive={isNavItemActive(item, {}, pathname)}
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
  const navigate = useNavigate();
  const lastConsolePath = useShellStore((s) => s.lastConsolePath);
  return (
    <>
      <SidebarGroup>
        <SidebarGroupContent>
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton
                tooltip={t("sidebar.backToConsole")}
                onClick={() => void navigate({ to: (lastConsolePath ?? "/") as never })}
              >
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
            <SidebarMenuItem>
              <SidebarMenuButton
                tooltip={t("userMenu.myLlmUsage")}
                isActive={pathname === "/account/llm-usage"}
                render={<Link to="/account/llm-usage" />}
              >
                <BarChart3Icon />
                <span>{t("userMenu.myLlmUsage")}</span>
              </SidebarMenuButton>
            </SidebarMenuItem>
            <SidebarMenuItem>
              <SidebarMenuButton
                tooltip={t("userMenu.changePassword")}
                isActive={pathname === "/account/password"}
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
