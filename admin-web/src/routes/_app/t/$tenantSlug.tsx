import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { createFileRoute, Link, Outlet, redirect } from "@tanstack/react-router";
import { useEffect } from "react";
import { useTranslation } from "react-i18next";

import { setCurrentTenant } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ensureRouteQueryData } from "~/api/queryClient";
import { buttonVariants } from "~/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import {
  can,
  hasAdminAccess,
  needsProjectsForTenantAccess,
  tenantAccess,
} from "~/features/access/permissions";
import { tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";
import { recordTenantView } from "~/features/tenants/tenantView";
import {
  cancelPendingAutoLocale,
  detectLocale,
  i18n,
  isLocale,
  LOCALE_STORAGE_KEY,
  setLocale,
} from "~/i18n";
import { setCurrentTimeZone } from "~/lib/format";
import { useThemeStore } from "~/stores/theme";

function readStoredLocale(): string | null {
  try {
    return localStorage.getItem(LOCALE_STORAGE_KEY);
  } catch {
    return null;
  }
}

export const Route = createFileRoute("/_app/t/$tenantSlug")({
  beforeLoad: async ({ context, params, location, preload, abortController }) => {
    const slug = params.tenantSlug;
    const { queryClient, me } = context;
    const tq = tenantQuery(slug);
    const bootTenant = context.bootTenant?.slug === slug ? context.bootTenant : undefined;
    const baseTenantQueryFn = tq.queryFn;
    const tenantOptions =
      bootTenant && typeof baseTenantQueryFn === "function"
        ? {
            ...tq,
            queryFn: (ctx: Parameters<typeof baseTenantQueryFn>[0]) => {
              const inflight = bootTenant.takeInflight(ctx.signal);
              if (inflight) return inflight;
              return baseTenantQueryFn(ctx);
            },
          }
        : tq;
    const knownMembership = me.tenants.find((t) => t.slug === slug || t.id === slug);
    const shouldPrefetchProjects = needsProjectsForTenantAccess(me, knownMembership);
    let tenant: components["schemas"]["Tenant"];
    let projects: components["schemas"]["Project"][] = [];
    try {
      if (shouldPrefetchProjects) {
        const [tenantResult, projectsResult] = await Promise.allSettled([
          ensureRouteQueryData(queryClient, tenantOptions),
          ensureRouteQueryData(queryClient, tenantProjectsQuery(slug)),
        ]);
        if (tenantResult.status === "rejected") throw tenantResult.reason;
        tenant = tenantResult.value;
        const resolvedMembership = me.tenants.find((t) => t.id === tenant.id);
        if (needsProjectsForTenantAccess(me, resolvedMembership, tenant.status)) {
          if (projectsResult.status === "rejected") throw projectsResult.reason;
          projects = projectsResult.value;
        }
      } else {
        tenant = await ensureRouteQueryData(queryClient, tenantOptions);
        const resolvedMembership = me.tenants.find((t) => t.id === tenant.id);
        if (needsProjectsForTenantAccess(me, resolvedMembership, tenant.status)) {
          projects = await ensureRouteQueryData(queryClient, tenantProjectsQuery(slug));
        }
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
    if (!preload && !abortController?.signal.aborted) {
      if (!me.user.locale && !readStoredLocale() && isLocale(tenant.default_locale)) {
        const targetLocale = detectLocale({ tenant: tenant.default_locale });
        if (targetLocale !== i18n.language) {
          await setLocale(targetLocale, false, abortController?.signal).catch(() => undefined);
        } else {
          cancelPendingAutoLocale(targetLocale);
        }
      } else {
        cancelPendingAutoLocale(isLocale(i18n.language) ? i18n.language : undefined);
      }
    }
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
    if (!userLocale && !readStoredLocale() && isLocale(defaultLocale)) {
      const targetLocale = detectLocale({ tenant: defaultLocale });
      if (targetLocale !== i18n.language) {
        const controller = new AbortController();
        void setLocale(targetLocale, false, controller.signal);
        return () => controller.abort();
      }
      cancelPendingAutoLocale(targetLocale);
    } else {
      cancelPendingAutoLocale(isLocale(i18n.language) ? i18n.language : undefined);
    }
  }, [defaultLocale, userLocale]);

  return <Outlet />;
}
