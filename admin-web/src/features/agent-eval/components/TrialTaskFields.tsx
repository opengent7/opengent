import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";

import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { Textarea } from "~/components/ui/textarea";
import {
  EVAL_AGENT_DRIVERS,
  type EvalAgentDriver,
  parseCommandArgs,
} from "~/features/agent-eval/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export type TrialTaskMode = "none" | "prompt" | "recipe";

export type TrialTaskDraft = {
  taskMode: TrialTaskMode;
  agentDriver: EvalAgentDriver;
  maxTurns: string;
  taskPrompt: string;
  taskRecipeCmd: string;
  autoComplete: boolean;
};

export const DEFAULT_TRIAL_TASK_DRAFT: TrialTaskDraft = {
  taskMode: "prompt",
  agentDriver: "coding_agent_loop",
  maxTurns: "8",
  taskPrompt: "",
  taskRecipeCmd: "",
  autoComplete: true,
};

export function isTrialTaskDirty(draft: TrialTaskDraft): boolean {
  return (
    draft.taskMode !== DEFAULT_TRIAL_TASK_DRAFT.taskMode ||
    draft.agentDriver !== DEFAULT_TRIAL_TASK_DRAFT.agentDriver ||
    draft.maxTurns !== DEFAULT_TRIAL_TASK_DRAFT.maxTurns ||
    draft.taskPrompt !== DEFAULT_TRIAL_TASK_DRAFT.taskPrompt ||
    draft.taskRecipeCmd !== DEFAULT_TRIAL_TASK_DRAFT.taskRecipeCmd ||
    draft.autoComplete !== DEFAULT_TRIAL_TASK_DRAFT.autoComplete
  );
}

export type TrialTaskPayload = {
  auto_complete: boolean;
  agent_driver?: EvalAgentDriver;
  max_turns?: number;
  task_prompt?: string;
  task_recipe?: {
    recipe_id: string;
    command: string[];
  };
};

export function validateAndBuildTrialTask(
  draft: TrialTaskDraft,
  t: TFunction<["agentEval", "common"]>,
): { errors: Record<string, string>; payload: TrialTaskPayload } {
  const errors: Record<string, string> = {};
  let parsedTurns: number | undefined;
  let cmdTokens: string[] = [];

  if (draft.taskMode === "prompt") {
    if (!draft.taskPrompt.trim()) {
      errors.taskPrompt = t("agentEval:validation.promptRequired");
    }
    const n = Number.parseInt(draft.maxTurns.trim(), 10);
    if (!Number.isFinite(n) || n < 1 || n > 25) {
      errors.maxTurns = t("agentEval:validation.maxTurnsRange");
    } else {
      parsedTurns = n;
    }
  } else if (draft.taskMode === "recipe") {
    cmdTokens = parseCommandArgs(draft.taskRecipeCmd);
    if (cmdTokens.length === 0) {
      errors.taskRecipeCmd = t("agentEval:validation.recipeCmdRequired");
    }
  }

  return {
    errors,
    payload: {
      auto_complete: draft.autoComplete,
      ...(draft.taskMode === "prompt"
        ? {
            agent_driver: draft.agentDriver,
            max_turns: parsedTurns,
            task_prompt: draft.taskPrompt.trim(),
          }
        : {}),
      ...(draft.taskMode === "recipe"
        ? {
            task_recipe: {
              recipe_id: "eval-task-recipe",
              command: cmdTokens,
            },
          }
        : {}),
    },
  };
}

type TrialTaskFieldsProps = {
  idPrefix: string;
  draft: TrialTaskDraft;
  fieldErrors: Record<string, string>;
  onChange: (patch: Partial<TrialTaskDraft>) => void;
};

export function TrialTaskFields({ idPrefix, draft, fieldErrors, onChange }: TrialTaskFieldsProps) {
  const { t } = useTranslation(["agentEval", "common"]);

  return (
    <>
      <Field>
        <FieldLabel>{t("agentEval:claimTrial.taskMode")}</FieldLabel>
        <OptionSelect
          label={t("agentEval:claimTrial.taskMode")}
          value={draft.taskMode}
          options={[
            { value: "prompt", label: t("agentEval:claimTrial.taskModes.prompt") },
            { value: "recipe", label: t("agentEval:claimTrial.taskModes.recipe") },
            { value: "none", label: t("agentEval:claimTrial.taskModes.none") },
          ]}
          onChange={(v) => onChange({ taskMode: v as TrialTaskMode })}
        />
      </Field>

      {draft.taskMode === "prompt" ? (
        <>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <div className="sm:col-span-2">
              <Field>
                <FieldLabel>{t("agentEval:claimTrial.agentDriver")}</FieldLabel>
                <OptionSelect
                  label={t("agentEval:claimTrial.agentDriver")}
                  value={draft.agentDriver}
                  options={EVAL_AGENT_DRIVERS.map((d) => ({
                    value: d,
                    label: t(`agentEval:drivers.${d}`),
                  }))}
                  onChange={(v) => {
                    const next = v as EvalAgentDriver;
                    const maxTurns =
                      next === "gateway_prompt"
                        ? "1"
                        : draft.maxTurns === "1"
                          ? "8"
                          : draft.maxTurns;
                    onChange({ agentDriver: next, maxTurns });
                  }}
                />
              </Field>
            </div>
            <Field>
              <FieldLabel htmlFor={`${idPrefix}-turns`}>
                {t("agentEval:claimTrial.maxTurns")}
              </FieldLabel>
              <Input
                id={`${idPrefix}-turns`}
                type="number"
                min={1}
                max={25}
                value={draft.maxTurns}
                onChange={(e) => onChange({ maxTurns: e.target.value })}
              />
              {fieldErrors.maxTurns ? <FieldError>{fieldErrors.maxTurns}</FieldError> : null}
            </Field>
          </div>
          <Field>
            <FieldLabel htmlFor={`${idPrefix}-prompt`}>
              {t("agentEval:claimTrial.taskPrompt")}
            </FieldLabel>
            <Textarea
              id={`${idPrefix}-prompt`}
              rows={3}
              value={draft.taskPrompt}
              onChange={(e) => onChange({ taskPrompt: e.target.value })}
              placeholder={t("agentEval:claimTrial.taskPromptPlaceholder")}
            />
            {fieldErrors.taskPrompt ? <FieldError>{fieldErrors.taskPrompt}</FieldError> : null}
          </Field>
        </>
      ) : null}

      {draft.taskMode === "recipe" ? (
        <Field>
          <FieldLabel htmlFor={`${idPrefix}-recipe-cmd`}>
            {t("agentEval:claimTrial.taskRecipeCmd")}
          </FieldLabel>
          <Textarea
            id={`${idPrefix}-recipe-cmd`}
            rows={2}
            value={draft.taskRecipeCmd}
            onChange={(e) => onChange({ taskRecipeCmd: e.target.value })}
            placeholder={t("agentEval:claimTrial.taskRecipeCmdPlaceholder")}
          />
          {fieldErrors.taskRecipeCmd ? <FieldError>{fieldErrors.taskRecipeCmd}</FieldError> : null}
        </Field>
      ) : null}

      <div className="flex items-center justify-between gap-2 pt-1">
        <FieldDescription>{t("agentEval:claimTrial.autoComplete")}</FieldDescription>
        <Switch
          aria-label={t("agentEval:claimTrial.autoComplete")}
          checked={draft.autoComplete}
          onCheckedChange={(checked) => onChange({ autoComplete: checked })}
        />
      </div>
    </>
  );
}
