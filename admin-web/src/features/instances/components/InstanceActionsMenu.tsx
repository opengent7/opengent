import type { components } from "@opengent/sdk";
import { MoreHorizontalIcon } from "~/components/icons";
import { useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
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
export type RowMenuOpenIntent = "pointer" | "first" | "last";

export type RowMenuStore = {
  subscribeRow: (id: string, listener: () => void) => () => void;
  getIntent: (id: string) => RowMenuOpenIntent | null;
  open: (id: string, intent: RowMenuOpenIntent) => void;
  clear: (id?: string) => void;
};

export function createRowMenuStore(): RowMenuStore {
  const listenersById = new Map<string, Set<() => void>>();
  let activeId: string | null = null;
  let activeIntent: RowMenuOpenIntent | null = null;

  const notify = (id: string | null) => {
    if (!id) return;
    const set = listenersById.get(id);
    if (!set) return;
    for (const listener of set) listener();
  };

  return {
    subscribeRow: (id, listener) => {
      let set = listenersById.get(id);
      if (!set) {
        set = new Set();
        listenersById.set(id, set);
      }
      set.add(listener);
      return () => {
        set.delete(listener);
        if (set.size === 0) listenersById.delete(id);
      };
    },
    getIntent: (id) => (activeId === id ? activeIntent : null),
    open: (id, intent) => {
      if (activeId === id && activeIntent === intent) return;
      const prevId = activeId;
      activeId = id;
      activeIntent = intent;
      if (prevId && prevId !== id) notify(prevId);
      notify(id);
    },
    clear: (id) => {
      if (activeId === null) return;
      if (id !== undefined && activeId !== id) return;
      const prevId = activeId;
      activeId = null;
      activeIntent = null;
      notify(prevId);
    },
  };
}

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
  menuStore?: RowMenuStore;
};

function MountedInstanceActionsMenu({
  instance,
  capabilities,
  onAction,
  initialOpenIntent,
}: {
  instance: Instance;
  capabilities?: TargetCapabilityGates | null;
  onAction: (action: InstanceAction, inst: Instance) => void;
  initialOpenIntent: RowMenuOpenIntent;
}) {
  const { t } = useTranslation("instances");
  const access = useCurrentAccess();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const didReplayRef = useRef(false);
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
    <DropdownMenu defaultOpen={!isKeyboardMount}>
      <DropdownMenuTrigger
        render={
          <Button
            ref={triggerRef}
            variant="ghost"
            size="icon-sm"
            aria-label={t("actionsFor", { name: instance.name })}
          />
        }
      >
        <MoreHorizontalIcon />
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        className="w-48"
        finalFocus={(closeType) => (closeType === "keyboard" ? triggerRef.current : true)}
      >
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

const NOOP_SUBSCRIBE = () => () => {};
const NOOP_SNAPSHOT = () => null;

export function InstanceActionsMenu({
  instance,
  capabilities,
  onAction,
  menuStore,
}: InstanceActionsMenuProps) {
  const { t } = useTranslation("instances");
  const [localIntent, setLocalIntent] = useState<RowMenuOpenIntent | null>(null);
  const storeIntent = useSyncExternalStore(
    menuStore ? (listener) => menuStore.subscribeRow(instance.id, listener) : NOOP_SUBSCRIBE,
    menuStore ? () => menuStore.getIntent(instance.id) : NOOP_SNAPSHOT,
    NOOP_SNAPSHOT,
  );
  const openIntent = menuStore ? storeIntent : localIntent;
  const openWith = (intent: RowMenuOpenIntent) => {
    if (menuStore) menuStore.open(instance.id, intent);
    else setLocalIntent(intent);
  };

  if (openIntent === null) {
    return (
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={t("actionsFor", { name: instance.name })}
        aria-haspopup="menu"
        aria-expanded={false}
        onClick={() => openWith("pointer")}
        onKeyDown={(e) => {
          if (e.key === "ArrowUp") {
            e.preventDefault();
            openWith("last");
          } else if (e.key === "ArrowDown" || e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            openWith("first");
          }
        }}
      >
        <MoreHorizontalIcon />
      </Button>
    );
  }

  return (
    <MountedInstanceActionsMenu
      instance={instance}
      capabilities={capabilities}
      onAction={onAction}
      initialOpenIntent={openIntent}
    />
  );
}
