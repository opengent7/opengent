import type { components } from "@opengent/sdk";
import { MoreHorizontalIcon } from "~/components/icons";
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
import {
  canRun,
  capabilityUnavailableReason,
  isHibernateColdStart,
  type InstanceAction,
  type TargetCapabilityGates,
} from "~/features/instances/actions";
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
  capabilities?: TargetCapabilityGates | null;
  onAction: (action: InstanceAction, inst: Instance) => void;
};

export function InstanceActionsMenu({
  instance,
  capabilities,
  onAction,
}: InstanceActionsMenuProps) {
  const { t } = useTranslation("instances");
  const access = useCurrentAccess();
  const admin =
    access !== null && can(access, "project.manage", { projectId: instance.project_id });
  const tenantAdmin = access !== null && isTenantAdmin(access);
  const s = instance.state;
  const coldStartHibernate = isHibernateColdStart(capabilities, instance.sandbox);
  const lifecycle = LIFECYCLE.filter((a) => canRun(s, a, admin, tenantAdmin));
  const pin: InstanceAction | null = instance.pinned
    ? canRun(s, "unpin", admin, tenantAdmin, capabilities)
      ? "unpin"
      : null
    : canRun(s, "pin", admin, tenantAdmin, capabilities)
      ? "pin"
      : null;
  const removal = (["undelete", "delete", "forceDelete"] as const).filter((a) =>
    canRun(s, a, admin, tenantAdmin, capabilities),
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
      <DropdownMenuContent align="end" className="w-48">
        {lifecycle.length > 0 ? (
          <DropdownMenuGroup>
            {lifecycle.map((a) => {
              const disabledReason = capabilityUnavailableReason(a, capabilities);
              const title = disabledReason
                ? t(`capabilityDisabled.${disabledReason}`)
                : a === "hibernate" && coldStartHibernate
                  ? t("hibernateColdStartNotice")
                  : undefined;
              return (
                <DropdownMenuItem
                  key={a}
                  disabled={disabledReason !== null}
                  title={title}
                  onClick={() => onAction(a, instance)}
                >
                  {t(`actions.${a}.label`)}
                </DropdownMenuItem>
              );
            })}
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
