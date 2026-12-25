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
import { FieldGroup } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { type DriveEvalTrialRequest, type EvalTrial, evalKeys } from "~/features/agent-eval/api";
import {
  DEFAULT_TRIAL_TASK_DRAFT,
  isTrialTaskDirty,
  type TrialTaskDraft,
  TrialTaskFields,
  validateAndBuildTrialTask,
} from "~/features/agent-eval/components/TrialTaskFields";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type DriveTrialDialogProps = {
  tenant: string;
  suiteId?: string;
  runId: string;
  trial: EvalTrial;
  onClose: () => void;
};

export function DriveTrialDialog({
  tenant,
  suiteId,
  runId,
  trial,
  onClose,
}: DriveTrialDialogProps) {
  const { t } = useTranslation(["agentEval", "common"]);
  const id = useId();
  const initialAsync = trial.instance_state !== "running";

  const [asyncMode, setAsyncMode] = useState(initialAsync);
  const [taskDraft, setTaskDraft] = useState<TrialTaskDraft>(DEFAULT_TRIAL_TASK_DRAFT);
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});

  const drive = useApiMutation({
    toastError: false,
    mutationFn: (body: DriveEvalTrialRequest) =>
      api.agentEval.driveEvalTrial({
        path: { trial: trial.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body,
      }),
    invalidate: [
      evalKeys.run(tenant, runId),
      evalKeys.trial(tenant, trial.id),
      ...(suiteId ? [evalKeys.runs(tenant, suiteId)] : []),
    ],
    success: (_, body) =>
      body.async ? t("agentEval:driveTrial.queuedToast") : t("agentEval:driveTrial.drivenToast"),
    onSuccess: onClose,
  });

  const dirty = asyncMode !== initialAsync || isTrialTaskDirty(taskDraft);
  const guard = useDirtyGuard({ dirty, blocked: drive.isPending, onClose });

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const { errors, payload } = validateAndBuildTrialTask(taskDraft, t);
    setFieldErrors(errors);
    if (Object.keys(errors).length > 0) return;

    drive.mutate({
      async: asyncMode,
      ...payload,
    });
  };

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("agentEval:driveTrial.title", { id: trial.id })}</DialogTitle>
          <DialogDescription>{t("agentEval:driveTrial.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={handleSubmit} className="flex flex-col gap-4">
          {drive.error ? <ErrorAlert error={drive.error} /> : null}

          <div className="flex items-start justify-between gap-3 rounded-lg border border-border p-3">
            <div className="flex flex-col gap-1">
              <span className="text-sm font-medium">{t("agentEval:driveTrial.asyncMode")}</span>
              <span className="text-xs text-muted-foreground">
                {asyncMode
                  ? t("agentEval:driveTrial.asyncHint")
                  : t("agentEval:driveTrial.syncReadyHint")}
              </span>
            </div>
            <Switch
              aria-label={t("agentEval:driveTrial.asyncMode")}
              checked={asyncMode}
              onCheckedChange={setAsyncMode}
            />
          </div>

          <FieldGroup>
            <TrialTaskFields
              idPrefix={id}
              draft={taskDraft}
              fieldErrors={fieldErrors}
              onChange={(patch) => setTaskDraft((prev) => ({ ...prev, ...patch }))}
            />
          </FieldGroup>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={guard.requestClose}
              disabled={drive.isPending}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={drive.isPending}>
              {drive.isPending ? <Spinner data-icon="inline-start" /> : null}
              {asyncMode
                ? t("agentEval:driveTrial.submitAsync")
                : t("agentEval:driveTrial.submitSync")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
