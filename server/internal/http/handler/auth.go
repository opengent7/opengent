package handler

import (
	"context"
	"net/http"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// RefreshCookieName 是 Web 端保存 Refresh Token 的 Cookie。__Host- 前缀要求 Secure、Path=/ 且不带 Domain，
// 子域名（实例域名）无法覆盖它（需求文档 §7.7）。
const RefreshCookieName = "__Host-og_refresh"

// Login 账号密码登录。
func (a *API) Login(ctx context.Context, req gen.LoginRequestObject) (gen.LoginResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	delivery := gen.LoginRequestRefreshTokenDeliveryCookie
	if b.RefreshTokenDelivery != nil {
		if !b.RefreshTokenDelivery.Valid() {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid refresh_token_delivery")
		}
		delivery = *b.RefreshTokenDelivery
	}
	device := ""
	if b.Device != nil {
		device = *b.Device
	}
	if len(b.Email) > 254 || len(b.Password) > 256 || len(device) > 128 {
		return nil, errs.New(errs.CodeInvalidArgument, "field too long")
	}
	tokens, err := a.Auth.Login(ctx, service.LoginInput{Email: string(b.Email), Password: b.Password, Device: device})
	if err != nil {
		return nil, err
	}
	body, cookie := a.tokenResponse(tokens, delivery == gen.LoginRequestRefreshTokenDeliveryCookie)
	return gen.Login200JSONResponse{Body: body, Headers: gen.Login200ResponseHeaders{SetCookie: cookie}}, nil
}

// RefreshToken 刷新令牌。请求体中的令牌优先于 Cookie，新令牌按原方式下发。
func (a *API) RefreshToken(ctx context.Context, req gen.RefreshTokenRequestObject) (gen.RefreshTokenResponseObject, error) {
	token, fromCookie := refreshTokenFrom(req.Body, req.Params.UnderscoreUnderscoreHostOgRefresh)
	if token == "" {
		return nil, errs.New(errs.CodeUnauthenticated, "refresh token is required")
	}
	tokens, err := a.Auth.Refresh(ctx, token)
	if err != nil {
		return nil, err
	}
	body, cookie := a.tokenResponse(tokens, fromCookie)
	return gen.RefreshToken200JSONResponse{Body: body, Headers: gen.RefreshToken200ResponseHeaders{SetCookie: cookie}}, nil
}

// Logout 登出并清除 Cookie。
func (a *API) Logout(ctx context.Context, req gen.LogoutRequestObject) (gen.LogoutResponseObject, error) {
	token, _ := refreshTokenFrom(req.Body, req.Params.UnderscoreUnderscoreHostOgRefresh)
	if token != "" {
		if err := a.Auth.Logout(ctx, token); err != nil {
			return nil, err
		}
	}
	expired := refreshCookie("", -1)
	return gen.Logout204Response{Headers: gen.Logout204ResponseHeaders{SetCookie: &expired}}, nil
}

func refreshTokenFrom(body *gen.RefreshRequest, cookie *string) (token string, fromCookie bool) {
	if body != nil && body.RefreshToken != nil && *body.RefreshToken != "" {
		return *body.RefreshToken, false
	}
	if cookie != nil && *cookie != "" {
		return *cookie, true
	}
	return "", false
}

// tokenResponse 构造令牌响应；useCookie 为 true 时 Refresh Token 只经 Cookie 下发，不出现在响应体中。
func (a *API) tokenResponse(t *service.Tokens, useCookie bool) (gen.TokenResponse, *string) {
	now := a.Clock.Now()
	body := gen.TokenResponse{
		AccessToken:        t.AccessToken,
		TokenType:          gen.TokenResponseTokenTypeBearer,
		ExpiresIn:          int(t.AccessExpiresAt.Sub(now).Seconds()),
		MustChangePassword: t.MustChangePassword,
	}
	if !useCookie {
		body.RefreshToken = &t.RefreshToken
		return body, nil
	}
	c := refreshCookie(t.RefreshToken, int(t.RefreshExpiresAt.Sub(now).Seconds()))
	return body, &c
}

// refreshCookie 返回 Set-Cookie 值。maxAge < 0 表示删除。
// SameSite=Strict：跨站请求不携带，刷新与登出接口因此不受 CSRF 影响。
func refreshCookie(value string, maxAge int) string {
	c := http.Cookie{
		Name: RefreshCookieName, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	}
	return c.String()
}

// CreateNativeAuthorization 为桌面端签发一次性授权码（浏览器中已登录的身份）。
func (a *API) CreateNativeAuthorization(ctx context.Context, req gen.CreateNativeAuthorizationRequestObject) (gen.CreateNativeAuthorizationResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	id, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	b := req.Body
	res, err := a.Auth.CreateNativeAuthorization(ctx, id, service.NativeAuthorizationInput{
		CodeChallenge: b.CodeChallenge, CodeChallengeMethod: string(b.CodeChallengeMethod), RedirectURI: b.RedirectUri, State: deref(b.State),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateNativeAuthorization201JSONResponse{RedirectUrl: res.RedirectURL, ExpiresAt: res.ExpiresAt}, nil
}

// ExchangeNativeAuthorization 用授权码与 code_verifier 换取令牌；Refresh Token 总是在响应体中返回。
func (a *API) ExchangeNativeAuthorization(ctx context.Context, req gen.ExchangeNativeAuthorizationRequestObject) (gen.ExchangeNativeAuthorizationResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	tokens, err := a.Auth.ExchangeNativeAuthorization(ctx, service.NativeTokenInput{
		Code: b.Code, CodeVerifier: b.CodeVerifier, RedirectURI: b.RedirectUri, Device: deref(b.Device),
	})
	if err != nil {
		return nil, err
	}
	body, _ := a.tokenResponse(tokens, false)
	return gen.ExchangeNativeAuthorization200JSONResponse(body), nil
}
