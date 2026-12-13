package eval

import (
	"testing"
)

func TestParseArmAgentVersionsAndSeedBuilders(t *testing.T) {
	// Explicit map wins.
	m, err := ParseArmAgentVersions(ArmSpec{
		AgentVersions: map[string]string{"claude-code": "2.1.300"},
	}, true)
	if err != nil || m["claude-code"] != "2.1.300" {
		t.Fatalf("explicit map: got %v err=%v", m, err)
	}

	// Single and comma-separated expressions parse cleanly.
	m, err = ParseArmAgentVersions(ArmSpec{AgentVersion: "claude-code=2.1.300, codex@0.162.1"}, true)
	if err != nil || m["claude-code"] != "2.1.300" || m["codex"] != "0.162.1" {
		t.Fatalf("expression parse: got %v err=%v", m, err)
	}

	// Strict mode rejects bare labels so callers never think a CLI version was pinned silently.
	if _, err := ParseArmAgentVersions(ArmSpec{AgentVersion: "v1"}, true); err == nil {
		t.Fatal("expected strict mode to reject bare agent_version label")
	}
	if m, err := ParseArmAgentVersions(ArmSpec{AgentVersion: "v1"}, false); err != nil || m != nil {
		t.Fatalf("non-strict mode should tolerate legacy bare labels: m=%v err=%v", m, err)
	}

	// Git seed validation and request builder.
	if _, err := BuildGitSeedVerifyRequest("ext::sh -c id", ""); err == nil {
		t.Fatal("expected ext:: seed ref to be rejected")
	}
	if _, err := BuildGitSeedVerifyRequest("-u/tmp/x", ""); err == nil {
		t.Fatal("expected leading '-' seed ref to be rejected")
	}
	req, err := BuildGitSeedVerifyRequest("https://example.com/org/repo.git@main", "sha256:abc")
	if err != nil || req.RecipeID != EvalSeedCheckoutRecipeID || req.Command[0] != EvalSeedCheckoutBinary {
		t.Fatalf("unexpected git seed verify request: %+v err=%v", req, err)
	}

	// Prompt task request builder (single-turn default & multi-turn coding agent drivers).
	preq, err := BuildPromptTaskVerifyRequest("eval-model", "fix the bug")
	if err != nil || preq.RecipeID != EvalTaskPromptRecipeID || preq.Command[0] != EvalTaskRunBinary || preq.TimeoutSeconds != 180 {
		t.Fatalf("unexpected prompt task verify request: %+v err=%v", preq, err)
	}

	for _, drv := range []string{AgentDriverCodingAgentLoop, AgentDriverClaudeCode, AgentDriverCodex, AgentDriverOpenCode, AgentDriverPi} {
		areq, aerr := BuildTaskRunVerifyRequest(TaskRunVerifyOptions{
			Model:  "eval-model",
			Driver: drv,
			Prompt: "implement feature",
		})
		if aerr != nil || areq.RecipeID != EvalTaskAgentRecipeID || areq.TimeoutSeconds != 600 {
			t.Fatalf("driver %s verify request: %+v err=%v", drv, areq, aerr)
		}
	}

	if _, err := ValidateTrialTaskSpec(TrialTaskSpec{AgentDriver: "unknown", TaskPrompt: "x"}); err == nil {
		t.Fatal("expected unknown agent_driver to be rejected")
	}
	if _, err := ValidateTrialTaskSpec(TrialTaskSpec{AgentDriver: AgentDriverCodingAgentLoop}); err == nil {
		t.Fatal("expected agent_driver without task_prompt to be rejected")
	}
	if _, err := ValidateTrialTaskSpec(TrialTaskSpec{MaxTurns: MaxAgentMaxTurns + 1, TaskPrompt: "x"}); err == nil {
		t.Fatal("expected max_turns > MaxAgentMaxTurns to be rejected")
	}
}
