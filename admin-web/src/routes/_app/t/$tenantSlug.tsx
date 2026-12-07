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

/** 跨租户与不存在的租户统一跳转无权访问页，不泄露租户存在性。 */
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
