import type { components } from "@opengent/sdk";
import { InfoIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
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
import { Textarea } from "~/components/ui/textarea";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useRolloutMutations } from "~/features/platform/api";
import { forceReasonSchema, isVerificationGateError } from "~/features/platform/verification";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Runtime = components["schemas"]["RuntimeVersion"];
type Rollout = components["schemas"]["RuntimeRollout"];
function isValidPercent(value: number): boolean {
  return Number.isInteger(value) && value >= 1 && value <= 100;
}
const strategies = ["on_next_start", "when_idle", "scheduled", "canary"] as const;
type RuntimeRolloutDialogProps = { versions: Runtime[]; onClose: () => void; rollout?: Rollout };

export function RuntimeRolloutDialog({ versions, onClose, rollout }: RuntimeRolloutDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const mutations = useRolloutMutations();
  const published = versions.filter((rt) => rt.status === "published");
  const initialVersion = published.find((rt) => !rt.is_default)?.id ?? published[0]?.id;
  const initialCanary = rollout ? Math.min(rollout.canary_percent + 10, 100) : 10;
  const [version, setVersion] = useState(initialVersion);
  const [strategy, setStrategy] = useState<(typeof strategies)[number]>("on_next_start");
  const [canary, setCanary] = useState(initialCanary);
  const [threshold, setThreshold] = useState(20);
  const [gateVersion, setGateVersion] = useState<string>();
  const [reason, setReason] = useState("");
  const minCanary = rollout ? rollout.canary_percent + 1 : 1;
  const canaryValid = isValidPercent(canary) && (!rollout || canary > rollout.canary_percent);
  const thresholdValid = isValidPercent(threshold);
  const selectedRuntime = published.find((rt) => rt.id === version);
  const promotesDefault = Boolean(!rollout && selectedRuntime && !selectedRuntime.is_default);
  const valid = rollout
    ? canaryValid
    : Boolean(selectedRuntime) && (strategy !== "canary" || (canaryValid && thresholdValid));
  const mutation = rollout ? mutations.promote : mutations.create;
  const gateActive = Boolean(!rollout && gateVersion === version && gateVersion);
  const dirty = rollout
    ? canary !== initialCanary
    : version !== initialVersion ||
      strategy !== "on_next_start" ||
      canary !== 10 ||
      threshold !== 20 ||
      reason !== "";
  const guard = useDirtyGuard({ dirty, blocked: mutation.isPending, onClose });
  const submit = async (force = false) => {
    if (force && !forceReasonSchema.safeParse(reason).success) return;
    const createPayload = {
      force,
      reason: force ? reason.trim() : undefined,
      runtime_version_id: version!,
      strategy,
      canary_percent: strategy === "canary" ? canary : 100,
      failure_threshold_percent: strategy === "canary" ? threshold : 20,
    };
    try {
      if (rollout) await mutations.promote.mutateAsync({ id: rollout.id, canary_percent: canary });
      else await mutations.create.mutateAsync(createPayload);
      onClose();
    } catch (error) {
      if (!rollout && isVerificationGateError(error)) setGateVersion(version);
    }
  };
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {t(rollout ? "platform:rollouts.promote" : "platform:rollouts.create")}
          </DialogTitle>
          {!rollout ? (
            <DialogDescription>{t("platform:rollouts.createHelp")}</DialogDescription>
          ) : null}
        </DialogHeader>
        <FieldGroup>
          {!rollout ? (
            <>
              <Field>
                <FieldLabel>{t("platform:rollouts.version")}</FieldLabel>
                <OptionSelect
                  label={t("platform:rollouts.version")}
                  value={version}
                  onChange={(value) => {
                    setVersion(value);
                    setGateVersion(undefined);
                    setReason("");
                    mutations.create.reset();
                  }}
                  options={published.map((rt) => ({ value: rt.id, label: rt.version }))}
                />
              </Field>
              {promotesDefault && selectedRuntime ? (
                <Alert data-testid="rollout-default-promotion-notice">
                  <InfoIcon />
                  <AlertDescription className="text-xs">
                    {t("platform:rollouts.defaultPromotionNotice", {
                      version: selectedRuntime.version,
                    })}
                  </AlertDescription>
                </Alert>
              ) : null}
              <Field>
                <FieldLabel>{t("platform:rollouts.strategy")}</FieldLabel>
                <OptionSelect
                  label={t("platform:rollouts.strategy")}
                  value={strategy}
                  onChange={(v) => setStrategy(v as typeof strategy)}
                  options={strategies.map((value) => ({
                    value,
                    label: t(`platform:rollouts.strategies.${value}`),
                  }))}
                />
                <FieldDescription>
                  {t(`platform:rollouts.strategyHelp.${strategy}`)}
                </FieldDescription>
              </Field>
            </>
          ) : null}
          {rollout || strategy === "canary" ? (
            <>
              <Field data-invalid={!canaryValid}>
                <FieldLabel htmlFor="rollout-canary">{t("platform:rollouts.canary")}</FieldLabel>
                <Input
                  id="rollout-canary"
                  type="number"
                  min={minCanary}
                  max={100}
                  step={1}
                  aria-invalid={!canaryValid}
                  value={Number.isNaN(canary) ? "" : canary}
                  onChange={(e) => setCanary(e.target.valueAsNumber)}
                />
                {!canaryValid ? (
                  <FieldError>
                    {t("platform:rollouts.canaryInvalid", { min: minCanary })}
                  </FieldError>
                ) : null}
              </Field>
              {!rollout ? (
                <Field data-invalid={!thresholdValid}>
                  <FieldLabel htmlFor="rollout-threshold">
                    {t("platform:rollouts.threshold")}
                  </FieldLabel>
                  <Input
                    id="rollout-threshold"
                    type="number"
                    min={1}
                    max={100}
                    step={1}
                    aria-invalid={!thresholdValid}
                    value={Number.isNaN(threshold) ? "" : threshold}
                    onChange={(e) => setThreshold(e.target.valueAsNumber)}
                  />
                  {!thresholdValid ? (
                    <FieldError>{t("platform:rollouts.thresholdInvalid")}</FieldError>
                  ) : null}
                </Field>
              ) : null}
            </>
          ) : null}
          {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
          {gateActive ? (
            <>
              <Alert>
                <AlertDescription>{t("platform:verification.gateHelp")}</AlertDescription>
              </Alert>
              <Field>
                <FieldLabel htmlFor="rollout-force-reason">
                  {t("platform:verification.reason")}
                </FieldLabel>
                <Textarea
                  id="rollout-force-reason"
                  value={reason}
                  maxLength={500}
                  onChange={(event) => setReason(event.target.value)}
                />
              </Field>
            </>
          ) : null}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={mutation.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!valid || mutation.isPending || gateActive}
            onClick={() => void submit()}
          >
            {t(rollout ? "platform:rollouts.promote" : "platform:rollouts.create")}
          </Button>
          {gateActive ? (
            <Button
              variant="destructive"
              disabled={
                !valid || !forceReasonSchema.safeParse(reason).success || mutation.isPending
              }
              onClick={() => void submit(true)}
            >
              {t("platform:verification.force")}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
