package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type PIITestClient interface {
	TestPIIMasking(ctx context.Context, req gateway.PIITestRequest) (gateway.PIITestResponse, error)
}

func (s *ModelRouteGroupService) WithPIITestClient(c PIITestClient) *ModelRouteGroupService {
	s.piiClient = c
	return s
}

type TestPIIMaskingResult struct {
	MaskedText       string
	ReplacementCount int32
	CategoriesHit    []string
}

// TestPIIMasking proxies a dry-run PII masking sample to the Gateway over mTLS so plaintext never runs on the control plane.
func (s *ModelRouteGroupService) TestPIIMasking(ctx context.Context, textSample string, cfgOverride *domain.PIIMaskingConfig) (TestPIIMaskingResult, error) {
	if textSample == "" {
		return TestPIIMaskingResult{}, invalidArgument("text", errors.New("text is required"))
	}
	if len(textSample) > domain.MaxPIITestTextBytes {
		return TestPIIMaskingResult{}, invalidArgument("text", fmt.Errorf("text must be at most %d bytes", domain.MaxPIITestTextBytes))
	}
	var normOverride *domain.PIIMaskingConfig
	if cfgOverride != nil {
		var err error
		normOverride, err = cfgOverride.NormalizeAndValidate()
		if err != nil {
			return TestPIIMaskingResult{}, invalidArgument("config", err)
		}
	}
	if s.piiClient == nil {
		return TestPIIMaskingResult{}, errs.New(errs.CodeUnavailable, "model gateway is unavailable for PII masking test")
	}

	var (
		effectiveCfg *domain.PIIMaskingConfig
		tenantID     string
	)
	if err := withGatewayAction(ctx, s.store, authz.RouteGroupManage, func(q *sqlc.Queries, tid, _ string) error {
		tenantID = tid
		if normOverride != nil {
			effectiveCfg = normOverride
			return nil
		}
		sec, err := loadSecurityPolicy(ctx, q, tid)
		if err != nil {
			return err
		}
		effectiveCfg = sec.ModelGatewayPIIConfig
		return nil
	}); err != nil {
		return TestPIIMaskingResult{}, err
	}

	resp, err := s.piiClient.TestPIIMasking(ctx, gateway.PIITestRequest{
		Text:   textSample,
		Config: effectiveCfg,
	})
	if err != nil {
		return TestPIIMaskingResult{}, errs.Wrap(errs.CodeUnavailable, "model gateway is unavailable for PII masking test", err)
	}

	// Audit metadata only (never log textSample or resp.MaskedText).
	if err := withGatewayAction(ctx, s.store, authz.RouteGroupManage, func(q *sqlc.Queries, _, _ string) error {
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "testModelGatewayPiiMasking",
			ResourceType: "tenant",
			ResourceID:   tenantID,
			Params: map[string]any{
				"text_bytes":        len(textSample),
				"replacement_count": resp.ReplacementCount,
				"categories_hit":    resp.CategoriesHit,
				"custom_config":     normOverride != nil,
			},
		})
	}); err != nil {
		return TestPIIMaskingResult{}, fmt.Errorf("audit pii masking test: %w", err)
	}

	cats := resp.CategoriesHit
	if cats == nil {
		cats = []string{}
	}
	return TestPIIMaskingResult{
		MaskedText:       resp.MaskedText,
		ReplacementCount: resp.ReplacementCount,
		CategoriesHit:    cats,
	}, nil
}
