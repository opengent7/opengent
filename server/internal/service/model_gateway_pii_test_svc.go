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

func (s *ModelRouteGroupService) TestPIIMasking(ctx context.Context, textSample string, cfgOverride *domain.PIIMaskingConfig) (TestPIIMaskingResult, error) {
	var (
		effectiveCfg *domain.PIIMaskingConfig
		tenantID     string
	)
	if err := withGatewayAction(ctx, s.store, authz.RouteGroupManage, func(q *sqlc.Queries, tid, _ string) error {
		tenantID = tid
		if textSample == "" {
			return invalidArgument("text", errors.New("text is required"))
		}
		if len(textSample) > domain.MaxPIITestTextBytes {
			return invalidArgument("text", fmt.Errorf("text must be at most %d bytes", domain.MaxPIITestTextBytes))
		}
		if cfgOverride != nil {
			normOverride, err := cfgOverride.NormalizeAndValidate()
			if err != nil {
				return invalidArgument("config", err)
			}
			effectiveCfg = normOverride
		}
		if s.piiClient == nil {
			return errs.New(errs.CodeUnavailable, "model gateway is unavailable for PII masking test")
		}
		if effectiveCfg != nil {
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
				"custom_config":     cfgOverride != nil,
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
