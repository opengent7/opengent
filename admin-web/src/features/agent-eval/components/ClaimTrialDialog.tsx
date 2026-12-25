import { useQuery } from "@tanstack/react-query";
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
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { type ClaimEvalTrialRequest, type EvalArmSpec, evalKeys } from "~/features/agent-eval/api";
import {
  EvalApprovalField,
  useActiveEvalApprovals,
} from "~/features/agent-eval/components/EvalApprovalField";
import {
  DEFAULT_TRIAL_TASK_DRAFT,
  isTrialTaskDirty,
  type TrialTaskDraft,
  TrialTaskFields,
  validateAndBuildTrialTask,
} from "~/features/agent-eval/components/TrialTaskFields";
import { instanceClassesQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { targetsQuery } from "~/features/machines/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type ClaimTrialDialogProps = {
  tenant: string;
  suiteId?: string;
  runId: string;
  projectId?: string;
  arms: readonly EvalArmSpec[];
  onClose: () => void;
};

const DEFAULT_CLASS_SENTINEL = "__default__";

export function ClaimTrialDialog({
  tenant,
  suiteId,
  runId,
  projectId,
  arms,
  onClose,
}: ClaimTrialDialogProps) {
  const { t } = useTranslation(["agentEval", "common"]);
  const id = useId();

  const targetsQ = useQuery(targetsQuery(tenant, projectId));
  const classesQ = useQuery(instanceClassesQuery(tenant));
  const targets = targetsQ.data?.items ?? [];
  const classes = classesQ.data?.items ?? [];

  const [armKey, setArmKey] = useState(arms[0]?.arm_key ?? "");
  const [targetId, setTargetId] = useState("");
  const [instanceClass, setInstanceClass] = useState(DEFAULT_CLASS_SENTINEL);
  const [evalApprovalId, setEvalApprovalId] = useState("");
  const [manualApproval, setManualApproval] = useState(false);
  const activeApprovals = useActiveEvalApprovals(tenant);
  const [autoDrive, setAutoDrive] = useState(true);
  const [taskDraft, setTaskDraft] = useState<TrialTaskDraft>(DEFAULT_TRIAL_TASK_DRAFT);

  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});

  const selectedArm = arms.find((a) => a.arm_key === armKey);

  const claim = useApiMutation({
    toastError: false,
    mutationFn: (body: ClaimEvalTrialRequest) =>
      api.agentEval.claimEvalTrial({
        path: { run: runId },
        headers: { "X-OpenGent-Tenant": tenant },
        body,
      }),
    invalidate: [evalKeys.run(tenant, runId), ...(suiteId ? [evalKeys.runs(tenant, suiteId)] : [])],
    success: (_, body) =>
      body.auto_drive
        ? t("agentEval:claimTrial.claimedAutoDrive")
        : t("agentEval:claimTrial.claimed"),
    onSuccess: onClose,
  });

  const dirty =
    armKey !== (arms[0]?.arm_key ?? "") ||
    targetId !== "" ||
    instanceClass !== DEFAULT_CLASS_SENTINEL ||
    evalApprovalId !== "" ||
    !autoDrive ||
    isTrialTaskDirty(taskDraft);
  const guard = useDirtyGuard({ dirty, blocked: claim.isPending, onClose });

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const errs: Record<string, string> = {};
    if (!selectedArm) errs.armKey = t("agentEval:validation.armRequired");
    if (!targetId) errs.targetId = t("agentEval:validation.targetRequired");

    const taskResult = autoDrive ? validateAndBuildTrialTask(taskDraft, t) : null;
    if (taskResult) Object.assign(errs, taskResult.errors);

    setFieldErrors(errs);
    if (Object.keys(errs).length > 0 || !selectedArm) return;

    const body: ClaimEvalTrialRequest = {
      target_id: targetId,
      instance_class: instanceClass === DEFAULT_CLASS_SENTINEL ? undefined : instanceClass,
      eval_approval_id: evalApprovalId.trim() || selectedArm.eval_approval_id || undefined,
      arm: selectedArm,
      ...(autoDrive && taskResult
        ? {
            auto_drive: true,
            ...taskResult.payload,
          }
        : {}),
    };

    claim.mutate(body);
  };

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("agentEval:claimTrial.title")}</DialogTitle>
          <DialogDescription>{t("agentEval:claimTrial.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={handleSubmit} className="flex flex-col gap-4">
          {claim.error ? <ErrorAlert error={claim.error} /> : null}
          <FieldGroup>
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <Field>
                <FieldLabel>{t("agentEval:claimTrial.arm")}</FieldLabel>
                <OptionSelect
                  label={t("agentEval:claimTrial.arm")}
                  value={armKey || undefined}
                  placeholder={t("agentEval:claimTrial.armPlaceholder")}
                  options={arms.map((a) => ({
                    value: a.arm_key,
                    label: a.requested_model ? `${a.arm_key} (${a.requested_model})` : a.arm_key,
                  }))}
                  onChange={setArmKey}
                />
                {fieldErrors.armKey ? <FieldError>{fieldErrors.armKey}</FieldError> : null}
              </Field>
              <Field>
                <FieldLabel>{t("agentEval:claimTrial.target")}</FieldLabel>
                <OptionSelect
                  label={t("agentEval:claimTrial.target")}
                  value={targetId || undefined}
                  placeholder={t("agentEval:claimTrial.targetPlaceholder")}
                  options={targets.map((tgt) => ({
                    value: tgt.id,
                    label: `${tgt.name} (${tgt.type})`,
                  }))}
                  onChange={setTargetId}
                />
                {fieldErrors.targetId ? <FieldError>{fieldErrors.targetId}</FieldError> : null}
              </Field>
            </div>

            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <Field>
                <FieldLabel>{t("agentEval:claimTrial.instanceClass")}</FieldLabel>
                <OptionSelect
                  label={t("agentEval:claimTrial.instanceClass")}
                  value={instanceClass}
                  options={[
                    {
                      value: DEFAULT_CLASS_SENTINEL,
                      label: t("agentEval:claimTrial.instanceClassDefault"),
                    },
                    ...classes.map((cls) => ({
                      value: cls.key,
                      label: `${cls.name} (${cls.key})`,
                    })),
                  ]}
                  onChange={setInstanceClass}
                />
              </Field>
              <EvalApprovalField
                label={t("agentEval:claimTrial.evalApprovalId")}
                inputId={`${id}-approval`}
                value={evalApprovalId}
                manual={manualApproval}
                approvals={activeApprovals}
                defaultOptionLabel={
                  selectedArm?.eval_approval_id
                    ? t("agentEval:claimTrial.evalApprovalInheritValue", {
                        id: selectedArm.eval_approval_id,
                      })
                    : t("agentEval:claimTrial.evalApprovalInherit")
                }
                manualOptionLabel={t("agentEval:claimTrial.evalApprovalManual")}
                inputPlaceholder={selectedArm?.eval_approval_id || "pea_..."}
                onChange={(nextValue, nextManual) => {
                  setEvalApprovalId(nextValue);
                  setManualApproval(nextManual);
                }}
              />
            </div>
          </FieldGroup>

          <div className="flex flex-col gap-3 rounded-lg border border-border p-3">
            <div className="flex items-start justify-between gap-3">
              <div className="flex flex-col gap-1">
                <span className="text-sm font-medium">{t("agentEval:claimTrial.autoDrive")}</span>
                <span className="text-xs text-muted-foreground">
                  {t("agentEval:claimTrial.autoDriveDescription")}
                </span>
              </div>
              <Switch
                aria-label={t("agentEval:claimTrial.autoDrive")}
                checked={autoDrive}
                onCheckedChange={setAutoDrive}
              />
            </div>

            {autoDrive ? (
              <div className="flex flex-col gap-3 border-t border-border pt-3">
                <TrialTaskFields
                  idPrefix={id}
                  draft={taskDraft}
                  fieldErrors={fieldErrors}
                  onChange={(patch) => setTaskDraft((prev) => ({ ...prev, ...patch }))}
                />
              </div>
            ) : null}
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={guard.requestClose}
              disabled={claim.isPending}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={claim.isPending}>
              {claim.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("agentEval:claimTrial.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
