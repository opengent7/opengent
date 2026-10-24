//go:build integration

package newapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
)

// TestRealNewAPIRotationSmoke 是托管轮换推理令牌（tokens.issue，self 级别，PR E.7）对真实 New API v1.0.0-rc.44 的冒烟（默认跳过，启动方式
// 同 TestRealNewAPISmoke，OPENGENT_NEWAPI_SMOKE_URL）。root 建一个渠道（上游是测试进程里的假服务）与一个普通用户；该用户会话登录、建
// 一个有限额度的推理令牌，再经 POST /api/verify 创建两个 PAT：勾了 api_key:reveal 的与没勾的（都有 profile:read、api_key:read、
// api_key:write）。核对：级别探测只对前者确认 tokens.issue；CurrentToken 由令牌名称与脱敏 Key 找到它；IssueToken 沿用其分组、额度与有效期
// 新建 opengent-… 并读出 Key，新令牌能列出模型；RevokeToken 删除旧令牌，旧 Key 随后被拒绝；没有 reveal 的 PAT 新建后读 Key 被拒（403），
// 新令牌由清理删除；版本取自 X-New-Api-Version（锁定版本，版本门放行）。
func TestRealNewAPIRotationSmoke(t *testing.T) {
	raw := os.Getenv("OPENGENT_NEWAPI_SMOKE_URL")
	if raw == "" {
		t.Skip("OPENGENT_NEWAPI_SMOKE_URL is not set (real New API smoke)")
	}
	base, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	admin := newAPIAdmin(ctx, t, raw)
	suffix := fmt.Sprint(time.Now().UnixNano())
	const upstreamKey, model = "sk-upstreamROTFAKE", "og-rot-gpt"
	newapitest.New(t, newapitest.Options{Tokens: []string{upstreamKey}, Models: []string{model}, Addr: envOr("OPENGENT_NEWAPI_SMOKE_UPSTREAM", "0.0.0.0:18432")})
	admin.do(ctx, t, http.MethodPost, "/api/channel/", map[string]any{"mode": "single", "channel": map[string]any{
		"type": 1, "name": "og-rot-gpt-" + suffix, "key": upstreamKey, "models": model, "group": "default",
		"base_url": envOr("OPENGENT_NEWAPI_SMOKE_UPSTREAM_URL", "http://host.docker.internal:18432"),
	}})
	username, password := "ogrot"+suffix[len(suffix)-8:], "OgRotFake123!"
	admin.do(ctx, t, http.MethodPost, "/api/user/", map[string]any{"username": username, "password": password})
	user := newAPILogin(ctx, t, raw, username, password)
	tokenName := "og-rot-" + suffix[len(suffix)-6:]
	expires := time.Now().Add(240 * time.Hour).Unix()
	user.do(ctx, t, http.MethodPost, "/api/token/", map[string]any{"name": tokenName, "remain_quota": 123456, "expired_time": expires, "group": "default"})
	type item struct {
		ID          int    `json:"id"`
		Name        string `json:"name"`
		RemainQuota int64  `json:"remain_quota"`
		ExpiredTime int64  `json:"expired_time"`
		Group       string `json:"group"`
	}
	list := func() []item {
		var l struct {
			Data struct {
				Items []item `json:"items"`
			} `json:"data"`
		}
		_ = json.Unmarshal(user.do(ctx, t, http.MethodGet, "/api/token/?p=1&page_size=100", nil), &l)
		return l.Data.Items
	}
	var oldID int
	for _, it := range list() {
		if it.Name == tokenName {
			oldID = it.ID
		}
	}
	var k struct {
		Data struct {
			Key string `json:"key"`
		} `json:"data"`
	}
	_ = json.Unmarshal(user.do(ctx, t, http.MethodPost, fmt.Sprintf("/api/token/%d/key", oldID), nil), &k)
	oldKey := "sk-" + k.Data.Key
	base2 := []string{"profile:read", "api_key:read", "api_key:write"}
	revealPAT := user.createPAT(ctx, t, password, "og-rot-reveal", append(slices.Clone(base2), "api_key:reveal"))
	plainPAT := user.createPAT(ctx, t, password, "og-rot-plain", base2)
	conn := newapi.New(connector.Options{})
	target := func(pat string) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{
			BaseURL: base, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: pat},
			ScopeRef: fmt.Sprint(user.userID), KeySalt: "mgw_rotsmoke",
		}
	}
	works := func(key string) bool {
		return conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: modelgateway.Credential{Value: key}}) == nil
	}

	// the reveal grant
	if id, err := conn.ProbeScope(ctx, target(revealPAT)); err != nil || !slices.Equal(id.Grants, []string{modelgateway.GrantTokenIssue}) {
		t.Fatalf("probe with reveal: %+v %v", id, err)
	}
	if id, err := conn.ProbeScope(ctx, target(plainPAT)); err != nil || len(id.Grants) != 0 {
		t.Fatalf("probe without reveal: %+v %v", id, err)
	}
	cur, err := conn.CurrentToken(ctx, target(revealPAT), modelgateway.Credential{Value: oldKey})
	if err != nil || cur.ExternalID != fmt.Sprint(oldID) || cur.Name != tokenName {
		t.Fatalf("current token: %+v %v", cur, err)
	}
	// without reveal: the token is created, the reveal refused (403), the token removed by the cleanup
	half, _, err := conn.IssueToken(ctx, target(plainPAT), "opengent-mgw_rotsmoke-9", cur, func(modelgateway.BackendTokenRef) error { return nil })
	if modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden || half.ExternalID == "" {
		t.Fatalf("issue without reveal: %+v %v", half, err)
	}
	if err := conn.RevokeToken(ctx, target(revealPAT), half); err != nil {
		t.Fatal(err)
	}
	// with reveal
	name := "opengent-mgw_rotsmoke-2"
	ref, cred, err := conn.IssueToken(ctx, target(revealPAT), name, cur, func(modelgateway.BackendTokenRef) error { return nil })
	if err != nil || ref.ExternalID == "" || !strings.HasPrefix(cred.Value, "sk-") || cred.Value == oldKey {
		t.Fatalf("issue: %+v %v", ref, err)
	}
	if !works(cred.Value) {
		t.Fatal("the new token cannot list models")
	}
	if err := conn.RevokeToken(ctx, target(revealPAT), cur); err != nil {
		t.Fatal(err)
	}
	if works(oldKey) {
		t.Fatal("the old token still works")
	}
	var names []string
	for _, it := range list() {
		names = append(names, it.Name)
		if it.Name == name && (it.RemainQuota != 123456 || it.ExpiredTime != expires || it.Group != "default") {
			t.Fatalf("the new token's settings %+v", it)
		}
	}
	if !slices.Equal(names, []string{name}) {
		t.Fatalf("tokens left %v", names)
	}
	t.Logf("rotated %s → %s (token %s), old token %d deleted; the PAT without api_key:reveal was refused and its token cleaned up", tokenName, name, ref.ExternalID, oldID)
}
