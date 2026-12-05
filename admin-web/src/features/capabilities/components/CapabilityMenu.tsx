import { MoreHorizontalIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { type CapabilityKind, capKeys } from "~/features/capabilities/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Status = "active" | "disabled" | "blocked";
type Item = { id: string; name: string; status: Status };
export type MenuAction = { key: string; label: string; disabled?: boolean; onSelect: () => void };

type CapabilityMenuProps = {
  tenant: string;
  kind: CapabilityKind;
  item: Item;
  /** 条目自己的操作（上传版本、编辑、版本历史等），列在状态操作之前。 */
  actions: MenuAction[];
  /** 拉黑只有租户管理员可以设置或解除。 */
  canBlock: boolean;
};

/** 条目的操作菜单：自定义操作 + 停用 / 启用、拉黑 / 解除、删除（需求文档 §10.2.17）。 */
export function CapabilityMenu({ tenant, kind, item, actions, canBlock }: CapabilityMenuProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [confirm, setConfirm] = useState<"block" | "delete" | null>(null);
  const invalidate = [capKeys.all(tenant)];
  const setStatus = useApiMutation<Status, unknown>({
    mutationFn: (status: Status): Promise<unknown> => {
      if (kind === "skill")
        return api.skills.update({ path: { skill: item.id }, body: { status } });
      if (kind === "mcp")
        return api.mcpServers.update({ path: { mcp_server: item.id }, body: { status } });
      return api.agentPlugins.update({ path: { plugin: item.id }, body: { status } });
    },
    invalidate,
    success: (_, s) => t(`capabilities:statusChanged.${s}`, { name: item.name }),
  });
  const remove = useApiMutation<void, unknown>({
    mutationFn: (): Promise<unknown> => {
      if (kind === "skill") return api.skills.delete({ path: { skill: item.id } });
      if (kind === "mcp") return api.mcpServers.delete({ path: { mcp_server: item.id } });
      return api.agentPlugins.delete({ path: { plugin: item.id } });
    },
    invalidate,
    success: t("capabilities:deleted"),
  });
  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger
          render={
            <Button
              variant="ghost"
              size="icon-sm"
              aria-label={t("capabilities:actionsFor", { name: item.name })}
            />
          }
        >
          <MoreHorizontalIcon />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-44">
          {actions.length > 0 ? (
            <DropdownMenuGroup>
              {actions.map((a) => (
                <DropdownMenuItem key={a.key} disabled={a.disabled} onClick={a.onSelect}>
                  {a.label}
                </DropdownMenuItem>
              ))}
            </DropdownMenuGroup>
          ) : null}
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            {item.status === "active" ? (
              <DropdownMenuItem onClick={() => setStatus.mutate("disabled")}>
                {t("capabilities:disable")}
              </DropdownMenuItem>
            ) : item.status === "disabled" ? (
              <DropdownMenuItem onClick={() => setStatus.mutate("active")}>
                {t("capabilities:enable")}
              </DropdownMenuItem>
            ) : null}
            {canBlock && item.status !== "blocked" ? (
              <DropdownMenuItem variant="destructive" onClick={() => setConfirm("block")}>
                {t("capabilities:block")}
              </DropdownMenuItem>
            ) : null}
            {canBlock && item.status === "blocked" ? (
              <DropdownMenuItem onClick={() => setStatus.mutate("active")}>
                {t("capabilities:unblock")}
              </DropdownMenuItem>
            ) : null}
            <DropdownMenuItem variant="destructive" onClick={() => setConfirm("delete")}>
              {t("common:actions.delete")}
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <ConfirmDialog
        open={confirm !== null}
        onOpenChange={(o) => !o && setConfirm(null)}
        title={confirm === "block" ? t("capabilities:blockTitle") : t("capabilities:deleteTitle")}
        description={
          confirm === "block"
            ? t("capabilities:blockDescription", { name: item.name })
            : t("capabilities:deleteDescription", { name: item.name })
        }
        confirmLabel={confirm === "block" ? t("capabilities:block") : t("common:actions.delete")}
        destructive
        onConfirm={async () => {
          if (confirm === "block") await setStatus.mutateAsync("blocked");
          else await remove.mutateAsync();
        }}
      />
    </>
  );
}
