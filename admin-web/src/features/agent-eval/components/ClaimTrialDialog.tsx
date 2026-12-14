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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import {
  type ClaimEvalTrialRequest,
  EVAL_AGENT_DRIVERS,
  type EvalAgentDriver,
  type EvalArmSpec,
  evalKeys,
  parseCommandArgs,
} from "~/features/agent-eval/api";
import { instanceClassesQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { targetsQuery } from "~/features/machines/api";
import { providerPluginsQuery } from "~/features/model-gateway/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

const APPROVAL_INHERIT = "__inherit__";
const APPROVAL_MANUAL = "__manual__";

type TaskMode = "none" | "prompt" | "recipe";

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
  const providerPlugins = useQuery({ ...providerPluginsQuery(tenant), retry: false });
  const activeApprovals = (providerPlugins.data?.items ?? []).flatMap((p) =>
    p.active_eval_approval
      ? [
          {
            id: p.active_eval_approval.id,
            label: `${p.display_name || p.provider_id || p.spec} (${p.active_eval_approval.id})`,
          },
        ]
      : [],
  );
  const [autoDrive, setAutoDrive] = useState(true);
  const [taskMode, setTaskMode] = useState<TaskMode>("prompt");
  const [agentDriver, setAgentDriver] = useState<EvalAgentDriver>("coding_agent_loop");
  const [maxTurns, setMaxTurns] = useState("8");
  const [taskPrompt, setTaskPrompt] = useState("");
  const [taskRecipeCmd, setTaskRecipeCmd] = useState("");
  const [autoComplete, setAutoComplete] = useState(true);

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
    taskMode !== "prompt" ||
    agentDriver !== "coding_agent_loop" ||
    maxTurns !== "8" ||
    taskPrompt !== "" ||
    taskRecipeCmd !== "" ||
    !autoComplete;
  const guard = useDirtyGuard({ dirty, blocked: claim.isPending, onClose });

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const errs: Record<string, string> = {};
    if (!selectedArm) errs.armKey = t("agentEval:validation.armRequired");
    if (!targetId) errs.targetId = t("agentEval:validation.targetRequired");

    let parsedTurns: number | undefined;
    let cmdTokens: string[] = [];
    if (autoDrive) {
      if (taskMode === "prompt") {
        if (!taskPrompt.trim()) errs.taskPrompt = t("agentEval:validation.promptRequired");
        const n = Number.parseInt(maxTurns.trim(), 10);
        if (!Number.isFinite(n) || n < 1 || n > 25) {
          errs.maxTurns = t("agentEval:validation.maxTurnsRange");
        } else {
          parsedTurns = n;
        }
      } else if (taskMode === "recipe") {
        cmdTokens = parseCommandArgs(taskRecipeCmd);
        if (cmdTokens.length === 0) {
          errs.taskRecipeCmd = t("agentEval:validation.recipeCmdRequired");
        }
      }
    }
    setFieldErrors(errs);
    if (Object.keys(errs).length > 0 || !selectedArm) return;

    const body: ClaimEvalTrialRequest = {
      target_id: targetId,
      instance_class: instanceClass === DEFAULT_CLASS_SENTINEL ? undefined : instanceClass,
      eval_approval_id: evalApprovalId.trim() || selectedArm.eval_approval_id || undefined,
      arm: selectedArm,
      ...(autoDrive
        ? {
            auto_drive: true,
            auto_complete: autoComplete,
            ...(taskMode === "prompt"
              ? {
                  agent_driver: agentDriver,
                  max_turns: parsedTurns,
                  task_prompt: taskPrompt.trim(),
                }
              : {}),
            ...(taskMode === "recipe"
              ? {
                  task_recipe: {
                    recipe_id: "eval-task-recipe",
                    command: cmdTokens,
                  },
                }
              : {}),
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
              <Field>
                <FieldLabel htmlFor={`${id}-approval`}>
                  {t("agentEval:claimTrial.evalApprovalId")}
                </FieldLabel>
                <OptionSelect
                  label={t("agentEval:claimTrial.evalApprovalId")}
                  value={
                    manualApproval
                      ? APPROVAL_MANUAL
                      : evalApprovalId
                        ? activeApprovals.some((a) => a.id === evalApprovalId)
                          ? evalApprovalId
                          : APPROVAL_MANUAL
                        : APPROVAL_INHERIT
                  }
                  options={[
                    {
                      value: APPROVAL_INHERIT,
                      label: selectedArm?.eval_approval_id
                        ? t("agentEval:claimTrial.evalApprovalInheritValue", {
                            id: selectedArm.eval_approval_id,
                          })
                        : t("agentEval:claimTrial.evalApprovalInherit"),
                    },
                    ...activeApprovals.map((a) => ({ value: a.id, label: a.label })),
                    {
                      value: APPROVAL_MANUAL,
                      label: t("agentEval:claimTrial.evalApprovalManual"),
                    },
                  ]}
                  onChange={(v) => {
                    if (v === APPROVAL_INHERIT) {
                      setEvalApprovalId("");
                      setManualApproval(false);
                    } else if (v === APPROVAL_MANUAL) {
                      setManualApproval(true);
                    } else {
                      setEvalApprovalId(v);
                      setManualApproval(false);
                    }
                  }}
                />
                {manualApproval ||
                (evalApprovalId !== "" && !activeApprovals.some((a) => a.id === evalApprovalId)) ? (
                  <Input
                    id={`${id}-approval`}
                    className="mt-1.5 font-mono text-xs"
                    value={evalApprovalId}
                    onChange={(e) => setEvalApprovalId(e.target.value)}
                    placeholder={selectedArm?.eval_approval_id || "pea_..."}
                  />
                ) : null}
              </Field>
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
                <Field>
                  <FieldLabel>{t("agentEval:claimTrial.taskMode")}</FieldLabel>
                  <OptionSelect
                    label={t("agentEval:claimTrial.taskMode")}
                    value={taskMode}
                    options={[
                      { value: "prompt", label: t("agentEval:claimTrial.taskModes.prompt") },
                      { value: "recipe", label: t("agentEval:claimTrial.taskModes.recipe") },
                      { value: "none", label: t("agentEval:claimTrial.taskModes.none") },
                    ]}
                    onChange={(v) => setTaskMode(v as TaskMode)}
                  />
                </Field>

                {taskMode === "prompt" ? (
                  <>
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                      <div className="sm:col-span-2">
                        <Field>
                          <FieldLabel>{t("agentEval:claimTrial.agentDriver")}</FieldLabel>
                          <OptionSelect
                            label={t("agentEval:claimTrial.agentDriver")}
                            value={agentDriver}
                            options={EVAL_AGENT_DRIVERS.map((d) => ({
                              value: d,
                              label: t(`agentEval:drivers.${d}`),
                            }))}
                            onChange={(v) => {
                              const next = v as EvalAgentDriver;
                              setAgentDriver(next);
                              if (next === "gateway_prompt") setMaxTurns("1");
                              else if (maxTurns === "1") setMaxTurns("8");
                            }}
                          />
                        </Field>
                      </div>
                      <Field>
                        <FieldLabel htmlFor={`${id}-turns`}>
                          {t("agentEval:claimTrial.maxTurns")}
                        </FieldLabel>
                        <Input
                          id={`${id}-turns`}
                          type="number"
                          min={1}
                          max={25}
                          value={maxTurns}
                          onChange={(e) => setMaxTurns(e.target.value)}
                        />
                        {fieldErrors.maxTurns ? (
                          <FieldError>{fieldErrors.maxTurns}</FieldError>
                        ) : null}
                      </Field>
                    </div>
                    <Field>
                      <FieldLabel htmlFor={`${id}-prompt`}>
                        {t("agentEval:claimTrial.taskPrompt")}
                      </FieldLabel>
                      <Textarea
                        id={`${id}-prompt`}
                        rows={3}
                        value={taskPrompt}
                        onChange={(e) => setTaskPrompt(e.target.value)}
                        placeholder={t("agentEval:claimTrial.taskPromptPlaceholder")}
                      />
                      {fieldErrors.taskPrompt ? (
                        <FieldError>{fieldErrors.taskPrompt}</FieldError>
                      ) : null}
                    </Field>
                  </>
                ) : null}

                {taskMode === "recipe" ? (
                  <Field>
                    <FieldLabel htmlFor={`${id}-recipe-cmd`}>
                      {t("agentEval:claimTrial.taskRecipeCmd")}
                    </FieldLabel>
                    <Textarea
                      id={`${id}-recipe-cmd`}
                      rows={2}
                      value={taskRecipeCmd}
                      onChange={(e) => setTaskRecipeCmd(e.target.value)}
                      placeholder={t("agentEval:claimTrial.taskRecipeCmdPlaceholder")}
                    />
                    {fieldErrors.taskRecipeCmd ? (
                      <FieldError>{fieldErrors.taskRecipeCmd}</FieldError>
                    ) : null}
                  </Field>
                ) : null}

                <div className="flex items-center justify-between gap-2 pt-1">
                  <FieldDescription>{t("agentEval:claimTrial.autoComplete")}</FieldDescription>
                  <Switch
                    aria-label={t("agentEval:claimTrial.autoComplete")}
                    checked={autoComplete}
                    onCheckedChange={setAutoComplete}
                  />
                </div>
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
