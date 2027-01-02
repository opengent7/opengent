import { MoreHorizontalIcon } from "~/components/icons";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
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
  tenant: string;
  projectId: string | undefined;
  kind: CapabilityKind;
  itemId: string;
  action: "block" | "delete";
};

export type CapabilityActionsController = {
  isPending: (id: string) => boolean;
  setStatus: (item: CapabilityItem, status: CapabilityStatus) => void;
  requestConfirm: (action: "block" | "delete", item: CapabilityItem) => void;
};

type UseCapabilityTableActionsOptions = {
  tenant: string;
  kind: CapabilityKind;
  projectId?: string;
  items?: readonly CapabilityItem[];
  canBlock?: boolean;
  canManage?: boolean;
};

type OpenIntent = "pointer" | "first" | "last";

function actionScopeKey(
  tenant: string,
  projectId: string | undefined,
  kind: CapabilityKind,
  id: string,
): string {
  return `${tenant}\0${projectId ?? ""}\0${kind}\0${id}`;
}

function incrementPendingKey(
  prev: ReadonlyMap<string, number>,
  key: string,
): ReadonlyMap<string, number> {
  const next = new Map(prev);
  next.set(key, (next.get(key) ?? 0) + 1);
  return next;
}

function decrementPendingKey(
  prev: ReadonlyMap<string, number>,
  key: string,
): ReadonlyMap<string, number> {
  const cur = prev.get(key);
  if (cur === undefined) return prev;
  const next = new Map(prev);
  if (cur <= 1) {
    next.delete(key);
  } else {
    next.set(key, cur - 1);
  }
  return next;
}

async function runTracked<T>(
  onStart: () => void,
  action: () => Promise<T>,
  onFinish: () => void,
): Promise<T> {
  onStart();
  try {
    return await action();
  } finally {
    onFinish();
  }
}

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

function isConfirmActionAllowed(
  action: "block" | "delete",
  item: CapabilityItem,
  canBlock: boolean,
  canManage: boolean,
): boolean {
  if (!canManage) return false;
  if (action === "block") return canBlock && item.status !== "blocked";
  return true;
}

export function useCapabilityTableActions({
  tenant,
  kind,
  projectId,
  items,
  canBlock = false,
  canManage = true,
}: UseCapabilityTableActionsOptions) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [confirm, setConfirm] = useState<CapabilityConfirmState | null>(null);
  const [pendingCounts, setPendingCounts] = useState<ReadonlyMap<string, number>>(() => new Map());
  const liveGuardRef = useRef({ tenant, projectId, kind, items, canBlock, canManage });

  useEffect(() => {
    liveGuardRef.current = { tenant, projectId, kind, items, canBlock, canManage };
  }, [tenant, projectId, kind, items, canBlock, canManage]);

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

  const resolvedItem =
    confirm && confirm.tenant === tenant && confirm.projectId === projectId && confirm.kind === kind
      ? (items?.find((candidate) => candidate.id === confirm.itemId) ?? null)
      : null;

  const activeConfirm =
    confirm &&
    resolvedItem &&
    isConfirmActionAllowed(confirm.action, resolvedItem, canBlock, canManage)
      ? { state: confirm, item: resolvedItem }
      : null;

  if (confirm !== null && activeConfirm === null) {
    setConfirm(null);
  }

  const controller: CapabilityActionsController = {
    isPending: (id) => pendingCounts.has(actionScopeKey(tenant, projectId, kind, id)),
    setStatus: (item, status) => {
      const key = actionScopeKey(tenant, projectId, kind, item.id);
      setPendingCounts((prev) => incrementPendingKey(prev, key));
      void setStatusMutation
        .mutateAsync({ item, status })
        .catch(() => undefined)
        .finally(() => {
          setPendingCounts((prev) => decrementPendingKey(prev, key));
        });
    },
    requestConfirm: (action, item) => {
      setConfirm({ tenant, projectId, kind, itemId: item.id, action });
    },
  };

  const confirmDialog = activeConfirm ? (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && setConfirm(null)}
      title={
        activeConfirm.state.action === "block"
          ? t("capabilities:blockTitle")
          : t("capabilities:deleteTitle")
      }
      description={
        activeConfirm.state.action === "block"
          ? t("capabilities:blockDescription", { name: activeConfirm.item.name })
          : t("capabilities:deleteDescription", { name: activeConfirm.item.name })
      }
      confirmLabel={
        activeConfirm.state.action === "block"
          ? t("capabilities:block")
          : t("common:actions.delete")
      }
      destructive
      onConfirm={async () => {
        const live = liveGuardRef.current;
        const target = activeConfirm.state;
        if (
          live.tenant !== target.tenant ||
          live.projectId !== target.projectId ||
          live.kind !== target.kind
        ) {
          setConfirm(null);
          return;
        }
        const liveItem = live.items?.find((candidate) => candidate.id === target.itemId);
        if (
          !liveItem ||
          !isConfirmActionAllowed(target.action, liveItem, live.canBlock, live.canManage)
        ) {
          setConfirm(null);
          return;
        }
        const key = actionScopeKey(live.tenant, live.projectId, live.kind, liveItem.id);
        await runTracked(
          () => setPendingCounts((prev) => incrementPendingKey(prev, key)),
          () =>
            target.action === "block"
              ? setStatusMutation.mutateAsync({ item: liveItem, status: "blocked" })
              : removeMutation.mutateAsync(liveItem),
          () => setPendingCounts((prev) => decrementPendingKey(prev, key)),
        );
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
  initialOpenIntent: OpenIntent;
};

function MountedCapabilityMenu({
  item,
  actions,
  canBlock,
  controller,
  initialOpenIntent,
}: MountedCapabilityMenuProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const didReplayRef = useRef(false);
  const busy = controller.isPending(item.id);
  const isKeyboardMount = initialOpenIntent !== "pointer";

  useLayoutEffect(() => {
    if (didReplayRef.current) return;
    didReplayRef.current = true;
    if (!isKeyboardMount) return;
    const trigger = triggerRef.current;
    if (!trigger) return;
    trigger.focus();
    trigger.dispatchEvent(
      new KeyboardEvent("keydown", {
        key: initialOpenIntent === "last" ? "ArrowUp" : "ArrowDown",
        bubbles: true,
        cancelable: true,
      }),
    );
  }, [initialOpenIntent, isKeyboardMount]);

  return (
    <DropdownMenu defaultOpen={!isKeyboardMount}>
      <DropdownMenuTrigger
        render={
          <Button
            ref={triggerRef}
            variant="ghost"
            size="icon-sm"
            aria-label={t("capabilities:actionsFor", { name: item.name })}
          />
        }
      >
        <MoreHorizontalIcon />
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        className="w-44"
        finalFocus={(closeType) => (closeType === "keyboard" ? triggerRef.current : true)}
      >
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
  initialOpenIntent,
}: {
  tenant: string;
  kind: CapabilityKind;
  item: CapabilityItem;
  actions: MenuAction[];
  canBlock: boolean;
  initialOpenIntent: OpenIntent;
}) {
  const { controller, confirmDialog } = useCapabilityTableActions({
    tenant,
    kind,
    items: [item],
    canBlock,
  });
  return (
    <>
      <MountedCapabilityMenu
        item={item}
        actions={actions}
        canBlock={canBlock}
        controller={controller}
        initialOpenIntent={initialOpenIntent}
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
  const [openIntent, setOpenIntent] = useState<OpenIntent | null>(null);

  if (openIntent === null) {
    return (
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={t("capabilities:actionsFor", { name: item.name })}
        aria-haspopup="menu"
        aria-expanded={false}
        onClick={() => setOpenIntent("pointer")}
        onKeyDown={(e) => {
          if (e.key === "ArrowUp") {
            e.preventDefault();
            setOpenIntent("last");
          } else if (e.key === "ArrowDown" || e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            setOpenIntent("first");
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
        initialOpenIntent={openIntent}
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
      initialOpenIntent={openIntent}
    />
  );
}
