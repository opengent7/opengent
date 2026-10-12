package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// EgressService 是出站网络接口依赖的用例。
type EgressService interface {
	ListRules(ctx context.Context, projectID string) ([]sqlc.EgressRule, error)
	CreateRule(ctx context.Context, in service.EgressRuleInput) (sqlc.EgressRule, error)
	DeleteRule(ctx context.Context, ruleID string) error
	ListPresets(ctx context.Context) ([]service.EgressPresetView, error)
	SetPreset(ctx context.Context, key string, enabled bool) ([]service.EgressPresetView, error)
}

// ListEgressRules 返回出站规则。
func (a *API) ListEgressRules(ctx context.Context, req gen.ListEgressRulesRequestObject) (gen.ListEgressRulesResponseObject, error) {
	rows, err := a.Egress.ListRules(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	resp := gen.ListEgressRules200JSONResponse{Items: make([]gen.EgressRule, 0, len(rows))}
	for _, r := range rows {
		resp.Items = append(resp.Items, egressRuleDTO(r))
	}
	return resp, nil
}

// CreateEgressRule 新增出站规则。
func (a *API) CreateEgressRule(ctx context.Context, req gen.CreateEgressRuleRequestObject) (gen.CreateEgressRuleResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	rule := domain.EgressRule{Domain: deref(b.Domain), CIDR: deref(b.Cidr), Action: string(b.Action), ExpiresAt: b.ExpiresAt}
	if b.Ports != nil {
		rule.Ports = *b.Ports
	}
	r, err := a.Egress.CreateRule(ctx, service.EgressRuleInput{ProjectID: deref(b.ProjectId), Rule: rule, Description: deref(b.Description)})
	if err != nil {
		return nil, err
	}
	return gen.CreateEgressRule201JSONResponse(egressRuleDTO(r)), nil
}

// DeleteEgressRule 删除出站规则。
func (a *API) DeleteEgressRule(ctx context.Context, req gen.DeleteEgressRuleRequestObject) (gen.DeleteEgressRuleResponseObject, error) {
	if err := a.Egress.DeleteRule(ctx, req.Rule); err != nil {
		return nil, err
	}
	return gen.DeleteEgressRule204Response{}, nil
}

// ListEgressPresets 返回内置预设。
func (a *API) ListEgressPresets(ctx context.Context, _ gen.ListEgressPresetsRequestObject) (gen.ListEgressPresetsResponseObject, error) {
	views, err := a.Egress.ListPresets(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListEgressPresets200JSONResponse(egressPresetsDTO(views)), nil
}

// SetEgressPreset 启用或停用内置预设。
func (a *API) SetEgressPreset(ctx context.Context, req gen.SetEgressPresetRequestObject) (gen.SetEgressPresetResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	views, err := a.Egress.SetPreset(ctx, string(req.Preset), req.Body.Enabled)
	if err != nil {
		return nil, err
	}
	return gen.SetEgressPreset200JSONResponse(egressPresetsDTO(views)), nil
}

func egressRuleDTO(r sqlc.EgressRule) gen.EgressRule {
	rule := domain.EgressRule{Domain: r.Domain, CIDR: r.Cidr, Ports: r.Ports, Action: r.Action}
	out := gen.EgressRule{
		Id: r.ID, Domain: r.Domain, Cidr: r.Cidr, Ports: append([]int32{}, r.Ports...), Action: gen.EgressRuleAction(r.Action),
		Description: r.Description, Source: gen.EgressRuleSource(r.Source), Private: rule.Private(), CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt.Time.UTC(),
	}
	if r.ProjectID.Valid {
		out.ProjectId = &r.ProjectID.String
	}
	if r.ExpiresAt.Valid {
		at := r.ExpiresAt.Time.UTC()
		out.ExpiresAt = &at
	}
	return out
}

func egressPresetsDTO(views []service.EgressPresetView) gen.EgressPresetList {
	out := gen.EgressPresetList{}
	for _, v := range views {
		out.Items = append(out.Items, struct {
			Domains []string `json:"domains"`
			Enabled bool     `json:"enabled"`
			Key     string   `json:"key"`
		}{Domains: append([]string{}, v.Domains...), Enabled: v.Enabled, Key: v.Key})
	}
	return out
}
