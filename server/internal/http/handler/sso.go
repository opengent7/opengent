package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ssoTokenResponse(result *service.OIDCVerificationResult) ssoTokenJSONResponse {
	tokenBody, cookie := a.tokenResponse(result.Tokens, true)
	return ssoTokenJSONResponse{
		body: gen.OIDCVerificationResponse{
			AccessToken: tokenBody.AccessToken, ExpiresIn: tokenBody.ExpiresIn,
			MustChangePassword: tokenBody.MustChangePassword, RefreshToken: tokenBody.RefreshToken,
			TokenType: gen.OIDCVerificationResponseTokenType(tokenBody.TokenType), ReturnTo: result.ReturnTo,
		},
		refreshCookie: cookie,
	}
}

type ssoTokenJSONResponse struct {
	body          gen.OIDCVerificationResponse
	refreshCookie *string
}

func (r ssoTokenJSONResponse) write(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	if r.refreshCookie != nil {
		w.Header().Add("Set-Cookie", *r.refreshCookie)
	}
	w.Header().Add("Set-Cookie", ssoBindingCookie("", -1))
	w.WriteHeader(http.StatusOK)
	return json.NewEncoder(w).Encode(r.body) //nolint:gosec // G117: intentional OAuth/SSO access_token JSON response
}

func (r ssoTokenJSONResponse) VisitCompleteOIDCLoginResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r ssoTokenJSONResponse) VisitVerifyOIDCEmailResponse(w http.ResponseWriter) error {
	return r.write(w)
}

const SSOBindingCookieName = "__Host-og_sso"

func ssoBindingCookie(value string, maxAge int) string {
	c := http.Cookie{
		Name: SSOBindingCookieName, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	}
	return c.String()
}

func (a *API) GetTenantSSO(ctx context.Context, _ gen.GetTenantSSORequestObject) (gen.GetTenantSSOResponseObject, error) {
	c, err := a.SSO.Get(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenantSSO200JSONResponse(ssoDTO(c)), nil
}

func (a *API) PutTenantSSO(ctx context.Context, req gen.PutTenantSSORequestObject) (gen.PutTenantSSOResponseObject, error) {
	c, err := requireBody(req.Body, func(b *gen.SSOConfigInput) (*service.SSOConfig, error) {
		return a.SSO.Put(ctx, service.SSOConfigInput{
			Issuer: deref(b.Issuer), ClientID: b.ClientId, OrgID: deref(b.OrgId), AgentID: deref(b.AgentId), ClientSecret: b.ClientSecret,
			GroupsClaim: deref(b.GroupsClaim), Enabled: b.Enabled, DefaultRole: enumStr(b.DefaultRole), Protocol: enumStr(b.Protocol),
			RoleMappings: mapSlice(b.RoleMappings, func(m gen.RoleMapping) domain.RoleMapping {
				return domain.RoleMapping{Group: m.Group, Role: string(m.Role)}
			}),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.PutTenantSSO200JSONResponse(ssoDTO(c)), nil
}

func (a *API) TestTenantSSO(ctx context.Context, _ gen.TestTenantSSORequestObject) (gen.TestTenantSSOResponseObject, error) {
	r, err := a.SSO.Test(requestContext(ctx))
	if err != nil {
		return nil, err
	}
	return gen.TestTenantSSO200JSONResponse{Ok: r.OK, AuthorizationEndpoint: optStr(r.AuthorizationEndpoint), Error: optStr(r.Error)}, nil
}

func (a *API) TestTenantSSODraft(ctx context.Context, req gen.TestTenantSSODraftRequestObject) (gen.TestTenantSSODraftResponseObject, error) {
	r, err := requireBody(req.Body, func(b *gen.TestTenantSSODraftJSONRequestBody) (*service.SSOTestResult, error) {
		return a.SSO.TestDraft(requestContext(ctx), service.SSOTestDraftInput{
			Protocol: enumStr(b.Protocol), Issuer: deref(b.Issuer), ClientID: deref(b.ClientId),
			OrgID: deref(b.OrgId), AgentID: deref(b.AgentId), ClientSecret: b.ClientSecret,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.TestTenantSSODraft200JSONResponse{Ok: r.OK, AuthorizationEndpoint: optStr(r.AuthorizationEndpoint), Error: optStr(r.Error)}, nil
}

func (a *API) OidcAuthorize(ctx context.Context, req gen.OidcAuthorizeRequestObject) (gen.OidcAuthorizeResponseObject, error) {
	res, err := a.SSO.Authorize(
		requestContext(ctx), req.TenantSlug, deref(req.Params.ReturnTo), deref(req.Params.InitiatorNonce), clientinfo.From(ctx).UserAgent,
	)
	if err != nil {
		return gen.OidcAuthorize302Response{Headers: gen.OidcAuthorize302ResponseHeaders{Location: a.ssoErrorURL(err)}}, nil
	}
	headers := gen.OidcAuthorize302ResponseHeaders{Location: res.Location}
	if res.BindingCookie != "" {
		c := ssoBindingCookie(res.BindingCookie, res.BindingMaxAge)
		headers.SetCookie = &c
	}
	return gen.OidcAuthorize302Response{Headers: headers}, nil
}

func (a *API) OidcCallback(ctx context.Context, req gen.OidcCallbackRequestObject) (gen.OidcCallbackResponseObject, error) {
	p := req.Params
	code := deref(p.Code)
	if code == "" {
		code = deref(p.AuthCode)
	}
	res, err := a.SSO.Callback(requestContext(ctx), req.TenantSlug, code, deref(p.State), deref(p.Error), deref(p.UnderscoreUnderscoreHostOgSso))
	if err != nil {
		if errs.From(err).Code == errs.CodeRateLimited {
			return nil, err
		}
		return gen.OidcCallback302Response{Headers: gen.OidcCallback302ResponseHeaders{Location: a.ssoErrorURL(err)}}, nil
	}
	if res.FlowVersion == 2 {
		frag := "code=" + url.QueryEscape(res.CompletionCode)
		if res.InitiatorNonce != "" {
			frag += "&nonce=" + url.QueryEscape(res.InitiatorNonce)
		}
		noRef := "no-referrer"
		noStore := "no-store"
		return gen.OidcCallback302Response{Headers: gen.OidcCallback302ResponseHeaders{
			Location:       a.PublicURL + "/admin/sso/complete#" + frag,
			ReferrerPolicy: &noRef,
			CacheControl:   &noStore,
		}}, nil
	}
	cookie := refreshCookie(res.Tokens.RefreshToken, int(res.Tokens.RefreshExpiresAt.Sub(a.Clock.Now()).Seconds()))
	return gen.OidcCallback302Response{Headers: gen.OidcCallback302ResponseHeaders{
		Location: a.PublicURL + res.ReturnTo, SetCookie: &cookie,
	}}, nil
}

func (a *API) CompleteOIDCLogin(ctx context.Context, req gen.CompleteOIDCLoginRequestObject) (gen.CompleteOIDCLoginResponseObject, error) {
	result, err := requireBody(req.Body, func(b *gen.OIDCCompleteRequest) (*service.OIDCVerificationResult, error) {
		return a.SSO.CompleteLogin(ctx, b.Code, deref(req.Params.UnderscoreUnderscoreHostOgSso))
	})
	if err != nil {
		return nil, err
	}
	return a.ssoTokenResponse(result), nil
}

func (a *API) ssoErrorURL(err error) string {
	reason := "internal"
	var se *service.SSOError
	if errors.As(err, &se) {
		reason = se.Reason
	}
	return a.PublicURL + "/admin/login?" + url.Values{"sso_error": {reason}}.Encode()
}

func ssoDTO(c *service.SSOConfig) gen.SSOConfig {
	return gen.SSOConfig{
		Protocol: gen.SSOProtocol(c.Protocol), Issuer: c.Issuer, ClientId: c.ClientID, ClientSecretLast4: c.ClientSecretLast4, GroupsClaim: c.GroupsClaim,
		DefaultRole: c.DefaultRole, Enabled: c.Enabled, CallbackUrl: c.CallbackURL, LoginUrl: c.LoginURL,
		OrgId: optStr(c.OrgID), AgentId: optStr(c.AgentID),
		RoleMappings: mapSlice(c.RoleMappings, func(m domain.RoleMapping) gen.RoleMapping {
			return gen.RoleMapping{Group: m.Group, Role: gen.RoleMappingRole(m.Role)}
		}),
	}
}

func (a *API) GetOIDCVerificationInfo(ctx context.Context, req gen.GetOIDCVerificationInfoRequestObject) (gen.GetOIDCVerificationInfoResponseObject, error) {
	info, err := requireBody(req.Body, func(b *gen.OIDCVerificationTokenRequest) (*service.OIDCVerificationInfo, error) {
		return a.SSO.OIDCVerificationInfo(ctx, b.Token)
	})
	if err != nil {
		return nil, err
	}
	return gen.GetOIDCVerificationInfo200JSONResponse{
		TenantName:     info.TenantName,
		InitiatorNonce: optStr(info.InitiatorNonce),
	}, nil
}

func (a *API) VerifyOIDCEmail(ctx context.Context, req gen.VerifyOIDCEmailRequestObject) (gen.VerifyOIDCEmailResponseObject, error) {
	result, err := requireBody(req.Body, func(b *gen.OIDCVerificationTokenRequest) (*service.OIDCVerificationResult, error) {
		return a.SSO.VerifyEmail(ctx, b.Token, clientinfo.SSOBindingCookie(ctx))
	})
	if err != nil {
		return nil, err
	}
	return a.ssoTokenResponse(result), nil
}
