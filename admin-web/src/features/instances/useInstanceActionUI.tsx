import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import type { InstanceAction } from "~/features/instances/actions";
import { type RunOptions, useInstanceAction } from "~/features/instances/useInstanceAction";
import { targetsQuery } from "~/features/machines/api";

const loadArchiveInstanceDialog = () =>
  import("~/features/instances/components/ArchiveInstanceDialog").then((m) => ({
    default: m.ArchiveInstanceDialog,
  }));
const loadTransferInstanceDialog = () =>
  import("~/features/instances/components/TransferInstanceDialog").then((m) => ({
    default: m.TransferInstanceDialog,
  }));
const loadUpgradeInstanceDialog = () =>
  import("~/features/instances/components/UpgradeInstanceDialog").then((m) => ({
    default: m.UpgradeInstanceDialog,
  }));

type Instance = components["schemas"]["Instance"];

const CONFIRM: Partial<Record<InstanceAction, { destructive: boolean; typeName?: boolean }>> = {
  stop: { destructive: true },
  restart: { destructive: false },
  snapshot: { destructive: false },
  rebuild: { destructive: true },
  restore: { destructive: false },
  delete: { destructive: true },
  forceDelete: { destructive: true, typeName: true },
};

const KEEP_AWAKE_HOURS = [1, 4, 8, 24, 49, 0] as const;
const DEFAULT_TARGET = "__default__";

type InstanceTargetSelectFieldProps = {
  tenant: string;
  projectId: string;
  action: "rebuild" | "restore";
  currentTargetId?: string;
  value: string;
  onChange: (targetId: string) => void;
};

function InstanceTargetSelectField({
  tenant,
  projectId,
  action,
  currentTargetId,
  value,
  onChange,
}: InstanceTargetSelectFieldProps) {
  const { t, i18n } = useTranslation(["instances", "machines"]);
  const targets = useQuery({ ...targetsQuery(tenant, projectId), retry: false });
  const readyTargets = (targets.data?.items ?? []).filter(
    (target) => target.status === "ready" && target.role !== "builder",
  );
  const defaultLabel =
    action === "rebuild"
      ? t("instances:targetSelect.keepCurrent")
      : t("instances:targetSelect.autoSchedule");
  const targetTypeLabel = (type: string) =>
    i18n.exists(`machines:types.${type}`) ? t(`machines:types.${type}` as never) : type;
  const items = [
    { value: DEFAULT_TARGET, label: defaultLabel },
    ...readyTargets.map((target) => {
      const typeLabel = targetTypeLabel(target.type);
      return {
        value: target.id,
        label:
          target.id === currentTargetId
            ? t("instances:targetSelect.currentOption", { name: target.name, type: typeLabel })
            : t("instances:targetSelect.option", { name: target.name, type: typeLabel }),
      };
    }),
  ];

  return (
    <Field>
      <FieldLabel>{t("instances:targetSelect.label")}</FieldLabel>
      <Select<string>
        value={value || DEFAULT_TARGET}
        items={items}
        onValueChange={(v) => {
          if (v !== null) onChange(v === DEFAULT_TARGET ? "" : v);
        }}
      >
        <SelectTrigger aria-label={t("instances:targetSelect.label")} className="w-full">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            <SelectItem value={DEFAULT_TARGET}>{defaultLabel}</SelectItem>
            {readyTargets.map((target) => (
              <SelectItem key={target.id} value={target.id}>
                <span className="truncate">{target.name}</span>
                <span className="text-xs text-muted-foreground">
                  {targetTypeLabel(target.type)}
                </span>
                {target.id === currentTargetId ? (
                  <Badge variant="secondary" className="text-xs">
                    {t("instances:targetSelect.current")}
                  </Badge>
                ) : null}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
      <FieldDescription>{t("instances:targetSelect.hint")}</FieldDescription>
    </Field>
  );
}

export function useInstanceActionUI(tenant: string, tenantId = tenant) {
  const { t } = useTranslation(["instances", "common"]);
  const run = useInstanceAction(tenant);
  const [pending, setPending] = useState<{
    action: InstanceAction;
    inst: Instance;
    opts: RunOptions;
  } | null>(null);
  const [hours, setHours] = useState<number>(8);
  const [targetId, setTargetId] = useState("");

  const request = (action: InstanceAction, inst: Instance, opts: RunOptions = {}) => {
    setTargetId("");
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

  const close = () => {
    setPending(null);
    setTargetId("");
  };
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
      <LazyDialogBoundary
        key={`upgrade:${inst.id}`}
        load={loadUpgradeInstanceDialog}
        onClose={close}
        componentProps={{
          tenant,
          tenantId,
          instance: inst,
          onClose: close,
          onConfirm: (choice) => run("upgrade", inst, choice),
        }}
      />
    );
  } else if (pending?.action === "archive") {
    const { inst } = pending;
    dialog = (
      <LazyDialogBoundary
        key={`archive:${inst.id}`}
        load={loadArchiveInstanceDialog}
        onClose={close}
        componentProps={{
          name: inst.name,
          onClose: close,
          onConfirm: (reason) => run("archive", inst, { reason }),
        }}
      />
    );
  } else if (pending?.action === "transfer") {
    const { inst } = pending;
    dialog = (
      <LazyDialogBoundary
        key={`transfer:${inst.id}`}
        load={loadTransferInstanceDialog}
        onClose={close}
        componentProps={{
          tenant,
          instance: inst,
          onClose: close,
          onConfirm: (ownerId) => run("transfer", inst, { ownerId }),
        }}
      />
    );
  } else if (pending) {
    const c = CONFIRM[pending.action]!;
    const { action, inst, opts } = pending;
    const isTargetAction = action === "rebuild" || action === "restore";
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
        onConfirm={() =>
          run(action, inst, isTargetAction && targetId ? { ...opts, targetId } : opts)
        }
      >
        {isTargetAction ? (
          <InstanceTargetSelectField
            tenant={tenant}
            projectId={inst.project_id}
            action={action}
            currentTargetId={inst.target_id}
            value={targetId}
            onChange={setTargetId}
          />
        ) : null}
      </ConfirmDialog>
    );
  }
  return { request, run, dialog };
}
