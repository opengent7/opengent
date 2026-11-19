import { useQuery } from "@tanstack/react-query";
import { useLocation, useNavigate } from "@tanstack/react-router";
import { ChevronsUpDownIcon, ShieldIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { useCurrentTenant, useIsPlatformArea, useMe } from "~/features/shell/context";
import { tenantSection } from "~/features/shell/nav";
import { platformTenantsQuery } from "~/features/tenants/api";

/** 租户切换：切换时保留当前页面类型（AGENTS.md §4.5）；超级管理员还可以进入平台区或其他租户的租户视图。 */
export function TenantSwitcher() {
  const { t } = useTranslation("shell");
  const me = useMe();
  const tenant = useCurrentTenant();
  const platform = useIsPlatformArea();
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const superAdmin = me.user.is_super_admin;
  const others = useQuery({ ...platformTenantsQuery(), enabled: superAdmin });
  const memberIDs = new Set(me.tenants.map((m) => m.id));
  const otherTenants = (others.data?.items ?? []).filter((x) => !memberIDs.has(x.id));

  const go = (slug: string) =>
    void navigate({ to: tenantSection(pathname), params: { tenantSlug: slug } });
  const current = platform ? t("tenantSwitcher.platform") : tenant?.name;
  const label = current ?? t("tenantSwitcher.label");

  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <Button
            variant="ghost"
            className="max-w-64 gap-1.5"
            // 可访问名称要包含按钮上显示的文字（WCAG 2.5.3），否则语音输入念出看到的名称时找不到这个按钮。
            aria-label={current ? t("tenantSwitcher.labelCurrent", { name: current }) : label}
          />
        }
      >
        <span className="truncate font-medium">{label}</span>
        <ChevronsUpDownIcon data-icon="inline-end" className="text-muted-foreground" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-64">
        {me.tenants.length > 0 ? (
          <DropdownMenuGroup>
            <DropdownMenuLabel>{t("tenantSwitcher.myTenants")}</DropdownMenuLabel>
            {me.tenants.map((m) => (
              <DropdownMenuItem
                key={m.id}
                disabled={m.status !== "active" && !superAdmin}
                onClick={() => go(m.slug)}
              >
                <span className="flex-1 truncate">{m.name}</span>
                {m.status !== "active" ? (
                  <Badge variant="outline">{t("tenantSwitcher.suspended")}</Badge>
                ) : (
                  <Badge variant="secondary">{t(`roles.${m.role}`)}</Badge>
                )}
              </DropdownMenuItem>
            ))}
          </DropdownMenuGroup>
        ) : null}
        {superAdmin ? (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuItem onClick={() => void navigate({ to: "/platform" })}>
                <ShieldIcon />
                {t("tenantSwitcher.platform")}
              </DropdownMenuItem>
            </DropdownMenuGroup>
            {otherTenants.length > 0 ? (
              <DropdownMenuGroup>
                <DropdownMenuLabel>{t("tenantSwitcher.allTenants")}</DropdownMenuLabel>
                {otherTenants.map((x) => (
                  <DropdownMenuItem key={x.id} onClick={() => go(x.slug)}>
                    <span className="flex-1 truncate">{x.name}</span>
                  </DropdownMenuItem>
                ))}
              </DropdownMenuGroup>
            ) : null}
          </>
        ) : null}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
