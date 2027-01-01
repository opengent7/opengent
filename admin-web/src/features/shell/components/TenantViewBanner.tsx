import { Link } from "@tanstack/react-router";
import { ShieldAlertIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { buttonVariants } from "~/components/ui/button";
import { useCurrentAccess } from "~/features/shell/context";
import { parseStoredLocation, useShellStore } from "~/features/shell/store";

export function TenantViewBanner() {
  const { t } = useTranslation("shell");
  const access = useCurrentAccess();
  const lastPlatformPath = useShellStore((s) => s.lastPlatformPath);
  if (!access?.viaPlatform) return null;
  const back = parseStoredLocation(lastPlatformPath, "/platform", "/platform");
  return (
    <div
      role="status"
      className="flex items-center gap-3 border-b border-warning/30 bg-warning/10 px-4 py-2 text-xs text-warning-foreground sm:px-6 lg:px-8"
    >
      <ShieldAlertIcon className="size-4 shrink-0" />
      <span className="flex-1">{t("tenantView.banner", { tenant: access.tenant.name })}</span>
      <Link
        to={back.to as never}
        search={back.search as never}
        className={buttonVariants({ size: "sm", variant: "outline" })}
      >
        {t("tenantView.back")}
      </Link>
    </div>
  );
}
