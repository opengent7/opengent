package eval

import (
	"fmt"
	"strings"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

const (
	EvalSeedCheckoutBinary   = "/opt/opengent/bin/og-eval-seed"
	EvalSeedCheckoutRecipeID = "eval-seed-checkout"

	EvalTaskRunBinary      = "/opt/opengent/bin/og-eval-run"
	EvalTaskPromptRecipeID = "eval-task-prompt"
	EvalTaskAgentRecipeID  = "eval-task-agent"

	SeedStatusPending = "pending"
	SeedStatusReady   = "ready"
	SeedStatusFailed  = "failed"
)

var allowedGitSeedSchemes = []string{"https://", "http://", "file://", "ssh://", "git://"}

func ValidateGitSeedRef(raw string) error {
	ref := strings.TrimSpace(raw)
	if ref == "" {
		return errs.New(errs.CodeInvalidArgument, "git_ref seed_ref is required")
	}
	if strings.HasPrefix(ref, "-") {
		return errs.New(errs.CodeInvalidArgument, "git_ref seed_ref must not start with '-'")
	}
	if strings.ContainsAny(ref, "\x00\r\n\t ") {
		return errs.New(errs.CodeInvalidArgument, "git_ref seed_ref must not contain whitespace or control characters")
	}
	low := strings.ToLower(ref)
	if strings.Contains(low, "ext::") {
		return errs.New(errs.CodeInvalidArgument, "git_ref seed_ref must not use git ext:: remote helpers")
	}
	for _, s := range allowedGitSeedSchemes {
		if strings.HasPrefix(low, s) {
			return nil
		}
	}
	return errs.New(errs.CodeInvalidArgument, "git_ref seed_ref must start with an allowed scheme (https://, http://, ssh://, git://, file://)")
}

func BuildGitSeedVerifyRequest(seedRef, seedDigest string) (oginit.VerifyRequest, error) {
	if err := ValidateGitSeedRef(seedRef); err != nil {
		return oginit.VerifyRequest{}, err
	}
	cmd := []string{EvalSeedCheckoutBinary, "--ref", strings.TrimSpace(seedRef)}
	if d := strings.TrimSpace(seedDigest); d != "" {
		if strings.HasPrefix(d, "-") || strings.ContainsAny(d, "\x00\r\n\t ") {
			return oginit.VerifyRequest{}, errs.New(errs.CodeInvalidArgument, "invalid seed_digest")
		}
		cmd = append(cmd, "--digest", d)
	}
	req := oginit.VerifyRequest{
		RecipeID:       EvalSeedCheckoutRecipeID,
		Command:        cmd,
		TimeoutSeconds: 180,
		EgressProfile:  oginit.EgressProfileDefault,
	}
	if err := oginit.ValidateVerifyRequest(req); err != nil {
		return oginit.VerifyRequest{}, fmt.Errorf("invalid eval seed verify request: %w", err)
	}
	return req, nil
}
