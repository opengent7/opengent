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

	// Prompt task request builder.
	preq, err := BuildPromptTaskVerifyRequest("eval-model", "fix the bug")
	if err != nil || preq.RecipeID != EvalTaskPromptRecipeID || preq.Command[0] != EvalTaskRunBinary {
		t.Fatalf("unexpected prompt task verify request: %+v err=%v", preq, err)
	}
}
