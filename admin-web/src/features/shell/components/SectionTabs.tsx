import { useQuery } from "@tanstack/react-query";
import { Link, useLocation } from "@tanstack/react-router";
import { ChevronLeftIcon, ChevronRightIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { can } from "~/features/access/permissions";
import { useCurrentAccess, useCurrentTenant, useIsPlatformArea } from "~/features/shell/context";
import {
  isNavActive,
  PLATFORM_NAV,
  sectionTabs,
  TENANT_NAV,
  visibleNav,
} from "~/features/shell/nav";
import { usePlatformPendingCounts, useTenantPendingCounts } from "~/features/shell/pending";
import { tenantQuery } from "~/features/tenants/api";
import { cn } from "~/lib/utils";

export function SectionTabs() {
  const { t } = useTranslation(["nav", "shell"]);
  const access = useCurrentAccess();
  const platform = useIsPlatformArea();
  const currentTenant = useCurrentTenant();
  const tenantDetail = useQuery({
    ...tenantQuery(access?.tenant.slug ?? ""),
    enabled: Boolean(access) && !platform,
    initialData: currentTenant ?? undefined,
  });
  const gatewayEnabled = tenantDetail.data?.security_policy.instance_model_gateway ?? true;
  const pathname = useLocation({ select: (location) => location.pathname });
  const navRef = useRef<HTMLElement>(null);
  const [fade, setFade] = useState({ start: false, end: false });
  const tenantTabs =
    !platform && access
      ? sectionTabs(
          visibleNav(TENANT_NAV, (action) => !action || can(access, action), { gatewayEnabled }),
          { tenantSlug: access.tenant.slug },
          pathname,
        )
      : [];
  const platformTabs = platform ? sectionTabs(PLATFORM_NAV, {}, pathname) : [];
  const tabs = platform ? platformTabs : tenantTabs;
  const params = platform ? {} : { tenantSlug: access?.tenant.slug };
  const activeKey = tabs.find((tab) => isNavActive(tab.to, params, pathname))?.key;

  const hasCustomImagesTab = !platform && tabs.some((tab) => tab.key === "customImages");
  const tenantPending = useTenantPendingCounts(
    hasCustomImagesTab ? access : null,
    hasCustomImagesTab ? { scopes: ["customImages"] } : undefined,
  );
  const platformPending = usePlatformPendingCounts(
    platform && tabs.some((tab) => tab.key === "signupRequests"),
  );
  const tabBadges: Record<string, number> = {
    customImages: tenantPending.customImages,
    signupRequests: platformPending.signupRequests,
  };

  useEffect(() => {
    const el = navRef.current;
    if (!el || tabs.length === 0) return;
    let rafId: number | null = null;
    let scheduled = false;
    let lastFade = el.dataset.fade;
    const update = () => {
      const start = el.scrollLeft > 1;
      const end = el.scrollLeft + el.clientWidth < el.scrollWidth - 1;
      const nextFade = start && end ? "both" : start ? "start" : end ? "end" : "none";
      if (nextFade !== lastFade) {
        lastFade = nextFade;
        el.dataset.fade = nextFade;
      }
      setFade((prev) => (prev.start === start && prev.end === end ? prev : { start, end }));
    };
    const scheduleUpdate = () => {
      if (scheduled) return;
      scheduled = true;
      const id = requestAnimationFrame(() => {
        scheduled = false;
        rafId = null;
        update();
      });
      if (scheduled) {
        rafId = id;
      }
    };
    const active = activeKey
      ? el.querySelector<HTMLElement>(`[data-tab-key="${activeKey}"]`)
      : null;
    if (active && active.offsetLeft + active.offsetWidth > el.clientWidth) {
      el.scrollLeft = active.offsetLeft + active.offsetWidth - el.clientWidth + 48;
    }
    update();
    el.addEventListener("scroll", scheduleUpdate, { passive: true });
    const resizeObserver = typeof ResizeObserver === "function" ? new ResizeObserver(update) : null;
    resizeObserver?.observe(el);
    const mutationObserver =
      typeof MutationObserver === "function" ? new MutationObserver(scheduleUpdate) : null;
    mutationObserver?.observe(el, { childList: true });
    return () => {
      if (rafId !== null) cancelAnimationFrame(rafId);
      scheduled = false;
      el.removeEventListener("scroll", scheduleUpdate);
      resizeObserver?.disconnect();
      mutationObserver?.disconnect();
    };
  }, [activeKey, tabs.length]);

  if ((!platform && !access) || tabs.length === 0) return null;
  const scrollBy = (delta: number) => navRef.current?.scrollBy({ left: delta, behavior: "smooth" });
  return (
    <div className="relative -mb-2 flex min-w-0 items-center">
      {fade.start ? (
        <button
          type="button"
          tabIndex={-1}
          aria-label={t("shell:tabs.scrollLeft")}
          onClick={() => scrollBy(-200)}
          className="absolute left-0 z-10 flex size-6 items-center justify-center rounded-full border bg-background/95 text-muted-foreground shadow-xs transition-colors hover:text-foreground"
        >
          <ChevronLeftIcon className="size-3.5" />
        </button>
      ) : null}
      <nav
        ref={navRef}
        aria-label={t("nav:sectionTabs")}
        className="no-scrollbar flex w-full gap-1 overflow-x-auto border-b data-[fade=both]:mask-[linear-gradient(to_right,transparent,black_3rem,black_calc(100%-3rem),transparent)] data-[fade=end]:mask-[linear-gradient(to_right,black_calc(100%-3rem),transparent)] data-[fade=start]:mask-[linear-gradient(to_right,transparent,black_3rem)]"
      >
        {tabs.map((tab) => {
          const active = isNavActive(tab.to, params, pathname);
          const badgeCount = tabBadges[tab.key] ?? 0;
          const label = t(`nav:items.${tab.key}` as never);
          const linkClass = cn(
            "-mb-px flex shrink-0 items-center gap-1.5 border-b-2 px-3 pt-1 pb-2.5 text-sm font-medium whitespace-nowrap transition-colors outline-none focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid",
            active
              ? "border-foreground text-foreground"
              : "border-transparent text-muted-foreground hover:text-foreground",
          );
          const badge =
            badgeCount > 0 ? (
              <span
                aria-hidden="true"
                className="rounded-full bg-warning/15 px-1.5 py-0.5 text-xs leading-none font-medium text-warning-foreground tabular-nums"
              >
                {badgeCount > 99 ? "99+" : badgeCount}
              </span>
            ) : null;
          return platform ? (
            <Link
              key={tab.key}
              data-tab-key={tab.key}
              to={tab.to as (typeof platformTabs)[number]["to"]}
              aria-current={active ? "page" : undefined}
              aria-label={
                badgeCount > 0
                  ? t("shell:sidebar.pendingTooltip", { label, count: badgeCount })
                  : undefined
              }
              className={linkClass}
            >
              <tab.icon className="size-4" />
              {label}
              {badge}
            </Link>
          ) : (
            <Link
              key={tab.key}
              data-tab-key={tab.key}
              to={tab.to as (typeof tenantTabs)[number]["to"]}
              params={{ tenantSlug: access!.tenant.slug }}
              aria-current={active ? "page" : undefined}
              aria-label={
                badgeCount > 0
                  ? t("shell:sidebar.pendingTooltip", { label, count: badgeCount })
                  : undefined
              }
              className={linkClass}
            >
              <tab.icon className="size-4" />
              {label}
              {badge}
            </Link>
          );
        })}
      </nav>
      {fade.end ? (
        <button
          type="button"
          tabIndex={-1}
          aria-label={t("shell:tabs.scrollRight")}
          onClick={() => scrollBy(200)}
          className="absolute right-0 z-10 flex size-6 items-center justify-center rounded-full border bg-background/95 text-muted-foreground shadow-xs transition-colors hover:text-foreground"
        >
          <ChevronRightIcon className="size-3.5" />
        </button>
      ) : null}
    </div>
  );
}
