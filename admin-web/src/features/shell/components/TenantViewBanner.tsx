import { Link } from "@tanstack/react-router";
import { ShieldAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { useCurrentAccess } from "~/features/shell/context";

/** 超级管理员以租户视图管理租户时常驻的提示条（需求文档 §10.2.14）。 */
export function TenantViewBanner() {
  const { t } = useTranslation("shell");
  const access = useCurrentAccess();
  if (!access?.viaPlatform) return null;
  return (
    <div
      role="status"
      className="flex items-center gap-3 border-b border-warning/30 bg-warning/10 px-6 py-2 text-xs text-warning-foreground"
    >
      <ShieldAlertIcon className="size-4 shrink-0" />
      <span className="flex-1">{t("tenantView.banner", { tenant: access.tenant.name })}</span>
      <Button size="sm" variant="outline" nativeButton={false} render={<Link to="/platform" />}>
        {t("tenantView.back")}
      </Button>
    </div>
  );
}
