import { MoreHorizontalIcon } from "~/components/icons";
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
import { instanceCapabilityFilter } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Status = "active" | "disabled" | "blocked";
type Item = { id: string; name: string; status: Status };
export type MenuAction = { key: string; label: string; disabled?: boolean; onSelect: () => void };

type CapabilityMenuProps = {
  tenant: string;
  kind: CapabilityKind;
  item: Item;
  actions: MenuAction[];
  canBlock: boolean;
};

export function CapabilityMenu({ tenant, kind, item, actions, canBlock }: CapabilityMenuProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [confirm, setConfirm] = useState<"block" | "delete" | null>(null);
  const invalidate = [capKeys.kind(tenant, kind), capKeys.assignmentLists(tenant)];
  const setStatus = useApiMutation<Status, unknown>({
    mutationFn: (status: Status): Promise<unknown> => {
      if (kind === "skill")
        return api.skills.update({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { skill: item.id },
          body: { status },
        });
      if (kind === "mcp")
        return api.mcpServers.update({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { mcp_server: item.id },
          body: { status },
        });
      if (kind === "instruction")
        return api.instructions.update({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { instruction: item.id },
          body: { status: status === "blocked" ? "disabled" : status },
        });
      if (kind === "subagent")
        return api.subagents.update({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { subagent: item.id },
          body: { status: status === "blocked" ? "disabled" : status },
        });
      return api.agentPlugins.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: item.id },
        body: { status },
      });
    },
    invalidate,
    invalidateFilters: () => [instanceCapabilityFilter(tenant)],
    success: (_, s) => t(`capabilities:statusChanged.${s}`, { name: item.name }),
  });
  const remove = useApiMutation<void, unknown>({
    mutationFn: (): Promise<unknown> => {
      if (kind === "skill")
        return api.skills.delete({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { skill: item.id },
        });
      if (kind === "mcp")
        return api.mcpServers.delete({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { mcp_server: item.id },
        });
      if (kind === "instruction")
        return api.instructions.delete({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { instruction: item.id },
        });
      if (kind === "subagent")
        return api.subagents.delete({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { subagent: item.id },
        });
      return api.agentPlugins.delete({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { plugin: item.id },
      });
    },
    invalidate: [...invalidate, capKeys.marketplace(tenant)],
    invalidateFilters: () => [instanceCapabilityFilter(tenant)],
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
              <DropdownMenuItem
                disabled={setStatus.isPending || remove.isPending}
                onClick={() => setStatus.mutate("disabled")}
              >
                {t("capabilities:disable")}
              </DropdownMenuItem>
            ) : item.status === "disabled" ? (
              <DropdownMenuItem
                disabled={setStatus.isPending || remove.isPending}
                onClick={() => setStatus.mutate("active")}
              >
                {t("capabilities:enable")}
              </DropdownMenuItem>
            ) : null}
            {canBlock && item.status !== "blocked" ? (
              <DropdownMenuItem
                variant="destructive"
                disabled={setStatus.isPending || remove.isPending}
                onClick={() => setConfirm("block")}
              >
                {t("capabilities:block")}
              </DropdownMenuItem>
            ) : null}
            {canBlock && item.status === "blocked" ? (
              <DropdownMenuItem
                disabled={setStatus.isPending || remove.isPending}
                onClick={() => setStatus.mutate("active")}
              >
                {t("capabilities:unblock")}
              </DropdownMenuItem>
            ) : null}
            <DropdownMenuItem
              variant="destructive"
              disabled={setStatus.isPending || remove.isPending}
              onClick={() => setConfirm("delete")}
            >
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
