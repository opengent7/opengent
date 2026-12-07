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

// 手动冒烟（默认跳过）：验证 self 级托管轮换，启动方式同 TestRealNewAPISmoke。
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
	half, _, err := conn.IssueToken(ctx, target(plainPAT), "opengent-mgw_rotsmoke-9", cur, func(modelgateway.BackendTokenRef) error { return nil })
	if modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden || half.ExternalID == "" {
		t.Fatalf("issue without reveal: %+v %v", half, err)
	}
	if err := conn.RevokeToken(ctx, target(revealPAT), half); err != nil {
		t.Fatal(err)
	}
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
