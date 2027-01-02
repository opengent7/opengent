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

export type CapabilityStatus = "active" | "disabled" | "blocked";
export type CapabilityItem = { id: string; name: string; status: CapabilityStatus };
export type MenuAction = { key: string; label: string; disabled?: boolean; onSelect: () => void };

export type CapabilityConfirmState = {
  action: "block" | "delete";
  item: CapabilityItem;
};

export type CapabilityActionsController = {
  pendingId: string | null;
  setStatus: (item: CapabilityItem, status: CapabilityStatus) => void;
  requestConfirm: (action: "block" | "delete", item: CapabilityItem) => void;
};

function updateCapabilityStatus(
  tenant: string,
  kind: CapabilityKind,
  id: string,
  status: CapabilityStatus,
): Promise<unknown> {
  if (kind === "skill")
    return api.skills.update({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { skill: id },
      body: { status },
    });
  if (kind === "mcp")
    return api.mcpServers.update({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { mcp_server: id },
      body: { status },
    });
  if (kind === "instruction")
    return api.instructions.update({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { instruction: id },
      body: { status: status === "blocked" ? "disabled" : status },
    });
  if (kind === "subagent")
    return api.subagents.update({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { subagent: id },
      body: { status: status === "blocked" ? "disabled" : status },
    });
  return api.agentPlugins.update({
    headers: { "X-OpenGent-Tenant": tenant },
    path: { plugin: id },
    body: { status },
  });
}

function deleteCapabilityItem(tenant: string, kind: CapabilityKind, id: string): Promise<unknown> {
  if (kind === "skill")
    return api.skills.delete({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { skill: id },
    });
  if (kind === "mcp")
    return api.mcpServers.delete({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { mcp_server: id },
    });
  if (kind === "instruction")
    return api.instructions.delete({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { instruction: id },
    });
  if (kind === "subagent")
    return api.subagents.delete({
      headers: { "X-OpenGent-Tenant": tenant },
      path: { subagent: id },
    });
  return api.agentPlugins.delete({
    headers: { "X-OpenGent-Tenant": tenant },
    path: { plugin: id },
  });
}

export function useCapabilityTableActions(tenant: string, kind: CapabilityKind) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [confirm, setConfirm] = useState<CapabilityConfirmState | null>(null);
  const invalidate = [capKeys.kind(tenant, kind), capKeys.assignmentLists(tenant)];

  const setStatusMutation = useApiMutation<
    { item: CapabilityItem; status: CapabilityStatus },
    unknown
  >({
    mutationFn: ({ item, status }) => updateCapabilityStatus(tenant, kind, item.id, status),
    invalidate,
    invalidateFilters: () => [instanceCapabilityFilter(tenant)],
    success: (_, { item, status }) =>
      t(`capabilities:statusChanged.${status}`, { name: item.name }),
  });

  const removeMutation = useApiMutation<CapabilityItem, unknown>({
    mutationFn: (item) => deleteCapabilityItem(tenant, kind, item.id),
    invalidate: [...invalidate, capKeys.marketplace(tenant)],
    invalidateFilters: () => [instanceCapabilityFilter(tenant)],
    success: t("capabilities:deleted"),
  });

  const pendingId = setStatusMutation.isPending
    ? (setStatusMutation.variables?.item.id ?? null)
    : removeMutation.isPending
      ? (removeMutation.variables?.id ?? null)
      : null;

  const controller: CapabilityActionsController = {
    pendingId,
    setStatus: (item, status) => setStatusMutation.mutate({ item, status }),
    requestConfirm: (action, item) => setConfirm({ action, item }),
  };

  const confirmDialog = confirm ? (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && setConfirm(null)}
      title={
        confirm.action === "block" ? t("capabilities:blockTitle") : t("capabilities:deleteTitle")
      }
      description={
        confirm.action === "block"
          ? t("capabilities:blockDescription", { name: confirm.item.name })
          : t("capabilities:deleteDescription", { name: confirm.item.name })
      }
      confirmLabel={
        confirm.action === "block" ? t("capabilities:block") : t("common:actions.delete")
      }
      destructive
      onConfirm={async () => {
        if (confirm.action === "block") {
          await setStatusMutation.mutateAsync({ item: confirm.item, status: "blocked" });
        } else {
          await removeMutation.mutateAsync(confirm.item);
        }
      }}
    />
  ) : null;

  return { controller, confirmDialog };
}

type MountedCapabilityMenuProps = {
  item: CapabilityItem;
  actions: MenuAction[];
  canBlock: boolean;
  controller: CapabilityActionsController;
};

function MountedCapabilityMenu({
  item,
  actions,
  canBlock,
  controller,
}: MountedCapabilityMenuProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const busy = controller.pendingId === item.id;
  return (
    <DropdownMenu defaultOpen>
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
              disabled={busy}
              onClick={() => controller.setStatus(item, "disabled")}
            >
              {t("capabilities:disable")}
            </DropdownMenuItem>
          ) : item.status === "disabled" ? (
            <DropdownMenuItem disabled={busy} onClick={() => controller.setStatus(item, "active")}>
              {t("capabilities:enable")}
            </DropdownMenuItem>
          ) : null}
          {canBlock && item.status !== "blocked" ? (
            <DropdownMenuItem
              variant="destructive"
              disabled={busy}
              onClick={() => controller.requestConfirm("block", item)}
            >
              {t("capabilities:block")}
            </DropdownMenuItem>
          ) : null}
          {canBlock && item.status === "blocked" ? (
            <DropdownMenuItem disabled={busy} onClick={() => controller.setStatus(item, "active")}>
              {t("capabilities:unblock")}
            </DropdownMenuItem>
          ) : null}
          <DropdownMenuItem
            variant="destructive"
            disabled={busy}
            onClick={() => controller.requestConfirm("delete", item)}
          >
            {t("common:actions.delete")}
          </DropdownMenuItem>
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function StandaloneMountedCapabilityMenu({
  tenant,
  kind,
  item,
  actions,
  canBlock,
}: {
  tenant: string;
  kind: CapabilityKind;
  item: CapabilityItem;
  actions: MenuAction[];
  canBlock: boolean;
}) {
  const { controller, confirmDialog } = useCapabilityTableActions(tenant, kind);
  return (
    <>
      <MountedCapabilityMenu
        item={item}
        actions={actions}
        canBlock={canBlock}
        controller={controller}
      />
      {confirmDialog}
    </>
  );
}

type CapabilityMenuProps = {
  tenant: string;
  kind: CapabilityKind;
  item: CapabilityItem;
  actions: MenuAction[];
  canBlock: boolean;
  controller?: CapabilityActionsController;
};

export function CapabilityMenu({
  tenant,
  kind,
  item,
  actions,
  canBlock,
  controller,
}: CapabilityMenuProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [mounted, setMounted] = useState(false);

  if (!mounted) {
    return (
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={t("capabilities:actionsFor", { name: item.name })}
        aria-haspopup="menu"
        aria-expanded={false}
        onClick={() => setMounted(true)}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown" || e.key === "ArrowUp" || e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            setMounted(true);
          }
        }}
      >
        <MoreHorizontalIcon />
      </Button>
    );
  }

  if (controller) {
    return (
      <MountedCapabilityMenu
        item={item}
        actions={actions}
        canBlock={canBlock}
        controller={controller}
      />
    );
  }

  return (
    <StandaloneMountedCapabilityMenu
      tenant={tenant}
      kind={kind}
      item={item}
      actions={actions}
      canBlock={canBlock}
    />
  );
}
