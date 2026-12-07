package newapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
)

func TestReadReconciliation(t *testing.T) {
	since := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	var logs []newapitest.LogEntry
	for i := range 250 {
		logs = append(logs, newapitest.LogEntry{
			UserID: 42, RequestID: fmt.Sprintf("req-%04d", i), CreatedAt: since.Add(time.Duration(i) * time.Minute).Unix(), Type: 2,
			Model: "claude-sonnet-5", Group: "default", TokenName: "SECRET_TOKEN_NAME", TokenID: 9, PromptTokens: int64(i), CompletionTokens: 2,
			Quota: 100, UseTime: 1,
		})
	}
	logs = append(logs,
		newapitest.LogEntry{UserID: 42, RequestID: "req-before", CreatedAt: since.Add(-time.Second).Unix(), Type: 2},
		newapitest.LogEntry{UserID: 42, RequestID: "req-at-until", CreatedAt: until.Unix(), Type: 2},
		newapitest.LogEntry{UserID: 7, RequestID: "req-other-user", CreatedAt: since.Add(time.Hour).Unix(), Type: 2},
		newapitest.LogEntry{UserID: 42, RequestID: "req-topup", CreatedAt: since.Add(time.Hour).Unix(), Type: 1},
		newapitest.LogEntry{UserID: 42, RequestID: "", CreatedAt: since.Add(time.Hour).Unix(), Type: 2},
	)
	personal := []string{"profile:read", "usage:read"}
	fake := newapitest.New(t, newapitest.Options{
		Users: map[int]newapitest.User{42: {Username: "og-acme", Role: 1}, 1: {Username: "root", Role: 100}, 7: {Username: "other", Role: 1}},
		PATs: map[string]newapitest.PAT{
			"nap_SELF42": {UserID: 42, Scopes: personal}, "nap_NOUSAGE": {UserID: 42, Scopes: []string{"profile:read"}},
			"nap_ADMIN": {UserID: 1, Scopes: []string{"profile:read", "log:read"}},
		},
		Logs: logs,
	})
	var logBuf bytes.Buffer
	conn := newapi.New(connector.Options{Logger: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	base, _ := url.Parse(fake.URL + "/v1")
	target := func(key string, tier modelgateway.ManagementTier) modelgateway.ManagementTarget {
		return modelgateway.ManagementTarget{BaseURL: base, Tier: tier, Credential: modelgateway.Credential{Value: key}, ScopeRef: "42"}
	}
	ctx := context.Background()
	rr := modelgateway.ReconcileRange{Since: since, Until: until}
	br, err := conn.ReadReconciliation(ctx, target("nap_SELF42", modelgateway.TierSelf), rr)
	if err != nil {
		t.Fatal(err)
	}
	if br.Unit != modelgateway.UnitQuotaPoints || br.Truncated || len(br.Requests) != 250 || br.Source != modelgateway.SourceBackendReported ||
		br.BackendVersion != "v1.0.0-rc.44" || len(br.Warnings) != 0 {
		t.Fatalf("reconciliation: unit %s truncated %v requests %d meta %+v", br.Unit, br.Truncated, len(br.Requests), br.ReportMeta)
	}
	first := br.Requests[0]
	if first.RequestID != "req-0249" || first.PromptTokens != 249 || first.CompletionTokens != 2 || first.Quota != "100" || first.TokenID != 9 ||
		first.Model != "claude-sonnet-5" || !first.CreatedAt.Equal(since.Add(249*time.Minute)) {
		t.Fatalf("first %+v", first)
	}
	reqs := fake.ManagementRequests()
	if len(reqs) != 3 {
		t.Fatalf("%d pages read", len(reqs))
	}
	for i, r := range reqs {
		q, _ := url.ParseQuery(r.Query)
		if r.Path != newapi.LogSelfPath || r.Authorization != "Bearer nap_SELF42" || q.Get("type") != "2" || q.Get("page_size") != "100" ||
			q.Get("p") != fmt.Sprint(i+1) || q.Get("start_timestamp") != fmt.Sprint(since.Unix()) || q.Get("end_timestamp") != fmt.Sprint(until.Unix()-1) {
			t.Fatalf("page %d: %+v", i+1, r)
		}
	}
	assertAllowlisted(t, fake, conn)

	fake.Reset()
	br, err = conn.ReadReconciliation(ctx, target("nap_ADMIN", modelgateway.TierDedicated), rr)
	if err != nil || len(br.Requests) != 251 {
		t.Fatalf("dedicated: %d %v", len(br.Requests), err)
	}
	if reqs := fake.ManagementRequests(); reqs[0].Path != newapi.LogAllPath {
		t.Fatalf("dedicated path %s", reqs[0].Path)
	}
	fake.Reset()
	br, err = conn.ReadReconciliation(ctx, target("nap_SELF42", modelgateway.TierSelf), modelgateway.ReconcileRange{Since: since, Until: since.Add(10 * time.Minute)})
	if err != nil || len(br.Requests) != 10 || len(fake.ManagementRequests()) != 1 {
		t.Fatalf("narrow: %d %v", len(br.Requests), err)
	}

	var many []newapitest.LogEntry
	for i := range modelgateway.MaxReconcileRequests + 5 {
		many = append(many, newapitest.LogEntry{UserID: 42, RequestID: fmt.Sprintf("m-%05d", i), CreatedAt: since.Add(time.Duration(i) * time.Second).Unix(), Type: 2})
	}
	big := newapitest.New(t, newapitest.Options{
		Users: map[int]newapitest.User{42: {Username: "og-acme", Role: 1}}, PATs: map[string]newapitest.PAT{"nap_SELF42": {UserID: 42, Scopes: personal}},
		Logs: many,
	})
	bigBase, _ := url.Parse(big.URL)
	br, err = conn.ReadReconciliation(ctx, modelgateway.ManagementTarget{BaseURL: bigBase, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: "nap_SELF42"}}, rr)
	if err != nil || !br.Truncated || len(br.Requests) != modelgateway.MaxReconcileRequests || br.Requests[0].RequestID != fmt.Sprintf("m-%05d", modelgateway.MaxReconcileRequests+4) ||
		len(big.ManagementRequests()) != modelgateway.MaxReconcileRequests/100 {
		t.Fatalf("truncated: %v %d %d %v", br.Truncated, len(br.Requests), len(big.ManagementRequests()), err)
	}

	fake.Reset()
	if _, err := conn.ReadReconciliation(ctx, target("sk-token", modelgateway.TierInference), rr); !errors.Is(err, modelgateway.ErrUnsupported) {
		t.Fatalf("inference tier: %v", err)
	}
	if _, err := conn.ReadReconciliation(ctx, target("nap_SELF42", modelgateway.TierSelf), modelgateway.ReconcileRange{Since: until, Until: since}); modelgateway.Classify(err) != modelgateway.ErrorBadRequest {
		t.Fatalf("empty range: %v", err)
	}
	if _, err := conn.ReadReconciliation(ctx, target("", modelgateway.TierSelf), rr); modelgateway.Classify(err) != modelgateway.ErrorManagementNotConfigured {
		t.Fatalf("no credential: %v", err)
	}
	if n := len(fake.ManagementRequests()); n != 0 {
		t.Fatalf("%d refused reads reached the backend", n)
	}
	if _, err := conn.ReadReconciliation(ctx, target("nap_NOUSAGE", modelgateway.TierSelf), rr); modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
		t.Fatalf("no usage scope: %v", err)
	}
	fake.FailManagement(newapi.LogSelfPath, http.StatusInternalServerError)
	if _, err := conn.ReadReconciliation(ctx, target("nap_SELF42", modelgateway.TierSelf), rr); modelgateway.Classify(err) != modelgateway.ErrorUpstreamHTTP {
		t.Fatalf("backend failure: %v", err)
	}
	fake.Recover()

	raw, _ := json.Marshal(br)
	all := string(raw) + logBuf.String()
	for _, s := range []string{"SECRET_", "nap_SELF42", "nap_ADMIN", "og-acme"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked: %s", s, all)
		}
	}
}

func TestReadReconciliationOptions(t *testing.T) {
	since := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	const connKey = "napiRECONOPTCONNKEY000000000000000000000000000000"
	logs := []newapitest.LogEntry{
		{UserID: 42, RequestID: "req-conn", CreatedAt: since.Add(time.Hour).Unix(), Type: 2, TokenName: "SECRET_CONN_TOKEN", Quota: 500},
		{UserID: 42, RequestID: "req-other", CreatedAt: since.Add(2 * time.Hour).Unix(), Type: 2, TokenName: "SECRET_OTHER_TOKEN", Quota: 7},
	}
	opts := newapitest.Options{
		Users:        map[int]newapitest.User{42: {Username: "og-acme", Role: 1}},
		PATs:         map[string]newapitest.PAT{"nap_SELF42": {UserID: 42, Scopes: []string{"profile:read", "usage:read"}}},
		TokenRecords: []newapitest.TokenRecord{{ID: 3, UserID: 42, Name: "SECRET_CONN_TOKEN", Key: connKey, Unlimited: true}},
		Logs:         logs,
	}
	fake := newapitest.New(t, opts)
	conn := newapi.New(connector.Options{})
	base, _ := url.Parse(fake.URL + "/v1")
	target := modelgateway.ManagementTarget{BaseURL: base, Tier: modelgateway.TierSelf, Credential: modelgateway.Credential{Value: "nap_SELF42"}, ScopeRef: "42"}
	ctx := context.Background()
	ids := func(br modelgateway.BackendRequests) string {
		var out []string
		for _, r := range br.Requests {
			out = append(out, r.RequestID)
		}
		return strings.Join(out, ",")
	}

	br, err := conn.ReadReconciliation(ctx, target, modelgateway.ReconcileRange{Since: since, Until: until})
	if err != nil || ids(br) != "req-other,req-conn" || br.TokenScoped || br.QuotaPerUnit != "" {
		t.Fatalf("default: %v %s %+v", err, ids(br), br)
	}
	for _, r := range fake.ManagementRequests() {
		if r.Path == newapi.StatusPath || strings.Contains(r.Query, "token_name") {
			t.Fatalf("default read %+v", r)
		}
	}

	fake.Reset()
	cred := modelgateway.Credential{Value: "sk-" + connKey}
	br, err = conn.ReadReconciliation(ctx, target, modelgateway.ReconcileRange{Since: since, Until: until, CurrentToken: &cred, QuotaPerUnit: true})
	if err != nil || ids(br) != "req-conn" || !br.TokenScoped || br.QuotaPerUnit != "500000" {
		t.Fatalf("token scoped: %v %s %+v", err, ids(br), br)
	}
	var sawUsage, sawStatus bool
	for _, r := range fake.ManagementRequests() {
		switch r.Path {
		case newapitest.TokenUsagePath:
			sawUsage = r.Authorization == "Bearer sk-"+connKey && r.Query == ""
		case newapi.StatusPath:
			sawStatus = r.Authorization == ""
		case newapi.LogSelfPath:
			if q, _ := url.ParseQuery(r.Query); q.Get("token_name") != "SECRET_CONN_TOKEN" || strings.Contains(r.Query, connKey) {
				t.Fatalf("log query %s", r.Query)
			}
		}
	}
	if !sawUsage || !sawStatus {
		t.Fatalf("usage %v status %v", sawUsage, sawStatus)
	}
	raw, _ := json.Marshal(br)
	if strings.Contains(string(raw), "SECRET_") || strings.Contains(string(raw), connKey) {
		t.Fatalf("leak in %s", raw)
	}

	for _, v := range []string{"omit", "0", "-5"} {
		o := opts
		o.QuotaPerUnit = v
		f := newapitest.New(t, o)
		b, _ := url.Parse(f.URL + "/v1")
		tg := target
		tg.BaseURL = b
		br, err := conn.ReadReconciliation(ctx, tg, modelgateway.ReconcileRange{Since: since, Until: until, QuotaPerUnit: true})
		if err != nil || br.QuotaPerUnit != "" || len(br.Requests) != 2 {
			t.Fatalf("quota_per_unit %q: %v %+v", v, err, br)
		}
	}

	o := opts
	o.DisabledTokens = []string{connKey}
	f := newapitest.New(t, o)
	b, _ := url.Parse(f.URL + "/v1")
	tg := target
	tg.BaseURL = b
	if _, err := conn.ReadReconciliation(ctx, tg, modelgateway.ReconcileRange{Since: since, Until: until, CurrentToken: &cred}); !errors.Is(err, modelgateway.ErrBackendTokenNotFound) {
		t.Fatalf("disabled token: %v", err)
	}
	for _, r := range f.ManagementRequests() {
		if r.Path == newapi.LogSelfPath {
			t.Fatal("logs read without the token name")
		}
	}
}
