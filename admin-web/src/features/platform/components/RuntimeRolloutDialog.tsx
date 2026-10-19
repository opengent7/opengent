import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useRolloutMutations } from "~/features/platform/api";

type Runtime = components["schemas"]["RuntimeVersion"];
type Rollout = components["schemas"]["RuntimeRollout"];
const percent = z.number().int().min(1).max(100);
const strategies = ["on_next_start", "when_idle", "scheduled", "canary"] as const;
type RuntimeRolloutDialogProps = { versions: Runtime[]; onClose: () => void; rollout?: Rollout };

export function RuntimeRolloutDialog({ versions, onClose, rollout }: RuntimeRolloutDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const mutations = useRolloutMutations();
  const published = versions.filter((rt) => rt.status === "published");
  const [version, setVersion] = useState(
    published.find((rt) => rt.is_default)?.id ?? published[0]?.id,
  );
  const [strategy, setStrategy] = useState<(typeof strategies)[number]>("on_next_start");
  const [canary, setCanary] = useState(rollout ? Math.min(rollout.canary_percent + 10, 100) : 10);
  const [threshold, setThreshold] = useState(20);
  const canaryValid =
    percent.safeParse(canary).success && (!rollout || canary > rollout.canary_percent);
  const valid = rollout
    ? canaryValid
    : published.some((rt) => rt.id === version) &&
      (strategy !== "canary" || (canaryValid && percent.safeParse(threshold).success));
  const mutation = rollout ? mutations.promote : mutations.create;
  const submit = async () => {
    try {
      if (rollout) await mutations.promote.mutateAsync({ id: rollout.id, canary_percent: canary });
      else
        await mutations.create.mutateAsync({
          force: false,
          runtime_version_id: version!,
          strategy,
          canary_percent: strategy === "canary" ? canary : 100,
          failure_threshold_percent: strategy === "canary" ? threshold : 20,
        });
      onClose();
    } catch {
      /* Keep the form for retry; the mutation displays the API error. */
    }
  };
  return (
    <Dialog open onOpenChange={(open) => !open && !mutation.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {t(rollout ? "platform:rollouts.promote" : "platform:rollouts.create")}
          </DialogTitle>
          <DialogDescription>
            {t(rollout ? "platform:rollouts.promoteHelp" : "platform:rollouts.createHelp")}
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          {!rollout ? (
            <>
              <Field>
                <FieldLabel>{t("platform:rollouts.version")}</FieldLabel>
                <OptionSelect
                  label={t("platform:rollouts.version")}
                  value={version}
                  onChange={setVersion}
                  options={published.map((rt) => ({ value: rt.id, label: rt.version }))}
                />
              </Field>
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
              </Field>
            </>
          ) : null}
          {rollout || strategy === "canary" ? (
            <>
              <Field>
                <FieldLabel htmlFor="rollout-canary">{t("platform:rollouts.canary")}</FieldLabel>
                <Input
                  id="rollout-canary"
                  type="number"
                  min={rollout ? rollout.canary_percent + 1 : 1}
                  max={100}
                  step={1}
                  value={Number.isNaN(canary) ? "" : canary}
                  onChange={(e) => setCanary(e.target.valueAsNumber)}
                />
              </Field>
              {!rollout ? (
                <Field>
                  <FieldLabel htmlFor="rollout-threshold">
                    {t("platform:rollouts.threshold")}
                  </FieldLabel>
                  <Input
                    id="rollout-threshold"
                    type="number"
                    min={1}
                    max={100}
                    step={1}
                    value={Number.isNaN(threshold) ? "" : threshold}
                    onChange={(e) => setThreshold(e.target.valueAsNumber)}
                  />
                </Field>
              ) : null}
            </>
          ) : null}
          {mutation.error ? <ErrorAlert error={mutation.error} /> : null}
        </FieldGroup>
        <DialogFooter>
          <Button variant="ghost" disabled={mutation.isPending} onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={!valid || mutation.isPending} onClick={() => void submit()}>
            {t(rollout ? "platform:rollouts.promote" : "platform:rollouts.create")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
