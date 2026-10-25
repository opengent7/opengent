package idp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// dingtalk 实现钉钉网页登录（新版 OAuth 2.0）：授权码换用户令牌，再读取通讯录中的当前用户。
// 应用需要开通"通讯录个人信息读权限"与"邮箱等个人信息"权限，否则不返回邮箱。钉钉不支持 PKCE。
type dingtalk struct {
	cfg Config
	c   httpClient
	ep  Endpoints
}

// AuthEndpoint 返回钉钉授权页地址，供连接测试展示。
func (d *dingtalk) AuthEndpoint() string { return d.ep.DingTalkLogin + "/oauth2/auth" }

// AuthURL 构造钉钉网页登录地址；该协议不支持 PKCE。
func (d *dingtalk) AuthURL(state, _ string) string {
	return withQuery(d.AuthEndpoint(), url.Values{
		"client_id": {d.cfg.ClientID}, "redirect_uri": {d.cfg.RedirectURL}, "response_type": {"code"},
		"scope": {"openid corpid"}, "state": {state}, "prompt": {"consent"},
	})
}

// Exchange 用授权码换取用户身份，并拒绝缺少用户 ID 或邮箱的响应。
func (d *dingtalk) Exchange(ctx context.Context, code, _ string) (Identity, error) {
	var tok struct {
		AccessToken string `json:"accessToken"`
		CorpID      string `json:"corpId"`
	}
	if err := d.c.do(ctx, http.MethodPost, d.ep.DingTalkAPI+"/v1.0/oauth2/userAccessToken", nil, map[string]string{
		"clientId": d.cfg.ClientID, "clientSecret": d.cfg.ClientSecret, "code": code, "grantType": "authorization_code",
	}, &tok); err != nil {
		return Identity{}, err
	}
	if tok.AccessToken == "" {
		return Identity{}, errors.New("dingtalk token: empty access token")
	}
	var me struct {
		Nick    string `json:"nick"`
		UnionID string `json:"unionId"`
		OpenID  string `json:"openId"`
		Email   string `json:"email"`
	}
	if err := d.c.do(ctx, http.MethodGet, d.ep.DingTalkAPI+"/v1.0/contact/users/me",
		http.Header{"X-Acs-Dingtalk-Access-Token": {tok.AccessToken}}, nil, &me); err != nil {
		return Identity{}, err
	}
	id := Identity{Subject: firstNonEmpty(me.UnionID, me.OpenID), Name: me.Nick, Email: firstNonEmpty(me.Email), OrgID: tok.CorpID}
	if id.Subject == "" {
		return Identity{}, errors.New("dingtalk users/me: no user id")
	}
	if id.Email == "" {
		return id, ErrNoEmail
	}
	return id, nil
}

// CheckCredentials 验证应用凭据，不向调用方返回取得的应用令牌。
func (d *dingtalk) CheckCredentials(ctx context.Context) error {
	var out struct {
		AccessToken string `json:"accessToken"`
	}
	if err := d.c.do(ctx, http.MethodPost, d.ep.DingTalkAPI+"/v1.0/oauth2/accessToken", nil,
		map[string]string{"appKey": d.cfg.ClientID, "appSecret": d.cfg.ClientSecret}, &out); err != nil {
		return err
	}
	if out.AccessToken == "" {
		return errors.New("dingtalk rejected the app credentials")
	}
	return nil
}
