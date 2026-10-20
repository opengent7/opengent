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

// GetTenantSSO 返回租户 OIDC 配置。
func (a *API) GetTenantSSO(ctx context.Context, _ gen.GetTenantSSORequestObject) (gen.GetTenantSSOResponseObject, error) {
	c, err := a.SSO.Get(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenantSSO200JSONResponse(ssoDTO(c)), nil
}

// PutTenantSSO 保存租户 OIDC 配置。
func (a *API) PutTenantSSO(ctx context.Context, req gen.PutTenantSSORequestObject) (gen.PutTenantSSOResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := service.SSOConfigInput{
		Issuer: deref(b.Issuer), ClientID: b.ClientId, OrgID: deref(b.OrgId), AgentID: deref(b.AgentId), ClientSecret: b.ClientSecret, GroupsClaim: deref(b.GroupsClaim),
		Enabled: b.Enabled, RoleMappings: make([]domain.RoleMapping, 0, len(b.RoleMappings)),
	}
	if b.DefaultRole != nil {
		in.DefaultRole = string(*b.DefaultRole)
	}
	if b.Protocol != nil {
		in.Protocol = string(*b.Protocol)
	}
	for _, m := range b.RoleMappings {
		in.RoleMappings = append(in.RoleMappings, domain.RoleMapping{Group: m.Group, Role: string(m.Role)})
	}
	c, err := a.SSO.Put(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.PutTenantSSO200JSONResponse(ssoDTO(c)), nil
}

// TestTenantSSO 测试租户 OIDC。
func (a *API) TestTenantSSO(ctx context.Context, _ gen.TestTenantSSORequestObject) (gen.TestTenantSSOResponseObject, error) {
	r, err := a.SSO.Test(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.TestTenantSSO200JSONResponse{Ok: r.OK}
	if r.AuthorizationEndpoint != "" {
		resp.AuthorizationEndpoint = &r.AuthorizationEndpoint
	}
	if r.Error != "" {
		resp.Error = &r.Error
	}
	return resp, nil
}

// OidcAuthorize 发起 SSO 登录：跳转到身份提供方，失败时跳转回登录页。User-Agent 原样交给 service 选择登录入口。
func (a *API) OidcAuthorize(ctx context.Context, req gen.OidcAuthorizeRequestObject) (gen.OidcAuthorizeResponseObject, error) {
	target, err := a.SSO.Authorize(ctx, req.TenantSlug, deref(req.Params.ReturnTo), clientinfo.From(ctx).UserAgent)
	if err != nil {
		target = a.ssoErrorURL(err)
	}
	return gen.OidcAuthorize302Response{Headers: gen.OidcAuthorize302ResponseHeaders{Location: target}}, nil
}

// OidcCallback 完成 SSO 登录：下发 Refresh Token Cookie 并跳转回客户端。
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

// ssoErrorURL 返回带失败原因的登录页地址；原因只取预定义的枚举值，不包含内部错误细节。
func (a *API) ssoErrorURL(err error) string {
	reason := "internal"
	var se *service.SSOError
	if errors.As(err, &se) {
		reason = se.Reason
	}
	return a.PublicURL + "/admin/login?" + url.Values{"sso_error": {reason}}.Encode()
}

func ssoDTO(c *service.SSOConfig) gen.SSOConfig {
	out := gen.SSOConfig{
		Protocol: gen.SSOProtocol(c.Protocol), Issuer: c.Issuer, ClientId: c.ClientID, ClientSecretLast4: c.ClientSecretLast4, GroupsClaim: c.GroupsClaim,
		DefaultRole: c.DefaultRole, Enabled: c.Enabled, CallbackUrl: c.CallbackURL, LoginUrl: c.LoginURL,
		RoleMappings: make([]gen.RoleMapping, 0, len(c.RoleMappings)),
	}
	for _, m := range c.RoleMappings {
		out.RoleMappings = append(out.RoleMappings, gen.RoleMapping{Group: m.Group, Role: gen.RoleMappingRole(m.Role)})
	}
	if c.OrgID != "" {
		out.OrgId = &c.OrgID
	}
	if c.AgentID != "" {
		out.AgentId = &c.AgentID
	}
	return out
}

// GetOIDCVerificationInfo 返回确认页面所需的租户信息，不消费令牌。
func (a *API) GetOIDCVerificationInfo(
	ctx context.Context,
	req gen.GetOIDCVerificationInfoRequestObject,
) (gen.GetOIDCVerificationInfoResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	info, err := a.SSO.OIDCVerificationInfo(ctx, req.Body.Token)
	if err != nil {
		return nil, err
	}
	return gen.GetOIDCVerificationInfo200JSONResponse{TenantName: info.TenantName}, nil
}

// VerifyOIDCEmail 确认独立邮件中的令牌后签发登录会话。
func (a *API) VerifyOIDCEmail(ctx context.Context, req gen.VerifyOIDCEmailRequestObject) (gen.VerifyOIDCEmailResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	result, err := a.SSO.VerifyEmail(ctx, req.Body.Token)
	if err != nil {
		return nil, err
	}
	tokenBody, cookie := a.tokenResponse(result.Tokens, true)
	body := gen.OIDCVerificationResponse{
		AccessToken: tokenBody.AccessToken, ExpiresIn: tokenBody.ExpiresIn,
		MustChangePassword: tokenBody.MustChangePassword, RefreshToken: tokenBody.RefreshToken,
		TokenType: gen.OIDCVerificationResponseTokenType(tokenBody.TokenType), ReturnTo: result.ReturnTo,
	}
	return gen.VerifyOIDCEmail200JSONResponse{
		Body: body, Headers: gen.VerifyOIDCEmail200ResponseHeaders{SetCookie: cookie},
	}, nil
}
