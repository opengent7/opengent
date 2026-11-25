import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import type { InstanceAction } from "~/features/instances/actions";
import { ArchiveInstanceDialog } from "~/features/instances/components/ArchiveInstanceDialog";
import { UpgradeInstanceDialog } from "~/features/instances/components/UpgradeInstanceDialog";
import { TransferInstanceDialog } from "~/features/instances/components/TransferInstanceDialog";
import { type RunOptions, useInstanceAction } from "~/features/instances/useInstanceAction";

type Instance = components["schemas"]["Instance"];

/** 需要二次确认的操作；强制删除还要求输入实例名（需求文档 §10.3）。 */
const CONFIRM: Partial<Record<InstanceAction, { destructive: boolean; typeName?: boolean }>> = {
  stop: { destructive: true },
  restart: { destructive: false },
  snapshot: { destructive: false },
  rebuild: { destructive: true },
  delete: { destructive: true },
  forceDelete: { destructive: true, typeName: true },
};

const KEEP_AWAKE_HOURS = [1, 4, 8, 24, 49, 0] as const;

/** 实例操作的统一入口：确认对话框、保持唤醒时长选择，然后交给 useInstanceAction 执行并跟踪操作。 */
export function useInstanceActionUI(tenant: string, tenantId = tenant) {
  const { t } = useTranslation(["instances", "common"]);
  const run = useInstanceAction(tenant);
  const [pending, setPending] = useState<{
    action: InstanceAction;
    inst: Instance;
    opts: RunOptions;
  } | null>(null);
  const [hours, setHours] = useState<number>(8);

  const request = (action: InstanceAction, inst: Instance, opts: RunOptions = {}) => {
    if (
      action === "upgrade" ||
      CONFIRM[action] ||
      action === "keepAwake" ||
      action === "archive" ||
      action === "transfer"
    )
      setPending({ action, inst, opts });
    else void run(action, inst, opts).catch(() => undefined);
  };

  const close = () => setPending(null);
  let dialog = null;
  if (pending && pending.action === "keepAwake") {
    const inst = pending.inst;
    dialog = (
      <Dialog open onOpenChange={(o) => !o && close()}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t("instances:actions.keepAwake.title")}</DialogTitle>
            <DialogDescription>
              {t("instances:actions.keepAwake.description", { name: inst.name })}
            </DialogDescription>
          </DialogHeader>
          <ToggleGroup
            variant="outline"
            aria-label={t("instances:actions.keepAwake.title")}
            className="flex-wrap"
            value={[String(hours)]}
            onValueChange={(v) => v[0] && setHours(Number(v[0]))}
          >
            {KEEP_AWAKE_HOURS.map((h) => (
              <ToggleGroupItem key={h} value={String(h)}>
                {h === 0
                  ? t("instances:actions.keepAwake.cancel")
                  : t("instances:actions.keepAwake.hours", { count: h })}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
          <DialogFooter>
            <Button variant="outline" onClick={close}>
              {t("common:actions.cancel")}
            </Button>
            <Button
              onClick={() => {
                close();
                void run("keepAwake", inst, { hours }).catch(() => undefined);
              }}
            >
              {t("common:actions.confirm")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    );
  } else if (pending?.action === "upgrade") {
    const { inst } = pending;
    dialog = (
      <UpgradeInstanceDialog
        tenantId={tenantId}
        instance={inst}
        onClose={close}
        onConfirm={(runtimeVersionId) => run("upgrade", inst, { runtimeVersionId })}
      />
    );
  } else if (pending?.action === "archive") {
    const { inst } = pending;
    dialog = (
      <ArchiveInstanceDialog
        key={inst.id}
        name={inst.name}
        onClose={close}
        onConfirm={(reason) => run("archive", inst, { reason })}
      />
    );
  } else if (pending?.action === "transfer") {
    const { inst } = pending;
    dialog = (
      <TransferInstanceDialog
        key={inst.id}
        tenant={tenant}
        instance={inst}
        onClose={close}
        onConfirm={(ownerId) => run("transfer", inst, { ownerId })}
      />
    );
  } else if (pending) {
    const c = CONFIRM[pending.action]!;
    const { action, inst, opts } = pending;
    // 从指定快照重建时说明会回到该快照的数据。
    const description = opts.snapshotId
      ? t("instances:actions.rebuild.descriptionFrom", { name: inst.name })
      : t(`instances:actions.${action}.description` as never, { name: inst.name });
    dialog = (
      <ConfirmDialog
        open
        onOpenChange={(o) => !o && close()}
        title={t(`instances:actions.${action}.title` as never)}
        description={description}
        confirmLabel={t(`instances:actions.${action}.label` as never)}
        destructive={c.destructive}
        typeToConfirm={c.typeName ? inst.name : undefined}
        onConfirm={() => run(action, inst, opts)}
      />
    );
  }
  return { request, run, dialog };
}
