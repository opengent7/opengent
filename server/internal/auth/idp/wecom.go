package idp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// wecom 实现企业微信扫码登录（自建应用，login_type=CorpApp）：用应用凭据取得 access_token，用授权码换取成员 userid，
// 再读取成员的邮箱。2022 年 6 月之后新建的自建应用调用"读取成员"不再返回邮箱，需要成员在企业微信内授权
// （snsapi_privateinfo，回调中带 user_ticket）；两种方式都取不到邮箱时登录失败。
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
		return fmt.Errorf("wecom %s: errcode %d %s", api, s.ErrCode, s.ErrMsg)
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
		// 非企业成员只返回 openid。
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
