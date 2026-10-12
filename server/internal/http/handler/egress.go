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

// EgressRequestService 是出站放行申请接口依赖的用例。
type EgressRequestService interface {
	CreateRequest(ctx context.Context, in service.EgressRequestInput) (sqlc.EgressRuleRequest, error)
	ListRequests(ctx context.Context, projectID, status string) ([]sqlc.EgressRuleRequest, error)
	Approve(ctx context.Context, requestID string, d service.EgressDecision) (sqlc.EgressRuleRequest, error)
	Reject(ctx context.Context, requestID, reason string) (sqlc.EgressRuleRequest, error)
}

// ListEgressRuleRequests 返回出站放行申请。
func (a *API) ListEgressRuleRequests(ctx context.Context, req gen.ListEgressRuleRequestsRequestObject) (gen.ListEgressRuleRequestsResponseObject, error) {
	rows, err := a.EgressRequests.ListRequests(ctx, deref(req.Params.ProjectId), string(deref(req.Params.Status)))
	if err != nil {
		return nil, err
	}
	resp := gen.ListEgressRuleRequests200JSONResponse{Items: make([]gen.EgressRuleRequest, 0, len(rows))}
	for _, r := range rows {
		resp.Items = append(resp.Items, egressRequestDTO(r))
	}
	return resp, nil
}

// CreateEgressRuleRequest 提交出站放行申请。
func (a *API) CreateEgressRuleRequest(ctx context.Context, req gen.CreateEgressRuleRequestRequestObject) (gen.CreateEgressRuleRequestResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	rule := domain.EgressRule{Domain: deref(b.Domain), CIDR: deref(b.Cidr), ExpiresAt: b.ExpiresAt}
	if b.Ports != nil {
		rule.Ports = *b.Ports
	}
	r, err := a.EgressRequests.CreateRequest(ctx, service.EgressRequestInput{ProjectID: b.ProjectId, Rule: rule, Reason: b.Reason})
	if err != nil {
		return nil, err
	}
	return gen.CreateEgressRuleRequest201JSONResponse(egressRequestDTO(r)), nil
}

// ApproveEgressRuleRequest 批准申请。
func (a *API) ApproveEgressRuleRequest(ctx context.Context, req gen.ApproveEgressRuleRequestRequestObject) (gen.ApproveEgressRuleRequestResponseObject, error) {
	var d service.EgressDecision
	if b := req.Body; b != nil {
		d.ToTenant = deref(b.ToTenant)
		if b.Domain != nil || b.Cidr != nil {
			rule := domain.EgressRule{Domain: deref(b.Domain), CIDR: deref(b.Cidr), ExpiresAt: b.ExpiresAt}
			if b.Ports != nil {
				rule.Ports = *b.Ports
			}
			d.Rule = &rule
		}
	}
	r, err := a.EgressRequests.Approve(ctx, req.EgressRequest, d)
	if err != nil {
		return nil, err
	}
	return gen.ApproveEgressRuleRequest200JSONResponse(egressRequestDTO(r)), nil
}

// RejectEgressRuleRequest 拒绝申请。
func (a *API) RejectEgressRuleRequest(ctx context.Context, req gen.RejectEgressRuleRequestRequestObject) (gen.RejectEgressRuleRequestResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	r, err := a.EgressRequests.Reject(ctx, req.EgressRequest, req.Body.Reason)
	if err != nil {
		return nil, err
	}
	return gen.RejectEgressRuleRequest200JSONResponse(egressRequestDTO(r)), nil
}

func egressRequestDTO(r sqlc.EgressRuleRequest) gen.EgressRuleRequest {
	rule := domain.EgressRule{Domain: r.Domain, CIDR: r.Cidr, Ports: r.Ports, Action: "allow"}
	out := gen.EgressRuleRequest{
		Id: r.ID, ProjectId: r.ProjectID, RequestedBy: r.RequestedBy, Domain: r.Domain, Cidr: r.Cidr,
		Ports: append([]int32{}, r.Ports...), Reason: r.Reason, Status: gen.EgressRuleRequestStatus(r.Status),
		Private: rule.Private(), DecisionReason: r.DecisionReason, CreatedAt: r.CreatedAt.Time.UTC(),
	}
	if r.ExpiresAt.Valid {
		at := r.ExpiresAt.Time.UTC()
		out.ExpiresAt = &at
	}
	if r.DecidedBy.Valid {
		out.DecidedBy = &r.DecidedBy.String
	}
	if r.DecidedAt.Valid {
		at := r.DecidedAt.Time.UTC()
		out.DecidedAt = &at
	}
	if r.RuleID.Valid {
		out.RuleId = &r.RuleID.String
	}
	return out
}

// EgressBlockService 是拦截记录接口依赖的用例。
type EgressBlockService interface {
	ListBlocks(ctx context.Context, f service.EgressBlockFilter, pageSize int, pageToken string) (*service.EgressBlockPage, error)
}

// ListEgressBlocks 返回出站拦截记录。
func (a *API) ListEgressBlocks(ctx context.Context, req gen.ListEgressBlocksRequestObject) (gen.ListEgressBlocksResponseObject, error) {
	p := req.Params
	page, err := a.EgressBlocks.ListBlocks(ctx, service.EgressBlockFilter{
		InstanceID: deref(p.InstanceId), Host: deref(p.Host), Since: deref(p.Since), Until: deref(p.Until),
	}, deref(p.PageSize), deref(p.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListEgressBlocks200JSONResponse{Items: make([]gen.EgressBlock, 0, len(page.Items))}
	for _, b := range page.Items {
		resp.Items = append(resp.Items, gen.EgressBlock{
			Id: b.ID, InstanceId: b.InstanceID, ProjectId: b.ProjectID, Host: b.Host, Addr: b.Addr, Port: int(b.Port),
			Reason: b.Reason, Count: int(b.Count), FirstSeenAt: b.FirstSeenAt.Time.UTC(), LastSeenAt: b.LastSeenAt.Time.UTC(),
		})
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}
