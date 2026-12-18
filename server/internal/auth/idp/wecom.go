package idp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type wecom struct {
	cfg Config
	c   httpClient
	ep  Endpoints
}

type wecomStatus struct {
	ErrCode int    `json:"errcode"`
	ErrMsg  string `json:"errmsg"`
}

func (s wecomStatus) err(api string) error {
	if s.ErrCode != 0 {
		return fmt.Errorf("wecom %s: errcode %d", api, s.ErrCode)
	}
	return nil
}

func (w *wecom) AuthEndpoint() string { return w.ep.WeComLogin + "/wwlogin/sso/login" }

func (w *wecom) AuthURL(state, _ string) string {
	return withQuery(w.AuthEndpoint(), url.Values{
		"login_type": {"CorpApp"}, "appid": {w.cfg.ClientID}, "agentid": {w.cfg.AgentID},
		"redirect_uri": {w.cfg.RedirectURL}, "state": {state},
	})
}

// external: WeCom in-app browser User-Agent contains "wxwork", whereas personal WeChat only sends MicroMessenger.
func (w *wecom) InAppClient(userAgent string) bool {
	return strings.Contains(strings.ToLower(userAgent), "wxwork")
}

func (w *wecom) InAppAuthURL(state string) string {
	params := [][2]string{
		{"appid", w.cfg.ClientID},
		{"redirect_uri", w.cfg.RedirectURL},
		{"response_type", "code"},
		{"scope", "snsapi_privateinfo"},
		{"state", state},
		{"agentid", w.cfg.AgentID},
	}
	var b strings.Builder
	b.WriteString(w.ep.WeComOpen + "/connect/oauth2/authorize")
	for i, kv := range params {
		if i == 0 {
			b.WriteByte('?')
		} else {
			b.WriteByte('&')
		}
		b.WriteString(kv[0] + "=" + url.QueryEscape(kv[1]))
	}
	b.WriteString("#wechat_redirect")
	return b.String()
}

func (w *wecom) token(ctx context.Context) (string, error) {
	var out struct {
		wecomStatus
		AccessToken string `json:"access_token"`
	}
	if err := w.c.do(ctx, http.MethodGet, withQuery(w.ep.WeComAPI+"/cgi-bin/gettoken", url.Values{
		"corpid": {w.cfg.ClientID}, "corpsecret": {w.cfg.ClientSecret},
	}), nil, nil, &out); err != nil {
		return "", err
	}
	if err := out.err("gettoken"); err != nil {
		return "", err
	}
	return out.AccessToken, nil
}

func (w *wecom) Exchange(ctx context.Context, code, _ string) (Identity, error) {
	token, err := w.token(ctx)
	if err != nil {
		return Identity{}, err
	}
	var who struct {
		wecomStatus
		UserID     string `json:"userid"`
		UserTicket string `json:"user_ticket"`
	}
	if err := w.c.do(ctx, http.MethodGet, withQuery(w.ep.WeComAPI+"/cgi-bin/auth/getuserinfo", url.Values{
		"access_token": {token}, "code": {code},
	}), nil, nil, &who); err != nil {
		return Identity{}, err
	}
	if err := who.err("getuserinfo"); err != nil {
		return Identity{}, err
	}
	if who.UserID == "" {
		return Identity{}, errors.New("wecom getuserinfo: the user is not a member of the organization")
	}
	id := Identity{Subject: who.UserID, OrgID: w.cfg.ClientID}
	var user struct {
		wecomStatus
		Name    string `json:"name"`
		Email   string `json:"email"`
		BizMail string `json:"biz_mail"`
	}
	if err := w.c.do(ctx, http.MethodGet, withQuery(w.ep.WeComAPI+"/cgi-bin/user/get", url.Values{
		"access_token": {token}, "userid": {who.UserID},
	}), nil, nil, &user); err != nil {
		return Identity{}, err
	}
	if err := user.err("user/get"); err != nil {
		return Identity{}, err
	}
	id.Name, id.Email = user.Name, firstNonEmpty(user.BizMail, user.Email)
	if id.Email == "" && who.UserTicket != "" {
		var detail struct {
			wecomStatus
			Email   string `json:"email"`
			BizMail string `json:"biz_mail"`
		}
		if err := w.c.do(ctx, http.MethodPost, withQuery(w.ep.WeComAPI+"/cgi-bin/auth/getuserdetail", url.Values{
			"access_token": {token},
		}), nil, map[string]string{"user_ticket": who.UserTicket}, &detail); err != nil {
			return Identity{}, err
		}
		if err := detail.err("getuserdetail"); err != nil {
			return Identity{}, err
		}
		id.Email = firstNonEmpty(detail.BizMail, detail.Email)
	}
	if id.Email == "" {
		return id, ErrNoEmail
	}
	return id, nil
}

func (w *wecom) CheckCredentials(ctx context.Context) error {
	_, err := w.token(ctx)
	return err
}
