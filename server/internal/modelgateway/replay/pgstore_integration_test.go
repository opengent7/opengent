//go:build integration

package replay

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

func TestPGSessionStoreSurvivesGatewayRestartAndEnforcesRLS(t *testing.T) {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	url, terminate, err := storetest.StartPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(terminate)
	if err := store.Migrate(ctx, url, logger); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, url, 5, "opengent_app")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	planID := ids.New(ids.Plan)
	tnt1 := ids.New(ids.Tenant)
	tnt2 := ids.New(ids.Tenant)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, planID, "p-"+planID[4:10]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T1', $3)`, tnt1, "t1-"+tnt1[4:10], planID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id) VALUES ($1, $2, 'T2', $3)`, tnt2, "t2-"+tnt2[4:10], planID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	f, digest := sampleGateBFixture(t)
	pgStore := NewPGSessionStore(db)
	key := SessionKey{TenantID: tnt1, VerificationRunID: "rvf_pg_01", InstanceCertID: "cert_pg_01"}
	p1 := New(Options{Sessions: pgStore, Fixtures: []Fixture{f}})
	sctx := WithSessionContext(ctx, SessionContext{Key: key, FixtureDigest: digest})

	// Step 0 on Gateway instance #1.
	w0 := httptest.NewRecorder()
	if _, err := p1.Call(sctx, modelgateway.CallRequest{
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"model":"gpt-replay","messages":[{"role":"user","content":"step0"}]}`),
	}, w0); err != nil || w0.Code != http.StatusOK {
		t.Fatalf("step 0: code=%d err=%v", w0.Code, err)
	}

	// Simulate T3 restart + brand-new Gateway instance #2 backed by PostgreSQL.
	if _, err := pgStore.RecordT3Restart(ctx, key); err != nil {
		t.Fatalf("RecordT3Restart: %v", err)
	}
	p2 := New(Options{Sessions: NewPGSessionStore(db), Fixtures: []Fixture{f}})
	w1 := httptest.NewRecorder()
	if _, err := p2.Call(sctx, modelgateway.CallRequest{
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"model":"gpt-replay","messages":[{"role":"user","content":"step1"}]}`),
	}, w1); err != nil || w1.Code != http.StatusOK {
		t.Fatalf("step 1 after restart: code=%d err=%v", w1.Code, err)
	}

	st, err := pgStore.GetSession(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateCompletion(st, f); err != nil {
		t.Fatalf("ValidateCompletion after PG restart: %v", err)
	}

	// RLS check: tenant 2 must NEVER see tenant 1's replay verification session.
	if _, err := pgStore.GetSession(ctx, SessionKey{
		TenantID: tnt2, VerificationRunID: key.VerificationRunID, InstanceCertID: key.InstanceCertID,
	}); err == nil {
		t.Fatal("RLS violation: tenant 2 read tenant 1 replay session")
	}
}
