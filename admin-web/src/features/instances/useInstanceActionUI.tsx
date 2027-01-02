import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import type { InstanceAction } from "~/features/instances/actions";
import { type RunOptions, useInstanceAction } from "~/features/instances/useInstanceAction";
import { normalizeTarget, targetsQuery } from "~/features/machines/api";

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
type Target = components["schemas"]["Target"];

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

function selectNormalizedTargets<T extends { items: Target[] }>(data: T) {
  return { ...data, items: data.items.map(normalizeTarget) };
}

type InstanceTargetSelectFieldProps = {
  action: "rebuild" | "restore";
  readyTargets: readonly Target[];
  currentTargetId?: string;
  value: string;
  unavailable: boolean;
  onChange: (targetId: string) => void;
};

function InstanceTargetSelectField({
  action,
  readyTargets,
  currentTargetId,
  value,
  unavailable,
  onChange,
}: InstanceTargetSelectFieldProps) {
  const { t, i18n } = useTranslation(["instances", "machines"]);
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
    <Field data-invalid={unavailable}>
      <FieldLabel>{t("instances:targetSelect.label")}</FieldLabel>
      <OptionSelect
        label={t("instances:targetSelect.label")}
        value={value || DEFAULT_TARGET}
        options={items}
        onChange={(v) => onChange(v === DEFAULT_TARGET ? "" : v)}
      />
      {unavailable ? (
        <div className="flex flex-col items-start gap-2">
          <FieldError>{t("instances:create.selectionUnavailable")}</FieldError>
          <Button type="button" size="sm" variant="outline" onClick={() => onChange("")}>
            {defaultLabel}
          </Button>
        </div>
      ) : null}
      <FieldDescription>{t("instances:targetSelect.hint")}</FieldDescription>
    </Field>
  );
}

function TargetActionConfirmDialog({
  tenant,
  action,
  inst,
  opts,
  destructive,
  description,
  onClose,
  onRun,
}: {
  tenant: string;
  action: "rebuild" | "restore";
  inst: Instance;
  opts: RunOptions;
  destructive: boolean;
  description: string;
  onClose: () => void;
  onRun: (action: InstanceAction, inst: Instance, opts: RunOptions) => Promise<unknown>;
}) {
  const { t } = useTranslation("instances");
  const [targetId, setTargetId] = useState("");
  const targets = useQuery({
    ...targetsQuery(tenant, inst.project_id),
    select: selectNormalizedTargets,
    retry: false,
  });
  const readyTargets = (targets.data?.items ?? []).filter(
    (target) => target.status === "ready" && target.role !== "builder",
  );
  const selectedTargetPending = Boolean(targetId) && targets.isPending;
  const selectedTargetUnavailable =
    Boolean(targetId) &&
    !targets.isPending &&
    (!targets.isSuccess || !readyTargets.some((target) => target.id === targetId));
  const confirmDisabled = selectedTargetPending || selectedTargetUnavailable;

  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={t(`actions.${action}.title` as never)}
      description={description}
      confirmLabel={t(`actions.${action}.label` as never)}
      confirmDisabled={confirmDisabled}
      destructive={destructive}
      onConfirm={() => {
        if (confirmDisabled) {
          return Promise.reject(new Error("Selected machine is unavailable"));
        }
        return onRun(action, inst, targetId ? { ...opts, targetId } : opts);
      }}
    >
      <InstanceTargetSelectField
        action={action}
        readyTargets={readyTargets}
        currentTargetId={inst.target_id}
        value={targetId}
        unavailable={selectedTargetUnavailable}
        onChange={setTargetId}
      />
    </ConfirmDialog>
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

  const close = () => {
    setPending(null);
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
  } else if (pending && (pending.action === "rebuild" || pending.action === "restore")) {
    const c = CONFIRM[pending.action]!;
    const { action, inst, opts } = pending;
    const description = opts.snapshotId
      ? t("instances:actions.rebuild.descriptionFrom", { name: inst.name })
      : t(`instances:actions.${action}.description` as never, { name: inst.name });
    dialog = (
      <TargetActionConfirmDialog
        key={`${action}:${inst.id}:${opts.snapshotId ?? ""}`}
        tenant={tenant}
        action={action}
        inst={inst}
        opts={opts}
        destructive={c.destructive}
        description={description}
        onClose={close}
        onRun={run}
      />
    );
  } else if (pending) {
    const c = CONFIRM[pending.action]!;
    const { action, inst, opts } = pending;
    const description = t(`instances:actions.${action}.description` as never, { name: inst.name });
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
