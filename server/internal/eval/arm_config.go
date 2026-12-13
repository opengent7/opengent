package eval

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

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
// /opt/opengent/bin/og-eval-run inside the trial sandbox against the local Model Gateway proxy.
func BuildPromptTaskVerifyRequest(model, prompt string) (oginit.VerifyRequest, error) {
	m := strings.TrimSpace(model)
	if m == "" || strings.HasPrefix(m, "-") || strings.ContainsAny(m, "\x00\r\n\t ") {
		return oginit.VerifyRequest{}, errs.New(errs.CodeInvalidArgument, "valid arm model slug is required to drive a prompt task")
	}
	p := strings.TrimSpace(prompt)
	if p == "" {
		return oginit.VerifyRequest{}, errs.New(errs.CodeInvalidArgument, "task_prompt must not be empty")
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(p))
	if len(encoded) > 4096 {
		return oginit.VerifyRequest{}, errs.New(errs.CodeInvalidArgument, "task_prompt exceeds maximum length for declarative trial driving")
	}
	req := oginit.VerifyRequest{
		RecipeID:       EvalTaskPromptRecipeID,
		Command:        []string{EvalTaskRunBinary, "--model", m, "--prompt-b64", encoded},
		TimeoutSeconds: 180,
		EgressProfile:  oginit.EgressProfileDefault,
	}
	if err := oginit.ValidateVerifyRequest(req); err != nil {
		return oginit.VerifyRequest{}, fmt.Errorf("invalid eval task prompt request: %w", err)
	}
	return req, nil
}
