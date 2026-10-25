package newapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
)

func TestTokenIssuePreservesIntegerSettings(t *testing.T) {
	const currentKey = "fakeCurrentTokenKey"
	for _, value := range []int64{1<<53 + 1, math.MaxInt64} {
		t.Run(strconv.FormatInt(value, 10), func(t *testing.T) {
			fake := newapitest.New(t, newapitest.Options{
				Users: map[int]newapitest.User{42: {Username: "og-acme", Role: 1}},
				PATs: map[string]newapitest.PAT{
					"nap_FULL": {UserID: 42, Scopes: []string{"api_key:read", "api_key:write", "api_key:reveal"}},
				},
				TokenRecords: []newapitest.TokenRecord{{
					ID: 5, UserID: 42, Name: "current", Key: currentKey, RemainQuota: value, ExpiredTime: value,
				}},
			})
			base, err := url.Parse(fake.URL)
			if err != nil {
				t.Fatal(err)
			}
			target := modelgateway.ManagementTarget{
				BaseURL: base, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: "nap_FULL"},
				ScopeRef: "42", KeySalt: "mgw_napi",
			}
			conn := newapi.New(connector.Options{})
			cur, err := conn.CurrentToken(context.Background(), target, modelgateway.Credential{Value: "sk-" + currentKey})
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = conn.IssueToken(context.Background(), target, "successor", cur, func(modelgateway.BackendTokenRef) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			records := fake.TokenRecords()
			if len(records) != 2 {
				t.Fatalf("got %d records, want 2", len(records))
			}
			if got := records[1]; got.RemainQuota != value || got.ExpiredTime != value {
				t.Fatalf("quota/expiry = %d/%d, want %d/%d", got.RemainQuota, got.ExpiredTime, value, value)
			}
		})
	}
}

// TestTokenIssue 覆盖托管轮换推理令牌（tokens.issue，self 级别，PR E.7）在 New API 上的三步与 api_key:reveal 的确认：级别探测以令牌
// ID 0 确认 PAT 有 api_key:reveal（产品决定 159，没有时没有 grant）；CurrentToken 由推理令牌自己的额度读取得到名称，再按名称与脱敏 Key
// 找到它（只读）；IssueToken 沿用当前令牌的分组、额度、有效期与限制建新令牌，按名称找到 ID 先交给 Host 登记，再读出 Key；同名的新令牌已
// 存在时沿用；缺少 reveal 时新令牌已建好、ID 已登记（Host 据此清理）；RevokeToken 只删名称与 ID 都一致的令牌（已不在为成功；没有 ID 时删
// 同名的全部）。版本不同时只读不写。只调用允许列表；Key 与 PAT 不进入错误与日志。
func TestTokenIssue(t *testing.T) {
	const currentKey = "abcd1234efgh5678ijkl9012mnop3456qrst7890uvwxSECR" //nolint:gosec // G101: a fake test token
	full := []string{"profile:read", "api_key:read", "api_key:write", "api_key:reveal"}
	fake := newapitest.New(t, newapitest.Options{
		Users: map[int]newapitest.User{42: {Username: "og-acme", Role: 1}, 7: {Username: "other", Role: 1}},
		PATs: map[string]newapitest.PAT{
			"nap_FULL":     {UserID: 42, Scopes: full},
			"nap_NOREVEAL": {UserID: 42, Scopes: []string{"profile:read", "api_key:read", "api_key:write"}},
			"nap_OTHER":    {UserID: 7, Scopes: full},
		},
		TokenRecords: []newapitest.TokenRecord{
			{ID: 5, UserID: 42, Name: "og-conn", Key: currentKey, Group: "vip", RemainQuota: 777, ExpiredTime: -1, ModelLimitsEnabled: true, ModelLimits: "gpt-5"},
			{ID: 6, UserID: 7, Name: "og-conn", Key: "zzzz0000other0000000000000000000000000000000ZZZZ"},
		},
	})
	var logs bytes.Buffer
	conn := newapi.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL + "/v1")
	target := func(pat string) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: pat}, ScopeRef: "42", KeySalt: "mgw_napi"}
	}
	ctx := context.Background()

	// the reveal grant
	if id, err := conn.ProbeScope(ctx, target("nap_FULL")); err != nil || !slices.Equal(id.Grants, []string{modelgateway.GrantTokenIssue}) {
		t.Fatalf("full PAT: %+v %v", id, err)
	}
	if id, err := conn.ProbeScope(ctx, target("nap_NOREVEAL")); err != nil || len(id.Grants) != 0 {
		t.Fatalf("PAT without reveal: %+v %v", id, err)
	}
	// a transient failure of the reveal check fails the probe instead of recording no grant
	for status, class := range map[int]modelgateway.ErrorClass{http.StatusTooManyRequests: modelgateway.ErrorRateLimited, http.StatusBadGateway: modelgateway.ErrorUpstreamHTTP} {
		fake.FailTokenOp("reveal", status)
		if id, err := conn.ProbeScope(ctx, target("nap_FULL")); modelgateway.Classify(err) != class || len(id.Grants) != 0 {
			t.Fatalf("reveal check %d: %+v %v", status, id, err)
		}
	}

	cur, err := conn.CurrentToken(ctx, target("nap_FULL"), modelgateway.Credential{Value: "sk-" + currentKey})
	if err != nil || cur.ExternalID != "5" || cur.Name != "og-conn" || cur.KeyHash != modelgateway.ManagedKeyHash("mgw_napi", currentKey) ||
		!bytes.Contains(cur.Template, []byte(`"group":"vip"`)) || !bytes.Contains(cur.Template, []byte(`"remain_quota":777`)) {
		t.Fatalf("current %+v %v", cur, err)
	}
	// another user's PAT does not see the token (same name, different user); an unknown key is not found
	if _, err := conn.CurrentToken(ctx, target("nap_OTHER"), modelgateway.Credential{Value: "sk-" + currentKey}); !errors.Is(err, modelgateway.ErrBackendTokenNotFound) {
		t.Fatalf("other user's PAT: %v", err)
	}
	if _, err := conn.CurrentToken(ctx, target("nap_FULL"), modelgateway.Credential{Value: "sk-unknownKEY"}); !errors.Is(err, modelgateway.ErrBackendTokenNotFound) {
		t.Fatalf("unknown key: %v", err)
	}

	var recorded []modelgateway.BackendTokenRef
	ref, cred, err := conn.IssueToken(ctx, target("nap_FULL"), "opengent-mgw_napi-2", cur, func(r modelgateway.BackendTokenRef) error {
		recorded = append(recorded, r)
		return nil
	})
	if err != nil || len(recorded) != 1 || recorded[0].ExternalID == "" || recorded[0].ExternalID != ref.ExternalID || ref.Name != "opengent-mgw_napi-2" ||
		!strings.HasPrefix(cred.Value, "sk-") || ref.KeyHash != modelgateway.ManagedKeyHash("mgw_napi", strings.TrimPrefix(cred.Value, "sk-")) {
		t.Fatalf("issue %+v %v %v", ref, recorded, err)
	}
	var created newapitest.TokenRecord
	for _, r := range fake.TokenRecords() {
		if r.Name == "opengent-mgw_napi-2" {
			created = r
		}
	}
	if created.UserID != 42 || created.Group != "vip" || created.RemainQuota != 777 || created.ExpiredTime != -1 || !created.ModelLimitsEnabled ||
		created.ModelLimits != "gpt-5" || "sk-"+created.Key != cred.Value {
		t.Fatalf("created %+v", created)
	}
	// the new token works for inference
	if err := conn.ValidateConnection(ctx, modelgateway.Upstream{BaseURL: base, Credential: cred}); err != nil {
		t.Fatalf("new token: %v", err)
	}
	// the same name again (an interrupted creation of the same ref) is used, not duplicated
	n := len(fake.TokenRecords())
	again, cred2, err := conn.IssueToken(ctx, target("nap_FULL"), "opengent-mgw_napi-2", cur, func(modelgateway.BackendTokenRef) error { return nil })
	if err != nil || again.ExternalID != ref.ExternalID || cred2.Value != cred.Value || len(fake.TokenRecords()) != n {
		t.Fatalf("same name: %+v %v (%d tokens)", again, err, len(fake.TokenRecords()))
	}

	// without api_key:reveal the token is created and recorded, then the reveal is refused
	recorded = nil
	half, _, err := conn.IssueToken(ctx, target("nap_NOREVEAL"), "opengent-mgw_napi-3", cur, func(r modelgateway.BackendTokenRef) error {
		recorded = append(recorded, r)
		return nil
	})
	if modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden || len(recorded) != 1 || half.ExternalID == "" {
		t.Fatalf("no reveal: %+v %v", half, err)
	}
	// so the Host cleans it up
	if err := conn.RevokeToken(ctx, target("nap_FULL"), half); err != nil {
		t.Fatal(err)
	}
	// an interrupted creation (no ID recorded) is cleaned up by its reserved name
	if _, _, err := conn.IssueToken(ctx, target("nap_NOREVEAL"), "opengent-mgw_napi-4", cur, func(modelgateway.BackendTokenRef) error { return nil }); err == nil {
		t.Fatal("issue without reveal succeeded")
	}
	if err := conn.RevokeToken(ctx, target("nap_FULL"), modelgateway.BackendTokenRef{Name: "opengent-mgw_napi-4"}); err != nil {
		t.Fatal(err)
	}
	// revoke the old token; a second revoke writes nothing; a token renamed since is not touched
	if err := conn.RevokeToken(ctx, target("nap_FULL"), cur); err != nil {
		t.Fatal(err)
	}
	deletes := func() int {
		c := 0
		for _, r := range fake.ManagementRequests() {
			if r.Method == http.MethodDelete {
				c++
			}
		}
		return c
	}
	d := deletes()
	if err := conn.RevokeToken(ctx, target("nap_FULL"), cur); err != nil || deletes() != d {
		t.Fatalf("idempotent revoke: %v", err)
	}
	// a recorded ID under another name whose key is not the recorded one is not touched (and not reported revoked)
	if err := conn.RevokeToken(ctx, target("nap_FULL"), modelgateway.BackendTokenRef{ExternalID: ref.ExternalID, Name: "renamed"}); !errors.Is(err, newapi.ErrTokenRenamed) ||
		modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition || deletes() != d {
		t.Fatalf("renamed token: %v", err)
	}
	if err := conn.RevokeToken(ctx, target("nap_FULL"), modelgateway.BackendTokenRef{ExternalID: ref.ExternalID, Name: "renamed", KeyHash: "other"}); !errors.Is(err, newapi.ErrTokenRenamed) || deletes() != d {
		t.Fatalf("renamed token, other key: %v", err)
	}
	var names []string
	for _, r := range fake.TokenRecords() {
		names = append(names, fmt.Sprint(r.UserID, "/", r.Name))
	}
	if !slices.Equal(names, []string{"7/og-conn", "42/opengent-mgw_napi-2"}) {
		t.Fatalf("tokens left %v", names)
	}
	// renamed on the backend with the recorded key: deleted by ID (a failed read by ID is not taken as gone)
	id2, _ := strconv.Atoi(ref.ExternalID)
	fake.RenameToken(id2, "renamed-by-admin")
	fake.FailTokenOp("reveal", http.StatusOK)
	if err := conn.RevokeToken(ctx, target("nap_FULL"), ref); modelgateway.Classify(err) != modelgateway.ErrorUpstreamHTTP || deletes() != d {
		t.Fatalf("failed read by ID: %v", err)
	}
	if err := conn.RevokeToken(ctx, target("nap_FULL"), ref); err != nil || deletes() != d+1 {
		t.Fatalf("renamed token with the recorded key: %v", err)
	}
	if n := len(fake.TokenRecords()); n != 1 {
		t.Fatalf("%d tokens left", n)
	}

	// failures: a creation the backend refuses (200 success:false), a failing search
	limited := newapitest.New(t, newapitest.Options{
		Users: map[int]newapitest.User{42: {Username: "og-acme", Role: 1}}, PATs: map[string]newapitest.PAT{"nap_FULL": {UserID: 42, Scopes: full}},
		TokenRecords:  []newapitest.TokenRecord{{ID: 1, UserID: 42, Name: "og-conn", Key: currentKey}},
		MaxUserTokens: 1,
	})
	lb, _ := url.Parse(limited.URL)
	lt := target("nap_FULL")
	lt.BaseURL = lb
	if _, _, err := conn.IssueToken(ctx, lt, "opengent-x-2", cur, func(modelgateway.BackendTokenRef) error { return nil }); modelgateway.Classify(err) != modelgateway.ErrorUpstreamHTTP {
		t.Fatalf("token limit: %v", err)
	}
	limited.FailTokenOp("search", http.StatusInternalServerError)
	if _, err := conn.CurrentToken(ctx, lt, modelgateway.Credential{Value: "sk-" + currentKey}); modelgateway.Classify(err) != modelgateway.ErrorUpstreamHTTP {
		t.Fatalf("search failure: %v", err)
	}
	// a version other than the locked one: reads only
	other := newapitest.New(t, newapitest.Options{
		Version: "v1.0.0-rc.45", Users: map[int]newapitest.User{42: {Username: "og-acme", Role: 1}},
		PATs: map[string]newapitest.PAT{"nap_FULL": {UserID: 42, Scopes: full}}, TokenRecords: []newapitest.TokenRecord{{ID: 1, UserID: 42, Name: "og-conn", Key: currentKey}},
	})
	ob, _ := url.Parse(other.URL)
	ot := target("nap_FULL")
	ot.BaseURL = ob
	if _, err := conn.CurrentToken(ctx, ot, modelgateway.Credential{Value: "sk-" + currentKey}); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition {
		t.Fatalf("version mismatch: %v", err)
	}
	if _, _, err := conn.IssueToken(ctx, ot, "opengent-x-2", cur, func(modelgateway.BackendTokenRef) error { return nil }); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition {
		t.Fatalf("version mismatch on issue: %v", err)
	}
	if err := conn.RevokeToken(ctx, ot, cur); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition {
		t.Fatalf("version mismatch on revoke: %v", err)
	}
	for _, f := range []*newapitest.Server{fake, limited, other} {
		for _, r := range f.ManagementRequests() {
			if !conn.AllowedEndpoint(r.Method, r.Path) {
				t.Fatalf("outside the allowlist: %s %s", r.Method, r.Path)
			}
		}
	}
	for _, r := range other.ManagementRequests() {
		if r.Method != http.MethodGet {
			t.Fatalf("a write despite the version mismatch: %s %s", r.Method, r.Path)
		}
	}
	all := logs.String() + fmt.Sprint(cur.ExternalID, ref, half, err)
	for _, s := range []string{currentKey, strings.TrimPrefix(cred.Value, "sk-"), "nap_FULL", "SECRET_"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked", s)
		}
	}
}
