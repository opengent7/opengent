package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type stubBreakGlassRuntime struct {
	revokeCalls int
	revokeErr   error
	abortCalls  int
	abortErr    error
}

func (s *stubBreakGlassRuntime) IssueBreakGlassPairing(context.Context, sqlc.AgentInstance, []string, string) (runtimeagent.Pairing, error) {
	return runtimeagent.Pairing{}, nil
}

func (s *stubBreakGlassRuntime) RevokeBreakGlassSessions(context.Context, sqlc.AgentInstance, string) error {
	s.revokeCalls++
	return s.revokeErr
}

func (s *stubBreakGlassRuntime) AbortBreakGlassPairing(context.Context, sqlc.AgentInstance, string) error {
	s.abortCalls++
	return s.abortErr
}

type fakeBreakGlassDB struct {
	backoffCalls     int
	markRevokedCalls int
}

func (f *fakeBreakGlassDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "revoke_next_attempt_at") && !strings.Contains(sql, "sessions_revoked = true"):
		f.backoffCalls++
	case strings.Contains(sql, "sessions_revoked = true"):
		f.markRevokedCalls++
	default:
		return pgconn.CommandTag{}, errors.New("unexpected Exec: " + sql)
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (f *fakeBreakGlassDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (f *fakeBreakGlassDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if strings.Contains(query, "GetRuntimeVersionByID") {
		return runtimeVersionTestRow{}
	}
	return instanceErrorRow{err: pgx.ErrNoRows}
}

type mockScopeStore struct {
	q *sqlc.Queries
}

func (m *mockScopeStore) Queries() *sqlc.Queries { return m.q }

func (m *mockScopeStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(m.q)
}

func (m *mockScopeStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(m.q)
}

func (m *mockScopeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(m.q, nil)
}

func TestBreakGlassRevokeSessionsRetainsPendingWorkWhileOffline(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name               string
		state              domain.InstanceState
		alreadyRevoked     bool
		expectBackoff      int
		expectMarkRevoked  int
		expectRuntimeCalls int
	}{
		{
			name:          "stopped instance defers initial revocation",
			state:         domain.StateStopped,
			expectBackoff: 1,
		},
		{
			name:          "hibernated instance defers initial revocation",
			state:         domain.StateHibernated,
			expectBackoff: 1,
		},
		{
			name:           "hibernated instance defers due legacy resweep",
			state:          domain.StateHibernated,
			alreadyRevoked: true,
			expectBackoff:  1,
		},
		{
			name:              "purged instance completes durable destruction immediately",
			state:             domain.StatePurged,
			expectMarkRevoked: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeBreakGlassDB{}
			rt := &stubBreakGlassRuntime{}
			svc := &BreakGlassService{
				store:   &mockScopeStore{q: sqlc.New(db)},
				clock:   fixedClock(now),
				runtime: rt,
			}
			grant := sqlc.BreakGlassGrant{
				ID: accessTestGrantID, Kind: domain.GrantKindShare,
				TenantID:        "tnt_1",
				InstanceID:      "ins_1",
				SessionsRevoked: tc.alreadyRevoked,
			}
			inst := sqlc.AgentInstance{
				ID:       "ins_1",
				TenantID: "tnt_1",
				State:    string(tc.state),
			}
			svc.revokeSessions(context.Background(), grant, inst)
			if rt.revokeCalls != tc.expectRuntimeCalls {
				t.Fatalf("runtime revoke calls = %d, want %d", rt.revokeCalls, tc.expectRuntimeCalls)
			}
			if db.backoffCalls != tc.expectBackoff {
				t.Fatalf("backoff calls = %d, want %d", db.backoffCalls, tc.expectBackoff)
			}
			if db.markRevokedCalls != tc.expectMarkRevoked {
				t.Fatalf("mark revoked calls = %d, want %d", db.markRevokedCalls, tc.expectMarkRevoked)
			}
		})
	}

	for _, tc := range []struct {
		name              string
		state             domain.InstanceState
		expectBackoff     int
		expectMarkRevoked int
	}{
		{name: "nil runtime on running instance defers with backoff", state: domain.StateRunning, expectBackoff: 1},
		{name: "nil runtime on stopped instance defers with backoff", state: domain.StateStopped, expectBackoff: 1},
		{name: "nil runtime on purged instance still completes", state: domain.StatePurged, expectMarkRevoked: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeBreakGlassDB{}
			svc := &BreakGlassService{
				store:   &mockScopeStore{q: sqlc.New(db)},
				clock:   fixedClock(now),
				runtime: nil,
			}
			grant := sqlc.BreakGlassGrant{ID: accessTestGrantID, Kind: domain.GrantKindShare, TenantID: "tnt_1", InstanceID: "ins_1"}
			inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", State: string(tc.state)}
			svc.revokeSessions(context.Background(), grant, inst)
			if db.backoffCalls != tc.expectBackoff {
				t.Fatalf("backoff calls = %d, want %d", db.backoffCalls, tc.expectBackoff)
			}
			if db.markRevokedCalls != tc.expectMarkRevoked {
				t.Fatalf("mark revoked calls = %d, want %d", db.markRevokedCalls, tc.expectMarkRevoked)
			}
		})
	}
}

func TestBreakGlassRevokeSessionsRequiresExactLabelAndKnownRuntime(t *testing.T) {
	for _, tc := range []struct{ name, id, kind, tenant string }{
		{"invalid ID", "bad", domain.GrantKindShare, "tnt_1"},
		{"unknown kind", accessTestGrantID, "owner", "tnt_1"},
		{"different tenant", accessTestGrantID, domain.GrantKindShare, "tnt_2"},
		{"unconfirmed runtime capability", accessTestGrantID, domain.GrantKindShare, "tnt_1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeBreakGlassDB{}
			rt := &stubBreakGlassRuntime{}
			svc := &BreakGlassService{store: &mockScopeStore{q: sqlc.New(db)}, clock: fixedClock(time.Now()), runtime: rt}
			grant := sqlc.BreakGlassGrant{ID: tc.id, Kind: tc.kind, TenantID: tc.tenant, InstanceID: "ins_1"}
			inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), RuntimeVersionID: "rtv_1"}
			svc.revokeSessions(t.Context(), grant, inst)
			if db.backoffCalls != 1 || db.markRevokedCalls != 0 || rt.revokeCalls != 0 {
				t.Fatal("unconfirmed label or capability must remain pending without revoking other sessions")
			}
		})
	}
}
