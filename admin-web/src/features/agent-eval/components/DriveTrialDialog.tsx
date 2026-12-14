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
  type DriveEvalTrialRequest,
  EVAL_AGENT_DRIVERS,
  type EvalAgentDriver,
  type EvalTrial,
  evalKeys,
  parseCommandArgs,
} from "~/features/agent-eval/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type TaskMode = "none" | "prompt" | "recipe";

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
  const [taskMode, setTaskMode] = useState<TaskMode>("prompt");
  const [agentDriver, setAgentDriver] = useState<EvalAgentDriver>("coding_agent_loop");
  const [maxTurns, setMaxTurns] = useState("8");
  const [taskPrompt, setTaskPrompt] = useState("");
  const [taskRecipeCmd, setTaskRecipeCmd] = useState("");
  const [autoComplete, setAutoComplete] = useState(true);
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

  const dirty =
    asyncMode !== initialAsync ||
    taskMode !== "prompt" ||
    agentDriver !== "coding_agent_loop" ||
    maxTurns !== "8" ||
    taskPrompt !== "" ||
    taskRecipeCmd !== "" ||
    !autoComplete;
  const guard = useDirtyGuard({ dirty, blocked: drive.isPending, onClose });

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const errs: Record<string, string> = {};
    let parsedTurns: number | undefined;
    let cmdTokens: string[] = [];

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
      if (cmdTokens.length === 0) errs.taskRecipeCmd = t("agentEval:validation.recipeCmdRequired");
    }

    setFieldErrors(errs);
    if (Object.keys(errs).length > 0) return;

    const body: DriveEvalTrialRequest = {
      async: asyncMode,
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
    };

    drive.mutate(body);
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
                    {fieldErrors.maxTurns ? <FieldError>{fieldErrors.maxTurns}</FieldError> : null}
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
