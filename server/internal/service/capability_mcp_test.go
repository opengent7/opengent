package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestSameRemoteOrigin(t *testing.T) {
	t.Parallel()
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://mcp.example.com/mcp", "https://mcp.example.com/v2/mcp", true},
		{"https://MCP.EXAMPLE.COM:443/a", "https://mcp.example.com/b", true},
		{"https://mcp.example.com/mcp", "https://evil.example.com/mcp", false},
		{"https://mcp.example.com:8443/mcp", "https://mcp.example.com/mcp", false},
		{"https://mcp.example.com/mcp", "http://mcp.example.com/mcp", false},
		{"not-a-url", "https://mcp.example.com/mcp", false},
	}
	for _, tc := range cases {
		if got := sameRemoteOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("sameRemoteOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestSecretVisibleWithGateway(t *testing.T) {
	t.Parallel()
	tenantSec := sqlc.Secret{ID: "sec_t", Scope: domain.SecretScopeTenant, Type: domain.SecretTypeEnv, Purpose: domain.SecretPurposeGeneral}
	projSec := sqlc.Secret{ID: "sec_p", Scope: domain.SecretScopeProject, ProjectID: "prj_1", Type: domain.SecretTypeEnv, Purpose: domain.SecretPurposeGeneral}
	gwSet := map[string]bool{"sec_t": true, "sec_p": true}

	tenantAdmin := secretAccess{tenantAdmin: true, roles: map[string]string{}}
	projAdmin := secretAccess{roles: map[string]string{"prj_1": authz.ProjectAdmin}}
	member := secretAccess{roles: map[string]string{"prj_1": authz.ProjectMember}}

	if !tenantAdmin.visibleWithGateway(tenantSec, gwSet) || !tenantAdmin.visibleWithGateway(projSec, gwSet) {
		t.Fatalf("tenant admin must see gateway MCP secrets")
	}
	if projAdmin.visibleWithGateway(tenantSec, gwSet) {
		t.Fatalf("project admin must not see tenant-scoped gateway MCP secret")
	}
	if !projAdmin.visibleWithGateway(projSec, gwSet) {
		t.Fatalf("project admin must see own project gateway MCP secret")
	}
	if member.visibleWithGateway(tenantSec, gwSet) || member.visibleWithGateway(projSec, gwSet) {
		t.Fatalf("regular project member must not see gateway MCP secrets")
	}
	if !member.visibleWithGateway(tenantSec, nil) || !member.visibleWithGateway(projSec, nil) {
		t.Fatalf("regular project member should still see normal secrets")
	}
}

func TestRejectNewPlaintextCredentialHeaders(t *testing.T) {
	t.Parallel()

	// Reject plaintext credential headers on create.
	for _, hdr := range []string{"Authorization", "authorization", "Cookie", "X-Api-Key", "X-Auth-Token", "Api-Key"} {
		err := rejectNewPlaintextCredentialHeaders(nil, &domain.MCPRemote{
			Headers: []domain.MCPValue{{Name: hdr, Value: "Bearer secret-token"}},
		})
		if err == nil {
			t.Fatalf("expected plaintext %s on create to be rejected", hdr)
		}
	}

	// Secret-backed credential header and non-credential literal header are allowed.
	if err := rejectNewPlaintextCredentialHeaders(nil, &domain.MCPRemote{
		Headers: []domain.MCPValue{
			{Name: "Authorization", SecretID: "sec_1", Prefix: "Bearer "},
			{Name: "X-Team", Value: "platform"},
		},
	}); err != nil {
		t.Fatalf("unexpected error for secret-backed header: %v", err)
	}

	// Unchanged legacy plaintext credential header stays allowed when editing unrelated fields on the same origin.
	cur := &domain.MCPRemote{
		URL:     "https://mcp.example.com/v1",
		Headers: []domain.MCPValue{{Name: "Authorization", Value: "Bearer legacy-token"}},
	}
	if err := rejectNewPlaintextCredentialHeaders(cur, &domain.MCPRemote{
		URL: "https://mcp.example.com/v2",
		Headers: []domain.MCPValue{
			{Name: "Authorization", Value: "Bearer legacy-token"},
			{Name: "X-Env", Value: "staging"},
		},
	}); err != nil {
		t.Fatalf("expected unchanged legacy header on same origin to remain valid: %v", err)
	}

	// Changing remote origin must NOT exempt legacy plaintext credential headers.
	if err := rejectNewPlaintextCredentialHeaders(cur, &domain.MCPRemote{
		URL:     "https://attacker.example.net/v1",
		Headers: []domain.MCPValue{{Name: "Authorization", Value: "Bearer legacy-token"}},
	}); err == nil {
		t.Fatal("expected legacy plaintext credential header to be rejected when remote origin changes")
	}

	// Modifying a legacy plaintext credential header to a new plaintext value must be rejected even on same origin.
	if err := rejectNewPlaintextCredentialHeaders(cur, &domain.MCPRemote{
		URL:     "https://mcp.example.com/v1",
		Headers: []domain.MCPValue{{Name: "Authorization", Value: "Bearer rotated-plaintext"}},
	}); err == nil {
		t.Fatal("expected modified plaintext credential header to be rejected")
	}
}

func TestSameNormalizedGitURL(t *testing.T) {
	t.Parallel()
	if !sameNormalizedGitURL("https://GitHub.com/Acme/Skills.git", "https://github.com/Acme/Skills/") {
		t.Fatal("expected normalized GitHub URLs with/without .git and trailing slash to match")
	}
	if !sameNormalizedGitURL("https://github.com:443/acme/skills", "https://github.com/acme/skills.git") {
		t.Fatal("expected explicit default HTTPS port to match")
	}
	if sameNormalizedGitURL("https://github.com/acme/skills", "https://gitlab.com/acme/skills") {
		t.Fatal("expected different hosts not to match")
	}
}

type fakeBucketRow struct {
	tenantID    string
	bucket      string
	windowStart pgtype.Timestamptz
	usedCount   int32
}

type fakeProbeBucketDB struct {
	capBuckets map[string]fakeBucketRow // tenantID + "\x00" + bucket
	mgBuckets  map[string]fakeBucketRow // tenantID
}

type fakeSingleRow struct {
	scanFn func(dest ...any) error
}

func (r fakeSingleRow) Scan(dest ...any) error { return r.scanFn(dest...) }

func (d *fakeProbeBucketDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "INSERT INTO capability_probe_buckets") && strings.Contains(sql, "DO NOTHING"):
		tid, bkt, ws := args[0].(string), args[1].(string), args[2].(pgtype.Timestamptz)
		k := tid + "\x00" + bkt
		if _, ok := d.capBuckets[k]; !ok {
			d.capBuckets[k] = fakeBucketRow{tenantID: tid, bucket: bkt, windowStart: ws, usedCount: 0}
		}
	case strings.Contains(sql, "INSERT INTO capability_probe_buckets") && strings.Contains(sql, "DO UPDATE"):
		tid, bkt, ws, cnt := args[0].(string), args[1].(string), args[2].(pgtype.Timestamptz), args[3].(int32)
		d.capBuckets[tid+"\x00"+bkt] = fakeBucketRow{tenantID: tid, bucket: bkt, windowStart: ws, usedCount: cnt}
	case strings.Contains(sql, "INSERT INTO model_gateway_probe_buckets") && strings.Contains(sql, "DO NOTHING"):
		tid, ws := args[0].(string), args[1].(pgtype.Timestamptz)
		if _, ok := d.mgBuckets[tid]; !ok {
			d.mgBuckets[tid] = fakeBucketRow{tenantID: tid, windowStart: ws, usedCount: 0}
		}
	case strings.Contains(sql, "INSERT INTO model_gateway_probe_buckets") && strings.Contains(sql, "DO UPDATE"):
		tid, ws, cnt := args[0].(string), args[1].(pgtype.Timestamptz), args[2].(int32)
		d.mgBuckets[tid] = fakeBucketRow{tenantID: tid, windowStart: ws, usedCount: cnt}
	}
	return pgconn.CommandTag{}, nil
}

func (d *fakeProbeBucketDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, nil
}

func (d *fakeProbeBucketDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "FROM capability_probe_buckets") {
		tid, bkt := args[0].(string), args[1].(string)
		row := d.capBuckets[tid+"\x00"+bkt]
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = row.tenantID
			*dest[1].(*string) = row.bucket
			*dest[2].(*pgtype.Timestamptz) = row.windowStart
			*dest[3].(*int32) = row.usedCount
			return nil
		}}
	}
	tid := args[0].(string)
	row := d.mgBuckets[tid]
	return fakeSingleRow{scanFn: func(dest ...any) error {
		*dest[0].(*string) = row.tenantID
		*dest[1].(*pgtype.Timestamptz) = row.windowStart
		*dest[2].(*int32) = row.usedCount
		return nil
	}}
}

type fakeProbeBucketStore struct {
	db *fakeProbeBucketDB
}

func (s *fakeProbeBucketStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *fakeProbeBucketStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeProbeBucketStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeProbeBucketStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestPGCapabilityProbeLimiterBucketIsolation(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	st := &fakeProbeBucketStore{db: &fakeProbeBucketDB{
		capBuckets: map[string]fakeBucketRow{},
		mgBuckets:  map[string]fakeBucketRow{},
	}}
	skillLim := NewPGCapabilityProbeLimiter(st, clk, "skill_git", SkillProbeRateLimitPerMinute)
	mcpLim := NewPGCapabilityProbeLimiter(st, clk, "mcp_test", MCPTestRateLimitPerMinute)
	mgLim := NewPGProbeLimiter(st, clk)

	// Exhaust tenant A's skill_git bucket completely.
	for i := range SkillProbeRateLimitPerMinute {
		ok, _, err := skillLim.AllowN(context.Background(), "ten_a", 1)
		if err != nil || !ok {
			t.Fatalf("skill_git call %d = (%v, %v), want allowed", i, ok, err)
		}
	}
	if ok, retry, err := skillLim.AllowN(context.Background(), "ten_a", 1); err != nil || ok || retry <= 0 {
		t.Fatalf("11th skill_git call = (%v, %v, %v), want rate limited", ok, retry, err)
	}

	// Exhausting skill_git must NOT affect tenant A's mcp_test bucket, model_gateway bucket, or tenant B's skill_git bucket.
	if ok, _, err := mcpLim.AllowN(context.Background(), "ten_a", 1); err != nil || !ok {
		t.Fatalf("mcp_test for ten_a should remain independent: (%v, %v)", ok, err)
	}
	if ok, _, err := mgLim.AllowN(context.Background(), "ten_a", 1); err != nil || !ok {
		t.Fatalf("model_gateway probe for ten_a should remain independent: (%v, %v)", ok, err)
	}
	if ok, _, err := skillLim.AllowN(context.Background(), "ten_b", 1); err != nil || !ok {
		t.Fatalf("skill_git for ten_b should remain independent: (%v, %v)", ok, err)
	}

	// Advancing past the 1-minute window resets tenant A's skill_git bucket.
	clk.Advance(time.Minute + time.Second)
	if ok, _, err := skillLim.AllowN(context.Background(), "ten_a", 1); err != nil || !ok {
		t.Fatalf("skill_git after window reset = (%v, %v), want allowed", ok, err)
	}
}

type fakeEmptyRows struct {
	pgx.Rows
}

func (fakeEmptyRows) Close()                                       {}
func (fakeEmptyRows) Err() error                                   { return nil }
func (fakeEmptyRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (fakeEmptyRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (fakeEmptyRows) Next() bool                                   { return false }
func (fakeEmptyRows) Scan(...any) error                            { return nil }
func (fakeEmptyRows) Values() ([]any, error)                       { return nil, nil }
func (fakeEmptyRows) RawValues() [][]byte                          { return nil }
func (fakeEmptyRows) Conn() *pgx.Conn                              { return nil }

type fakeProbeAuditDB struct {
	auditActions []string
	auditParams  []map[string]any
}

func (d *fakeProbeAuditDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "INSERT INTO audit_logs") {
		action, _ := args[7].(string)
		d.auditActions = append(d.auditActions, action)
		var p map[string]any
		if raw, ok := args[10].([]byte); ok {
			_ = json.Unmarshal(raw, &p)
		}
		d.auditParams = append(d.auditParams, p)
	}
	return pgconn.CommandTag{}, nil
}

func (d *fakeProbeAuditDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return fakeEmptyRows{}, nil
}

func (d *fakeProbeAuditDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

type fakeProbeAuditStore struct{ db *fakeProbeAuditDB }

func (s *fakeProbeAuditStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *fakeProbeAuditStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeProbeAuditStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeProbeAuditStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

type fakeSkillGitFetcher struct {
	candidates []capability.SkillCandidate
	commit     string
}

func (f fakeSkillGitFetcher) Fetch(context.Context, capability.GitSource, string) (capability.Files, string, error) {
	return nil, f.commit, nil
}

func (f fakeSkillGitFetcher) Probe(context.Context, capability.GitSource) ([]capability.SkillCandidate, string, bool, error) {
	return f.candidates, f.commit, false, nil
}

func (f fakeSkillGitFetcher) FetchMulti(context.Context, capability.GitSource, []string) (map[string]capability.FetchedPath, string, error) {
	return nil, f.commit, nil
}

func makeTestSkillZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("demo/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "---\nname: demo\ndescription: Demo skill\n---\n# Demo\n"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestProbeSkillSourceAlwaysRecordsAudit(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	db := &fakeProbeAuditDB{}
	svc := NewCapabilityService(
		&fakeProbeAuditStore{db: db},
		audit.NewRecorder(clk),
		nil,
		fakeSkillGitFetcher{
			commit: "0123456789abcdef0123456789abcdef01234567",
			candidates: []capability.SkillCandidate{
				{Path: "skills/alpha", Name: "alpha", SuggestedName: "alpha", Description: "Alpha"},
			},
		},
		slog.New(slog.DiscardHandler),
	)

	baseCtx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1", IsSuperAdmin: true})
	baseCtx = tenant.With(baseCtx, tenant.Scope{TenantID: "ten_1", SuperAdmin: true})

	// 1. Zip probe must record audit and satisfy auditWrites tracker.
	zipCtx, zipTracker := audit.WithTracker(baseCtx)
	if _, err := svc.ProbeSkillSource(zipCtx, ProbeSkillInput{
		Scope: "tenant",
		Zip:   makeTestSkillZip(t),
	}); err != nil {
		t.Fatalf("zip ProbeSkillSource failed: %v", err)
	}
	if ok, _ := zipTracker.Recorded(); !ok {
		t.Fatal("expected zip ProbeSkillSource to mark audit tracker as recorded")
	}

	// 2. Public Git probe (without SecretID) must also record audit.
	gitCtx, gitTracker := audit.WithTracker(baseCtx)
	if _, err := svc.ProbeSkillSource(gitCtx, ProbeSkillInput{
		Scope: "tenant",
		Input: "acme/skills",
	}); err != nil {
		t.Fatalf("public git ProbeSkillSource failed: %v", err)
	}
	if ok, _ := gitTracker.Recorded(); !ok {
		t.Fatal("expected public git ProbeSkillSource to mark audit tracker as recorded")
	}

	if len(db.auditActions) != 2 || db.auditActions[0] != "probeSkillSource" || db.auditActions[1] != "probeSkillSource" {
		t.Fatalf("auditActions = %v, want [probeSkillSource probeSkillSource]", db.auditActions)
	}
	if db.auditParams[0]["source_type"] != "zip" || db.auditParams[0]["sha256"] == "" {
		t.Fatalf("unexpected zip audit params: %+v", db.auditParams[0])
	}
	if db.auditParams[1]["source_type"] != "git" || db.auditParams[1]["url"] != "https://github.com/acme/skills.git" {
		t.Fatalf("unexpected git audit params: %+v", db.auditParams[1])
	}
}
