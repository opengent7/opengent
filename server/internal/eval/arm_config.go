package eval

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// NormalizeAgentDriver validates and canonicalizes an optional AgentEval task driver name.
func NormalizeAgentDriver(raw string) (string, error) {
	d := strings.TrimSpace(raw)
	if d == "" {
		return "", nil
	}
	switch d {
	case AgentDriverGatewayPrompt,
		AgentDriverCodingAgentLoop,
		AgentDriverClaudeCode,
		AgentDriverCodex,
		AgentDriverOpenCode,
		AgentDriverPi:
		return d, nil
	default:
		return "", errs.New(errs.CodeInvalidArgument, fmt.Sprintf("unsupported agent_driver %q", d)).
			WithDetails(map[string]any{"field": "agent_driver"})
	}
}

// ValidateTrialTaskSpec validates and normalizes a declarative TrialTaskSpec before persistence
// or execution. Rejects ambiguous combinations (both task_recipe and task_prompt), oversized
// prompts, unsupported drivers, or out-of-bounds max_turns.
func ValidateTrialTaskSpec(in TrialTaskSpec) (TrialTaskSpec, error) {
	driver, err := NormalizeAgentDriver(in.AgentDriver)
	if err != nil {
		return TrialTaskSpec{}, err
	}
	prompt := strings.TrimSpace(in.TaskPrompt)
	hasRecipe := in.TaskRecipe != nil && len(in.TaskRecipe.Command) > 0
	if hasRecipe && prompt != "" {
		return TrialTaskSpec{}, errs.New(errs.CodeInvalidArgument, "specify either task_recipe or task_prompt, not both")
	}
	if driver != "" && prompt == "" {
		return TrialTaskSpec{}, errs.New(errs.CodeInvalidArgument, "task_prompt is required when agent_driver is specified").
			WithDetails(map[string]any{"field": "task_prompt"})
	}
	if in.MaxTurns < 0 || in.MaxTurns > MaxAgentMaxTurns {
		return TrialTaskSpec{}, errs.New(errs.CodeInvalidArgument, fmt.Sprintf("max_turns must be between 1 and %d", MaxAgentMaxTurns)).
			WithDetails(map[string]any{"field": "max_turns"})
	}
	if in.MaxTurns > 0 && prompt == "" {
		return TrialTaskSpec{}, errs.New(errs.CodeInvalidArgument, "task_prompt is required when max_turns is specified").
			WithDetails(map[string]any{"field": "max_turns"})
	}
	out := TrialTaskSpec{
		AgentDriver:  driver,
		MaxTurns:     in.MaxTurns,
		TaskPrompt:   prompt,
		AutoComplete: in.AutoComplete,
		RequestedBy:  strings.TrimSpace(in.RequestedBy),
	}
	if prompt != "" {
		if encoded := base64.StdEncoding.EncodeToString([]byte(prompt)); len(encoded) > 4096 {
			return TrialTaskSpec{}, errs.New(errs.CodeInvalidArgument, "task_prompt exceeds maximum length for declarative trial driving").
				WithDetails(map[string]any{"field": "task_prompt"})
		}
		if out.AgentDriver == "" {
			out.AgentDriver = AgentDriverGatewayPrompt
		}
		if out.MaxTurns == 0 {
			if out.AgentDriver == AgentDriverGatewayPrompt {
				out.MaxTurns = 1
			} else {
				out.MaxTurns = DefaultAgentMaxTurns
			}
		}
	}
	if hasRecipe {
		req := *in.TaskRecipe
		if !strings.HasPrefix(req.RecipeID, "eval-") {
			if req.RecipeID == "" {
				req.RecipeID = "eval-task-recipe"
			} else {
				req.RecipeID = "eval-task-" + req.RecipeID
			}
		}
		if err := oginit.ValidateVerifyRequest(req); err != nil {
			return TrialTaskSpec{}, errs.Wrap(errs.CodeInvalidArgument, err.Error(), err)
		}
		out.TaskRecipe = &req
	}
	return out, nil
}

// TaskRunVerifyOptions specifies parameters for building an /opt/opengent/bin/og-eval-run recipe.
type TaskRunVerifyOptions struct {
	Model    string
	Driver   string
	MaxTurns int
	Prompt   string
}

// BuildTaskRunVerifyRequest constructs a bounded, shell-free OpRunVerify request that invokes
// /opt/opengent/bin/og-eval-run inside the trial sandbox in either single-turn gateway_prompt
// mode or multi-turn Coding Agent mode (coding_agent_loop / claude-code / codex / opencode / pi).
func BuildTaskRunVerifyRequest(opts TaskRunVerifyOptions) (oginit.VerifyRequest, error) {
	m := strings.TrimSpace(opts.Model)
	if m == "" || strings.HasPrefix(m, "-") || strings.ContainsAny(m, "\x00\r\n\t ") {
		return oginit.VerifyRequest{}, errs.New(errs.CodeInvalidArgument, "valid arm model slug is required to drive a prompt or coding agent task")
	}
	spec, err := ValidateTrialTaskSpec(TrialTaskSpec{
		AgentDriver: opts.Driver,
		MaxTurns:    opts.MaxTurns,
		TaskPrompt:  opts.Prompt,
	})
	if err != nil {
		return oginit.VerifyRequest{}, err
	}
	if spec.TaskPrompt == "" {
		return oginit.VerifyRequest{}, errs.New(errs.CodeInvalidArgument, "task_prompt must not be empty")
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(spec.TaskPrompt))
	recipeID := EvalTaskPromptRecipeID
	timeoutSec := 180
	if spec.AgentDriver != AgentDriverGatewayPrompt {
		recipeID = EvalTaskAgentRecipeID
		timeoutSec = 600
	}
	cmd := []string{
		EvalTaskRunBinary,
		"--driver", spec.AgentDriver,
		"--model", m,
		"--max-turns", strconv.Itoa(spec.MaxTurns),
		"--prompt-b64", encoded,
	}
	req := oginit.VerifyRequest{
		RecipeID:       recipeID,
		Command:        cmd,
		TimeoutSeconds: timeoutSec,
		EgressProfile:  oginit.EgressProfileDefault,
	}
	if err := oginit.ValidateVerifyRequest(req); err != nil {
		return oginit.VerifyRequest{}, fmt.Errorf("invalid eval task run request: %w", err)
	}
	return req, nil
}

// ParseArmAgentVersions extracts the structured builtin agent version pin map for an Arm.
// Accepts either explicit arm.AgentVersions or arm.AgentVersion formatted as
// "<agent_key>=<version>" / "<agent_key>@<version>" (comma-separated for multiple agents).
// When strict is true (provisioning a real trial sandbox), a non-empty bare label without
// key=version is rejected so callers never mistakenly assume a CLI version was pinned.
func ParseArmAgentVersions(arm ArmSpec, strict bool) (map[string]string, error) {
	if len(arm.AgentVersions) > 0 {
		out := make(map[string]string, len(arm.AgentVersions))
		for k, v := range arm.AgentVersions {
			key := strings.TrimSpace(k)
			ver := strings.TrimSpace(v)
			if key == "" || ver == "" {
				return nil, errs.New(errs.CodeInvalidArgument, "arm agent_versions entries must specify non-empty agent key and version").
					WithDetails(map[string]any{"field": "agent_versions"})
			}
			out[key] = ver
		}
		return out, nil
	}
	raw := strings.TrimSpace(arm.AgentVersion)
	if raw == "" {
		return nil, nil
	}
	if !strings.ContainsAny(raw, "=@") {
		if strict {
			return nil, errs.New(errs.CodeInvalidArgument, "arm agent_version must use '<agent_key>=<version>' (or pass agent_versions map) when provisioning trial sandboxes").
				WithDetails(map[string]any{"field": "agent_version"})
		}
		return nil, nil
	}
	out := make(map[string]string)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		sep := strings.IndexAny(part, "=@")
		if sep <= 0 || sep == len(part)-1 {
			return nil, errs.New(errs.CodeInvalidArgument, fmt.Sprintf("invalid arm agent_version segment %q (expected '<agent_key>=<version>')", part)).
				WithDetails(map[string]any{"field": "agent_version"})
		}
		key := strings.TrimSpace(part[:sep])
		ver := strings.TrimSpace(part[sep+1:])
		if key == "" || ver == "" {
			return nil, errs.New(errs.CodeInvalidArgument, fmt.Sprintf("invalid arm agent_version segment %q", part)).
				WithDetails(map[string]any{"field": "agent_version"})
		}
		out[key] = ver
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// BuildPromptTaskVerifyRequest constructs a bounded, shell-free OpRunVerify request that invokes
// /opt/opengent/bin/og-eval-run inside the trial sandbox in single-turn gateway_prompt mode.
func BuildPromptTaskVerifyRequest(model, prompt string) (oginit.VerifyRequest, error) {
	return BuildTaskRunVerifyRequest(TaskRunVerifyOptions{
		Model:    model,
		Driver:   AgentDriverGatewayPrompt,
		MaxTurns: 1,
		Prompt:   prompt,
	})
}
