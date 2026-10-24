package cliproxyapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
)

// TestTokenIssue 覆盖托管轮换推理 Key（tokens.issue，dedicated，PR E.7）在 CLIProxyAPI 上的三步：CurrentToken 在 access.api-keys 中找到
// 连接当前的 Key（只读，版本不同时拒绝）；IssueToken 先交出新 Key 的摘要再带 If-Match 追加（412 时重新读取，最多 3 次；其他 Key 原样
// 保留、顺序不变；新 Key 在异步重新加载后才可用于推理）；RevokeToken 只删摘要相同的项（已不在为成功；从不写空列表）。只调用允许列表，
// Key 不进入错误与日志。
func TestTokenIssue(t *testing.T) {
	const mgmt, current = "SECRET-CPA-MGMT", "sk-current-SECRET-KEY" //nolint:gosec // G101: fake test keys
	others := []string{"sk-other-one", "sk-other-two"}
	fake := cliproxyapitest.New(t, cliproxyapitest.Options{
		InferenceKeys: []string{others[0], current, others[1]}, ManagementKey: mgmt, ReloadDelay: 150 * time.Millisecond,
	})
	var logs bytes.Buffer
	conn := cliproxyapi.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL)
	target := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: mgmt}, KeySalt: "mgw_cpa"}
	ctx := context.Background()

	cur, err := conn.CurrentToken(ctx, target, modelgateway.Credential{Value: current})
	if err != nil || cur.KeyHash != modelgateway.ManagedKeyHash("mgw_cpa", current) || cur.ExternalID != "" {
		t.Fatalf("current %+v %v", cur, err)
	}
	if _, err := conn.CurrentToken(ctx, target, modelgateway.Credential{Value: "sk-unknown"}); !errors.Is(err, modelgateway.ErrBackendTokenNotFound) {
		t.Fatalf("unknown key: %v", err)
	}

	// issue: the hash is recorded before the write
	var recorded []modelgateway.BackendTokenRef
	puts := func() int {
		n := 0
		for _, r := range fake.ManagementRequests() {
			if r.Method == http.MethodPut {
				n++
			}
		}
		return n
	}
	record := func(r modelgateway.BackendTokenRef) error {
		if puts() != 0 {
			t.Error("recorded after the write")
		}
		recorded = append(recorded, r)
		return nil
	}
	ref, cred, err := conn.IssueToken(ctx, target, "opengent-mgw_cpa-2", cur, record)
	if err != nil || len(recorded) != 1 || recorded[0].KeyHash != ref.KeyHash || ref.Name != "opengent-mgw_cpa-2" ||
		ref.KeyHash != modelgateway.ManagedKeyHash("mgw_cpa", cred.Value) || !strings.HasPrefix(cred.Value, "sk-og-") || len(cred.Value) != 54 {
		t.Fatalf("issue %+v %v (%d recorded)", ref, err, len(recorded))
	}
	if got := fake.APIKeys(); !slices.Equal(got, []string{others[0], current, others[1], cred.Value}) {
		t.Fatalf("keys after issue %d %v", len(got), slices.Index(got, cred.Value))
	}
	for _, r := range fake.ManagementRequests() {
		if r.Method == http.MethodPut && (r.Authorization != "Bearer "+mgmt || !bytes.Contains(r.Body, []byte(others[0]))) {
			t.Fatalf("put %+v", r.Path)
		}
	}
	// the new key works for inference once CLIProxyAPI reloaded its configuration
	up := modelgateway.Upstream{BaseURL: base, Credential: cred}
	deadline := time.Now().Add(3 * time.Second)
	for conn.ValidateConnection(ctx, up) != nil {
		if time.Now().After(deadline) {
			t.Fatal("the new key never became valid")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// revoke the old key: only its entry goes, the others stay in order; a second revoke writes nothing
	if err := conn.RevokeToken(ctx, target, cur); err != nil {
		t.Fatal(err)
	}
	if got := fake.APIKeys(); !slices.Equal(got, []string{others[0], others[1], cred.Value}) {
		t.Fatalf("keys after revoke: %d", len(got))
	}
	n := puts()
	if err := conn.RevokeToken(ctx, target, cur); err != nil || puts() != n {
		t.Fatalf("idempotent revoke: %v (%d puts)", err, puts()-n)
	}

	// 412: another writer saved in between; two drifts are retried, three fail without a change
	fake.ConflictWrites(2)
	ref2, cred2, err := conn.IssueToken(ctx, target, "opengent-mgw_cpa-3", cur, func(modelgateway.BackendTokenRef) error { return nil })
	if err != nil || !slices.Contains(fake.APIKeys(), cred2.Value) {
		t.Fatalf("issue after two drifts: %v", err)
	}
	before := fake.APIKeys()
	fake.ConflictWrites(3)
	if _, _, err := conn.IssueToken(ctx, target, "opengent-mgw_cpa-4", cur, func(modelgateway.BackendTokenRef) error { return nil }); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition {
		t.Fatalf("persistent drift: %v", err)
	}
	if !slices.Equal(fake.APIKeys(), before) {
		t.Fatal("a failed issue changed the key list")
	}
	fake.ConflictWrites(0)
	// a failing write, a failing record
	fake.FailConfigWrite(http.StatusInternalServerError)
	if _, _, err := conn.IssueToken(ctx, target, "opengent-mgw_cpa-5", cur, func(modelgateway.BackendTokenRef) error { return nil }); modelgateway.Classify(err) != modelgateway.ErrorUpstreamHTTP {
		t.Fatalf("write failure: %v", err)
	}
	n = puts()
	stop := errors.New("record failed")
	if _, _, err := conn.IssueToken(ctx, target, "opengent-mgw_cpa-6", cur, func(modelgateway.BackendTokenRef) error { return stop }); !errors.Is(err, stop) || puts() != n {
		t.Fatalf("record failure: %v", err)
	}
	if err := conn.RevokeToken(ctx, target, ref2); err != nil || slices.Contains(fake.APIKeys(), cred2.Value) {
		t.Fatalf("revoke the second key: %v", err)
	}

	// never an empty list
	fake.SetAPIKeys([]string{current})
	if err := conn.RevokeToken(ctx, target, cur); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition || len(fake.APIKeys()) != 1 {
		t.Fatalf("empty list: %v", err)
	}

	// refused before any request: other tiers, no salt
	fake.Reset()
	for _, tg := range []modelgateway.ManagementTarget{
		{BaseURL: base, Tier: modelgateway.TierInference, Credential: modelgateway.Credential{Value: mgmt}, KeySalt: "x"},
		{BaseURL: base, Tier: modelgateway.TierDedicated, Credential: modelgateway.Credential{Value: mgmt}},
	} {
		if _, err := conn.CurrentToken(ctx, tg, modelgateway.Credential{Value: current}); err == nil {
			t.Fatalf("target %+v accepted", tg.Tier)
		}
	}
	if len(fake.Requests()) != 0 {
		t.Fatal("a refused target reached the backend")
	}

	// a version other than the locked one: no write at all
	other := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{current}, ManagementKey: mgmt, Version: "v8.0.37"})
	ob, _ := url.Parse(other.URL)
	ot := target
	ot.BaseURL = ob
	if _, err := conn.CurrentToken(ctx, ot, modelgateway.Credential{Value: current}); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition {
		t.Fatalf("version mismatch: %v", err)
	}
	if _, _, err := conn.IssueToken(ctx, ot, "opengent-x-1", cur, func(modelgateway.BackendTokenRef) error { return nil }); modelgateway.Classify(err) != modelgateway.ErrorBackendPrecondition {
		t.Fatalf("version mismatch on issue: %v", err)
	}
	for _, r := range other.ManagementRequests() {
		if r.Method != http.MethodGet {
			t.Fatalf("a write despite the version mismatch: %s %s", r.Method, r.Path)
		}
	}

	for _, f := range []*cliproxyapitest.Server{fake, other} {
		for _, r := range f.ManagementRequests() {
			if !conn.AllowedEndpoint(r.Method, r.Path) {
				t.Fatalf("outside the allowlist: %s %s", r.Method, r.Path)
			}
		}
	}
	all := logs.String() + fmt.Sprint(err, ref, ref2)
	for _, s := range []string{current, cred.Value, cred2.Value, mgmt, others[0], "SECRET"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked", s)
		}
	}
}
