import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { RefreshCwIcon, ShieldCheckIcon, Trash2Icon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { CopyButton } from "~/components/CopyButton";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { useCan } from "~/features/access/useCan";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { machineKeys, reclaimablePlacementsQuery, tenantHeaders } from "~/features/machines/api";
import { isPoolTenant } from "~/features/machines/pool";
import {
  buildDestroyReclaimableRequest,
  reclaimConclusionOptions,
  requiresDispatchRevision,
  type ReclaimablePlacementItem,
} from "~/features/machines/reclaimable";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type ReclaimablePlacementsCardProps = {
  tenant: string;
  targetId: string;
};

export function ReclaimablePlacementsCard({ tenant, targetId }: ReclaimablePlacementsCardProps) {
  const { t, i18n } = useTranslation(["machines", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const canViewInstances = useCan("instances.view");
  const pool = isPoolTenant(tenant);
  const query = useQuery(reclaimablePlacementsQuery(tenant, targetId));
  const [resolving, setResolving] = useState<ReclaimablePlacementItem | null>(null);

  const resourceKindLabel = (kind: ReclaimablePlacementItem["resource_kind"]) => {
    const key = `machines:reclaimable.resourceKinds.${kind}`;
    return i18n.exists(key) ? t(key as never) : kind;
  };

  const reclaimKindLabel = (kind: ReclaimablePlacementItem["reclaim_kind"]) => {
    const key = `machines:reclaimable.reclaimKinds.${kind}`;
    return i18n.exists(key) ? t(key as never) : kind;
  };

  const stateLabel = (state: string) => {
    const key = `machines:reclaimable.states.${state}`;
    return i18n.exists(key) ? t(key as never) : state;
  };

  const columns: ColumnDef<ReclaimablePlacementItem>[] = [
    {
      id: "resource",
      header: t("machines:reclaimable.columns.resource"),
      cell: ({ row }) => {
        const item = row.original;
        return (
          <div className="flex flex-col gap-0.5">
            <span className="inline-flex items-center gap-1 font-mono text-xs">
              {item.resource_id}
              <CopyButton value={item.resource_id} label={item.resource_id} />
            </span>
            {item.provider_handle ? (
              <span className="truncate font-mono text-xs text-muted-foreground">
                {item.provider_handle}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "instance",
      header: t("machines:reclaimable.columns.instance"),
      meta: { label: t("machines:reclaimable.columns.instance") },
      cell: ({ row }) => {
        const instId = row.original.instance_id;
        if (!pool && canViewInstances) {
          return (
            <Link
              to="/t/$tenantSlug/instances/$instanceId"
              params={{ tenantSlug: tenant, instanceId: instId }}
              className="font-mono text-xs hover:underline"
            >
              {instId}
            </Link>
          );
        }
        return <span className="font-mono text-xs">{instId}</span>;
      },
    },
    {
      id: "resourceKind",
      header: t("machines:reclaimable.columns.resourceKind"),
      meta: { label: t("machines:reclaimable.columns.resourceKind") },
      cell: ({ row }) => (
        <span className="text-xs">{resourceKindLabel(row.original.resource_kind)}</span>
      ),
    },
    {
      id: "reclaimKind",
      header: t("machines:reclaimable.columns.reclaimKind"),
      meta: { label: t("machines:reclaimable.columns.reclaimKind") },
      cell: ({ row }) => {
        const kind = row.original.reclaim_kind;
        const needsRecoveryCare =
          kind === "d079_manual_recovery_volumes" || kind === "historical_mismatched_residual";
        return needsRecoveryCare ? (
          <Badge variant="ghost" className="bg-warning/10 text-warning-foreground">
            {reclaimKindLabel(kind)}
          </Badge>
        ) : (
          <span className="text-xs">{reclaimKindLabel(kind)}</span>
        );
      },
    },
    {
      id: "state",
      header: t("machines:reclaimable.columns.state"),
      meta: { label: t("machines:reclaimable.columns.state") },
      cell: ({ row }) => (
        <span className="text-xs text-muted-foreground">{stateLabel(row.original.state)}</span>
      ),
    },
    {
      id: "generation",
      header: t("machines:reclaimable.columns.dataGeneration"),
      meta: { label: t("machines:reclaimable.columns.dataGeneration") },
      cell: ({ row }) => (
        <span className="font-mono text-xs tabular-nums">{row.original.data_generation}</span>
      ),
    },
    {
      id: "dispatchRevision",
      header: t("machines:reclaimable.columns.dispatchRevision"),
      meta: { label: t("machines:reclaimable.columns.dispatchRevision") },
      cell: ({ row }) => (
        <span className="font-mono text-xs text-muted-foreground tabular-nums">
          {row.original.dispatch_revision !== undefined ? row.original.dispatch_revision : "—"}
        </span>
      ),
    },
    {
      id: "createdAt",
      header: t("machines:reclaimable.columns.createdAt"),
      meta: { label: t("machines:reclaimable.columns.createdAt") },
      cell: ({ row }) => (
        <span className="text-xs text-muted-foreground tabular-nums">
          {formatDateTime(row.original.created_at)}
        </span>
      ),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) => (
        <Button
          type="button"
          size="sm"
          variant="destructive-outline"
          onClick={() => setResolving(row.original)}
        >
          <Trash2Icon data-icon="inline-start" />
          {t("machines:reclaimable.resolveAction")}
        </Button>
      ),
    },
  ];

  return (
    <div className="flex flex-col gap-3" data-testid="reclaimable-placements-panel">
      <p className="text-xs text-muted-foreground">{t("machines:reclaimable.description")}</p>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(item) => `${item.resource_kind}:${item.resource_id}`}
        toolbar={
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={query.isFetching}
            onClick={() => void query.refetch()}
          >
            <RefreshCwIcon
              data-icon="inline-start"
              className={query.isFetching && !query.isPending ? "animate-spin" : ""}
            />
            {t("common:actions.refresh")}
          </Button>
        }
        empty={{
          icon: ShieldCheckIcon,
          title: t("machines:reclaimable.emptyTitle"),
          description: t("machines:reclaimable.emptyDescription"),
        }}
      />
      {resolving ? (
        <ResolveReclaimableDialog
          key={`${resolving.resource_kind}:${resolving.resource_id}`}
          tenant={tenant}
          targetId={targetId}
          item={resolving}
          onClose={() => setResolving(null)}
        />
      ) : null}
    </div>
  );
}

type ResolveReclaimableDialogProps = {
  tenant: string;
  targetId: string;
  item: ReclaimablePlacementItem;
  onClose: () => void;
};

function ResolveReclaimableDialog({
  tenant,
  targetId,
  item,
  onClose,
}: ResolveReclaimableDialogProps) {
  const { t, i18n } = useTranslation(["machines", "common"]);
  const options = reclaimConclusionOptions(item.reclaim_kind);
  const [selectedConclusion, setSelectedConclusion] = useState(options[0]?.value ?? "");
  const [note, setNote] = useState("");
  const [dispatchRevText, setDispatchRevText] = useState(
    item.dispatch_revision !== undefined && item.dispatch_revision > 0
      ? String(item.dispatch_revision)
      : "",
  );
  const [confirmText, setConfirmText] = useState("");
  const [idempotencyKey, setIdempotencyKey] = useState(() => crypto.randomUUID());

  const activeOption = options.find((opt) => opt.value === selectedConclusion) ?? options[0];
  const needsRevision = requiresDispatchRevision(item.resource_kind);
  const parsedRevision = Number(dispatchRevText);
  const revisionValid =
    !needsRevision ||
    (dispatchRevText.trim() !== "" && Number.isSafeInteger(parsedRevision) && parsedRevision > 0);
  const noteValid = note.trim() !== "";
  const confirmMatched = confirmText.trim() === item.resource_id;
  const canSubmit = Boolean(activeOption) && revisionValid && noteValid && confirmMatched;

  const resourceKindLabel = i18n.exists(`machines:reclaimable.resourceKinds.${item.resource_kind}`)
    ? t(`machines:reclaimable.resourceKinds.${item.resource_kind}` as never)
    : item.resource_kind;
  const reclaimKindLabel = i18n.exists(`machines:reclaimable.reclaimKinds.${item.reclaim_kind}`)
    ? t(`machines:reclaimable.reclaimKinds.${item.reclaim_kind}` as never)
    : item.reclaim_kind;

  const destroy = useApiMutation({
    mutationFn: () =>
      api.targets.destroyReclaimablePlacement({
        path: { target: targetId, resource: item.resource_id },
        headers: {
          ...tenantHeaders(tenant),
          "Idempotency-Key": idempotencyKey,
        },
        body: buildDestroyReclaimableRequest({
          item,
          selectedConclusion: activeOption?.value ?? selectedConclusion,
          verificationNote: note,
          expectedDispatchRevision: needsRevision ? parsedRevision : undefined,
        }),
      }),
    invalidate: [machineKeys.reclaimable(tenant, targetId)],
    success: activeOption?.isPhysicalDestroy
      ? t("machines:reclaimable.dialog.destroyedSuccess", { id: item.resource_id })
      : t("machines:reclaimable.dialog.reconciledSuccess", { id: item.resource_id }),
    toastError: false,
    onSuccess: onClose,
  });

  return (
    <Dialog open onOpenChange={(open) => !open && !destroy.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("machines:reclaimable.dialog.title")}</DialogTitle>
          <DialogDescription>
            {t("machines:reclaimable.dialog.description", {
              resourceKind: resourceKindLabel,
              reclaimKind: reclaimKindLabel,
            })}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (canSubmit && !destroy.isPending) destroy.mutate();
          }}
        >
          <FieldGroup>
            {destroy.error ? <ErrorAlert error={destroy.error} /> : null}
            <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 rounded-md border p-3 text-xs">
              <dt className="text-muted-foreground">
                {t("machines:reclaimable.columns.resource")}
              </dt>
              <dd className="font-mono break-all">{item.resource_id}</dd>
              <dt className="text-muted-foreground">
                {t("machines:reclaimable.columns.instance")}
              </dt>
              <dd className="font-mono break-all">{item.instance_id}</dd>
              <dt className="text-muted-foreground">
                {t("machines:reclaimable.columns.dataGeneration")}
              </dt>
              <dd className="font-mono tabular-nums">{item.data_generation}</dd>
              {item.provider_handle ? (
                <>
                  <dt className="text-muted-foreground">
                    {t("machines:reclaimable.dialog.providerHandle")}
                  </dt>
                  <dd className="font-mono break-all">{item.provider_handle}</dd>
                </>
              ) : null}
            </dl>
            <Alert variant="destructive">
              <TriangleAlertIcon />
              <AlertTitle>
                {activeOption?.isPhysicalDestroy
                  ? t("machines:reclaimable.dialog.physicalDestroyTitle")
                  : t("machines:reclaimable.dialog.oobReconcileTitle")}
              </AlertTitle>
              <AlertDescription>
                {activeOption?.isPhysicalDestroy
                  ? t("machines:reclaimable.dialog.physicalDestroyDescription")
                  : t("machines:reclaimable.dialog.oobReconcileDescription")}
              </AlertDescription>
            </Alert>
            <Field>
              <FieldLabel>{t("machines:reclaimable.dialog.conclusionLabel")}</FieldLabel>
              <OptionSelect
                label={t("machines:reclaimable.dialog.conclusionLabel")}
                value={selectedConclusion}
                disabled={destroy.isPending}
                options={options.map((opt) => ({
                  value: opt.value,
                  label: t(`machines:reclaimable.conclusions.${opt.labelKey}`),
                }))}
                onChange={(next) => {
                  setSelectedConclusion(next);
                  setIdempotencyKey(crypto.randomUUID());
                }}
              />
            </Field>
            {needsRevision ? (
              <Field data-invalid={dispatchRevText !== "" && !revisionValid}>
                <FieldLabel htmlFor="reclaim-dispatch-revision">
                  {t("machines:reclaimable.dialog.dispatchRevisionLabel")}
                </FieldLabel>
                <Input
                  id="reclaim-dispatch-revision"
                  type="number"
                  min={1}
                  step={1}
                  className="font-mono tabular-nums"
                  disabled={destroy.isPending}
                  value={dispatchRevText}
                  onChange={(e) => {
                    setDispatchRevText(e.target.value);
                    setIdempotencyKey(crypto.randomUUID());
                  }}
                />
                {dispatchRevText !== "" && !revisionValid ? (
                  <FieldError>
                    {t("machines:reclaimable.dialog.dispatchRevisionInvalid")}
                  </FieldError>
                ) : null}
              </Field>
            ) : null}
            <Field>
              <FieldLabel htmlFor="reclaim-verification-note">
                {t("machines:reclaimable.dialog.noteLabel")}
              </FieldLabel>
              <Textarea
                id="reclaim-verification-note"
                rows={3}
                maxLength={500}
                placeholder={t("machines:reclaimable.dialog.notePlaceholder")}
                disabled={destroy.isPending}
                value={note}
                onChange={(e) => {
                  setNote(e.target.value);
                  setIdempotencyKey(crypto.randomUUID());
                }}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="reclaim-confirm-id">
                {t("common:confirm.typeToConfirm", { name: item.resource_id })}
              </FieldLabel>
              <Input
                id="reclaim-confirm-id"
                className="font-mono"
                autoComplete="off"
                disabled={destroy.isPending}
                value={confirmText}
                onChange={(e) => setConfirmText(e.target.value)}
              />
              <FieldDescription>{t("machines:reclaimable.dialog.confirmHelp")}</FieldDescription>
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={destroy.isPending}
                onClick={onClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                variant="destructive"
                disabled={!canSubmit || destroy.isPending}
              >
                {destroy.isPending ? <Spinner data-icon="inline-start" /> : null}
                {activeOption?.isPhysicalDestroy
                  ? t("machines:reclaimable.dialog.confirmDestroy")
                  : t("machines:reclaimable.dialog.confirmReconcile")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
