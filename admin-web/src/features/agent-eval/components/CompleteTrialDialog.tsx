import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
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
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { type CompleteEvalTrialRequest, type EvalTrial, evalKeys } from "~/features/agent-eval/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type CompleteTrialDialogProps = {
  tenant: string;
  suiteId?: string;
  runId: string;
  trial: EvalTrial;
  onClose: () => void;
};

function parseIntOpt(raw: string): number | undefined {
  const s = raw.trim();
  if (!s) return undefined;
  const n = Number.parseInt(s, 10);
  return Number.isFinite(n) && n >= 0 ? n : undefined;
}

export function CompleteTrialDialog({
  tenant,
  suiteId,
  runId,
  trial,
  onClose,
}: CompleteTrialDialogProps) {
  const { t } = useTranslation(["agentEval", "common"]);
  const id = useId();

  const [infraError, setInfraError] = useState("");
  const [mutantsTotal, setMutantsTotal] = useState("");
  const [mutantsKilled, setMutantsKilled] = useState("");
  const [mutationSkipped, setMutationSkipped] = useState(false);
  const [checksTotal, setChecksTotal] = useState("");
  const [checksPassed, setChecksPassed] = useState("");
  const [checksFailed, setChecksFailed] = useState("");

  const complete = useApiMutation({
    toastError: false,
    mutationFn: (body: CompleteEvalTrialRequest) =>
      api.agentEval.completeEvalTrial({
        path: { trial: trial.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body,
      }),
    invalidate: [
      evalKeys.run(tenant, runId),
      evalKeys.trial(tenant, trial.id),
      ...(suiteId ? [evalKeys.runs(tenant, suiteId)] : []),
    ],
    success: t("agentEval:completeTrial.completedToast"),
    onSuccess: onClose,
  });

  const dirty =
    infraError !== "" ||
    mutantsTotal !== "" ||
    mutantsKilled !== "" ||
    mutationSkipped ||
    checksTotal !== "" ||
    checksPassed !== "" ||
    checksFailed !== "";
  const guard = useDirtyGuard({ dirty, blocked: complete.isPending, onClose });

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const body: CompleteEvalTrialRequest = {};
    if (infraError.trim()) body.infra_error = infraError.trim();

    const mt = parseIntOpt(mutantsTotal);
    const mk = parseIntOpt(mutantsKilled);
    if (mt !== undefined || mk !== undefined || mutationSkipped) {
      body.mutation = {
        mutants_total: mt ?? 0,
        mutants_killed: mk ?? 0,
        skipped: mutationSkipped || undefined,
      };
    }

    const ct = parseIntOpt(checksTotal);
    const cp = parseIntOpt(checksPassed);
    const cf = parseIntOpt(checksFailed);
    if (ct !== undefined || cp !== undefined || cf !== undefined) {
      body.contract = {
        checks_total: ct ?? 0,
        checks_passed: cp ?? 0,
        checks_failed: cf ?? 0,
      };
    }

    complete.mutate(body);
  };

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("agentEval:completeTrial.title", { id: trial.id })}</DialogTitle>
          <DialogDescription>{t("agentEval:completeTrial.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={handleSubmit} className="flex flex-col gap-4">
          {complete.error ? <ErrorAlert error={complete.error} /> : null}
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor={`${id}-infra`}>
                {t("agentEval:completeTrial.infraError")}
              </FieldLabel>
              <Input
                id={`${id}-infra`}
                value={infraError}
                onChange={(e) => setInfraError(e.target.value)}
                placeholder={t("agentEval:completeTrial.infraErrorPlaceholder")}
              />
            </Field>
          </FieldGroup>

          <div className="flex flex-col gap-3 rounded-lg border border-border p-3">
            <div className="flex items-center justify-between gap-2">
              <span className="text-sm font-medium">
                {t("agentEval:completeTrial.mutationSection")}
              </span>
              <div className="flex items-center gap-2">
                <span className="text-xs text-muted-foreground">
                  {t("agentEval:completeTrial.mutationSkipped")}
                </span>
                <Switch
                  aria-label={t("agentEval:completeTrial.mutationSkipped")}
                  checked={mutationSkipped}
                  onCheckedChange={setMutationSkipped}
                />
              </div>
            </div>
            <div className="grid grid-cols-2 gap-3">
              <Field>
                <FieldLabel htmlFor={`${id}-mt`}>
                  {t("agentEval:completeTrial.mutantsTotal")}
                </FieldLabel>
                <Input
                  id={`${id}-mt`}
                  type="number"
                  min={0}
                  value={mutantsTotal}
                  onChange={(e) => setMutantsTotal(e.target.value)}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor={`${id}-mk`}>
                  {t("agentEval:completeTrial.mutantsKilled")}
                </FieldLabel>
                <Input
                  id={`${id}-mk`}
                  type="number"
                  min={0}
                  value={mutantsKilled}
                  onChange={(e) => setMutantsKilled(e.target.value)}
                />
              </Field>
            </div>
          </div>

          <div className="flex flex-col gap-3 rounded-lg border border-border p-3">
            <span className="text-sm font-medium">
              {t("agentEval:completeTrial.contractSection")}
            </span>
            <div className="grid grid-cols-3 gap-3">
              <Field>
                <FieldLabel htmlFor={`${id}-ct`}>
                  {t("agentEval:completeTrial.checksTotal")}
                </FieldLabel>
                <Input
                  id={`${id}-ct`}
                  type="number"
                  min={0}
                  value={checksTotal}
                  onChange={(e) => setChecksTotal(e.target.value)}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor={`${id}-cp`}>
                  {t("agentEval:completeTrial.checksPassed")}
                </FieldLabel>
                <Input
                  id={`${id}-cp`}
                  type="number"
                  min={0}
                  value={checksPassed}
                  onChange={(e) => setChecksPassed(e.target.value)}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor={`${id}-cf`}>
                  {t("agentEval:completeTrial.checksFailed")}
                </FieldLabel>
                <Input
                  id={`${id}-cf`}
                  type="number"
                  min={0}
                  value={checksFailed}
                  onChange={(e) => setChecksFailed(e.target.value)}
                />
              </Field>
            </div>
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={guard.requestClose}
              disabled={complete.isPending}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={complete.isPending}>
              {complete.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("agentEval:completeTrial.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
