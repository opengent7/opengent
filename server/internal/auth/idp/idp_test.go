package idp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// fakePlatform 模拟三个开放平台的接口，按测试用例返回不同的用户信息。
type fakePlatform struct {
	t *testing.T
	// email 为空时模拟应用没有邮箱权限。
	email, bizMail, userTicketEmail string
	userTicket                      string
	// badSecret 模拟凭据错误。
	badSecret bool
	got       map[string]map[string]string
}

func (f *fakePlatform) record(name string, v map[string]string) {
	if f.got == nil {
		f.got = map[string]map[string]string{}
	}
	f.got[name] = v
}

func (f *fakePlatform) body(r *http.Request) map[string]string {
	var m map[string]string
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		f.t.Fatalf("decode %s: %v", r.URL.Path, err)
	}
	return m
}

func (f *fakePlatform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	q := r.URL.Query()
	switch r.URL.Path {
	// 飞书
	case "/open-apis/authen/v2/oauth/token":
		b := f.body(r)
		f.record("feishu_token", b)
		if b["code"] != "good-code" || b["client_secret"] != "secret" {
			reply(map[string]any{"code": 20003, "error": "invalid_grant"})
			return
		}
		reply(map[string]any{"code": 0, "access_token": "u-token"})
	case "/open-apis/authen/v1/user_info":
		if r.Header.Get("Authorization") != "Bearer u-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reply(map[string]any{"code": 0, "data": map[string]any{
			"name": "张三", "open_id": "ou_1", "email": f.email, "enterprise_email": f.bizMail, "tenant_key": "tk_1",
		}})
	case "/open-apis/auth/v3/app_access_token/internal":
		if f.body(r)["app_secret"] != "secret" {
			reply(map[string]any{"code": 10014, "msg": "app secret invalid"})
			return
		}
		reply(map[string]any{"code": 0, "app_access_token": "a"})
	// 钉钉
	case "/v1.0/oauth2/userAccessToken":
		b := f.body(r)
		f.record("dingtalk_token", b)
		if b["code"] != "good-code" || b["clientSecret"] != "secret" {
			w.WriteHeader(http.StatusBadRequest)
			reply(map[string]any{"code": "InvalidAuthentication"})
			return
		}
		reply(map[string]any{"accessToken": "d-token", "corpId": "ding_corp"})
	case "/v1.0/contact/users/me":
		if r.Header.Get("x-acs-dingtalk-access-token") != "d-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reply(map[string]any{"nick": "李四", "unionId": "union_1", "openId": "open_1", "email": f.email})
	case "/v1.0/oauth2/accessToken":
		if f.body(r)["appSecret"] != "secret" {
			w.WriteHeader(http.StatusBadRequest)
			reply(map[string]any{"code": "invalidClientSecret"})
			return
		}
		reply(map[string]any{"accessToken": "app"})
	// 企业微信
	case "/cgi-bin/gettoken":
		if q.Get("corpsecret") != "secret" || q.Get("corpid") != "ww_corp" {
			reply(map[string]any{"errcode": 40001, "errmsg": "invalid credential"})
			return
		}
		reply(map[string]any{"errcode": 0, "access_token": "w-token"})
	case "/cgi-bin/auth/getuserinfo":
		if q.Get("access_token") != "w-token" || q.Get("code") != "good-code" {
			reply(map[string]any{"errcode": 40029, "errmsg": "invalid code"})
			return
		}
		reply(map[string]any{"errcode": 0, "userid": "wangwu", "user_ticket": f.userTicket})
	case "/cgi-bin/user/get":
		reply(map[string]any{"errcode": 0, "name": "王五", "email": f.email, "biz_mail": f.bizMail})
	case "/cgi-bin/auth/getuserdetail":
		if f.body(r)["user_ticket"] != f.userTicket {
			reply(map[string]any{"errcode": 40001, "errmsg": "bad ticket"})
			return
		}
		reply(map[string]any{"errcode": 0, "email": f.userTicketEmail})
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func setup(t *testing.T, fp *fakePlatform, protocol string) Provider {
	t.Helper()
	fp.t = t
	srv := httptest.NewServer(fp)
	t.Cleanup(srv.Close)
	ep := Endpoints{
		FeishuAccounts: srv.URL, FeishuOpen: srv.URL, DingTalkLogin: srv.URL, DingTalkAPI: srv.URL, WeComLogin: srv.URL, WeComAPI: srv.URL,
		WeComOpen: srv.URL,
	}
	clientID := "cli_1"
	if protocol == WeCom {
		clientID = "ww_corp"
	}
	secret := "secret"
	if fp.badSecret {
		secret = "wrong"
	}
	p, err := New(protocol, Config{ClientID: clientID, ClientSecret: secret, AgentID: "1000002", RedirectURL: "https://og.test/cb"}, srv.Client(), ep)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAuthURLs(t *testing.T) {
	cases := []struct {
		protocol, path string
		want           map[string]string
	}{
		{Feishu, "/open-apis/authen/v1/authorize", map[string]string{
			"client_id": "cli_1", "state": "st", "code_challenge": "ch", "code_challenge_method": "S256", "redirect_uri": "https://og.test/cb",
		}},
		{DingTalk, "/oauth2/auth", map[string]string{
			"client_id": "cli_1", "state": "st", "response_type": "code", "scope": "openid corpid", "redirect_uri": "https://og.test/cb",
		}},
		{WeCom, "/wwlogin/sso/login", map[string]string{
			"login_type": "CorpApp", "appid": "ww_corp", "agentid": "1000002", "state": "st", "redirect_uri": "https://og.test/cb",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.protocol, func(t *testing.T) {
			p := setup(t, &fakePlatform{}, tc.protocol)
			u, err := url.Parse(p.AuthURL("st", "ch"))
			if err != nil {
				t.Fatal(err)
			}
			if u.Path != tc.path || !strings.HasPrefix(p.AuthURL("st", "ch"), p.AuthEndpoint()+"?") {
				t.Fatalf("path %q", u.Path)
			}
			for k, v := range tc.want {
				if got := u.Query().Get(k); got != v {
					t.Errorf("%s = %q, want %q", k, got, v)
				}
			}
		})
	}
}

func TestExchange(t *testing.T) {
	cases := []struct {
		name     string
		protocol string
		fp       fakePlatform
		want     Identity
		wantErr  error
	}{
		{
			"feishu prefers enterprise email", Feishu,
			fakePlatform{email: "p@gmail.com", bizMail: "zhang@acme.cn"},
			Identity{Subject: "ou_1", Email: "zhang@acme.cn", Name: "张三", OrgID: "tk_1"},
			nil,
		},
		{
			"feishu personal email", Feishu,
			fakePlatform{email: "p@acme.cn"},
			Identity{Subject: "ou_1", Email: "p@acme.cn", Name: "张三", OrgID: "tk_1"},
			nil,
		},
		{"feishu no email", Feishu, fakePlatform{}, Identity{}, ErrNoEmail},
		{
			"dingtalk", DingTalk,
			fakePlatform{email: "li@acme.cn"},
			Identity{Subject: "union_1", Email: "li@acme.cn", Name: "李四", OrgID: "ding_corp"},
			nil,
		},
		{"dingtalk no email", DingTalk, fakePlatform{}, Identity{}, ErrNoEmail},
		{
			"wecom biz mail", WeCom,
			fakePlatform{email: "w@qq.com", bizMail: "wangwu@acme.cn"},
			Identity{Subject: "wangwu", Email: "wangwu@acme.cn", Name: "王五", OrgID: "ww_corp"},
			nil,
		},
		{
			"wecom user ticket fallback", WeCom,
			fakePlatform{userTicket: "tkt", userTicketEmail: "ww@acme.cn"},
			Identity{Subject: "wangwu", Email: "ww@acme.cn", Name: "王五", OrgID: "ww_corp"},
			nil,
		},
		{"wecom no email", WeCom, fakePlatform{}, Identity{}, ErrNoEmail},
		// snsapi_privateinfo 回调带 user_ticket，但成员未授权邮箱或未设置邮箱：仍然失败。
		{"wecom privateinfo without email", WeCom, fakePlatform{userTicket: "tkt"}, Identity{}, ErrNoEmail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fp := tc.fp
			p := setup(t, &fp, tc.protocol)
			got, err := p.Exchange(context.Background(), "good-code", "verifier-1")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && got != tc.want {
				t.Fatalf("identity = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestWeComInAppAuthURL(t *testing.T) {
	p := setup(t, &fakePlatform{}, WeCom)
	ia, ok := p.(InAppAuthenticator)
	if !ok {
		t.Fatal("wecom must support in-app authorization")
	}
	raw := ia.InAppAuthURL("st")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/connect/oauth2/authorize" || u.Fragment != "wechat_redirect" || !strings.HasSuffix(raw, "#wechat_redirect") {
		t.Fatalf("in-app url %q", raw)
	}
	want := map[string]string{
		"appid": "ww_corp", "redirect_uri": "https://og.test/cb", "response_type": "code",
		"scope": "snsapi_privateinfo", "state": "st", "agentid": "1000002",
	}
	for k, v := range want {
		if got := u.Query().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	// 参数按文档顺序排列。
	var keys []string
	for _, kv := range strings.Split(u.RawQuery, "&") {
		keys = append(keys, strings.SplitN(kv, "=", 2)[0])
	}
	if got := strings.Join(keys, ","); got != "appid,redirect_uri,response_type,scope,state,agentid" {
		t.Fatalf("parameter order %s", got)
	}
}

func TestInAppClient(t *testing.T) {
	ia := setup(t, &fakePlatform{}, WeCom).(InAppAuthenticator)
	cases := map[string]bool{
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 wxwork/4.1.20 MicroMessenger/7.0.1 Language/zh": true,
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/81.0 Safari/537.36 wxwork/4.1.22 (MicroMessenger/6.2) WindowsWechat":  true,
		"Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 Chrome/120.0 Mobile Safari/537.36 MicroMessenger/8.0.47":                                                   false, // 个人微信
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/605.1.15 Version/17.0 Safari/605.1.15":                                                               false,
		"": false,
	}
	for ua, want := range cases {
		if got := ia.InAppClient(ua); got != want {
			t.Errorf("InAppClient(%q) = %v, want %v", ua, got, want)
		}
	}
	for _, protocol := range []string{Feishu, DingTalk} {
		if _, ok := setup(t, &fakePlatform{}, protocol).(InAppAuthenticator); ok {
			t.Errorf("%s must not claim in-app authorization", protocol)
		}
	}
}

func TestFeishuSendsPKCEVerifier(t *testing.T) {
	fp := &fakePlatform{email: "a@acme.cn"}
	p := setup(t, fp, Feishu)
	if _, err := p.Exchange(context.Background(), "good-code", "verifier-1"); err != nil {
		t.Fatal(err)
	}
	if b := fp.got["feishu_token"]; b["code_verifier"] != "verifier-1" || b["redirect_uri"] != "https://og.test/cb" || b["grant_type"] != "authorization_code" {
		t.Fatalf("token request: %v", b)
	}
}

func TestExchangeRejectsBadCode(t *testing.T) {
	for _, protocol := range Protocols() {
		t.Run(protocol, func(t *testing.T) {
			p := setup(t, &fakePlatform{email: "a@acme.cn"}, protocol)
			_, err := p.Exchange(context.Background(), "bad-code", "v")
			if err == nil || errors.Is(err, ErrNoEmail) {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "bad-code") {
				t.Fatalf("error must not leak credentials or the code: %v", err)
			}
		})
	}
}

func TestCheckCredentials(t *testing.T) {
	for _, protocol := range Protocols() {
		t.Run(protocol, func(t *testing.T) {
			if err := setup(t, &fakePlatform{}, protocol).CheckCredentials(context.Background()); err != nil {
				t.Fatalf("good credentials: %v", err)
			}
			if err := setup(t, &fakePlatform{badSecret: true}, protocol).CheckCredentials(context.Background()); err == nil {
				t.Fatal("bad credentials must fail")
			}
		})
	}
}

// TestTransportErrorsOmitQuery 覆盖密钥红线（AGENTS.md §3.6）：连接失败时错误文本不得带查询串中的应用密钥（企业微信 gettoken
// 的 corpsecret 在查询串中；SSO 连接测试会把该错误写入日志）。
func TestTransportErrorsOmitQuery(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	unreachable := srv.URL
	srv.Close()
	const secret = "corp-SECRET-must-not-leak"
	ep := Endpoints{WeComAPI: unreachable, WeComLogin: unreachable, WeComOpen: unreachable}
	p, err := New(WeCom, Config{ClientID: "ww_corp", ClientSecret: secret, AgentID: "1000002"}, http.DefaultClient, ep)
	if err != nil {
		t.Fatal(err)
	}
	err = p.CheckCredentials(context.Background())
	if err == nil {
		t.Fatal("an unreachable endpoint must fail")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "corpsecret") || !strings.Contains(err.Error(), "/cgi-bin/gettoken") {
		t.Fatalf("transport error: %v", err)
	}
}

func TestNewValidates(t *testing.T) {
	if _, err := New(WeCom, Config{ClientID: "ww"}, http.DefaultClient, DefaultEndpoints()); err == nil {
		t.Fatal("wecom without agent id must fail")
	}
	if _, err := New("okta", Config{}, http.DefaultClient, DefaultEndpoints()); err == nil {
		t.Fatal("unknown protocol must fail")
	}
}

func TestProviderErrorsOmitResponseText(t *testing.T) {
	const upstreamText = "credential-SECRET-must-not-leak"
	for _, tc := range []struct {
		name     string
		protocol string
		check    bool
		userInfo bool
	}{
		{name: "feishu token", protocol: Feishu},
		{name: "feishu user info", protocol: Feishu, userInfo: true},
		{name: "feishu credentials", protocol: Feishu, check: true},
		{name: "wecom token", protocol: WeCom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.userInfo && strings.HasSuffix(r.URL.Path, "/token") {
					_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "user-token"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 40001, "errcode": 40001, "msg": upstreamText, "error": upstreamText, "errmsg": upstreamText,
				})
			}))
			defer srv.Close()
			p, err := New(tc.protocol, Config{AgentID: "1"}, srv.Client(), Endpoints{
				FeishuOpen: srv.URL, WeComAPI: srv.URL,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.check {
				err = p.CheckCredentials(t.Context())
			} else {
				_, err = p.Exchange(t.Context(), "code", "verifier")
			}
			if err == nil || strings.Contains(err.Error(), upstreamText) {
				t.Fatalf("provider error must omit response text: %v", err)
			}
		})
	}
}

func TestHTTPClientRejectsOversizedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{}`+strings.Repeat(" ", maxResponse))
	}))
	defer srv.Close()
	var out map[string]any
	h := httpClient{client: srv.Client()}
	if err := h.do(t.Context(), http.MethodGet, srv.URL, nil, nil, &out); err == nil {
		t.Fatal("a valid JSON prefix must not hide an oversized response")
	}
}

func TestHTTPClientErrorsOmitUpstreamValues(t *testing.T) {
	for _, tc := range []struct {
		name   string
		secret string
		serve  func(http.ResponseWriter, *http.Request)
	}{
		{
			name: "invalid redirect location", secret: "redirect-SECRET-must-not-leak",
			serve: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "/callback/%zz?access_token=redirect-SECRET-must-not-leak")
				w.WriteHeader(http.StatusFound)
			},
		},
		{
			name: "overflowing numeric field", secret: "123456789012345678901234567890",
			serve: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"code":123456789012345678901234567890}`)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(tc.serve))
			defer srv.Close()
			h := httpClient{client: srv.Client()}
			var out struct{ Code int }
			err := h.do(t.Context(), http.MethodGet, srv.URL, nil, nil, &out)
			if err == nil || strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("request error must omit upstream values: %v", err)
			}
		})
	}
}

func TestHTTPClientPreservesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h := httpClient{client: http.DefaultClient}
	var out map[string]any
	if err := h.do(ctx, http.MethodGet, "https://example.test", nil, nil, &out); !errors.Is(err, context.Canceled) {
		t.Fatalf("request error = %v, want cancellation", err)
	}
}
