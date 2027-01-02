import { createFileRoute, Link, redirect } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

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
import { meQuery } from "~/features/auth/api";
import { consumeBootPrefetch, restoreSession } from "~/features/auth/session";
import { AppShell } from "~/features/shell/components/AppShell";
import { tenantQuery } from "~/features/tenants/api";

export function extractTenantSlugFromPath(pathname: string): string | undefined {
  const match = /^\/t\/([^/]+)(?:\/|$)/.exec(pathname);
  if (!match?.[1]) return undefined;
  try {
    return decodeURIComponent(match[1]);
  } catch {
    return match[1];
  }
}

const SIDEBAR_SKELETON_KEYS = ["s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8"] as const;
const CARD_SKELETON_KEYS = ["c1", "c2", "c3", "c4"] as const;

function AppShellPending() {
  return (
    <div className="flex min-h-svh w-full bg-background" aria-busy="true">
      <aside className="hidden w-64 shrink-0 flex-col gap-4 border-r bg-sidebar p-4 md:flex">
        <Skeleton className="h-8 w-36" />
        <div className="flex flex-col gap-2 pt-2">
          {SIDEBAR_SKELETON_KEYS.map((k) => (
            <Skeleton key={k} className="h-7 w-full" />
          ))}
        </div>
      </aside>
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-14 shrink-0 items-center justify-between border-b px-4">
          <Skeleton className="h-7 w-32" />
          <div className="flex items-center gap-2">
            <Skeleton className="h-8 w-8 rounded-md" />
            <Skeleton className="h-8 w-8 rounded-full" />
          </div>
        </header>
        <div className="flex flex-col gap-6 px-4 py-6 sm:px-6 lg:px-8">
          <div className="flex flex-col gap-2">
            <Skeleton className="h-7 w-40" />
            <Skeleton className="h-4 w-72" />
          </div>
          <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
            {CARD_SKELETON_KEYS.map((k) => (
              <Skeleton key={k} className="h-28 rounded-xl" />
            ))}
          </div>
          <Skeleton className="h-64 rounded-xl" />
        </div>
      </div>
    </div>
  );
}

export const Route = createFileRoute("/_app")({
  beforeLoad: async ({ context, location }) => {
    if (!(await restoreSession())) {
      throw redirect({ to: "/login", search: { redirect: location.href } });
    }
    const tenantSlug = extractTenantSlugFromPath(location.pathname);
    const boot = consumeBootPrefetch(tenantSlug);
    const skipTenantPrefetch = boot.me?.data?.user.must_change_password === true;
    if (tenantSlug && !skipTenantPrefetch) {
      const tq = tenantQuery(tenantSlug);
      if (boot.tenant?.data !== undefined) {
        context.queryClient.setQueryData(tq.queryKey, boot.tenant.data, {
          updatedAt: boot.tenant.fetchedAt,
        });
      } else {
        const baseTenantQueryFn = tq.queryFn;
        void context.queryClient.prefetchQuery({
          ...tq,
          queryFn: (ctx) => {
            const inflight = boot.tenant?.takeInflight(ctx.signal);
            if (inflight) return inflight;
            if (typeof baseTenantQueryFn !== "function") {
              throw new Error("Missing tenant query function");
            }
            return baseTenantQueryFn(ctx);
          },
        });
      }
    }
    const mq = meQuery();
    if (boot.me?.data !== undefined) {
      context.queryClient.setQueryData(mq.queryKey, boot.me.data, {
        updatedAt: boot.me.fetchedAt,
      });
    }
    const baseMeQueryFn = mq.queryFn;
    const me = await ensureRouteQueryData(context.queryClient, {
      ...mq,
      queryFn: (ctx) => {
        const inflight = boot.me?.takeInflight(ctx.signal);
        if (inflight) return inflight;
        if (typeof baseMeQueryFn !== "function") {
          throw new Error("Missing me query function");
        }
        return baseMeQueryFn(ctx);
      },
    });
    if (me.user.must_change_password) throw redirect({ to: "/change-password" });
    return { me };
  },
  pendingMs: 150,
  pendingComponent: AppShellPending,
  notFoundComponent: AppNotFound,
  component: AppShell,
});

function AppNotFound() {
  const { t } = useTranslation("common");
  return (
    <Empty className="min-h-80 border">
      <EmptyHeader>
        <EmptyTitle>404</EmptyTitle>
        <EmptyDescription>{t("errors.notFound")}</EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Link to="/" className={buttonVariants({ variant: "outline" })}>
          {t("actions.backHome")}
        </Link>
      </EmptyContent>
    </Empty>
  );
}
