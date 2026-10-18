import type { components } from "@opengent/sdk";
import { MoreHorizontalIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { can, isTenantAdmin } from "~/features/access/permissions";
import { canRun, type InstanceAction } from "~/features/instances/actions";
import { useCurrentAccess } from "~/features/shell/context";

type Instance = components["schemas"]["Instance"];

export const LIFECYCLE: InstanceAction[] = [
  "start",
  "wake",
  "hibernate",
  "restart",
  "stop",
  "retry",
  "keepAwake",
  "snapshot",
  "rebuild",
  "restore",
  "archive",
  "transfer",
];

type InstanceActionsMenuProps = {
  instance: Instance;
  onAction: (action: InstanceAction, inst: Instance) => void;
};

/** 实例行的操作菜单：只列出当前状态允许的操作；管理员界面没有"进入实例"（需求文档 §10.2.3）。 */
export function InstanceActionsMenu({ instance, onAction }: InstanceActionsMenuProps) {
  const { t } = useTranslation("instances");
  const access = useCurrentAccess();
  const admin =
    access !== null && can(access, "project.manage", { projectId: instance.project_id });
  const tenantAdmin = access !== null && isTenantAdmin(access);
  const s = instance.state;
  const lifecycle = LIFECYCLE.filter((a) => canRun(s, a, admin, tenantAdmin));
  const pin: InstanceAction | null = instance.pinned
    ? canRun(s, "unpin", admin, tenantAdmin)
      ? "unpin"
      : null
    : canRun(s, "pin", admin, tenantAdmin)
      ? "pin"
      : null;
  const removal = (["undelete", "delete", "forceDelete"] as const).filter((a) =>
    canRun(s, a, admin, tenantAdmin),
  );
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={t("actionsFor", { name: instance.name })}
          />
        }
      >
        <MoreHorizontalIcon />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-44">
        {lifecycle.length > 0 ? (
          <DropdownMenuGroup>
            {lifecycle.map((a) => (
              <DropdownMenuItem key={a} onClick={() => onAction(a, instance)}>
                {t(`actions.${a}.label`)}
              </DropdownMenuItem>
            ))}
          </DropdownMenuGroup>
        ) : null}
        {pin ? (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuItem onClick={() => onAction(pin, instance)}>
                {t(`actions.${pin}.label`)}
              </DropdownMenuItem>
            </DropdownMenuGroup>
          </>
        ) : null}
        {removal.length > 0 ? (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              {removal.map((a) => (
                <DropdownMenuItem
                  key={a}
                  variant={a === "undelete" ? "default" : "destructive"}
                  onClick={() => onAction(a, instance)}
                >
                  {t(`actions.${a}.label`)}
                </DropdownMenuItem>
              ))}
            </DropdownMenuGroup>
          </>
        ) : null}
        {lifecycle.length === 0 && !pin && removal.length === 0 ? (
          <DropdownMenuGroup>
            <DropdownMenuItem disabled>{t("noActions")}</DropdownMenuItem>
          </DropdownMenuGroup>
        ) : null}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
