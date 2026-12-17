import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { createFileRoute, Link, Outlet, redirect } from "@tanstack/react-router";
import { useEffect } from "react";
import { useTranslation } from "react-i18next";

import { setCurrentTenant } from "~/api/client";
import { isApiError } from "~/api/errors";
import { buttonVariants } from "~/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import { can, hasAdminAccess, tenantAccess } from "~/features/access/permissions";
import { tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";
import { recordTenantView } from "~/features/tenants/tenantView";
import { detectLocale, isLocale, LOCALE_STORAGE_KEY, setLocale } from "~/i18n";
import { setCurrentTimeZone } from "~/lib/format";
import { useThemeStore } from "~/stores/theme";

/** 跨租户与不存在的租户统一跳转无权访问页，不泄露租户存在性。 */
export const Route = createFileRoute("/_app/t/$tenantSlug")({
  beforeLoad: async ({ context, params, location }) => {
    const slug = params.tenantSlug;
    const { queryClient, me } = context;
    let tenant;
    let projects: components["schemas"]["Project"][] = [];
    try {
      tenant = await queryClient.ensureQueryData(tenantQuery(slug));
      if (tenant.status !== "deleting" || me.user.is_super_admin) {
        projects = await queryClient.ensureQueryData(tenantProjectsQuery(slug));
      }
    } catch (err) {
      if (isApiError(err) && (err.status === 403 || err.status === 404)) {
        throw redirect({ to: "/no-access", search: { tenant: slug } });
      }
      throw err;
    }
    const access = tenantAccess(
      me,
      { id: tenant.id, slug: tenant.slug, name: tenant.name, status: tenant.status },
      projects,
    );
    if (!access || !hasAdminAccess(access)) {
      throw redirect({ to: "/no-access", search: { tenant: slug } });
    }
    if (tenant.status === "deleting" && !me.user.is_super_admin) {
      if (!can(access, "settings.view")) {
        throw redirect({ to: "/no-access", search: { tenant: slug } });
      }
      const normalized = location.pathname.replace(/\/+$/, "");
      if (
        normalized !== `/t/${slug}/settings` &&
        normalized !== `/t/${encodeURIComponent(slug)}/settings`
      ) {
        throw redirect({
          to: "/t/$tenantSlug/settings",
          params: { tenantSlug: slug },
          replace: true,
        });
      }
    }
    // beforeLoad 保持纯读无副作用：绝不在异步加载中修改全局租户/时区或写审计，防止慢请求被取消后晚到污染当前租户。
    return { access, tenant };
  },
  pendingMs: 150,
  pendingComponent: TenantRoutePending,
  notFoundComponent: TenantNotFound,
  component: TenantLayout,
});

function TenantNotFound() {
  const { t } = useTranslation("common");
  const { tenantSlug } = Route.useParams();
  return (
    <Empty className="min-h-80 border">
      <EmptyHeader>
        <EmptyTitle>404</EmptyTitle>
        <EmptyDescription>{t("errors.notFound")}</EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Link
          to="/t/$tenantSlug"
          params={{ tenantSlug }}
          className={buttonVariants({ variant: "outline" })}
        >
          {t("actions.backHome")}
        </Link>
      </EmptyContent>
    </Empty>
  );
}

function TenantRoutePending() {
  return (
    <div className="flex flex-col gap-6" aria-busy="true">
      <div className="flex flex-col gap-2">
        <Skeleton className="h-7 w-40" />
        <Skeleton className="h-4 w-72" />
      </div>
      <Skeleton className="h-64 rounded-xl" />
    </div>
  );
}

function TenantLayout() {
  const { access, tenant, me } = Route.useRouteContext();
  const liveTenant = useQuery(tenantQuery(tenant.slug));
  const activeTenant = liveTenant.data ?? tenant;
  const setBrandColor = useThemeStore((s) => s.setBrandColor);
  const brandColor = activeTenant.branding.primary_color;

  useEffect(() => {
    setCurrentTenant(tenant.slug);
    setCurrentTimeZone(me.user.timezone, activeTenant.default_timezone);
    if (access.viaPlatform) {
      void recordTenantView(tenant.id).catch(() => undefined);
    }
  }, [access.viaPlatform, activeTenant.default_timezone, me.user.timezone, tenant.id, tenant.slug]);

  useEffect(() => {
    setBrandColor(brandColor);
    return () => setBrandColor(undefined);
  }, [brandColor, setBrandColor]);

  const defaultLocale = activeTenant.default_locale;
  const userLocale = me.user.locale;
  useEffect(() => {
    let stored: string | null = null;
    try {
      stored = localStorage.getItem(LOCALE_STORAGE_KEY);
    } catch {
      stored = null;
    }
    if (!userLocale && !stored && isLocale(defaultLocale)) {
      void setLocale(detectLocale({ tenant: defaultLocale }), false);
    }
  }, [defaultLocale, userLocale]);

  return <Outlet />;
}
