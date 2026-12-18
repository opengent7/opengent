package idp

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// external: DingTalk OAuth does not support PKCE and returns email only when contact/email read scopes are enabled.
type dingtalk struct {
	cfg Config
	c   httpClient
	ep  Endpoints
}

func (d *dingtalk) AuthEndpoint() string { return d.ep.DingTalkLogin + "/oauth2/auth" }

func (d *dingtalk) AuthURL(state, _ string) string {
	return withQuery(d.AuthEndpoint(), url.Values{
		"client_id": {d.cfg.ClientID}, "redirect_uri": {d.cfg.RedirectURL}, "response_type": {"code"},
		"scope": {"openid corpid"}, "state": {state}, "prompt": {"consent"},
	})
}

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
