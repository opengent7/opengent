package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) GetSignupOptions(_ context.Context, _ gen.GetSignupOptionsRequestObject) (gen.GetSignupOptionsResponseObject, error) {
	return gen.GetSignupOptions200JSONResponse{Mode: gen.GetSignupOptions200JSONResponseBodyMode(a.Signups.Mode())}, nil
}

func (a *API) Signup(ctx context.Context, req gen.SignupRequestObject) (gen.SignupResponseObject, error) {
	if err := requireBodyErr(req.Body, func(b *gen.SignupRequest) error {
		return a.Signups.Request(ctx, service.SignupInput{
			Email: string(b.Email), Name: b.Name, Password: b.Password, TenantName: b.TenantName, TenantSlug: b.TenantSlug, Locale: enumStr(b.Locale),
		})
	}); err != nil {
		return nil, err
	}
	return gen.Signup202Response{}, nil
}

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

func (a *API) ListSignupRequests(ctx context.Context, req gen.ListSignupRequestsRequestObject) (gen.ListSignupRequestsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Signups.List(ctx, enumStr(req.Params.Status), size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListSignupRequests200JSONResponse{Items: mapSlice(page.Items, signupDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) ApproveSignupRequest(ctx context.Context, req gen.ApproveSignupRequestRequestObject) (gen.ApproveSignupRequestResponseObject, error) {
	r, err := a.Signups.Approve(ctx, req.SignupRequest)
	if err != nil {
		return nil, err
	}
	return gen.ApproveSignupRequest200JSONResponse(signupDTO(r)), nil
}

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

func (a *API) ListAvailablePlans(ctx context.Context, _ gen.ListAvailablePlansRequestObject) (gen.ListAvailablePlansResponseObject, error) {
	plans, err := a.Tenants.SelfServicePlans(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListAvailablePlans200JSONResponse{Items: mapSlice(plans, planDTO)}, nil
}

func (a *API) ChangeTenantPlan(ctx context.Context, req gen.ChangeTenantPlanRequestObject) (gen.ChangeTenantPlanResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.ChangeTenantPlanJSONRequestBody) (*service.TenantView, error) {
		return a.Tenants.ChangePlan(ctx, b.PlanId)
	})
	if err != nil {
		return nil, err
	}
	return gen.ChangeTenantPlan200JSONResponse(tenantDTO(v)), nil
}

func signupDTO(r service.SignupRequestView) gen.SignupRequestRecord {
	return gen.SignupRequestRecord{
		Id: r.ID, Email: r.Email, Name: r.Name, TenantName: r.TenantName, TenantSlug: r.TenantSlug,
		Status: gen.SignupRequestRecordStatus(r.Status), CreatedAt: r.CreatedAt,
		VerifiedAt: r.VerifiedAt, DecidedAt: r.DecidedAt, DecidedBy: optStr(r.DecidedBy), TenantId: optStr(r.TenantID),
		RejectReason: optStr(r.RejectReason),
	}
}
