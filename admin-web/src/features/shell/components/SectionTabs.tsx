import { Link, useLocation } from "@tanstack/react-router";
import { ChevronLeftIcon, ChevronRightIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { can } from "~/features/access/permissions";
import { useCurrentAccess } from "~/features/shell/context";
import { isNavActive, sectionTabs, TENANT_NAV, visibleNav } from "~/features/shell/nav";
import { cn } from "~/lib/utils";

/** 合并入口（机器、模型）的同组页签：在子页面顶部切换，只列出有权限的子页面。 */
export function SectionTabs() {
  const { t } = useTranslation(["nav", "shell"]);
  const access = useCurrentAccess();
  const { pathname } = useLocation();
  const navRef = useRef<HTMLElement>(null);
  const [fade, setFade] = useState({ start: false, end: false });
  const tabs = access
    ? sectionTabs(
        visibleNav(TENANT_NAV, (action) => !action || can(access, action)),
        { tenantSlug: access.tenant.slug },
        pathname,
      )
    : [];

  const activeKey = access
    ? tabs.find((tab) => isNavActive(tab.to, { tenantSlug: access.tenant.slug }, pathname))?.key
    : undefined;

  useEffect(() => {
    const el = navRef.current;
    if (!el || typeof ResizeObserver === "undefined" || tabs.length === 0) return;
    const update = () => {
      const start = el.scrollLeft > 1;
      const end = el.scrollLeft + el.clientWidth < el.scrollWidth - 1;
      el.dataset.fade = start && end ? "both" : start ? "start" : end ? "end" : "none";
      setFade((prev) => (prev.start === start && prev.end === end ? prev : { start, end }));
    };
    const active = activeKey
      ? el.querySelector<HTMLElement>(`[data-tab-key="${activeKey}"]`)
      : null;
    if (active && active.offsetLeft + active.offsetWidth > el.clientWidth) {
      el.scrollLeft = active.offsetLeft + active.offsetWidth - el.clientWidth + 48;
    }
    update();
    el.addEventListener("scroll", update, { passive: true });
    const observer = new ResizeObserver(update);
    observer.observe(el);
    return () => {
      el.removeEventListener("scroll", update);
      observer.disconnect();
    };
  }, [activeKey, tabs.length]);

  if (!access || tabs.length === 0) return null;
  const params = { tenantSlug: access.tenant.slug };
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
          return (
            <Link
              key={tab.key}
              data-tab-key={tab.key}
              to={tab.to}
              params={params}
              aria-current={active ? "page" : undefined}
              className={cn(
                "-mb-px flex shrink-0 items-center gap-1.5 border-b-2 px-3 pt-1 pb-3 text-sm whitespace-nowrap transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring",
                active
                  ? "border-foreground font-medium text-foreground"
                  : "border-transparent text-muted-foreground hover:text-foreground",
              )}
            >
              <tab.icon className="size-4" />
              {t(`nav:items.${tab.key}` as never)}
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
