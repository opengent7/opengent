package service

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/auth/idp"
)

const (
	wxworkUA  = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148 wxwork/4.1.20 MicroMessenger/7.0.1"
	browserUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/605.1.15 Version/17.0 Safari/605.1.15"
)

func testProvider(t *testing.T, protocol string) idp.Provider {
	t.Helper()
	p, err := idp.New(protocol, idp.Config{ClientID: "ww_corp", ClientSecret: "s", AgentID: "1000002", RedirectURL: "https://og.test/cb"},
		http.DefaultClient, idp.DefaultEndpoints())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// 企业微信客户端内打开登录页时走 snsapi_privateinfo 网页授权，其他情况保持扫码登录（D-075）。
func TestDomesticAuthURLSelectsByUserAgent(t *testing.T) {
	cases := []struct {
		name, protocol, ua string
		wantPrefix         string
		wantInApp          bool
	}{
		{"wecom in client", idp.WeCom, wxworkUA, "https://open.weixin.qq.com/connect/oauth2/authorize?", true},
		{"wecom in browser", idp.WeCom, browserUA, "https://login.work.weixin.qq.com/wwlogin/sso/login?", false},
		{"wecom no user agent", idp.WeCom, "", "https://login.work.weixin.qq.com/wwlogin/sso/login?", false},
		{"feishu ignores wxwork", idp.Feishu, wxworkUA, "https://accounts.feishu.cn/", false},
		{"dingtalk ignores wxwork", idp.DingTalk, wxworkUA, "https://login.dingtalk.com/", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target, inApp := domesticAuthURL(testProvider(t, tc.protocol), tc.ua, "st", "ch")
			if inApp != tc.wantInApp || !strings.HasPrefix(target, tc.wantPrefix) {
				t.Fatalf("target %q inApp %v", target, inApp)
			}
			u, err := url.Parse(target)
			if err != nil {
				t.Fatal(err)
			}
			if u.Query().Get("state") != "st" {
				t.Fatalf("state missing: %s", target)
			}
			if tc.wantInApp && (u.Query().Get("scope") != "snsapi_privateinfo" || u.Fragment != "wechat_redirect") {
				t.Fatalf("in-app url: %s", target)
			}
		})
	}
}

// 扫码登录取不到邮箱时提示改在企业微信中打开；客户端内授权仍取不到时与其他平台一样为 email_missing。
func TestNoEmailReason(t *testing.T) {
	cases := []struct {
		protocol string
		inApp    bool
		want     string
	}{
		{idp.WeCom, false, "wecom_open_in_app"},
		{idp.WeCom, true, "email_missing"},
		{idp.Feishu, false, "email_missing"},
		{idp.DingTalk, false, "email_missing"},
	}
	for _, tc := range cases {
		if got := noEmailReason(testProvider(t, tc.protocol), tc.inApp); got != tc.want {
			t.Errorf("%s inApp=%v: %q, want %q", tc.protocol, tc.inApp, got, tc.want)
		}
	}
}
