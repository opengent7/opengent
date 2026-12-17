package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestBackendCostRetryBackoff(t *testing.T) {
	if got := backendCostRetryBackoff(0, 1); got != 0 {
		t.Fatalf("interval=0 backoff = %v, want 0", got)
	}
	want := []time.Duration{
		15 * time.Minute,
		30 * time.Minute,
		time.Hour,
		2 * time.Hour,
		4 * time.Hour,
		6 * time.Hour,
		6 * time.Hour,
	}
	for i, w := range want {
		if got := backendCostRetryBackoff(time.Hour, int32(i+1)); got != w { //nolint:gosec // small test index
			t.Fatalf("failures=%d backoff = %v, want %v", i+1, got, w)
		}
	}
	if got := backendCostRetryBackoff(5*time.Minute, 1); got != 5*time.Minute {
		t.Fatalf("short interval first retry = %v, want 5m", got)
	}
}

func TestMemberVersionAllowedParity(t *testing.T) {
	candidates := []domain.AgentVersionCandidate{
		{ID: "av_10", Version: "1.0.0", Status: domain.AgentVersionPublished, Channel: "stable"},
		{ID: "av_11", Version: "1.1.0", Status: domain.AgentVersionPublished, Channel: "stable"},
		{ID: "av_20b", Version: "2.0.0-beta.1", Status: domain.AgentVersionPublished, Channel: "beta"},
		{ID: "av_compat", Version: "1.2.0", Status: domain.AgentVersionPublished, Channel: "stable", CompatibleRuntime: ">=rt-99.0.0"},
	}

	if memberVersionAllowed(candidates, "av_20b", "2.0.0-beta.1", "", "", "", "stable", "rt-1.0.0", "") {
		t.Fatal("stable tenant must reject beta version")
	}
	if !memberVersionAllowed(candidates, "av_20b", "2.0.0-beta.1", "", "", "", "beta", "rt-1.0.0", "") {
		t.Fatal("beta tenant must allow beta version")
	}
	if memberVersionAllowed(candidates, "av_11", "1.1.0", "", "", "av_10", "stable", "rt-1.0.0", "") {
		t.Fatal("tenant with pinned_version av_10 must reject non-pinned av_11")
	}
	if !memberVersionAllowed(candidates, "av_10", "1.0.0", "", "", "av_10", "stable", "rt-1.0.0", "") {
		t.Fatal("tenant with pinned_version av_10 must allow av_10")
	}
	if memberVersionAllowed(candidates, "av_compat", "1.2.0", "", "", "", "stable", "rt-1.0.0", "") {
		t.Fatal("version incompatible with runtime must be rejected")
	}
	if !memberVersionAllowed(candidates, "av_11", "1.1.0", ">=1.0.0 <2.0.0", ">=1.1.0", "", "stable", "rt-1.0.0", "") {
		t.Fatal("in-range compatible stable version must be allowed")
	}
}

func TestSanitizeEphemeralErrorRedactsAndPreservesUTF8(t *testing.T) {
	raw := "delete failed: Authorization: Bearer super_secret_token_value_1234567890 url=https://alice:hunter2secret@api.example.com/v1 " +
		strings.Repeat("中文故障描述🚀", 40)
	got := sanitizeEphemeralError(errors.New(raw), 500)
	if !utf8.ValidString(got) {
		t.Fatalf("sanitized error is not valid UTF-8: %q", got)
	}
	if len(got) > 500 {
		t.Fatalf("sanitized error length %d > 500", len(got))
	}
	for _, leaked := range []string{"super_secret_token_value_1234567890", "hunter2secret"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("sanitized error leaked secret %q: %s", leaked, got)
		}
	}
	if !strings.Contains(got, domain.RedactedMarker) {
		t.Fatalf("expected redaction marker in %q", got)
	}

	// handleFailure on retryable attempt must also redact returned errors containing secrets (R1-01/F-02).
	var logBuf bytes.Buffer
	sweeper := &EphemeralLeaseSweeper{
		maxAttempts: 5,
		logger:      slog.New(slog.NewTextHandler(&logBuf, nil)),
	}
	_, retErr := sweeper.handleFailure(context.Background(), store.Scope{TenantID: "tnt_1"}, sqlc.EphemeralInstanceLease{
		ID: "eel_1", TenantID: "tnt_1", InstanceID: "ins_1", DeleteAttempts: 1,
	}, errors.New(raw))
	if retErr == nil {
		t.Fatal("expected retryable error from handleFailure")
	}
	for _, leaked := range []string{"super_secret_token_value_1234567890", "hunter2secret"} {
		if strings.Contains(retErr.Error(), leaked) {
			t.Fatalf("handleFailure returned raw secret %q: %s", leaked, retErr.Error())
		}
	}
}

type auditCapturingDB struct {
	sqlc.DBTX
	auditErr           error
	queryRowCount      int
	auditTenants       []pgtype.Text
	auditActorTypes    []string
	auditActorIDs      []string
	auditActions       []string
	auditResourceTypes []string
	auditResourceIDs   []string
	auditParams        [][]byte
}

func (db *auditCapturingDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "INSERT INTO audit_logs") {
		if db.auditErr != nil {
			return pgconn.CommandTag{}, db.auditErr
		}
		if len(args) >= 11 {
			if tid, ok := args[1].(pgtype.Text); ok {
				db.auditTenants = append(db.auditTenants, tid)
			}
			if at, ok := args[2].(string); ok {
				db.auditActorTypes = append(db.auditActorTypes, at)
			}
			if aid, ok := args[3].(string); ok {
				db.auditActorIDs = append(db.auditActorIDs, aid)
			}
			if act, ok := args[7].(string); ok {
				db.auditActions = append(db.auditActions, act)
			}
			if rt, ok := args[8].(string); ok {
				db.auditResourceTypes = append(db.auditResourceTypes, rt)
			}
			if rid, ok := args[9].(string); ok {
				db.auditResourceIDs = append(db.auditResourceIDs, rid)
			}
			if raw, ok := args[10].([]byte); ok {
				db.auditParams = append(db.auditParams, append([]byte(nil), raw...))
			}
		}
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (db *auditCapturingDB) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	db.queryRowCount++
	return fakeSingleRow{scanFn: func(...any) error {
		// CreateModelGatewaySecret / RotateModelGatewaySecret / SetInstanceResolvedAgentVersions return a row; zero values suffice.
		return nil
	}}
}

func TestGatewaySecretAuditRecordsTenantIDWithoutRequestScope(t *testing.T) {
	box, err := secret.New([]byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	svc := NewModelGatewayService(nil, audit.NewRecorder(clk), box)
	db := &auditCapturingDB{}
	q := sqlc.New(db)

	// Bare background context with no tenant.Scope simulates background sweepers (A-09).
	ctx := context.Background()
	secID, err := svc.newGatewaySecretWithLast4(ctx, q, "tnt_bg", "", "acct_1", domain.SecretPurposeUpstreamOAuth, `{"access_token":"tok"}`, "1234", "subscription:chatgpt")
	if err != nil {
		t.Fatalf("newGatewaySecretWithLast4: %v", err)
	}
	if err := svc.rotateGatewaySecretWithLast4(ctx, q, "tnt_bg", secID, domain.SecretPurposeUpstreamOAuth, `{"access_token":"tok2"}`, "5678", "subscription:chatgpt"); err != nil {
		t.Fatalf("rotateGatewaySecretWithLast4: %v", err)
	}
	if err := svc.deleteGatewaySecrets(ctx, q, "tnt_bg", secID); err != nil {
		t.Fatalf("deleteGatewaySecrets: %v", err)
	}
	if len(db.auditTenants) != 3 {
		t.Fatalf("captured %d audits, want 3 (%v)", len(db.auditTenants), db.auditActions)
	}
	for i, tid := range db.auditTenants {
		if !tid.Valid || tid.String != "tnt_bg" {
			t.Fatalf("audit[%d] (%s) tenant_id = %+v, want valid tnt_bg", i, db.auditActions[i], tid)
		}
	}
}

func TestPersistResolvedAgentVersionsAuditsAndRollsBackOnError(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC))
	rec := audit.NewRecorder(clk)
	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1"}

	// 1. Unchanged versions must be a no-op (no DB write, no audit).
	dbNoop := &auditCapturingDB{}
	qNoop := sqlc.New(dbNoop)
	if err := persistResolvedAgentVersions(context.Background(), qNoop, rec, inst, "agent_package",
		map[string]string{"codex": "1.0.0"}, map[string]string{"codex": "1.0.0"}); err != nil {
		t.Fatalf("no-op persistResolvedAgentVersions: %v", err)
	}
	if dbNoop.queryRowCount != 0 || len(dbNoop.auditActions) != 0 {
		t.Fatalf("no-op wrote queryRows=%d audits=%d, want 0/0", dbNoop.queryRowCount, len(dbNoop.auditActions))
	}

	// 2. Changed versions must update the row and record a system audit entry in the same tx.
	db := &auditCapturingDB{}
	q := sqlc.New(db)
	if err := persistResolvedAgentVersions(context.Background(), q, rec, inst, "agent_package",
		map[string]string{"codex": "1.0.0"}, map[string]string{"codex": "1.1.0"}); err != nil {
		t.Fatalf("persistResolvedAgentVersions: %v", err)
	}
	if db.queryRowCount != 1 || len(db.auditActions) != 1 {
		t.Fatalf("wrote queryRows=%d audits=%d, want 1/1", db.queryRowCount, len(db.auditActions))
	}
	if !db.auditTenants[0].Valid || db.auditTenants[0].String != "tnt_1" {
		t.Fatalf("tenant_id = %+v, want tnt_1", db.auditTenants[0])
	}
	if db.auditActorTypes[0] != audit.ActorSystem || db.auditActorIDs[0] != "system" {
		t.Fatalf("actor = (%q, %q), want (%q, %q)", db.auditActorTypes[0], db.auditActorIDs[0], audit.ActorSystem, "system")
	}
	if db.auditActions[0] != "syncInstanceResolvedAgentVersions" || db.auditResourceTypes[0] != "instance" || db.auditResourceIDs[0] != "ins_1" {
		t.Fatalf("audit target = (%q, %q, %q)", db.auditActions[0], db.auditResourceTypes[0], db.auditResourceIDs[0])
	}
	var params map[string]any
	if err := json.Unmarshal(db.auditParams[0], &params); err != nil {
		t.Fatalf("unmarshal audit params: %v", err)
	}
	if params["source"] != "agent_package" {
		t.Fatalf("params.source = %v, want agent_package", params["source"])
	}

	// 3. Audit failure must propagate an error so the enclosing WithScope transaction rolls back.
	auditBoom := errors.New("audit insert failed")
	dbFail := &auditCapturingDB{auditErr: auditBoom}
	qFail := sqlc.New(dbFail)
	err := persistResolvedAgentVersions(context.Background(), qFail, rec, inst, "cli_override",
		map[string]string{"codex": "1.0.0"}, map[string]string{"codex": "1.2.0"})
	if !errors.Is(err, auditBoom) {
		t.Fatalf("err = %v, want errors.Is(_, auditBoom)", err)
	}
}
