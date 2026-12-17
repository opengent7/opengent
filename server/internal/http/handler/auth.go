package handler

import (
	"context"
	"net/http"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// __Host- 前缀强制 Secure、Path=/ 且无 Domain，防止实例子域名覆盖 Refresh Token Cookie。
const RefreshCookieName = "__Host-og_refresh"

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
	device := deref(b.Device)
	// 与 domain.ValidateNewPassword 对齐按 Unicode 字符数计数（AUTH-02），同时限制 UTF-8 字节上限防大载荷消耗 Argon2。
	if len(b.Email) > 254 || utf8.RuneCountInString(b.Password) > domain.MaxPasswordLength || len(b.Password) > domain.MaxPasswordLength*utf8.UTFMax || len(device) > 128 {
		return nil, errs.New(errs.CodeInvalidArgument, "field too long")
	}
	tokens, err := a.Auth.Login(ctx, service.LoginInput{Email: string(b.Email), Password: b.Password, Device: device})
	if err != nil {
		return nil, err
	}
	body, cookie := a.tokenResponse(tokens, delivery == gen.LoginRequestRefreshTokenDeliveryCookie)
	return gen.Login200JSONResponse{Body: body, Headers: gen.Login200ResponseHeaders{SetCookie: cookie}}, nil
}

func (a *API) RefreshToken(ctx context.Context, req gen.RefreshTokenRequestObject) (gen.RefreshTokenResponseObject, error) {
	token, fromCookie := refreshTokenFrom(req.Body, req.Params.UnderscoreUnderscoreHostOgRefresh)
	expectedSID := expectedSIDFrom(req.Body)
	if len(expectedSID) > 128 {
		return nil, errs.New(errs.CodeInvalidArgument, "expected_sid too long")
	}
	tokens, err := a.Auth.Refresh(ctx, token, expectedSID)
	if err != nil {
		return nil, err
	}
	body, cookie := a.tokenResponse(tokens, fromCookie)
	return gen.RefreshToken200JSONResponse{Body: body, Headers: gen.RefreshToken200ResponseHeaders{SetCookie: cookie}}, nil
}

func (a *API) Logout(ctx context.Context, req gen.LogoutRequestObject) (gen.LogoutResponseObject, error) {
	token, _ := refreshTokenFrom(req.Body, req.Params.UnderscoreUnderscoreHostOgRefresh)
	expectedSID := expectedSIDFrom(req.Body)
	if len(expectedSID) > 128 {
		return nil, errs.New(errs.CodeInvalidArgument, "expected_sid too long")
	}
	if err := a.Auth.Logout(ctx, token, expectedSID); err != nil {
		return nil, err
	}
	expired := refreshCookie("", -1)
	return gen.Logout204Response{Headers: gen.Logout204ResponseHeaders{SetCookie: &expired}}, nil
}

func expectedSIDFrom(body *gen.RefreshRequest) string {
	if body == nil || body.ExpectedSid == nil {
		return ""
	}
	return *body.ExpectedSid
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

// SameSite=Strict 防跨站携带，使刷新与登出端点免受 CSRF 攻击。
func refreshCookie(value string, maxAge int) string {
	c := http.Cookie{
		Name: RefreshCookieName, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	}
	return c.String()
}

func (a *API) CreateNativeAuthorization(ctx context.Context, req gen.CreateNativeAuthorizationRequestObject) (gen.CreateNativeAuthorizationResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.NativeAuthorizationRequest) (*service.NativeAuthorization, error) {
		id, err := identity(ctx)
		if err != nil {
			return nil, err
		}
		return a.Auth.CreateNativeAuthorization(ctx, id, service.NativeAuthorizationInput{
			CodeChallenge: b.CodeChallenge, CodeChallengeMethod: string(b.CodeChallengeMethod), RedirectURI: b.RedirectUri, State: deref(b.State),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateNativeAuthorization201JSONResponse{RedirectUrl: res.RedirectURL, ExpiresAt: res.ExpiresAt}, nil
}

func (a *API) ExchangeNativeAuthorization(ctx context.Context, req gen.ExchangeNativeAuthorizationRequestObject) (gen.ExchangeNativeAuthorizationResponseObject, error) {
	tokens, err := requireBody(req.Body, func(b *gen.NativeTokenRequest) (*service.Tokens, error) {
		return a.Auth.ExchangeNativeAuthorization(ctx, service.NativeTokenInput{
			Code: b.Code, CodeVerifier: b.CodeVerifier, RedirectURI: b.RedirectUri, Device: deref(b.Device),
		})
	})
	if err != nil {
		return nil, err
	}
	body, _ := a.tokenResponse(tokens, false)
	return gen.ExchangeNativeAuthorization200JSONResponse(body), nil
}
