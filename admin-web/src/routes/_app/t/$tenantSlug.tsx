import { createFileRoute, Outlet, redirect } from "@tanstack/react-router";
import { useEffect } from "react";

import { setCurrentTenant } from "~/api/client";
import { isApiError } from "~/api/errors";
import { Skeleton } from "~/components/ui/skeleton";
import { hasAdminAccess, tenantAccess } from "~/features/access/permissions";
import { tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";
import { recordTenantView } from "~/features/tenants/tenantView";
import { detectLocale, isLocale, LOCALE_STORAGE_KEY, setLocale } from "~/i18n";
import { setCurrentTimeZone } from "~/lib/format";
import { useThemeStore } from "~/stores/theme";

/**
 * 租户作用域：加载租户与调用者可见的项目，计算访问上下文；没有管理功能时去"无权访问"页。
 * 跨租户或不存在的租户同样去"无权访问"页，不区分两者（AGENTS.md §3.3）。
 */
export const Route = createFileRoute("/_app/t/$tenantSlug")({
  beforeLoad: async ({ context, params }) => {
    const slug = params.tenantSlug;
    const { queryClient, me } = context;
    let tenant, projects;
    try {
      [tenant, projects] = await Promise.all([
        queryClient.ensureQueryData(tenantQuery(slug)),
        queryClient.ensureQueryData(tenantProjectsQuery(slug)),
      ]);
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
    setCurrentTenant(tenant.slug);
    setCurrentTimeZone(me.user.timezone, tenant.default_timezone);
    if (access.viaPlatform) await recordTenantView(tenant.id);
    return { access, tenant };
  },
  pendingMs: 150,
  pendingComponent: TenantRoutePending,
  component: TenantLayout,
});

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
  const { tenant, me } = Route.useRouteContext();
  const setBrandColor = useThemeStore((s) => s.setBrandColor);
  const brandColor = tenant.branding.primary_color;

  useEffect(() => {
    setBrandColor(brandColor);
    return () => setBrandColor(undefined);
  }, [brandColor, setBrandColor]);

  // 语言顺序：用户设置 → 租户默认 → 浏览器（AGENTS.md §5）。用户没有设置、本机也没有选择过时使用租户默认语言。
  const defaultLocale = tenant.default_locale;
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
