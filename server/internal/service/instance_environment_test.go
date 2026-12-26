package service

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type envGateFakeDB struct {
	rollout   string
	resyncSeq int64
	err       error
	queries   atomic.Int64
	onQuery   func()
}

func (d *envGateFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (d *envGateFakeDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}

func (d *envGateFakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	d.queries.Add(1)
	if d.onQuery != nil {
		d.onQuery()
	}
	if !strings.Contains(query, "-- name: GetEnvironmentIDRolloutState ") {
		return fakeSingleRow{scanFn: func(...any) error {
			return errors.New("unexpected query: " + query)
		}}
	}
	return fakeSingleRow{scanFn: func(dest ...any) error {
		if d.err != nil {
			return d.err
		}
		*dest[0].(*string) = d.rollout
		*dest[1].(*int64) = d.resyncSeq
		return nil
	}}
}

type envGateRTTStore struct {
	db              *envGateFakeDB
	withScopeCalls  atomic.Int64
	withScopeTxCall atomic.Int64
	directQueries   atomic.Int64
	rtts            atomic.Int64
}

func (s *envGateRTTStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *envGateRTTStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.rtts.Add(1)
	err := fn(sqlc.New(&envGateCountingDBTX{db: s.db, onCall: func() { s.rtts.Add(1) }}))
	if err == nil {
		s.rtts.Add(1)
	}
	return err
}

func (s *envGateRTTStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCall.Add(1)
	s.rtts.Add(2)
	err := fn(sqlc.New(&envGateCountingDBTX{db: s.db, onCall: func() { s.rtts.Add(1) }}), nil)
	if err == nil {
		s.rtts.Add(1)
	}
	return err
}

func (s *envGateRTTStore) Queries() *sqlc.Queries {
	return sqlc.New(&envGateCountingDBTX{
		db: s.db,
		onCall: func() {
			s.directQueries.Add(1)
			s.rtts.Add(1)
		},
	})
}

type envGateCountingDBTX struct {
	db     sqlc.DBTX
	onCall func()
}

func (c *envGateCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *envGateCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *envGateCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

func TestEnvironmentGateDirectQueryAndStateMapping(t *testing.T) {
	t.Parallel()

	t.Run("complete_with_env_domain", func(t *testing.T) {
		t.Parallel()
		db := &envGateFakeDB{rollout: domain.EnvironmentIDRolloutComplete, resyncSeq: 77}
		st := &envGateRTTStore{db: db}
		svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{
			EnvDomain: "env.example.com",
		})

		gate, err := svc.EnvironmentGate(context.Background())
		require.NoError(t, err)
		require.Equal(t, int64(0), st.withScopeCalls.Load(), "EnvironmentGate must not open a WithScope transaction")
		require.Equal(t, int64(0), st.withScopeTxCall.Load(), "EnvironmentGate must not open a WithScopeTx transaction")
		require.Equal(t, int64(1), st.directQueries.Load(), "EnvironmentGate must issue 1 direct Queries() call")
		require.Equal(t, int64(1), db.queries.Load())
		require.Equal(t, int64(1), st.rtts.Load(), "EnvironmentGate must complete in 1 DB RTT (down from 3)")

		require.True(t, gate.Complete())
		require.True(t, gate.Matches(EnvironmentGate{rollout: domain.EnvironmentIDRolloutComplete, resyncSeq: 77}))
		require.False(t, gate.Matches(EnvironmentGate{rollout: domain.EnvironmentIDRolloutComplete, resyncSeq: 78}))
		require.False(t, gate.Matches(gate.Pending()))

		view := newInstanceView(sqlc.AgentInstance{
			ID:                  "ins_01abc",
			EnvironmentIDStatus: "applied",
		})
		env := gate.For(view)
		require.Equal(t, envid.ForInstance("ins_01abc"), env.ID)
		require.Equal(t, "applied", env.Status)
		require.False(t, env.Pending)
		require.Equal(t, "https://ins_01abc.env.example.com", env.URL)
	})

	t.Run("pending_without_env_domain", func(t *testing.T) {
		t.Parallel()
		db := &envGateFakeDB{rollout: domain.EnvironmentIDRolloutPending, resyncSeq: 12}
		st := &envGateRTTStore{db: db}
		svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{})

		gate, err := svc.EnvironmentGate(context.Background())
		require.NoError(t, err)
		require.Equal(t, int64(0), st.withScopeCalls.Load())
		require.Equal(t, int64(1), st.directQueries.Load())
		require.Equal(t, int64(1), st.rtts.Load())
		require.False(t, gate.Complete())

		view := newInstanceView(sqlc.AgentInstance{
			ID:                  "ins_01xyz",
			EnvironmentIDStatus: "applied",
		})
		env := gate.For(view)
		require.Equal(t, domain.EnvironmentIDConfirming, env.Status)
		require.True(t, env.Pending)
		require.Empty(t, env.URL)
	})
}

func TestEnvironmentGateErrorPropagation(t *testing.T) {
	t.Parallel()
	boom := errors.New("connection refused")
	db := &envGateFakeDB{err: boom}
	st := &envGateRTTStore{db: db}
	svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{})

	gate, err := svc.EnvironmentGate(context.Background())
	require.Error(t, err)
	require.ErrorIs(t, err, boom)
	require.Contains(t, err.Error(), "read environment id rollout")
	require.Equal(t, EnvironmentGate{}, gate)
	require.Equal(t, int64(0), st.withScopeCalls.Load())
	require.Equal(t, int64(1), st.directQueries.Load())
	require.Equal(t, int64(1), st.rtts.Load())
}

func BenchmarkEnvironmentGate(b *testing.B) {
	db := &envGateFakeDB{rollout: domain.EnvironmentIDRolloutComplete, resyncSeq: 42}
	st := &envGateRTTStore{db: db}
	svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{EnvDomain: "env.example.com"})
	ctx := context.Background()

	b.ResetTimer()
	for range b.N {
		if _, err := svc.EnvironmentGate(ctx); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
	b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "txs/op")
	b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
}
