package idp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// feishu 实现飞书网页应用登录：OAuth 2.0 授权码 + PKCE，再读取 user_info。
// 应用需要开通"获取用户邮箱信息"权限（contact:user.email:readonly），否则不返回邮箱。
type feishu struct {
	cfg Config
	c   httpClient
	ep  Endpoints
}

// AuthEndpoint 返回飞书授权页地址，供连接测试展示。
func (f *feishu) AuthEndpoint() string { return f.ep.FeishuAccounts + "/open-apis/authen/v1/authorize" }

// AuthURL 构造携带 PKCE S256 挑战的飞书登录地址。
func (f *feishu) AuthURL(state, challenge string) string {
	return withQuery(f.AuthEndpoint(), url.Values{
		"client_id": {f.cfg.ClientID}, "redirect_uri": {f.cfg.RedirectURL}, "response_type": {"code"}, "state": {state},
		"scope": {"contact:user.email:readonly"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"},
	})
}

// Exchange 用授权码和 PKCE verifier 换取身份，优先采用企业邮箱。
func (f *feishu) Exchange(ctx context.Context, code, verifier string) (Identity, error) {
	var tok struct {
		Code        int    `json:"code"`
		Error       string `json:"error"`
		AccessToken string `json:"access_token"`
	}
	if err := f.c.do(ctx, http.MethodPost, f.ep.FeishuOpen+"/open-apis/authen/v2/oauth/token", nil, map[string]string{
		"grant_type": "authorization_code", "client_id": f.cfg.ClientID, "client_secret": f.cfg.ClientSecret,
		"code": code, "redirect_uri": f.cfg.RedirectURL, "code_verifier": verifier,
	}, &tok); err != nil {
		return Identity{}, err
	}
	if tok.Code != 0 || tok.AccessToken == "" {
		// 上游错误文本可能回显授权码或密钥；错误会写入 SSO 日志，只保留错误码。
		return Identity{}, fmt.Errorf("feishu token: code %d", tok.Code)
	}
	var info struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Name            string `json:"name"`
			OpenID          string `json:"open_id"`
			Email           string `json:"email"`
			EnterpriseEmail string `json:"enterprise_email"`
			TenantKey       string `json:"tenant_key"`
		} `json:"data"`
	}
	if err := f.c.do(ctx, http.MethodGet, f.ep.FeishuOpen+"/open-apis/authen/v1/user_info",
		http.Header{"Authorization": {"Bearer " + tok.AccessToken}}, nil, &info); err != nil {
		return Identity{}, err
	}
	if info.Code != 0 || info.Data.OpenID == "" {
		return Identity{}, fmt.Errorf("feishu user_info: code %d", info.Code)
	}
	id := Identity{
		Subject: info.Data.OpenID, Name: info.Data.Name, OrgID: info.Data.TenantKey,
		Email: firstNonEmpty(info.Data.EnterpriseEmail, info.Data.Email),
	}
	if id.Email == "" {
		return id, ErrNoEmail
	}
	return id, nil
}

// CheckCredentials 验证应用凭据，仅返回不含上游错误原文的失败原因。
func (f *feishu) CheckCredentials(ctx context.Context) error {
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := f.c.do(ctx, http.MethodPost, f.ep.FeishuOpen+"/open-apis/auth/v3/app_access_token/internal", nil,
		map[string]string{"app_id": f.cfg.ClientID, "app_secret": f.cfg.ClientSecret}, &out); err != nil {
		return err
	}
	if out.Code != 0 {
		return fmt.Errorf("feishu rejected the app credentials: code %d", out.Code)
	}
	return nil
}
