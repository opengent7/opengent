import { Link } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { cn } from "~/lib/utils";

type RoutingSectionTab = "groups" | "policies" | "pii";

type RoutingSectionTabsProps = {
  tenant: string;
  active: RoutingSectionTab;
};

export function RoutingSectionTabs({ tenant, active }: RoutingSectionTabsProps) {
  const { t } = useTranslation("modelGateway");
  const baseCls =
    "inline-flex items-center rounded-md px-3 py-1.5 text-sm font-medium transition-colors";
  return (
    <div
      role="tablist"
      aria-label={t("routeGroups.viewTabs.groups")}
      className="inline-flex w-fit items-center gap-1 rounded-lg border bg-muted/40 p-1"
    >
      <Link
        role="tab"
        aria-selected={active === "groups"}
        to="/t/$tenantSlug/config/route-groups"
        params={{ tenantSlug: tenant }}
        className={cn(
          baseCls,
          active === "groups"
            ? "bg-background text-foreground shadow-xs"
            : "text-muted-foreground hover:text-foreground",
        )}
      >
        {t("routeGroups.viewTabs.groups")}
      </Link>
      <Link
        role="tab"
        aria-selected={active === "policies"}
        to="/t/$tenantSlug/config/model-gateway-policies"
        params={{ tenantSlug: tenant }}
        className={cn(
          baseCls,
          active === "policies"
            ? "bg-background text-foreground shadow-xs"
            : "text-muted-foreground hover:text-foreground",
        )}
      >
        {t("routeGroups.viewTabs.policies")}
      </Link>
      <Link
        role="tab"
        aria-selected={active === "pii"}
        to="/t/$tenantSlug/config/model-gateway-pii"
        params={{ tenantSlug: tenant }}
        className={cn(
          baseCls,
          active === "pii"
            ? "bg-background text-foreground shadow-xs"
            : "text-muted-foreground hover:text-foreground",
        )}
      >
        {t("routeGroups.viewTabs.pii")}
      </Link>
    </div>
  );
}
