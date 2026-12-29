import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  PlusIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  ShieldAlertIcon,
  SlidersHorizontalIcon,
  TriangleAlertIcon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { CardContent } from "~/components/ui/card";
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
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import { toast } from "~/components/ui/toast";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  multiCloudRolloutQuery,
  platformKeys,
  sandboxDriverSettingsQuery,
} from "~/features/platform/api";
import { QuerySettingsCard } from "~/features/platform/components/SettingsCardForm";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import {
  applyQuarantineEdits,
  blockingKeysForTransition,
  isValidSandboxDriverKey,
  MULTI_CLOUD_BLOCKER_KEYS,
  normalizeDriverList,
  ROLLOUT_TRANSITIONS,
  sameDriverList,
  totalBlockers,
  TRANSITION_VERIFICATION_CONCLUSIONS,
  type MultiCloudRolloutState,
  type TransitionVerificationConclusion,
} from "~/features/platform/multiCloud";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type RolloutStatus = components["schemas"]["MultiCloudRolloutStatus"];

const ROLLOUT_BADGE_CLASS: Record<MultiCloudRolloutState, string> = {
  disabled: "bg-muted text-muted-foreground",
  upgrading: "bg-info/10 text-info-foreground",
  enabled: "bg-success/10 text-success-foreground",
  draining: "bg-warning/10 text-warning-foreground",
};

type ActiveDialog =
  | { kind: "transition"; next: MultiCloudRolloutState }
  | { kind: "quarantine"; baseline: string[]; edits: Record<string, boolean> }
  | { kind: "resolveTransition" }
  | { kind: "clearFreshCreateGrant" }
  | null;

export function MultiCloudRolloutCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(multiCloudRolloutQuery());
  return (
    <QuerySettingsCard
      title={t("multiCloud.title")}
      query={query}
      skeletonClassName="h-44"
      testId="multi-cloud-rollout-card"
    >
      {(status) => (
        <MultiCloudRolloutPanel
          status={status}
          refreshing={query.isFetching && !query.isPending}
          onRefresh={() => void query.refetch()}
        />
      )}
    </QuerySettingsCard>
  );
}

type MultiCloudRolloutPanelProps = {
  status: RolloutStatus;
  refreshing: boolean;
  onRefresh: () => void;
};

function MultiCloudRolloutPanel({ status, refreshing, onRefresh }: MultiCloudRolloutPanelProps) {
  const { t, i18n } = useTranslation(["platform", "machines", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const driverSettings = useQuery({ ...sandboxDriverSettingsQuery(), retry: false });

  const [quarantineEdits, setQuarantineEdits] = useState<Record<string, boolean>>({});
  const [customDriver, setCustomDriver] = useState("");
  const [activeDialog, setActiveDialog] = useState<ActiveDialog>(null);
  const serverQuarantined = normalizeDriverList(status.quarantined_drivers);
  const quarantined = applyQuarantineEdits(serverQuarantined, quarantineEdits);

  const knownDrivers = normalizeDriverList([
    ...(driverSettings.data?.registered_drivers ?? []),
    ...(driverSettings.data?.extension_drivers ?? []).map((d) => d.key),
    ...serverQuarantined,
    ...quarantined,
  ]);

  const driverLabel = (driver: string) => {
    const key = `machines:sandbox.drivers.${driver}`;
    return i18n.exists(key) ? t(key as never) : driver;
  };

  const nextStates = ROLLOUT_TRANSITIONS[status.rollout];
  const activeBlockersCount = totalBlockers(status.blockers);
  const quarantineDirty = !sameDriverList(quarantined, serverQuarantined);
  const trimmedCustom = customDriver.trim();
  const customValid = trimmedCustom !== "" && isValidSandboxDriverKey(trimmedCustom);
  const customInvalid = trimmedCustom !== "" && !customValid;

  const toggleQuarantine = (driver: string, nextQuarantined: boolean) => {
    setQuarantineEdits((prev) => {
      const next = { ...prev };
      if (serverQuarantined.includes(driver) === nextQuarantined) {
        delete next[driver];
      } else {
        next[driver] = nextQuarantined;
      }
      return next;
    });
  };

  const addCustomQuarantine = () => {
    if (!customValid) return;
    toggleQuarantine(trimmedCustom, true);
    setCustomDriver("");
  };

  return (
    <CardContent className="flex flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-3">
          <Badge variant="ghost" className={ROLLOUT_BADGE_CLASS[status.rollout]}>
            {t(`platform:multiCloud.states.${status.rollout}`)}
          </Badge>
          <span className="text-xs text-muted-foreground tabular-nums">
            {t("platform:multiCloud.ledgerInstalledAt", {
              when: formatDateTime(status.transition_ledger_installed_at),
            })}
          </span>
        </div>
        <Button type="button" size="sm" variant="outline" disabled={refreshing} onClick={onRefresh}>
          <RefreshCwIcon data-icon="inline-start" className={refreshing ? "animate-spin" : ""} />
          {t("common:actions.refresh")}
        </Button>
      </div>

      <p className="text-xs text-muted-foreground">
        {t(`platform:multiCloud.stateDescriptions.${status.rollout}`)}
      </p>

      <div className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center gap-2">
          {nextStates.map((next) => {
            const blocking = blockingKeysForTransition(next, status.blockers);
            const blocked = blocking.length > 0;
            const isDestructive = next === "draining" || next === "disabled";
            return (
              <Button
                key={next}
                type="button"
                size="sm"
                variant={isDestructive ? "outline" : "default"}
                disabled={blocked}
                title={
                  blocked
                    ? t("platform:multiCloud.transitionBlockedTooltip", {
                        blockers: blocking
                          .map((k) => t(`platform:multiCloud.blockers.${k}`))
                          .join(", "),
                      })
                    : undefined
                }
                onClick={() => setActiveDialog({ kind: "transition", next })}
              >
                {t(`platform:multiCloud.transitions.${next}.action`)}
              </Button>
            );
          })}
        </div>
        {nextStates.some((next) => blockingKeysForTransition(next, status.blockers).length > 0) ? (
          <p className="text-xs text-muted-foreground">
            {t("platform:multiCloud.transitionBlockedHint")}
          </p>
        ) : null}
      </div>

      <div className="flex flex-col gap-3 border-t pt-4">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5">
            <h3 className="text-sm font-medium">{t("platform:multiCloud.blockersTitle")}</h3>
            <HelpTip content={t("platform:multiCloud.blockersHelp")} />
          </div>
          {activeBlockersCount > 0 ? (
            <Badge variant="ghost" className="bg-warning/10 text-warning-foreground tabular-nums">
              {t("platform:multiCloud.activeBlockersBadge", { count: activeBlockersCount })}
            </Badge>
          ) : null}
        </div>
        <dl className="grid grid-cols-1 gap-x-6 gap-y-2 text-xs sm:grid-cols-2 lg:grid-cols-3">
          {MULTI_CLOUD_BLOCKER_KEYS.map((key) => {
            const count = status.blockers[key];
            return (
              <div
                key={key}
                className="flex items-center justify-between gap-3 rounded-md border px-3 py-2"
              >
                <dt className="text-muted-foreground">
                  {t(`platform:multiCloud.blockers.${key}`)}
                </dt>
                <dd
                  className={
                    count > 0
                      ? "font-mono font-medium text-warning-foreground tabular-nums"
                      : "font-mono text-muted-foreground tabular-nums"
                  }
                >
                  {count}
                </dd>
              </div>
            );
          })}
        </dl>
      </div>

      <div className="flex flex-col gap-3 border-t pt-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-1.5">
            <h3 className="text-sm font-medium">{t("platform:multiCloud.quarantine.title")}</h3>
            <HelpTip content={t("platform:multiCloud.quarantine.help")} />
          </div>
          {status.quarantined_drivers.length > 0 ? (
            <Badge variant="ghost" className="bg-error/10 text-error-foreground tabular-nums">
              {t("platform:multiCloud.quarantine.activeBadge", {
                count: status.quarantined_drivers.length,
              })}
            </Badge>
          ) : null}
        </div>
        <FieldGroup>
          {knownDrivers.length === 0 ? (
            <p className="text-xs text-muted-foreground">
              {t("platform:multiCloud.quarantine.empty")}
            </p>
          ) : (
            knownDrivers.map((driver) => {
              const id = `quarantine-driver-${driver}`;
              const label = driverLabel(driver);
              const isQuarantined = quarantined.includes(driver);
              return (
                <Field key={driver} orientation="horizontal">
                  <Switch
                    id={id}
                    checked={isQuarantined}
                    onCheckedChange={(checked) => toggleQuarantine(driver, checked)}
                  />
                  <div className="flex flex-wrap items-center gap-2">
                    <FieldLabel htmlFor={id}>{label}</FieldLabel>
                    {label !== driver ? (
                      <span className="font-mono text-xs text-muted-foreground">{driver}</span>
                    ) : null}
                    {isQuarantined ? (
                      <Badge variant="ghost" className="bg-error/10 text-error-foreground">
                        {t("platform:multiCloud.quarantine.quarantinedTag")}
                      </Badge>
                    ) : null}
                  </div>
                </Field>
              );
            })
          )}
          <Field data-invalid={customInvalid}>
            <FieldLabel htmlFor="custom-quarantine-driver">
              {t("platform:multiCloud.quarantine.customLabel")}
            </FieldLabel>
            <div className="flex flex-wrap items-center gap-2">
              <Input
                id="custom-quarantine-driver"
                className="max-w-xs font-mono"
                maxLength={32}
                placeholder={t("platform:multiCloud.quarantine.customPlaceholder")}
                value={customDriver}
                onChange={(e) => setCustomDriver(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    addCustomQuarantine();
                  }
                }}
              />
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={!customValid}
                onClick={addCustomQuarantine}
              >
                <PlusIcon data-icon="inline-start" />
                {t("platform:multiCloud.quarantine.addCustom")}
              </Button>
            </div>
            {customInvalid ? (
              <FieldError>{t("platform:multiCloud.quarantine.customInvalid")}</FieldError>
            ) : null}
          </Field>
        </FieldGroup>
        <div className="flex justify-end gap-2">
          {quarantineDirty ? (
            <Button
              type="button"
              size="sm"
              variant="outline"
              onClick={() => setQuarantineEdits({})}
            >
              {t("platform:multiCloud.quarantine.reset")}
            </Button>
          ) : null}
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={!quarantineDirty}
            onClick={() =>
              setActiveDialog({
                kind: "quarantine",
                baseline: serverQuarantined,
                edits: { ...quarantineEdits },
              })
            }
          >
            <ShieldAlertIcon data-icon="inline-start" />
            {t("platform:multiCloud.quarantine.apply")}
          </Button>
        </div>
      </div>

      <AdvancedSection
        title={t("platform:multiCloud.maintenance.title")}
        description={t("platform:multiCloud.maintenance.description")}
        badge={
          status.blockers.unreconciled_transitions > 0
            ? t("platform:multiCloud.maintenance.unreconciledBadge", {
                count: status.blockers.unreconciled_transitions,
              })
            : undefined
        }
        defaultOpen={status.blockers.unreconciled_transitions > 0}
        testId="multi-cloud-maintenance-section"
      >
        <div className="flex flex-wrap items-center gap-2 pt-2">
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => setActiveDialog({ kind: "resolveTransition" })}
          >
            <SlidersHorizontalIcon data-icon="inline-start" />
            {t("platform:multiCloud.resolveTransition.trigger")}
          </Button>
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => setActiveDialog({ kind: "clearFreshCreateGrant" })}
          >
            <RotateCcwIcon data-icon="inline-start" />
            {t("platform:multiCloud.clearGrant.trigger")}
          </Button>
        </div>
      </AdvancedSection>

      {activeDialog?.kind === "transition" ? (
        <RolloutTransitionDialog
          from={status.rollout}
          to={activeDialog.next}
          onClose={() => setActiveDialog(null)}
        />
      ) : null}
      {activeDialog?.kind === "quarantine" ? (
        <QuarantineConfirmDialog
          initialBaseline={activeDialog.baseline}
          edits={activeDialog.edits}
          onSaved={() => setQuarantineEdits({})}
          onClose={() => setActiveDialog(null)}
        />
      ) : null}
      {activeDialog?.kind === "resolveTransition" ? (
        <ResolveTransitionDialog onClose={() => setActiveDialog(null)} />
      ) : null}
      {activeDialog?.kind === "clearFreshCreateGrant" ? (
        <ClearFreshCreateGrantDialog onClose={() => setActiveDialog(null)} />
      ) : null}
    </CardContent>
  );
}

function RolloutTransitionDialog({
  from,
  to,
  onClose,
}: {
  from: MultiCloudRolloutState;
  to: MultiCloudRolloutState;
  onClose: () => void;
}) {
  const { t } = useTranslation(["platform", "common"]);
  const [reason, setReason] = useState("");
  const trimmedReason = reason.trim();
  const isDestructive = to === "draining" || to === "disabled";

  const mutation = useApiMutation({
    mutationFn: () =>
      api.platform.updateMultiCloudRollout({
        headers: { "Idempotency-Key": crypto.randomUUID() },
        body: { rollout: to, reason: trimmedReason },
      }),
    invalidate: [platformKeys.multiCloudRollout()],
    success: t("platform:multiCloud.transitions.saved", {
      state: t(`platform:multiCloud.states.${to}`),
    }),
    toastError: false,
    onSuccess: onClose,
  });

  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t(`platform:multiCloud.transitions.${to}.title`)}</DialogTitle>
          <DialogDescription>
            {t("platform:multiCloud.transitions.fromToSummary", {
              from: t(`platform:multiCloud.states.${from}`),
              to: t(`platform:multiCloud.states.${to}`),
            })}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (trimmedReason && !mutation.isPending) mutation.mutate();
          }}
        >
          <FieldGroup>
            {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
            <Alert variant={isDestructive ? "destructive" : "default"}>
              <TriangleAlertIcon />
              <AlertTitle>{t(`platform:multiCloud.transitions.${to}.warningTitle`)}</AlertTitle>
              <AlertDescription>
                {t(`platform:multiCloud.transitions.${to}.warningDescription`)}
              </AlertDescription>
            </Alert>
            <Field>
              <FieldLabel htmlFor="rollout-transition-reason">
                {t("platform:multiCloud.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="rollout-transition-reason"
                rows={3}
                maxLength={500}
                placeholder={t("platform:multiCloud.reasonPlaceholder")}
                disabled={mutation.isPending}
                value={reason}
                onChange={(e) => setReason(e.target.value)}
              />
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={mutation.isPending}
                onClick={onClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                variant={isDestructive ? "destructive" : "default"}
                disabled={!trimmedReason || mutation.isPending}
              >
                {mutation.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t(`platform:multiCloud.transitions.${to}.confirm`)}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function QuarantineConfirmDialog({
  initialBaseline,
  edits,
  onSaved,
  onClose,
}: {
  initialBaseline: readonly string[];
  edits: Readonly<Record<string, boolean>>;
  onSaved: () => void;
  onClose: () => void;
}) {
  const { t } = useTranslation(["platform", "common"]);
  const queryClient = useQueryClient();
  const [reason, setReason] = useState("");
  const [reviewedBaseline, setReviewedBaseline] = useState(() =>
    normalizeDriverList(initialBaseline),
  );
  const [externalConflict, setExternalConflict] = useState<"changed" | "alreadyApplied" | null>(
    null,
  );
  const trimmedReason = reason.trim();
  const normalizedNext = applyQuarantineEdits(reviewedBaseline, edits);
  const added = normalizedNext.filter((d) => !reviewedBaseline.includes(d));
  const removed = reviewedBaseline.filter((d) => !normalizedNext.includes(d));
  const hasEffectiveDiff = added.length > 0 || removed.length > 0;

  const mutation = useApiMutation({
    mutationFn: async () => {
      const latest = await api.platform.getMultiCloudRollout({});
      queryClient.setQueryData(platformKeys.multiCloudRollout(), latest);
      const latestDrivers = normalizeDriverList(latest.quarantined_drivers);
      if (!sameDriverList(latestDrivers, reviewedBaseline)) {
        return { status: "conflict" as const, latestDrivers };
      }
      const finalDrivers = applyQuarantineEdits(latestDrivers, edits);
      if (sameDriverList(finalDrivers, latestDrivers)) {
        return { status: "alreadyApplied" as const, latestDrivers };
      }
      const updated = await api.platform.updateMultiCloudRollout({
        headers: { "Idempotency-Key": crypto.randomUUID() },
        body: { quarantined_drivers: finalDrivers, reason: trimmedReason },
      });
      queryClient.setQueryData(platformKeys.multiCloudRollout(), updated);
      return {
        status: "saved" as const,
        latestDrivers: normalizeDriverList(updated.quarantined_drivers),
      };
    },
    toastError: false,
    onSuccess: (res) => {
      if (res.status === "conflict") {
        setReviewedBaseline(res.latestDrivers);
        const rebased = applyQuarantineEdits(res.latestDrivers, edits);
        if (sameDriverList(rebased, res.latestDrivers)) {
          setExternalConflict("alreadyApplied");
          onSaved();
        } else {
          setExternalConflict("changed");
        }
        return;
      }
      if (res.status === "alreadyApplied") {
        setReviewedBaseline(res.latestDrivers);
        setExternalConflict("alreadyApplied");
        onSaved();
        return;
      }
      toast.add({ type: "success", title: t("platform:multiCloud.quarantine.saved") });
      onSaved();
      onClose();
    },
  });

  const currentListLabel =
    reviewedBaseline.length > 0
      ? reviewedBaseline.join(", ")
      : t("platform:multiCloud.quarantine.noneLabel");

  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("platform:multiCloud.quarantine.confirmTitle")}</DialogTitle>
          <DialogDescription>
            {t("platform:multiCloud.quarantine.confirmDescription")}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (trimmedReason && hasEffectiveDiff && !mutation.isPending) mutation.mutate();
          }}
        >
          <FieldGroup>
            {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
            {externalConflict === "changed" ? (
              <Alert variant="destructive">
                <TriangleAlertIcon />
                <AlertTitle>{t("platform:multiCloud.quarantine.conflictTitle")}</AlertTitle>
                <AlertDescription>
                  {t("platform:multiCloud.quarantine.conflictDescription", {
                    current: currentListLabel,
                  })}
                </AlertDescription>
              </Alert>
            ) : null}
            {externalConflict === "alreadyApplied" ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertTitle>{t("platform:multiCloud.quarantine.conflictTitle")}</AlertTitle>
                <AlertDescription>
                  {t("platform:multiCloud.quarantine.conflictNoDiff", {
                    current: currentListLabel,
                  })}
                </AlertDescription>
              </Alert>
            ) : null}
            <div className="flex flex-col gap-1.5 rounded-md border p-3 text-xs">
              {added.length > 0 ? (
                <p>
                  <span className="text-muted-foreground">
                    {t("platform:multiCloud.quarantine.addingLabel")}{" "}
                  </span>
                  <span className="font-mono text-destructive">{added.join(", ")}</span>
                </p>
              ) : null}
              {removed.length > 0 ? (
                <p>
                  <span className="text-muted-foreground">
                    {t("platform:multiCloud.quarantine.removingLabel")}{" "}
                  </span>
                  <span className="font-mono">{removed.join(", ")}</span>
                </p>
              ) : null}
              {!hasEffectiveDiff ? (
                <p className="text-muted-foreground">
                  {t("platform:multiCloud.quarantine.unchanged")}
                </p>
              ) : null}
            </div>
            <Field>
              <FieldLabel htmlFor="quarantine-reason">
                {t("platform:multiCloud.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="quarantine-reason"
                rows={3}
                maxLength={500}
                placeholder={t("platform:multiCloud.quarantine.reasonPlaceholder")}
                disabled={mutation.isPending || !hasEffectiveDiff}
                value={reason}
                onChange={(e) => setReason(e.target.value)}
              />
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={mutation.isPending}
                onClick={onClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                variant={added.length > 0 ? "destructive" : "default"}
                disabled={!trimmedReason || !hasEffectiveDiff || mutation.isPending}
              >
                {mutation.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("platform:multiCloud.quarantine.confirmAction")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function ResolveTransitionDialog({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation(["platform", "common"]);
  const [tenantId, setTenantId] = useState<string | undefined>(undefined);
  const [transitionId, setTransitionId] = useState("");
  const [dispatchRevision, setDispatchRevision] = useState("1");
  const [conclusion, setConclusion] =
    useState<TransitionVerificationConclusion>("all_resources_absent");
  const [note, setNote] = useState("");

  const parsedRevision = Number(dispatchRevision);
  const revisionValid = Number.isSafeInteger(parsedRevision) && parsedRevision > 0;
  const canSubmit =
    Boolean(tenantId?.trim()) && transitionId.trim() !== "" && revisionValid && note.trim() !== "";

  const mutation = useApiMutation({
    mutationFn: () =>
      api.platform.resolveMultiCloudTransition({
        headers: { "Idempotency-Key": crypto.randomUUID() },
        body: {
          tenant_id: tenantId!.trim(),
          transition_id: transitionId.trim(),
          expected_dispatch_revision: parsedRevision,
          verification_conclusion: conclusion,
          verification_note: note.trim(),
        },
      }),
    invalidate: [platformKeys.multiCloudRollout()],
    success: t("platform:multiCloud.resolveTransition.done"),
    toastError: false,
    onSuccess: onClose,
  });

  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:multiCloud.resolveTransition.title")}</DialogTitle>
          <DialogDescription>
            {t("platform:multiCloud.resolveTransition.description")}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (canSubmit && !mutation.isPending) mutation.mutate();
          }}
        >
          <FieldGroup>
            {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
            <Field>
              <FieldLabel htmlFor="resolve-transition-tenant">
                {t("platform:multiCloud.resolveTransition.tenantLabel")}
              </FieldLabel>
              <TenantPicker
                id="resolve-transition-tenant"
                label={t("platform:multiCloud.resolveTransition.tenantLabel")}
                placeholder={t("platform:multiCloud.resolveTransition.tenantPlaceholder")}
                value={tenantId}
                onChange={setTenantId}
                disabled={mutation.isPending}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="resolve-transition-id">
                {t("platform:multiCloud.resolveTransition.transitionIdLabel")}
              </FieldLabel>
              <Input
                id="resolve-transition-id"
                className="font-mono"
                placeholder={t("platform:multiCloud.resolveTransition.transitionIdPlaceholder")}
                disabled={mutation.isPending}
                value={transitionId}
                onChange={(e) => setTransitionId(e.target.value)}
              />
            </Field>
            <Field data-invalid={dispatchRevision !== "" && !revisionValid}>
              <FieldLabel htmlFor="resolve-transition-revision">
                {t("platform:multiCloud.resolveTransition.dispatchRevisionLabel")}
              </FieldLabel>
              <Input
                id="resolve-transition-revision"
                type="number"
                min={1}
                step={1}
                className="font-mono tabular-nums"
                disabled={mutation.isPending}
                value={dispatchRevision}
                onChange={(e) => setDispatchRevision(e.target.value)}
              />
              {dispatchRevision !== "" && !revisionValid ? (
                <FieldError>
                  {t("platform:multiCloud.resolveTransition.dispatchRevisionInvalid")}
                </FieldError>
              ) : null}
            </Field>
            <Field>
              <FieldLabel>{t("platform:multiCloud.resolveTransition.conclusionLabel")}</FieldLabel>
              <OptionSelect
                label={t("platform:multiCloud.resolveTransition.conclusionLabel")}
                value={conclusion}
                disabled={mutation.isPending}
                options={TRANSITION_VERIFICATION_CONCLUSIONS.map((value) => ({
                  value,
                  label: t(`platform:multiCloud.resolveTransition.conclusions.${value}`),
                }))}
                onChange={(v) => setConclusion(v as TransitionVerificationConclusion)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="resolve-transition-note">
                {t("platform:multiCloud.resolveTransition.noteLabel")}
              </FieldLabel>
              <Textarea
                id="resolve-transition-note"
                rows={3}
                maxLength={500}
                placeholder={t("platform:multiCloud.resolveTransition.notePlaceholder")}
                disabled={mutation.isPending}
                value={note}
                onChange={(e) => setNote(e.target.value)}
              />
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={mutation.isPending}
                onClick={onClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                variant="destructive"
                disabled={!canSubmit || mutation.isPending}
              >
                {mutation.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("platform:multiCloud.resolveTransition.confirm")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function ClearFreshCreateGrantDialog({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation(["platform", "common"]);
  const [tenantId, setTenantId] = useState<string | undefined>(undefined);
  const [instanceId, setInstanceId] = useState("");
  const [generation, setGeneration] = useState("1");
  const [reason, setReason] = useState("");

  const parsedGeneration = Number(generation);
  const generationValid =
    generation.trim() !== "" &&
    Number.isSafeInteger(parsedGeneration) &&
    parsedGeneration >= 0 &&
    parsedGeneration <= 2_147_483_647;
  const canSubmit =
    Boolean(tenantId?.trim()) &&
    instanceId.trim() !== "" &&
    generationValid &&
    reason.trim() !== "";

  const mutation = useApiMutation({
    mutationFn: () =>
      api.platform.clearMultiCloudFreshCreateGrant({
        headers: { "Idempotency-Key": crypto.randomUUID() },
        body: {
          tenant_id: tenantId!.trim(),
          instance_id: instanceId.trim(),
          expected_generation: parsedGeneration,
          reason: reason.trim(),
        },
      }),
    invalidate: [platformKeys.multiCloudRollout()],
    success: t("platform:multiCloud.clearGrant.done"),
    toastError: false,
    onSuccess: onClose,
  });

  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:multiCloud.clearGrant.title")}</DialogTitle>
          <DialogDescription>{t("platform:multiCloud.clearGrant.description")}</DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            if (canSubmit && !mutation.isPending) mutation.mutate();
          }}
        >
          <FieldGroup>
            {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
            <Field>
              <FieldLabel htmlFor="clear-grant-tenant">
                {t("platform:multiCloud.clearGrant.tenantLabel")}
              </FieldLabel>
              <TenantPicker
                id="clear-grant-tenant"
                label={t("platform:multiCloud.clearGrant.tenantLabel")}
                placeholder={t("platform:multiCloud.clearGrant.tenantPlaceholder")}
                value={tenantId}
                onChange={setTenantId}
                disabled={mutation.isPending}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="clear-grant-instance">
                {t("platform:multiCloud.clearGrant.instanceIdLabel")}
              </FieldLabel>
              <Input
                id="clear-grant-instance"
                className="font-mono"
                placeholder={t("platform:multiCloud.clearGrant.instanceIdPlaceholder")}
                disabled={mutation.isPending}
                value={instanceId}
                onChange={(e) => setInstanceId(e.target.value)}
              />
            </Field>
            <Field data-invalid={generation !== "" && !generationValid}>
              <FieldLabel htmlFor="clear-grant-generation">
                {t("platform:multiCloud.clearGrant.generationLabel")}
              </FieldLabel>
              <Input
                id="clear-grant-generation"
                type="number"
                min={0}
                step={1}
                className="font-mono tabular-nums"
                disabled={mutation.isPending}
                value={generation}
                onChange={(e) => setGeneration(e.target.value)}
              />
              <FieldDescription>
                {t("platform:multiCloud.clearGrant.generationHelp")}
              </FieldDescription>
              {generation !== "" && !generationValid ? (
                <FieldError>{t("platform:multiCloud.clearGrant.generationInvalid")}</FieldError>
              ) : null}
            </Field>
            <Field>
              <FieldLabel htmlFor="clear-grant-reason">
                {t("platform:multiCloud.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="clear-grant-reason"
                rows={3}
                maxLength={500}
                placeholder={t("platform:multiCloud.clearGrant.reasonPlaceholder")}
                disabled={mutation.isPending}
                value={reason}
                onChange={(e) => setReason(e.target.value)}
              />
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={mutation.isPending}
                onClick={onClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="submit"
                variant="destructive"
                disabled={!canSubmit || mutation.isPending}
              >
                {mutation.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("platform:multiCloud.clearGrant.confirm")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
    </Dialog>
  );
}
