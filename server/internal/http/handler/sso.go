package handler

import (
	"context"
	"errors"
	"net/url"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/service"
)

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
	r, err := a.SSO.Test(ctx)
	if err != nil {
		return nil, err
	}
	return gen.TestTenantSSO200JSONResponse{Ok: r.OK, AuthorizationEndpoint: optStr(r.AuthorizationEndpoint), Error: optStr(r.Error)}, nil
}

func (a *API) OidcAuthorize(ctx context.Context, req gen.OidcAuthorizeRequestObject) (gen.OidcAuthorizeResponseObject, error) {
	target, err := a.SSO.Authorize(ctx, req.TenantSlug, deref(req.Params.ReturnTo), clientinfo.From(ctx).UserAgent)
	if err != nil {
		target = a.ssoErrorURL(err)
	}
	return gen.OidcAuthorize302Response{Headers: gen.OidcAuthorize302ResponseHeaders{Location: target}}, nil
}

func (a *API) OidcCallback(ctx context.Context, req gen.OidcCallbackRequestObject) (gen.OidcCallbackResponseObject, error) {
	p := req.Params
	code := deref(p.Code)
	if code == "" {
		code = deref(p.AuthCode) // 钉钉
	}
	res, err := a.SSO.Callback(ctx, req.TenantSlug, code, deref(p.State), deref(p.Error))
	if err != nil {
		return gen.OidcCallback302Response{Headers: gen.OidcCallback302ResponseHeaders{Location: a.ssoErrorURL(err)}}, nil
	}
	cookie := refreshCookie(res.Tokens.RefreshToken, int(res.Tokens.RefreshExpiresAt.Sub(a.Clock.Now()).Seconds()))
	return gen.OidcCallback302Response{Headers: gen.OidcCallback302ResponseHeaders{
		Location: a.PublicURL + res.ReturnTo, SetCookie: &cookie,
	}}, nil
}

// 仅传预定义错误枚举，不向跳转 URL 泄露内部错误细节。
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
	return gen.GetOIDCVerificationInfo200JSONResponse{TenantName: info.TenantName}, nil
}

func (a *API) VerifyOIDCEmail(ctx context.Context, req gen.VerifyOIDCEmailRequestObject) (gen.VerifyOIDCEmailResponseObject, error) {
	result, err := requireBody(req.Body, func(b *gen.OIDCVerificationTokenRequest) (*service.OIDCVerificationResult, error) {
		return a.SSO.VerifyEmail(ctx, b.Token)
	})
	if err != nil {
		return nil, err
	}
	tokenBody, cookie := a.tokenResponse(result.Tokens, true)
	return gen.VerifyOIDCEmail200JSONResponse{
		Body: gen.OIDCVerificationResponse{
			AccessToken: tokenBody.AccessToken, ExpiresIn: tokenBody.ExpiresIn,
			MustChangePassword: tokenBody.MustChangePassword, RefreshToken: tokenBody.RefreshToken,
			TokenType: gen.OIDCVerificationResponseTokenType(tokenBody.TokenType), ReturnTo: result.ReturnTo,
		},
		Headers: gen.VerifyOIDCEmail200ResponseHeaders{SetCookie: cookie},
	}, nil
}
