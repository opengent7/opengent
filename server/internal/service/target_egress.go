package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type EgressTranslator interface {
	TranslateForTarget(ctx context.Context, q *sqlc.Queries, tenantID, projectID, driver, entry string) (PlatformEgressTranslation, error)
}

func (s *TargetService) SetEgressTranslator(t EgressTranslator) { s.egress = t }

func (s *TargetService) egressModes(driver string) []string {
	d, _ := s.sandboxDriver(driver)
	if _, ok := sandbox.AsEgressApplier(d); ok && s.egress != nil {
		return []string{provider.EgressTunnel, provider.EgressPlatform}
	}
	return []string{provider.EgressTunnel}
}

func (s *TargetService) setSandboxEgressMode(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget, mode string, changed map[string]any) error {
	if t.Type != "sandbox" {
		return errs.New(errs.CodeInvalidArgument, "egress_mode is only for sandbox platform targets").
			WithDetails(map[string]any{"field": "egress_mode", "type": t.Type})
	}
	cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: t.TenantID, TargetID: t.ID})
	if err != nil {
		return err
	}
	if mode == domain.SandboxEgressModePlatform {
		tr, err := s.translate(ctx, q, t.TenantID, "", cfg)
		if err != nil {
			return err
		}
		if !tr.Supported {
			return errs.New(errs.CodeInvalidState, "the sandbox driver cannot apply platform egress policies").
				WithDetails(map[string]any{"reason": "egress_platform_unsupported", "driver": cfg.Driver})
		}
		if tr.Err != nil {
			return errs.New(errs.CodeInvalidState, "the tenant's egress rules cannot be translated for this platform").
				WithDetails(map[string]any{"reason": translationErrorReason(tr.Err)})
		}
		changed["egress_losses"] = lossCodes(tr.Losses)
	}
	_, err = q.SetTargetSandboxEgressMode(ctx, sqlc.SetTargetSandboxEgressModeParams{TenantID: t.TenantID, TargetID: t.ID, EgressMode: mode})
	return err
}

func (s *TargetService) translate(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, cfg sqlc.TargetSandboxConfig) (PlatformEgressTranslation, error) {
	if s.egress == nil {
		return PlatformEgressTranslation{}, nil
	}
	return s.egress.TranslateForTarget(ctx, q, tenantID, projectID, cfg.Driver, cfg.PlatformEntry)
}

func lossCodes(ls []domain.EgressLoss) []string {
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		out = append(out, l.Code)
	}
	return out
}

const (
	EgressTranslationTooLarge = "egress_policy_too_large"
	EgressTranslationRedLine  = "egress_red_line_unenforceable"
)

func translationErrorReason(err error) string {
	if errors.Is(err, domain.ErrEgressRedLineUnenforceable) {
		return EgressTranslationRedLine
	}
	return EgressTranslationTooLarge
}

type EgressTranslationView struct {
	EgressMode string
	Supported  bool
	Policy     provider.NativeEgress
	Losses     []domain.EgressLoss
	Error      string
	MaxRules   int
}

func (s *TargetService) EgressTranslation(ctx context.Context, targetID, projectID string) (*EgressTranslationView, error) {
	var out *EgressTranslationView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		cfg, err := sandboxTarget(ctx, q, sc.tenantID, targetID, false)
		if err != nil {
			return err
		}
		if projectID != "" {
			if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.tenantID, ID: projectID}); err != nil {
				return errs.NotFound("project")
			}
		}
		tr, err := s.translate(ctx, q, sc.tenantID, projectID, cfg)
		if err != nil {
			return fmt.Errorf("translate egress rules for %s: %w", targetID, err)
		}
		out = &EgressTranslationView{EgressMode: cfg.EgressMode, Supported: tr.Supported, Policy: tr.Policy, Losses: tr.Losses, MaxRules: tr.Spec.MaxRules}
		if tr.Err != nil {
			out.Error = translationErrorReason(tr.Err)
		}
		return nil
	})
	return out, err
}
