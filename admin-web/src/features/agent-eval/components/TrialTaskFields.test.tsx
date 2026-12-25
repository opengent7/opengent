import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vite-plus/test";

import {
  DEFAULT_TRIAL_TASK_DRAFT,
  isTrialTaskDirty,
  type TrialTaskDraft,
  TrialTaskFields,
  validateAndBuildTrialTask,
} from "~/features/agent-eval/components/TrialTaskFields";
import { i18n } from "~/i18n";

const t = i18n.getFixedT(null, ["agentEval", "common"] as const);

describe("validateAndBuildTrialTask", () => {
  it("validates prompt mode fields and builds trimmed payload", () => {
    const invalid = validateAndBuildTrialTask(
      { ...DEFAULT_TRIAL_TASK_DRAFT, taskPrompt: "   ", maxTurns: "30" },
      t,
    );
    expect(invalid.errors.taskPrompt).toBe(t("agentEval:validation.promptRequired"));
    expect(invalid.errors.maxTurns).toBe(t("agentEval:validation.maxTurnsRange"));

    const valid = validateAndBuildTrialTask(
      {
        ...DEFAULT_TRIAL_TASK_DRAFT,
        agentDriver: "gateway_prompt",
        maxTurns: "1",
        taskPrompt: "  fix bug  ",
        autoComplete: false,
      },
      t,
    );
    expect(valid.errors).toEqual({});
    expect(valid.payload).toEqual({
      auto_complete: false,
      agent_driver: "gateway_prompt",
      max_turns: 1,
      task_prompt: "fix bug",
    });
  });

  it("validates recipe mode commands and omits task fields for none mode", () => {
    const emptyRecipe = validateAndBuildTrialTask(
      { ...DEFAULT_TRIAL_TASK_DRAFT, taskMode: "recipe", taskRecipeCmd: "   " },
      t,
    );
    expect(emptyRecipe.errors.taskRecipeCmd).toBe(t("agentEval:validation.recipeCmdRequired"));

    const validRecipe = validateAndBuildTrialTask(
      { ...DEFAULT_TRIAL_TASK_DRAFT, taskMode: "recipe", taskRecipeCmd: 'sh -c "go test"' },
      t,
    );
    expect(validRecipe.errors).toEqual({});
    expect(validRecipe.payload).toEqual({
      auto_complete: true,
      task_recipe: { recipe_id: "eval-task-recipe", command: ["sh", "-c", "go test"] },
    });

    const noneMode = validateAndBuildTrialTask(
      { ...DEFAULT_TRIAL_TASK_DRAFT, taskMode: "none" },
      t,
    );
    expect(noneMode.errors).toEqual({});
    expect(noneMode.payload).toEqual({ auto_complete: true });
  });

  it("tracks dirty state against the default draft", () => {
    expect(isTrialTaskDirty(DEFAULT_TRIAL_TASK_DRAFT)).toBe(false);
    expect(isTrialTaskDirty({ ...DEFAULT_TRIAL_TASK_DRAFT, taskPrompt: "hi" })).toBe(true);
    expect(isTrialTaskDirty({ ...DEFAULT_TRIAL_TASK_DRAFT, autoComplete: false })).toBe(true);
  });
});

describe("TrialTaskFields", () => {
  it("switches maxTurns to 1 for gateway_prompt and back to 8 for coding_agent_loop", async () => {
    function Harness() {
      const [draft, setDraft] = useState<TrialTaskDraft>(DEFAULT_TRIAL_TASK_DRAFT);
      return (
        <TrialTaskFields
          idPrefix="trial"
          draft={draft}
          fieldErrors={{}}
          onChange={(patch) => setDraft((prev) => ({ ...prev, ...patch }))}
        />
      );
    }

    const user = userEvent.setup();
    render(<Harness />);

    const turns = screen.getByLabelText(t("agentEval:claimTrial.maxTurns"));
    expect(turns).toHaveValue(8);

    await user.click(screen.getByRole("combobox", { name: t("agentEval:claimTrial.agentDriver") }));
    await user.click(
      await screen.findByRole("option", { name: t("agentEval:drivers.gateway_prompt") }),
    );
    expect(turns).toHaveValue(1);

    await user.click(screen.getByRole("combobox", { name: t("agentEval:claimTrial.agentDriver") }));
    await user.click(
      await screen.findByRole("option", { name: t("agentEval:drivers.coding_agent_loop") }),
    );
    expect(turns).toHaveValue(8);
  });
});
