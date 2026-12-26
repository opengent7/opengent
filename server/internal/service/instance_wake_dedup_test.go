package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type wakeDedupFakeDriver struct {
	caps provider.Capabilities
}

func (d wakeDedupFakeDriver) Capabilities() provider.Capabilities { return d.caps }

func (d wakeDedupFakeDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

type wakeDedupFakeDB struct {
	instances      []sqlc.AgentInstance
	sandboxConfigs map[string]sqlc.TargetSandboxConfig
	wakeSamples    []sqlc.ListWakeSamplesRow
	classes        []sqlc.InstanceClass
	policies       []sqlc.LifecyclePolicy
	projectRoles   map[string]string
	rollout        string
	resyncSeq      int64
}

func (d *wakeDedupFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d *wakeDedupFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListInstancesPage "):
		return newPR9StructRows(d.instances), nil
	case strings.Contains(query, "-- name: ListTargetSandboxConfigsByTargets "):
		targetIDs := args[1].([]string)
		out := make([]sqlc.TargetSandboxConfig, 0, len(targetIDs))
		for _, tid := range targetIDs {
			if cfg, ok := d.sandboxConfigs[tid]; ok {
				out = append(out, cfg)
			}
		}
		return newPR9StructRows(out), nil
	case strings.Contains(query, "-- name: ListWakeSamples "):
		targetIDs := args[0].([]string)
		out := make([]sqlc.ListWakeSamplesRow, 0, len(d.wakeSamples))
		for _, r := range d.wakeSamples {
			if slices.Contains(targetIDs, r.TargetID) {
				out = append(out, r)
			}
		}
		return newPR9StructRows(out), nil
	case strings.Contains(query, "-- name: ListInstanceClasses "):
		return newPR9StructRows(d.classes), nil
	case strings.Contains(query, "-- name: ListLifecyclePolicies "):
		return newPR9StructRows(d.policies), nil
	case strings.Contains(query, "-- name: ListLifecyclePolicyLayers "):
		return fakeEmptyRows{}, nil
	default:
		return fakeEmptyRows{}, nil
	}
}

func (d *wakeDedupFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetInstance "):
		id := args[1].(string)
		for _, inst := range d.instances {
			if inst.ID == id {
				return pr9StructRow[sqlc.AgentInstance]{item: inst}
			}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(query, "-- name: GetTargetSandboxConfig "):
		tid := args[1].(string)
		if cfg, ok := d.sandboxConfigs[tid]; ok {
			return pr9StructRow[sqlc.TargetSandboxConfig]{item: cfg}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(query, "-- name: GetEnvironmentIDRolloutState "):
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = d.rollout
			*dest[1].(*int64) = d.resyncSeq
			return nil
		}}
	case strings.Contains(query, "-- name: GetProjectMemberRole "):
		pid := args[1].(string)
		if role, ok := d.projectRoles[pid]; ok {
			return fakeSingleRow{scanFn: func(dest ...any) error {
				*dest[0].(*string) = role
				return nil
			}}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(query, "-- name: GetInstanceClassByKey "):
		key := args[1].(string)
		for _, c := range d.classes {
			if c.Key == key {
				return pr9StructRow[sqlc.InstanceClass]{item: c}
			}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(query, "-- name: GetTenantSettings "), strings.Contains(query, "-- name: GetTenantSecurityPolicy "):
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte(`{}`)
			return nil
		}}
	default:
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	}
}

type wakeDedupRTTStore struct {
	db                   sqlc.DBTX
	rttDelay             time.Duration
	mu                   sync.Mutex
	scopes               []store.Scope
	byName               map[string]int64
	txCount              atomic.Int64
	queries              atomic.Int64
	sandboxConfigQueries atomic.Int64
	rtts                 atomic.Int64
}

func newWakeDedupRTTStore(db sqlc.DBTX, rttDelay time.Duration) *wakeDedupRTTStore {
	return &wakeDedupRTTStore{
		db:       db,
		rttDelay: rttDelay,
		byName:   map[string]int64{},
	}
}

func (s *wakeDedupRTTStore) tickRTT() {
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
}

func (s *wakeDedupRTTStore) recordQuery(sql string) {
	s.queries.Add(1)
	s.tickRTT()
	name := sql
	if first, _, ok := strings.Cut(sql, "\n"); ok {
		name = strings.TrimSpace(strings.TrimPrefix(first, "-- name:"))
		if n, _, ok := strings.Cut(name, " "); ok {
			name = n
		}
	}
	if name == "GetTargetSandboxConfig" || name == "ListTargetSandboxConfigsByTargets" {
		s.sandboxConfigQueries.Add(1)
	}
	s.mu.Lock()
	s.byName[name]++
	s.mu.Unlock()
}

func (s *wakeDedupRTTStore) queryCount(name string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byName[name]
}

type wakeDedupCountingDBTX struct {
	parent *wakeDedupRTTStore
	db     sqlc.DBTX
}

func (c *wakeDedupCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.parent.recordQuery(sql)
	return c.db.Exec(ctx, sql, args...)
}

func (c *wakeDedupCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.parent.recordQuery(sql)
	return c.db.Query(ctx, sql, args...)
}

func (c *wakeDedupCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.parent.recordQuery(sql)
	return c.db.QueryRow(ctx, sql, args...)
}

func (s *wakeDedupRTTStore) Queries() *sqlc.Queries {
	return sqlc.New(&wakeDedupCountingDBTX{parent: s, db: s.db})
}

func (s *wakeDedupRTTStore) WithTx(ctx context.Context, fn func(*sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *wakeDedupRTTStore) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (s *wakeDedupRTTStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.txCount.Add(1)
	s.mu.Lock()
	s.scopes = append(s.scopes, scope)
	s.mu.Unlock()
	s.tickRTT()
	err := fn(s.Queries(), nil)
	if err == nil {
		s.tickRTT()
	}
	return err
}

func newWakeDedupTargetService() *TargetService {
	ts := &TargetService{}
	ts.SetSandboxDrivers(map[string]SandboxDriver{
		"stop_drv": wakeDedupFakeDriver{caps: provider.Capabilities{
			Access:    provider.AccessInstanceTunnel,
			Hibernate: provider.HibernateStop,
		}},
		"pause_drv": wakeDedupFakeDriver{caps: provider.Capabilities{
			Access:    provider.AccessInstanceTunnel,
			Hibernate: provider.HibernatePause,
		}},
		"none_drv": wakeDedupFakeDriver{caps: provider.Capabilities{
			Access:    provider.AccessInstanceTunnel,
			Hibernate: "none",
		}},
	})
	return ts
}

type wakeCallbackCounters struct {
	capsSingle atomic.Int64
	capsBatch  atomic.Int64
	wakeSingle atomic.Int64
	wakeBatch  atomic.Int64
}

func wireInstanceServiceWithTargets(svc *InstanceService, ts *TargetService, wireCaps bool) *wakeCallbackCounters {
	c := &wakeCallbackCounters{}
	if wireCaps {
		svc.SetSandboxCapabilities(func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (provider.Capabilities, bool, error) {
			c.capsSingle.Add(1)
			return ts.SandboxCapabilities(ctx, q, tenantID, targetID)
		})
		svc.SetSandboxCapabilitiesBatch(func(ctx context.Context, q *sqlc.Queries, tenantID string, targetIDs []string) (map[string]provider.Capabilities, error) {
			c.capsBatch.Add(1)
			return ts.SandboxCapabilitiesByTargets(ctx, q, tenantID, targetIDs)
		})
	}
	svc.SetSandboxWakeKind(func(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (string, error) {
		c.wakeSingle.Add(1)
		return ts.SandboxWakeKind(ctx, q, tenantID, targetID)
	})
	svc.SetSandboxWakeKindBatch(func(ctx context.Context, q *sqlc.Queries, tenantID string, targetIDs []string) (map[string]string, error) {
		c.wakeBatch.Add(1)
		return ts.SandboxWakeKindsByTargets(ctx, q, tenantID, targetIDs)
	})
	return c
}

func makeWakeSamples(targetID, wakeKind string, durationsUs ...int64) []sqlc.ListWakeSamplesRow {
	rows := make([]sqlc.ListWakeSamplesRow, 0, len(durationsUs))
	for _, d := range durationsUs {
		rows = append(rows, sqlc.ListWakeSamplesRow{TargetID: targetID, WakeKind: wakeKind, DurationUs: d})
	}
	return rows
}

func buildWakeDedupFixture() *wakeDedupFakeDB {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := &wakeDedupFakeDB{
		rollout:      domain.EnvironmentIDRolloutComplete,
		resyncSeq:    11,
		projectRoles: map[string]string{"prj_1": "project_member"},
		sandboxConfigs: map[string]sqlc.TargetSandboxConfig{
			"tgt_stop":    {TargetID: "tgt_stop", TenantID: "ten_1", Driver: "stop_drv"},
			"tgt_pause":   {TargetID: "tgt_pause", TenantID: "ten_1", Driver: "pause_drv"},
			"tgt_none":    {TargetID: "tgt_none", TenantID: "ten_1", Driver: "none_drv"},
			"tgt_unknown": {TargetID: "tgt_unknown", TenantID: "ten_1", Driver: "unregistered_drv"},
		},
	}
	for _, tid := range []string{"tgt_stop", "tgt_pause", "tgt_none", "tgt_unknown", "tgt_missing", "tgt_node"} {
		db.wakeSamples = append(db.wakeSamples, makeWakeSamples(tid, domain.SandboxWakeCold, 11_000_000, 12_000_000, 13_000_000)...)
		db.wakeSamples = append(db.wakeSamples, makeWakeSamples(tid, domain.SandboxWakeWarm, 2_000_000, 3_000_000, 4_000_000)...)
	}
	mkInst := func(id string, state domain.InstanceState, targetID, nodeID string) sqlc.AgentInstance {
		inst := sqlc.AgentInstance{
			ID:                  id,
			TenantID:            "ten_1",
			ProjectID:           "prj_1",
			OwnerID:             "usr_1",
			Name:                id,
			State:               string(state),
			DesiredState:        string(state),
			InstanceClass:       "standard",
			Pinned:              true,
			LastActiveAt:        pgtype.Timestamptz{Time: now.Add(-5 * time.Minute), Valid: true},
			StateChangedAt:      pgtype.Timestamptz{Time: now.Add(-30 * time.Minute), Valid: true},
			CreatedAt:           pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
			EnvironmentIDStatus: "applied",
		}
		if targetID != "" {
			inst.TargetID = pgtype.Text{String: targetID, Valid: true}
		}
		if nodeID != "" {
			inst.NodeID = pgtype.Text{String: nodeID, Valid: true}
		}
		return inst
	}
	db.instances = []sqlc.AgentInstance{
		mkInst("ins_stop_hib", domain.StateHibernated, "tgt_stop", ""),
		mkInst("ins_pause_waking", domain.StateWaking, "tgt_pause", ""),
		mkInst("ins_none_hib", domain.StateHibernated, "tgt_none", ""),
		mkInst("ins_unknown_hib", domain.StateHibernated, "tgt_unknown", ""),
		mkInst("ins_missing_hib", domain.StateHibernated, "tgt_missing", ""),
		mkInst("ins_node_hib", domain.StateHibernated, "tgt_node", "nod_1"),
		mkInst("ins_running", domain.StateRunning, "tgt_pause", ""),
		mkInst("ins_stopped", domain.StateStopped, "tgt_stop", ""),
		mkInst("ins_untargeted", domain.StateHibernated, "", ""),
		mkInst("ins_purged", domain.StatePurged, "tgt_stop", ""),
	}
	return db
}

func legacyLifecycleTimesInTx(ctx context.Context, s *InstanceService, q *sqlc.Queries, tenantID string, insts []sqlc.AgentInstance, out map[string]InstanceTimes) error {
	wakes := map[string]string{}
	if s.sandboxCapsBatch != nil && len(insts) > 1 {
		placedTargets := make([]string, 0, len(insts))
		seenTarget := map[string]struct{}{}
		for _, inst := range insts {
			if !s.instancePlacedForCaps(inst) {
				continue
			}
			tid := inst.TargetID.String
			if _, ok := seenTarget[tid]; ok {
				continue
			}
			seenTarget[tid] = struct{}{}
			placedTargets = append(placedTargets, tid)
		}
		if len(placedTargets) > 1 {
			capsByTarget, err := s.sandboxCapsBatch(ctx, q, tenantID, placedTargets)
			if err != nil {
				return err
			}
			for _, tid := range placedTargets {
				if caps, ok := capsByTarget[tid]; ok {
					wakes[tid] = domain.SandboxWake(caps)
				} else {
					wakes[tid] = ""
				}
			}
		}
	}

	relevantCount := 0
	for _, inst := range insts {
		if lifecycleRelevant(inst) {
			relevantCount++
		}
	}
	var resolver *tenantLifecycleResolver
	if relevantCount > 1 {
		var err error
		if resolver, err = loadTenantLifecycleResolver(ctx, q, tenantID); err != nil {
			return err
		}
	}

	upgradeApply := ""
	for _, inst := range insts {
		if s.instancePlacedForCaps(inst) {
			wake, ok := wakes[inst.TargetID.String]
			if !ok {
				caps, sandboxTarget, err := s.sandboxCaps(ctx, q, inst.TenantID, inst.TargetID.String)
				if err != nil {
					return err
				}
				if sandboxTarget {
					wake = domain.SandboxWake(caps)
				}
				wakes[inst.TargetID.String] = wake
			}
			if wake != "" {
				if upgradeApply == "" {
					apply, err := tenantSandboxUpgradeApply(ctx, q, inst.TenantID)
					if err != nil {
						return err
					}
					upgradeApply = apply
				}
				t := out[inst.ID]
				t.SandboxWake, t.SandboxUpgradeApply = wake, upgradeApply
				if sandboxImageOf(inst).UpgradePending() {
					t.SandboxUpgrade = &SandboxUpgradeView{Apply: upgradeApply, SandboxRuntimeVersionID: inst.SandboxRuntimeVersionID.String}
				}
				out[inst.ID] = t
			}
		}
		if !lifecycleRelevant(inst) {
			continue
		}
		var (
			policy domain.Lifecycle
			err    error
		)
		if resolver != nil {
			policy, err = resolver.forInstance(inst)
			if err != nil {
				return err
			}
		} else {
			policy, err = instanceLifecycle(ctx, q, inst)
			if err != nil {
				return err
			}
		}
		t := out[inst.ID]
		t.Hibernate, t.Reclaim = HibernateAt(inst, policy), ReclaimAt(inst, policy)
		out[inst.ID] = t
	}
	return s.wakeEstimates(ctx, q, tenantID, insts, wakes, nil, wakeEstimable, out)
}

func TestInstanceWakeDedup_GetSnapshot(t *testing.T) {
	t.Parallel()
	ts := newWakeDedupTargetService()

	cases := []struct {
		name             string
		instanceID       string
		wantSandboxWake  string
		wantEstimateSecs *int
		wantConfigQuery  int64
	}{
		{
			name:             "HibernateStop emits cold wake and cold estimate with 1 query",
			instanceID:       "ins_stop_hib",
			wantSandboxWake:  domain.SandboxWakeCold,
			wantEstimateSecs: intPtr(12),
			wantConfigQuery:  1,
		},
		{
			name:             "HibernatePause emits warm wake and warm estimate with 1 query",
			instanceID:       "ins_pause_waking",
			wantSandboxWake:  domain.SandboxWakeWarm,
			wantEstimateSecs: intPtr(3),
			wantConfigQuery:  1,
		},
		{
			name:             "HibernateNone emits warm SandboxWake and NO wake estimate with 1 query",
			instanceID:       "ins_none_hib",
			wantSandboxWake:  domain.SandboxWakeWarm,
			wantEstimateSecs: nil,
			wantConfigQuery:  1,
		},
		{
			name:             "unknown unregistered driver emits warm SandboxWake and NO wake estimate with 1 query",
			instanceID:       "ins_unknown_hib",
			wantSandboxWake:  domain.SandboxWakeWarm,
			wantEstimateSecs: nil,
			wantConfigQuery:  1,
		},
		{
			name:             "missing target_sandbox_configs row without node emits empty wake and NO estimate with 1 query",
			instanceID:       "ins_missing_hib",
			wantSandboxWake:  "",
			wantEstimateSecs: nil,
			wantConfigQuery:  1,
		},
		{
			name:             "node instance without sandbox config preserves cold node wake estimate with 1 query",
			instanceID:       "ins_node_hib",
			wantSandboxWake:  "",
			wantEstimateSecs: intPtr(12),
			wantConfigQuery:  1,
		},
		{
			name:             "untargeted hibernated instance emits no wake and 0 sandbox config queries",
			instanceID:       "ins_untargeted",
			wantSandboxWake:  "",
			wantEstimateSecs: nil,
			wantConfigQuery:  0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := buildWakeDedupFixture()
			st := newWakeDedupRTTStore(db, 0)
			svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{})
			counters := wireInstanceServiceWithTargets(svc, ts, true)

			snap, err := svc.GetSnapshot(pr9AdminCtx("ten_1", "usr_1"), tc.instanceID)
			require.NoError(t, err)
			require.Equal(t, int64(1), st.txCount.Load(), "GetSnapshot must stay in 1 tx")
			require.True(t, st.scopes[0].ReadOnly && st.scopes[0].RepeatableRead, "GetSnapshot must remain ReadOnly + RepeatableRead")
			require.Equal(t, tc.wantConfigQuery, st.sandboxConfigQueries.Load(), "target_sandbox_configs query count")
			require.Equal(t, tc.wantConfigQuery, counters.capsSingle.Load(), "sandboxCaps single call count")
			require.Equal(t, int64(0), counters.capsBatch.Load(), "sandboxCapsBatch must not be called for 1 instance")
			require.Equal(t, int64(0), counters.wakeSingle.Load(), "sandboxWakeKind must not be called when sandboxCaps already loaded target")
			require.Equal(t, int64(0), counters.wakeBatch.Load(), "sandboxWakeKindBatch must not be called")

			got := snap.Times[tc.instanceID]
			require.Equal(t, tc.wantSandboxWake, got.SandboxWake)
			require.Equal(t, tc.wantEstimateSecs, got.WakeEstimateSeconds)
		})
	}
}

func TestInstanceWakeDedup_ListSnapshotMixedBatchParity(t *testing.T) {
	t.Parallel()
	db := buildWakeDedupFixture()
	ts := newWakeDedupTargetService()

	st := newWakeDedupRTTStore(db, 0)
	svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{})
	counters := wireInstanceServiceWithTargets(svc, ts, true)

	snap, err := svc.ListSnapshot(pr9AdminCtx("ten_1", "usr_1"), InstanceFilter{Scope: "tenant"}, 50, "")
	require.NoError(t, err)
	require.Len(t, snap.Page.Items, len(db.instances))
	require.Equal(t, int64(1), st.txCount.Load(), "ListSnapshot must stay in 1 tx")
	require.True(t, st.scopes[0].ReadOnly && st.scopes[0].RepeatableRead, "ListSnapshot must remain ReadOnly + RepeatableRead")
	require.Equal(t, int64(1), st.sandboxConfigQueries.Load(), "ListSnapshot must query target_sandbox_configs exactly once")
	require.Equal(t, int64(1), st.queryCount("ListTargetSandboxConfigsByTargets"))
	require.Equal(t, int64(0), st.queryCount("GetTargetSandboxConfig"))
	require.Equal(t, int64(1), counters.capsBatch.Load(), "single SandboxCapabilitiesByTargets call")
	require.Equal(t, int64(0), counters.capsSingle.Load(), "zero single SandboxCapabilities calls")
	require.Equal(t, int64(0), counters.wakeBatch.Load(), "zero SandboxWakeKindsByTargets calls")
	require.Equal(t, int64(0), counters.wakeSingle.Load(), "zero SandboxWakeKind calls")

	require.Equal(t, domain.SandboxWakeCold, snap.Times["ins_stop_hib"].SandboxWake)
	require.Equal(t, intPtr(12), snap.Times["ins_stop_hib"].WakeEstimateSeconds)

	require.Equal(t, domain.SandboxWakeWarm, snap.Times["ins_pause_waking"].SandboxWake)
	require.Equal(t, intPtr(3), snap.Times["ins_pause_waking"].WakeEstimateSeconds)

	require.Equal(t, domain.SandboxWakeWarm, snap.Times["ins_none_hib"].SandboxWake)
	require.Nil(t, snap.Times["ins_none_hib"].WakeEstimateSeconds)

	require.Equal(t, domain.SandboxWakeWarm, snap.Times["ins_unknown_hib"].SandboxWake)
	require.Nil(t, snap.Times["ins_unknown_hib"].WakeEstimateSeconds, "unknown driver must NOT emit a wake estimate")

	require.Empty(t, snap.Times["ins_missing_hib"].SandboxWake)
	require.Nil(t, snap.Times["ins_missing_hib"].WakeEstimateSeconds)

	require.Empty(t, snap.Times["ins_node_hib"].SandboxWake)
	require.Equal(t, intPtr(12), snap.Times["ins_node_hib"].WakeEstimateSeconds)

	require.Equal(t, domain.SandboxWakeWarm, snap.Times["ins_running"].SandboxWake)
	require.Nil(t, snap.Times["ins_running"].WakeEstimateSeconds)

	require.Equal(t, domain.SandboxWakeCold, snap.Times["ins_stopped"].SandboxWake)
	require.Nil(t, snap.Times["ins_stopped"].WakeEstimateSeconds)

	require.Empty(t, snap.Times["ins_untargeted"].SandboxWake)
	require.Nil(t, snap.Times["ins_untargeted"].WakeEstimateSeconds)

	require.Empty(t, snap.Times["ins_purged"].SandboxWake)
	require.Nil(t, snap.Times["ins_purged"].WakeEstimateSeconds)

	legacyStore := newWakeDedupRTTStore(db, 0)
	legacySvc := NewInstanceService(legacyStore, nil, clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{})
	legacyCounters := wireInstanceServiceWithTargets(legacySvc, ts, true)
	legacyOut, _ := legacySvc.sessionLifecycleTimes(db.instances)
	require.NoError(t, legacyLifecycleTimesInTx(context.Background(), legacySvc, legacyStore.Queries(), "ten_1", db.instances, legacyOut))
	require.Equal(t, int64(2), legacyStore.sandboxConfigQueries.Load(), "unoptimized path queried target_sandbox_configs twice")
	require.Equal(t, int64(1), legacyCounters.wakeBatch.Load(), "unoptimized path called SandboxWakeKindsByTargets")
	require.Equal(t, legacyOut, snap.Times, "deduped ListSnapshot output must have 100% parity with unoptimized path")
}

func TestInstanceWakeDedup_ListSnapshotSingleSharedTarget(t *testing.T) {
	t.Parallel()
	db := buildWakeDedupFixture()
	db.instances = []sqlc.AgentInstance{
		db.instances[0],
		db.instances[7],
	}
	ts := newWakeDedupTargetService()
	st := newWakeDedupRTTStore(db, 0)
	svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{})
	counters := wireInstanceServiceWithTargets(svc, ts, true)

	snap, err := svc.ListSnapshot(pr9AdminCtx("ten_1", "usr_1"), InstanceFilter{Scope: "tenant"}, 50, "")
	require.NoError(t, err)
	require.Equal(t, int64(1), st.sandboxConfigQueries.Load())
	require.Equal(t, int64(1), counters.capsSingle.Load())
	require.Equal(t, int64(0), counters.capsBatch.Load())
	require.Equal(t, int64(0), counters.wakeSingle.Load())
	require.Equal(t, int64(0), counters.wakeBatch.Load())
	require.Equal(t, domain.SandboxWakeCold, snap.Times["ins_stop_hib"].SandboxWake)
	require.Equal(t, intPtr(12), snap.Times["ins_stop_hib"].WakeEstimateSeconds)
	require.Equal(t, domain.SandboxWakeCold, snap.Times["ins_stopped"].SandboxWake)
	require.Nil(t, snap.Times["ins_stopped"].WakeEstimateSeconds)
}

func TestInstanceWakeDedup_FallbackWhenSandboxCapsNil(t *testing.T) {
	t.Parallel()
	ts := newWakeDedupTargetService()

	t.Run("GetSnapshot falls back to sandboxWakeKind", func(t *testing.T) {
		t.Parallel()
		db := buildWakeDedupFixture()
		st := newWakeDedupRTTStore(db, 0)
		svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{})
		counters := wireInstanceServiceWithTargets(svc, ts, false)

		snap, err := svc.GetSnapshot(pr9AdminCtx("ten_1", "usr_1"), "ins_pause_waking")
		require.NoError(t, err)
		require.Equal(t, int64(1), counters.wakeSingle.Load(), "must fall back to sandboxWakeKind when sandboxCaps is nil")
		require.Equal(t, int64(0), counters.wakeBatch.Load())
		require.Equal(t, int64(1), st.sandboxConfigQueries.Load())
		require.Empty(t, snap.Times["ins_pause_waking"].SandboxWake)
		require.Equal(t, intPtr(3), snap.Times["ins_pause_waking"].WakeEstimateSeconds)

		snapUnknown, err := svc.GetSnapshot(pr9AdminCtx("ten_1", "usr_1"), "ins_unknown_hib")
		require.NoError(t, err)
		require.Nil(t, snapUnknown.Times["ins_unknown_hib"].WakeEstimateSeconds)
	})

	t.Run("ListSnapshot falls back to sandboxWakeKindBatch", func(t *testing.T) {
		t.Parallel()
		db := buildWakeDedupFixture()
		st := newWakeDedupRTTStore(db, 0)
		svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{})
		counters := wireInstanceServiceWithTargets(svc, ts, false)

		snap, err := svc.ListSnapshot(pr9AdminCtx("ten_1", "usr_1"), InstanceFilter{Scope: "tenant"}, 50, "")
		require.NoError(t, err)
		require.Equal(t, int64(1), counters.wakeBatch.Load(), "must fall back to sandboxWakeKindBatch when sandboxCaps is nil")
		require.Equal(t, int64(0), counters.wakeSingle.Load())
		require.Equal(t, int64(1), st.sandboxConfigQueries.Load())

		require.Equal(t, intPtr(12), snap.Times["ins_stop_hib"].WakeEstimateSeconds)
		require.Equal(t, intPtr(3), snap.Times["ins_pause_waking"].WakeEstimateSeconds)
		require.Nil(t, snap.Times["ins_none_hib"].WakeEstimateSeconds)
		require.Nil(t, snap.Times["ins_unknown_hib"].WakeEstimateSeconds)
		require.Nil(t, snap.Times["ins_missing_hib"].WakeEstimateSeconds)
		require.Equal(t, intPtr(12), snap.Times["ins_node_hib"].WakeEstimateSeconds)
	})
}

func TestInstanceWakeDedup_PartialWakeKindsCacheFallbackAndErrors(t *testing.T) {
	t.Parallel()
	db := buildWakeDedupFixture()
	ts := newWakeDedupTargetService()
	st := newWakeDedupRTTStore(db, 0)
	svc := NewInstanceService(st, nil, clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)), nil, ConnectOptions{})
	counters := wireInstanceServiceWithTargets(svc, ts, false)

	subset := []sqlc.AgentInstance{db.instances[0], db.instances[1], db.instances[3]}
	wakes := map[string]string{
		"tgt_stop":    domain.SandboxWakeCold,
		"tgt_pause":   domain.SandboxWakeWarm,
		"tgt_unknown": domain.SandboxWakeWarm,
	}
	wakeKinds := map[string]string{
		"tgt_stop":    domain.SandboxWakeCold,
		"tgt_unknown": "",
	}
	out := map[string]InstanceTimes{}
	err := svc.wakeEstimates(context.Background(), st.Queries(), "ten_1", subset, wakes, wakeKinds, wakeEstimable, out)
	require.NoError(t, err)
	require.Equal(t, int64(1), counters.wakeSingle.Load(), "only uncached tgt_pause must query sandboxWakeKind")
	require.Equal(t, int64(0), counters.wakeBatch.Load(), "only 1 uncached target should not invoke batch")
	require.Equal(t, intPtr(12), out["ins_stop_hib"].WakeEstimateSeconds)
	require.Equal(t, intPtr(3), out["ins_pause_waking"].WakeEstimateSeconds)
	require.Nil(t, out["ins_unknown_hib"].WakeEstimateSeconds)

	boom := errors.New("wake kind query failed")
	svc.SetSandboxWakeKind(func(context.Context, *sqlc.Queries, string, string) (string, error) {
		return "", boom
	})
	err = svc.wakeEstimates(context.Background(), st.Queries(), "ten_1", subset, wakes, wakeKinds, wakeEstimable, map[string]InstanceTimes{})
	require.ErrorIs(t, err, boom)
}

func makeBenchmarkWakeFixture(n int) *wakeDedupFakeDB {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := &wakeDedupFakeDB{
		rollout:        domain.EnvironmentIDRolloutComplete,
		resyncSeq:      99,
		projectRoles:   map[string]string{"prj_1": "project_member"},
		sandboxConfigs: map[string]sqlc.TargetSandboxConfig{},
	}
	drivers := []string{"stop_drv", "pause_drv", "stop_drv", "pause_drv", "unregistered_drv"}
	numTargets := min(max(n, 1), 10)
	for i := range numTargets {
		tid := fmt.Sprintf("tgt_%02d", i)
		db.sandboxConfigs[tid] = sqlc.TargetSandboxConfig{
			TargetID: tid,
			TenantID: "ten_1",
			Driver:   drivers[i%len(drivers)],
		}
		db.wakeSamples = append(db.wakeSamples, makeWakeSamples(tid, domain.SandboxWakeCold, 9_000_000, 10_000_000, 11_000_000)...)
		db.wakeSamples = append(db.wakeSamples, makeWakeSamples(tid, domain.SandboxWakeWarm, 1_500_000, 2_000_000, 2_500_000)...)
	}
	for i := range n {
		state := domain.StateHibernated
		if i%2 == 1 {
			state = domain.StateWaking
		}
		tid := fmt.Sprintf("tgt_%02d", i%numTargets)
		db.instances = append(db.instances, sqlc.AgentInstance{
			ID:                  fmt.Sprintf("ins_%03d", i),
			TenantID:            "ten_1",
			ProjectID:           "prj_1",
			OwnerID:             "usr_1",
			Name:                fmt.Sprintf("ins_%03d", i),
			State:               string(state),
			DesiredState:        string(state),
			TargetID:            pgtype.Text{String: tid, Valid: true},
			InstanceClass:       "standard",
			Pinned:              true,
			LastActiveAt:        pgtype.Timestamptz{Time: now.Add(-5 * time.Minute), Valid: true},
			StateChangedAt:      pgtype.Timestamptz{Time: now.Add(-30 * time.Minute), Valid: true},
			CreatedAt:           pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
			EnvironmentIDStatus: "applied",
		})
	}
	return db
}

func runLegacyGetSnapshot(ctx context.Context, svc *InstanceService, instanceID string) (*InstanceGetSnapshot, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var (
		out   sqlc.AgentInstance
		gate  EnvironmentGate
		times map[string]InstanceTimes
	)
	err = svc.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return err
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		out = inst
		if gate, err = svc.environmentGateInTx(ctx, q); err != nil {
			return err
		}
		insts := []sqlc.AgentInstance{inst}
		var need bool
		times, need = svc.sessionLifecycleTimes(insts)
		if !need {
			return nil
		}
		return legacyLifecycleTimesInTx(ctx, svc, q, sc.TenantID, insts, times)
	})
	if err != nil {
		return nil, err
	}
	return &InstanceGetSnapshot{Instance: newInstanceView(out), Gate: gate, Times: times}, nil
}

func runLegacyListSnapshot(ctx context.Context, svc *InstanceService, f InstanceFilter, pageSize int) (*InstanceListSnapshot, error) {
	sc, p, size, arg, err := svc.prepareListArgs(ctx, f, pageSize, "")
	if err != nil {
		return nil, err
	}
	sc.ReadOnly = true
	sc.RepeatableRead = true
	var (
		page  *InstancePage
		gate  EnvironmentGate
		times map[string]InstanceTimes
	)
	err = svc.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		rows, err := svc.listRowsInTx(ctx, q, sc.TenantID, p, f, arg)
		if err != nil {
			return err
		}
		page, rows = buildInstancePage(rows, size)
		if len(rows) == 0 {
			times = map[string]InstanceTimes{}
			return nil
		}
		if gate, err = svc.environmentGateInTx(ctx, q); err != nil {
			return err
		}
		var need bool
		times, need = svc.sessionLifecycleTimes(rows)
		if !need {
			return nil
		}
		return legacyLifecycleTimesInTx(ctx, svc, q, sc.TenantID, rows, times)
	})
	if err != nil {
		return nil, err
	}
	return &InstanceListSnapshot{Page: page, Gate: gate, Times: times}, nil
}

func BenchmarkInstanceWakeDedup(b *testing.B) {
	ts := newWakeDedupTargetService()
	ctx := pr9AdminCtx("ten_1", "usr_1")
	clk := clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("GetSnapshot/Before_DuplicateSandboxConfigQuery", func(b *testing.B) {
				db := makeBenchmarkWakeFixture(1)
				st := newWakeDedupRTTStore(db, rtt.delay)
				svc := NewInstanceService(st, nil, clk, nil, ConnectOptions{})
				wireInstanceServiceWithTargets(svc, ts, true)

				b.ResetTimer()
				for range b.N {
					if _, err := runLegacyGetSnapshot(ctx, svc, "ins_000"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.sandboxConfigQueries.Load())/float64(b.N), "target_sandbox_config_queries/op")
				b.ReportMetric(float64(st.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
			})

			b.Run("GetSnapshot/After_DedupWakeKind", func(b *testing.B) {
				db := makeBenchmarkWakeFixture(1)
				st := newWakeDedupRTTStore(db, rtt.delay)
				svc := NewInstanceService(st, nil, clk, nil, ConnectOptions{})
				wireInstanceServiceWithTargets(svc, ts, true)

				b.ResetTimer()
				for range b.N {
					if _, err := svc.GetSnapshot(ctx, "ins_000"); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.sandboxConfigQueries.Load())/float64(b.N), "target_sandbox_config_queries/op")
				b.ReportMetric(float64(st.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
			})

			b.Run("ListSnapshot_20/Before_DuplicateSandboxConfigQuery", func(b *testing.B) {
				db := makeBenchmarkWakeFixture(20)
				st := newWakeDedupRTTStore(db, rtt.delay)
				svc := NewInstanceService(st, nil, clk, nil, ConnectOptions{})
				wireInstanceServiceWithTargets(svc, ts, true)
				filter := InstanceFilter{Scope: "tenant"}

				b.ResetTimer()
				for range b.N {
					if _, err := runLegacyListSnapshot(ctx, svc, filter, 50); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.sandboxConfigQueries.Load())/float64(b.N), "target_sandbox_config_queries/op")
				b.ReportMetric(float64(st.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
			})

			b.Run("ListSnapshot_20/After_DedupWakeKind", func(b *testing.B) {
				db := makeBenchmarkWakeFixture(20)
				st := newWakeDedupRTTStore(db, rtt.delay)
				svc := NewInstanceService(st, nil, clk, nil, ConnectOptions{})
				wireInstanceServiceWithTargets(svc, ts, true)
				filter := InstanceFilter{Scope: "tenant"}

				b.ResetTimer()
				for range b.N {
					if _, err := svc.ListSnapshot(ctx, filter, 50, ""); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.sandboxConfigQueries.Load())/float64(b.N), "target_sandbox_config_queries/op")
				b.ReportMetric(float64(st.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
			})
		})
	}
}
