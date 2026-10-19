package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SignupService 是租户自助注册接口依赖的用例（*service.SignupService 满足该接口）。
type SignupService interface {
	Mode() string
	Request(ctx context.Context, in service.SignupInput) error
	Verify(ctx context.Context, token string) (*service.SignupResult, error)
	List(ctx context.Context, status string, pageSize int, pageToken string) (*service.SignupPage, error)
	Approve(ctx context.Context, requestID string) (sqlc.SignupRequest, error)
	Reject(ctx context.Context, requestID, reason string) (sqlc.SignupRequest, error)
}

// GetSignupOptions 返回自助注册方式（公开）。
func (a *API) GetSignupOptions(_ context.Context, _ gen.GetSignupOptionsRequestObject) (gen.GetSignupOptionsResponseObject, error) {
	return gen.GetSignupOptions200JSONResponse{Mode: gen.GetSignupOptions200JSONResponseBodyMode(a.Signups.Mode())}, nil
}

// Signup 提交注册申请（公开）。
func (a *API) Signup(ctx context.Context, req gen.SignupRequestObject) (gen.SignupResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := service.SignupInput{
		Email: string(b.Email), Name: b.Name, Password: b.Password, TenantName: b.TenantName, TenantSlug: b.TenantSlug,
	}
	if b.Locale != nil {
		in.Locale = string(*b.Locale)
	}
	if err := a.Signups.Request(ctx, in); err != nil {
		return nil, err
	}
	return gen.Signup202Response{}, nil
}

// VerifySignup 兑换注册验证令牌（公开）。approved 时与登录相同：默认以 Cookie 下发 Refresh Token。
func (a *API) VerifySignup(ctx context.Context, req gen.VerifySignupRequestObject) (gen.VerifySignupResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	useCookie := true
	if d := req.Body.RefreshTokenDelivery; d != nil {
		if !d.Valid() {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid refresh_token_delivery")
		}
		useCookie = *d == gen.VerifySignupJSONBodyRefreshTokenDeliveryCookie
	}
	res, err := a.Signups.Verify(ctx, req.Body.Token)
	if err != nil {
		return nil, err
	}
	out := gen.VerifySignup200JSONResponse{Body: gen.SignupResult{Status: gen.SignupResultStatus(res.Status), TenantSlug: res.TenantSlug}}
	if res.Tokens != nil {
		body, cookie := a.tokenResponse(res.Tokens, useCookie)
		out.Body.AccessToken, out.Body.RefreshToken, out.Body.ExpiresIn = &body.AccessToken, body.RefreshToken, &body.ExpiresIn
		out.Headers.SetCookie = cookie
	}
	return out, nil
}

// ListSignupRequests 返回注册申请（超级管理员）。
func (a *API) ListSignupRequests(ctx context.Context, req gen.ListSignupRequestsRequestObject) (gen.ListSignupRequestsResponseObject, error) {
	page, err := a.Signups.List(ctx, string(deref(req.Params.Status)), deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListSignupRequests200JSONResponse{Items: make([]gen.SignupRequestRecord, 0, len(page.Items))}
	for _, r := range page.Items {
		out.Items = append(out.Items, signupDTO(r))
	}
	if page.NextPageToken != "" {
		out.NextPageToken = &page.NextPageToken
	}
	return out, nil
}

// ApproveSignupRequest 批准注册申请（超级管理员）。
func (a *API) ApproveSignupRequest(ctx context.Context, req gen.ApproveSignupRequestRequestObject) (gen.ApproveSignupRequestResponseObject, error) {
	r, err := a.Signups.Approve(ctx, req.SignupRequest)
	if err != nil {
		return nil, err
	}
	return gen.ApproveSignupRequest200JSONResponse(signupDTO(r)), nil
}

// RejectSignupRequest 拒绝注册申请（超级管理员）。
func (a *API) RejectSignupRequest(ctx context.Context, req gen.RejectSignupRequestRequestObject) (gen.RejectSignupRequestResponseObject, error) {
	reason := ""
	if req.Body != nil {
		reason = deref(req.Body.Reason)
	}
	r, err := a.Signups.Reject(ctx, req.SignupRequest, reason)
	if err != nil {
		return nil, err
	}
	return gen.RejectSignupRequest200JSONResponse(signupDTO(r)), nil
}

// ListAvailablePlans 返回可自选的套餐（租户管理员）。
func (a *API) ListAvailablePlans(ctx context.Context, _ gen.ListAvailablePlansRequestObject) (gen.ListAvailablePlansResponseObject, error) {
	plans, err := a.Tenants.SelfServicePlans(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.ListAvailablePlans200JSONResponse{Items: make([]gen.Plan, 0, len(plans))}
	for _, p := range plans {
		item, err := planDTO(p)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// ChangeTenantPlan 切换到自助套餐（租户管理员）。
func (a *API) ChangeTenantPlan(ctx context.Context, req gen.ChangeTenantPlanRequestObject) (gen.ChangeTenantPlanResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Tenants.ChangePlan(ctx, req.Body.PlanId)
	if err != nil {
		return nil, err
	}
	return gen.ChangeTenantPlan200JSONResponse(tenantDTO(v)), nil
}

func signupDTO(r sqlc.SignupRequest) gen.SignupRequestRecord {
	out := gen.SignupRequestRecord{
		Id: r.ID, Email: r.Email, Name: r.Name, TenantName: r.TenantName, TenantSlug: r.TenantSlug,
		Status: gen.SignupRequestRecordStatus(r.Status), CreatedAt: r.CreatedAt.Time,
		VerifiedAt: timePtr(r.VerifiedAt), DecidedAt: timePtr(r.DecidedAt), DecidedBy: textPtr(r.DecidedBy), TenantId: textPtr(r.TenantID),
	}
	if r.RejectReason != "" {
		out.RejectReason = &r.RejectReason
	}
	return out
}
