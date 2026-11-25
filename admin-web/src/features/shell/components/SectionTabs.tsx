import { Link, useLocation } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { can } from "~/features/access/permissions";
import { useCurrentAccess } from "~/features/shell/context";
import { isNavActive, sectionTabs, TENANT_NAV, visibleNav } from "~/features/shell/nav";
import { cn } from "~/lib/utils";

/** 合并入口（机器、模型）的同组页签：在子页面顶部切换，只列出有权限的子页面。 */
export function SectionTabs() {
  const { t } = useTranslation(["nav"]);
  const access = useCurrentAccess();
  const { pathname } = useLocation();
  if (!access) return null;
  const params = { tenantSlug: access.tenant.slug };
  const tabs = sectionTabs(
    visibleNav(TENANT_NAV, (action) => !action || can(access, action)),
    params,
    pathname,
  );
  if (tabs.length === 0) return null;
  return (
    <nav aria-label={t("nav:sectionTabs")} className="-mb-2 flex gap-1 overflow-x-auto border-b">
      {tabs.map((tab) => {
        const active = isNavActive(tab.to, params, pathname);
        return (
          <Link
            key={tab.key}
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
  );
}
