package idp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// wecom 实现企业微信登录（自建应用）：用应用凭据取得 access_token，用授权码换取成员 userid，再读取成员的邮箱。
//
// 两种入口共用同一个回调与 Exchange：
//   - 扫码登录（login_type=CorpApp），浏览器中使用；
//   - 企业微信客户端内的网页授权（scope=snsapi_privateinfo，D-075），回调中带 user_ticket。
//
// 2022 年 6 月之后新建的自建应用调用"读取成员"不再返回邮箱，只能经 user_ticket 调用 auth/getuserdetail 读取
// 成员同意授权的邮箱；两种方式都取不到邮箱时登录失败。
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
		// errmsg 可能回显凭据，不能进入会记录到日志的错误链。
		return fmt.Errorf("wecom %s: errcode %d", api, s.ErrCode)
	}
	return nil
}

// AuthEndpoint 返回企业微信扫码授权页地址，供连接测试展示。
func (w *wecom) AuthEndpoint() string { return w.ep.WeComLogin + "/wwlogin/sso/login" }

// AuthURL 构造企业微信扫码登录地址；该协议不支持 PKCE。
func (w *wecom) AuthURL(state, _ string) string {
	return withQuery(w.AuthEndpoint(), url.Values{
		"login_type": {"CorpApp"}, "appid": {w.cfg.ClientID}, "agentid": {w.cfg.AgentID},
		"redirect_uri": {w.cfg.RedirectURL}, "state": {state},
	})
}

// InAppClient 判断是否在企业微信客户端内：其内置浏览器的 User-Agent 含 "wxwork"（个人微信只有 MicroMessenger）。
func (w *wecom) InAppClient(userAgent string) bool {
	return strings.Contains(strings.ToLower(userAgent), "wxwork")
}

// InAppAuthURL 返回企业微信内的网页授权地址。snsapi_privateinfo 需要成员手动同意，回调的授权码兑换时返回 user_ticket；
// 地址必须以 #wechat_redirect 结尾，redirect_uri 的域名须是应用配置的可信域名。参数按文档顺序拼接
// （url.Values.Encode 会按键名排序），避免客户端对授权链接的格式校验失败。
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

// Exchange 兑换企业成员身份，邮箱缺失时尝试已授权的 user_ticket。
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

// CheckCredentials 验证应用凭据，不向调用方返回取得的应用令牌。
func (w *wecom) CheckCredentials(ctx context.Context) error {
	_, err := w.token(ctx)
	return err
}
