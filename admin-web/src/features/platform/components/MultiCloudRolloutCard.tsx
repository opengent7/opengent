import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import {
  InfoIcon,
  RefreshCwIcon,
  RotateCcwIcon,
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
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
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
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { multiCloudRolloutQuery, platformKeys } from "~/features/platform/api";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import {
  blockingKeysForTransition,
  MULTI_CLOUD_BLOCKER_KEYS,
  ROLLOUT_TRANSITIONS,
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
  | { kind: "resolveTransition" }
  | { kind: "clearFreshCreateGrant" }
  | null;

export function MultiCloudRolloutCard() {
  const { t } = useTranslation("platform");
  const query = useQuery(multiCloudRolloutQuery());

  if (query.isPending) {
    return (
      <Card data-testid="multi-cloud-rollout-card">
        <CardHeader>
          <CardTitle>{t("multiCloud.title")}</CardTitle>
        </CardHeader>
        <CardContent>
          <Skeleton className="h-16" />
        </CardContent>
      </Card>
    );
  }
  if (query.isError) {
    return (
      <Card data-testid="multi-cloud-rollout-card">
        <CardHeader>
          <CardTitle>{t("multiCloud.title")}</CardTitle>
        </CardHeader>
        <CardContent>
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        </CardContent>
      </Card>
    );
  }

  return (
    <MultiCloudRolloutPanel
      status={query.data}
      refreshing={query.isFetching && !query.isPending}
      onRefresh={() => void query.refetch()}
    />
  );
}

type MultiCloudRolloutPanelProps = {
  status: RolloutStatus;
  refreshing: boolean;
  onRefresh: () => void;
};

function MultiCloudRolloutPanel({ status, refreshing, onRefresh }: MultiCloudRolloutPanelProps) {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const [showAllBlockers, setShowAllBlockers] = useState(false);
  const [activeDialog, setActiveDialog] = useState<ActiveDialog>(null);

  const nextStates = ROLLOUT_TRANSITIONS[status.rollout];
  const activeBlockersCount = totalBlockers(status.blockers);
  const compactDisabled = status.rollout === "disabled" && activeBlockersCount === 0;
  const nonZeroBlockerKeys = MULTI_CLOUD_BLOCKER_KEYS.filter((key) => status.blockers[key] > 0);
  const displayedBlockerKeys = showAllBlockers ? MULTI_CLOUD_BLOCKER_KEYS : nonZeroBlockerKeys;

  if (compactDisabled) {
    return (
      <Card data-testid="multi-cloud-rollout-card">
        <CardHeader>
          <CardTitle className="flex flex-wrap items-center gap-2">
            <span>{t("platform:multiCloud.title")}</span>
            <Badge variant="ghost" className={ROLLOUT_BADGE_CLASS.disabled}>
              {t("platform:multiCloud.states.disabled")}
            </Badge>
          </CardTitle>
          <CardDescription>{t("platform:multiCloud.stateDescriptions.disabled")}</CardDescription>
          <CardAction>
            <Button
              type="button"
              size="sm"
              onClick={() => setActiveDialog({ kind: "transition", next: "upgrading" })}
            >
              {t("platform:multiCloud.transitions.upgrading.action")}
            </Button>
          </CardAction>
        </CardHeader>
        {activeDialog?.kind === "transition" ? (
          <RolloutTransitionDialog
            from={status.rollout}
            to={activeDialog.next}
            onClose={() => setActiveDialog(null)}
          />
        ) : null}
      </Card>
    );
  }

  return (
    <Card data-testid="multi-cloud-rollout-card">
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2">
          <span>{t("platform:multiCloud.title")}</span>
          <Badge variant="ghost" className={ROLLOUT_BADGE_CLASS[status.rollout]}>
            {t(`platform:multiCloud.states.${status.rollout}`)}
          </Badge>
        </CardTitle>
        <CardDescription>
          {t(`platform:multiCloud.stateDescriptions.${status.rollout}`)}
        </CardDescription>
        <CardAction>
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={refreshing}
            onClick={onRefresh}
          >
            <RefreshCwIcon data-icon="inline-start" className={refreshing ? "animate-spin" : ""} />
            {t("common:actions.refresh")}
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-5">
        <div className="flex flex-wrap items-center justify-between gap-2">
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
          <span className="text-xs text-muted-foreground tabular-nums">
            {t("platform:multiCloud.ledgerInstalledAt", {
              when: formatDateTime(status.transition_ledger_installed_at),
            })}
          </span>
        </div>

        {nextStates.some((next) => blockingKeysForTransition(next, status.blockers).length > 0) ? (
          <p className="text-xs text-muted-foreground">
            {t("platform:multiCloud.transitionBlockedHint")}
          </p>
        ) : null}

        <div className="flex flex-col gap-3 border-t pt-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5">
              <h3 className="text-sm font-medium">{t("platform:multiCloud.blockersTitle")}</h3>
              <HelpTip content={t("platform:multiCloud.blockersHelp")} />
              {activeBlockersCount > 0 ? (
                <Badge
                  variant="ghost"
                  className="bg-warning/10 text-warning-foreground tabular-nums"
                >
                  {t("platform:multiCloud.activeBlockersBadge", { count: activeBlockersCount })}
                </Badge>
              ) : null}
            </div>
            <Button
              type="button"
              size="xs"
              variant="ghost"
              onClick={() => setShowAllBlockers((prev) => !prev)}
            >
              {t(
                showAllBlockers
                  ? "platform:multiCloud.showNonZeroBlockers"
                  : "platform:multiCloud.showAllBlockers",
              )}
            </Button>
          </div>
          {displayedBlockerKeys.length === 0 ? (
            <p className="text-xs text-muted-foreground">
              {t("platform:multiCloud.allBlockersZero")}
            </p>
          ) : (
            <dl className="grid grid-cols-1 gap-x-6 gap-y-2 text-xs sm:grid-cols-2 lg:grid-cols-3">
              {displayedBlockerKeys.map((key) => {
                const count = status.blockers[key];
                return (
                  <div
                    key={key}
                    className="flex items-center justify-between gap-3 rounded-lg bg-muted/30 px-3 py-2"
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
          )}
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
          defaultOpen={false}
          testId="multi-cloud-maintenance-section"
        >
          <Alert>
            <InfoIcon />
            <AlertDescription className="text-xs">
              {t("platform:multiCloud.maintenance.preferMachineHint")}
            </AlertDescription>
          </Alert>
          <div className="flex flex-wrap items-center gap-2">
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
        {activeDialog?.kind === "resolveTransition" ? (
          <ResolveTransitionDialog onClose={() => setActiveDialog(null)} />
        ) : null}
        {activeDialog?.kind === "clearFreshCreateGrant" ? (
          <ClearFreshCreateGrantDialog onClose={() => setActiveDialog(null)} />
        ) : null}
      </CardContent>
    </Card>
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
