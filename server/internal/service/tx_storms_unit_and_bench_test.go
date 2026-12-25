package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type concurrentSnapshotObjects struct {
	mu          sync.Mutex
	failKeys    map[string]error
	deleted     []string
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	deleteDelay time.Duration
}

func (o *concurrentSnapshotObjects) List(context.Context, objectstore.Scope, string) ([]objectstore.ObjectInfo, error) {
	return nil, nil
}

func (o *concurrentSnapshotObjects) Delete(_ context.Context, _ objectstore.Scope, key string) error {
	cur := o.inFlight.Add(1)
	for {
		prev := o.maxInFlight.Load()
		if cur <= prev || o.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer o.inFlight.Add(-1)
	if o.deleteDelay > 0 {
		time.Sleep(o.deleteDelay)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err, fail := o.failKeys[key]; fail {
		return err
	}
	o.deleted = append(o.deleted, key)
	return nil
}

func TestSnapshotCollectPacksPartialS3FailureAndBatchDelete(t *testing.T) {
	const (
		tenantID = "tnt_01h00000000000000000000001"
		instID   = "ins_1"
		numPacks = 20
	)
	osScope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		t.Fatal(err)
	}
	orphans := make([]sqlc.SnapshotPack, 0, numPacks)
	failKeys := map[string]error{}
	wantDeleted := make([]string, 0, numPacks-3)
	failPackIDs := map[string]bool{"pck_03": true, "pck_09": true, "pck_17": true}
	for i := range numPacks {
		id := fmt.Sprintf("pck_%02d", i)
		key, kerr := osScope.Key("instances", instID, "packs", id+".pack")
		if kerr != nil {
			t.Fatal(kerr)
		}
		orphans = append(orphans, sqlc.SnapshotPack{
			ID: id, TenantID: tenantID, ProjectID: "prj_1", InstanceID: instID, ObjectKey: key, Deleting: true,
		})
		if failPackIDs[id] {
			failKeys[key] = fmt.Errorf("s3 503 on %s", id)
		} else {
			wantDeleted = append(wantDeleted, id)
		}
	}

	objs := &concurrentSnapshotObjects{failKeys: failKeys, deleteDelay: 2 * time.Millisecond}
	var (
		batchCalls  int
		deletedInDB []string
	)
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: LockSnapshotInstance "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = instID
					*dest[1].(*string) = tenantID
					return nil
				}}
			case strings.Contains(query, "-- name: SnapshotOperationInProgress "),
				strings.Contains(query, "-- name: InstanceSnapshotRestoreGrantReferenced "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = false; return nil }}
			case strings.Contains(query, "-- name: GetInstanceRecovery "):
				return instanceErrorRow{err: pgx.ErrNoRows}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
		query: func(query string, _ ...any) (pgx.Rows, error) {
			switch {
			case strings.Contains(query, "-- name: LockSnapshotPacksForGC "):
				return &stringSliceRows{items: []string{"pck_00"}}, nil
			case strings.Contains(query, "-- name: ClaimOrphanSnapshotPacks "):
				return &snapshotPackSliceRows{items: orphans}, nil
			default:
				t.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			}
		},
		exec: func(query string, args ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: DeleteSnapshotPacksBatch ") {
				batchCalls++
				idsArg := args[1].([]string)
				deletedInDB = append(deletedInDB, idsArg...)
				return pgconn.NewCommandTag("DELETE"), nil
			}
			t.Fatalf("unexpected Exec: %s", query)
			return pgconn.CommandTag{}, nil
		},
	})

	svc := NewSnapshotService(bothScopeMockStore{q: q}, nil, objs)
	err = svc.CollectInstancePacks(context.Background(), tenantID, instID)
	if err == nil {
		t.Fatal("expected error when 3 S3 deletes fail")
	}
	if batchCalls != 1 {
		t.Fatalf("DeleteSnapshotPacksBatch calls = %d, want 1", batchCalls)
	}
	slices.Sort(deletedInDB)
	slices.Sort(wantDeleted)
	if !slices.Equal(deletedInDB, wantDeleted) {
		t.Fatalf("DB deleted pack IDs = %v, want %v", deletedInDB, wantDeleted)
	}
	for id := range failPackIDs {
		if slices.Contains(deletedInDB, id) {
			t.Fatalf("failed S3 pack %s must NEVER be deleted from DB", id)
		}
	}
	if objs.maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent S3 deletes, maxInFlight = %d", objs.maxInFlight.Load())
	}
}

type mockNodeSender struct {
	failIDs     map[string]error
	delay       time.Duration
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	sent        atomic.Int32
}

func (m *mockNodeSender) SendControl(_ context.Context, nodeID string, _ *tunnelv1.ControlMessage) error {
	cur := m.inFlight.Add(1)
	for {
		prev := m.maxInFlight.Load()
		if cur <= prev || m.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer m.inFlight.Add(-1)
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	m.sent.Add(1)
	if err, ok := m.failIDs[nodeID]; ok {
		return err
	}
	return nil
}

func TestNodeSettingsSyncerConcurrentBatchUpdate(t *testing.T) {
	const numNodes = 24
	rows := make([]sqlc.ListNodeSettingsNodesRow, 0, numNodes)
	failIDs := map[string]error{
		"nod_02": errors.New("offline"),
		"nod_07": errors.New("timeout"),
		"nod_15": errors.New("offline"),
		"nod_23": errors.New("offline"),
	}
	wantUpdated := make([]string, 0, numNodes-len(failIDs))
	for i := range numNodes {
		id := fmt.Sprintf("nod_%02d", i)
		rows = append(rows, sqlc.ListNodeSettingsNodesRow{
			ID:               id,
			TenantID:         fmt.Sprintf("tnt_%02d", i%4),
			NodeSettingsHash: "old_hash",
		})
		if _, fail := failIDs[id]; !fail {
			wantUpdated = append(wantUpdated, id)
		}
	}

	var (
		batchExecs int
		updatedIDs []string
	)
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			if strings.Contains(query, "-- name: GetPlatformSettings") {
				return t3StructRow[sqlc.PlatformSetting]{val: sqlc.PlatformSetting{ID: "default", ImageBuild: []byte(`{}`)}}
			}
			t.Fatalf("unexpected QueryRow: %s", query)
			return nil
		},
		query: func(query string, _ ...any) (pgx.Rows, error) {
			if strings.Contains(query, "-- name: ListNodeSettingsNodes") {
				return &t3StructRows[sqlc.ListNodeSettingsNodesRow]{rows: rows}, nil
			}
			t.Fatalf("unexpected Query: %s", query)
			return emptyRows{}, nil
		},
		exec: func(query string, args ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: BatchSetNodeSettingsHash") {
				batchExecs++
				updatedIDs = append(updatedIDs, args[2].([]string)...)
				return pgconn.NewCommandTag("UPDATE"), nil
			}
			t.Fatalf("unexpected Exec: %s", query)
			return pgconn.CommandTag{}, nil
		},
	})
	sender := &mockNodeSender{failIDs: failIDs, delay: 2 * time.Millisecond}
	syncer := NewNodeSettingsSyncer(bothScopeMockStore{q: q}, sender, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := syncer.SyncNodeSettings(context.Background(), time.Now()); err != nil {
		t.Fatalf("SyncNodeSettings() err = %v", err)
	}
	if batchExecs != 1 {
		t.Fatalf("BatchSetNodeSettingsHash execs = %d, want 1", batchExecs)
	}
	slices.Sort(updatedIDs)
	slices.Sort(wantUpdated)
	if !slices.Equal(updatedIDs, wantUpdated) {
		t.Fatalf("updated node IDs = %v, want %v", updatedIDs, wantUpdated)
	}
	if sender.maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent SendControl, maxInFlight = %d", sender.maxInFlight.Load())
	}
}

func TestSweepModelProviderTestsBoundedConcurrencyAndShortCircuit(t *testing.T) {
	const total = 24
	dueRows := make([]sqlc.ListDueModelProviderTestsRow, total)
	for i := range total {
		dueRows[i] = sqlc.ListDueModelProviderTestsRow{
			TenantID: fmt.Sprintf("tnt_%02d", i%3),
			ID:       fmt.Sprintf("mpv_%02d", i),
		}
	}

	t.Run("runs concurrently within bound and records all", func(t *testing.T) {
		var (
			inFlight    atomic.Int32
			maxInFlight atomic.Int32
			recorded    atomic.Int32
		)
		st := providerSweepStoreMulti{
			rows: dueRows,
			record: func(context.Context, string) error {
				recorded.Add(1)
				return nil
			},
		}
		tester := providerSweepTester(func(context.Context) (gateway.ConnectionTestResult, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			time.Sleep(2 * time.Millisecond)
			return gateway.ConnectionTestResult{OK: true, LatencyMS: 10}, nil
		})
		s := NewModelProviderService(st, nil, nil).
			WithTester(tester).
			WithAutoTest(time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := s.SweepModelProviderTests(context.Background(), time.Now()); err != nil {
			t.Fatalf("SweepModelProviderTests() err = %v", err)
		}
		if recorded.Load() != total {
			t.Fatalf("recorded = %d, want %d", recorded.Load(), total)
		}
		if got := maxInFlight.Load(); got < 2 || got > modelProviderTestConcurrency {
			t.Fatalf("maxInFlight = %d, want in [2, %d]", got, modelProviderTestConcurrency)
		}
	})

	t.Run("gateway unavailable short-circuits cleanly", func(t *testing.T) {
		var calls atomic.Int32
		st := providerSweepStoreMulti{
			rows: dueRows,
			record: func(context.Context, string) error {
				t.Error("unexpected record on unavailable gateway")
				return nil
			},
		}
		tester := providerSweepTester(func(context.Context) (gateway.ConnectionTestResult, error) {
			calls.Add(1)
			return gateway.ConnectionTestResult{}, gateway.ErrModelGatewayUnavailable
		})
		s := NewModelProviderService(st, nil, nil).
			WithTester(tester).
			WithAutoTest(time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := s.SweepModelProviderTests(context.Background(), time.Now()); err != nil {
			t.Fatalf("SweepModelProviderTests() err = %v, want nil on gateway unavailable", err)
		}
		if calls.Load() >= total {
			t.Fatalf("expected short-circuit before all %d providers, got %d calls", total, calls.Load())
		}
	})
}

type providerSweepStoreMulti struct {
	Store
	rows   []sqlc.ListDueModelProviderTestsRow
	record func(context.Context, string) error
}

func (s providerSweepStoreMulti) WithScope(ctx context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	if scope.Platform {
		return fn(sqlc.New(mockQueryDB{
			query: func(string, ...any) (pgx.Rows, error) {
				return &t3StructRows[sqlc.ListDueModelProviderTestsRow]{rows: s.rows}, nil
			},
		}))
	}
	return s.record(ctx, scope.TenantID)
}

func TestProjectPolicyMCPsAvoidsNonMCPQueriesAndDoubleMcpFetch(t *testing.T) {
	inst := currentPolicyInstance(t)
	var mcpListCalls int
	q := sqlc.New(mockQueryDB{
		query: func(query string, _ ...any) (pgx.Rows, error) {
			switch {
			case strings.Contains(query, "-- name: ListMcpServers"):
				mcpListCalls++
				return &t3StructRows[sqlc.McpServer]{rows: []sqlc.McpServer{{
					ID: "mcp_1", TenantID: inst.TenantID, Scope: "tenant", Name: "docs", Kind: "stdio",
					Status: domain.CapabilityActive, Config: []byte(`{"stdio":{"command":"npx"}}`),
				}}}, nil
			case strings.Contains(query, "-- name: ListMCPCapabilityAssignments"):
				return &secretEmptyRows{}, nil
			case strings.Contains(query, "-- name: ListInstanceMCPCapabilityOverrides"):
				return &secretEmptyRows{}, nil
			default:
				t.Fatalf("projectPolicyMCPs must NOT execute non-MCP query: %s", query)
				return &secretEmptyRows{}, nil
			}
		},
	})
	caps := runtimeagent.Capabilities{ManagedOnly: true}
	if err := projectPolicyMCPs(context.Background(), q, inst, true, true, &caps); err != nil {
		t.Fatalf("projectPolicyMCPs() err = %v", err)
	}
	if mcpListCalls != 1 {
		t.Fatalf("ListMcpServers called %d times, want 1", mcpListCalls)
	}
	if len(caps.PolicyMCPs) != 1 || caps.PolicyMCPs[0].Name != "docs" || !caps.PolicyMCPs[0].Enabled {
		t.Fatalf("unexpected projected PolicyMCPs: %+v", caps.PolicyMCPs)
	}
}

func TestBreakGlassSweepParallelRevokeAndBatchInstanceLookup(t *testing.T) {
	now := time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC)
	const numPending = 16
	grants := make([]sqlc.BreakGlassGrant, numPending)
	insts := make([]sqlc.AgentInstance, numPending)
	for i := range numPending {
		gid := ids.New(ids.BreakGlassGrant)
		iid := fmt.Sprintf("ins_%02d", i)
		tid := fmt.Sprintf("tnt_%02d", i%4)
		grants[i] = sqlc.BreakGlassGrant{
			ID: gid, TenantID: tid, InstanceID: iid, Kind: domain.GrantKindBreakGlass, Status: domain.BreakGlassRevoked,
		}
		insts[i] = sqlc.AgentInstance{
			ID: iid, TenantID: tid, State: string(domain.StateRunning), RuntimeVersionID: "rtv_1",
		}
	}

	var (
		batchInstCalls atomic.Int32
		markCalls      atomic.Int32
		inFlight       atomic.Int32
		maxInFlight    atomic.Int32
	)
	rt := &concurrentBreakGlassRuntime{
		delay:       2 * time.Millisecond,
		inFlight:    &inFlight,
		maxInFlight: &maxInFlight,
	}
	q := sqlc.New(mockQueryDB{
		query: func(query string, _ ...any) (pgx.Rows, error) {
			switch {
			case strings.Contains(query, "-- name: ExpireBreakGlassGrants"):
				return &t3StructRows[sqlc.BreakGlassGrant]{}, nil
			case strings.Contains(query, "-- name: ListDisqualifiedActiveBreakGlassGrants"):
				return &t3StructRows[sqlc.ListDisqualifiedActiveBreakGlassGrantsRow]{}, nil
			case strings.Contains(query, "-- name: ListBreakGlassSessionsToRevoke"):
				return &t3StructRows[sqlc.BreakGlassGrant]{rows: grants}, nil
			case strings.Contains(query, "-- name: ListInstancesAnyStateByTenantAndIDs"):
				batchInstCalls.Add(1)
				return &t3StructRows[sqlc.AgentInstance]{rows: insts}, nil
			default:
				t.Fatalf("unexpected Query: %s", query)
				return &secretEmptyRows{}, nil
			}
		},
		queryRow: func(query string, _ ...any) pgx.Row {
			if strings.Contains(query, "-- name: GetRuntimeVersionByID") {
				return t3StructRow[sqlc.RuntimeVersion]{val: sqlc.RuntimeVersion{
					ID:                      "rtv_1",
					ControlledAccessV2Known: true,
					ControlledAccessV2:      true,
				}}
			}
			t.Fatalf("unexpected QueryRow: %s", query)
			return instanceErrorRow{err: pgx.ErrNoRows}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "sessions_revoked = true") {
				markCalls.Add(1)
				return pgconn.NewCommandTag("UPDATE 1"), nil
			}
			t.Fatalf("unexpected Exec: %s", query)
			return pgconn.CommandTag{}, nil
		},
	})
	svc := NewBreakGlassService(bothScopeMockStore{q: q}, nil, fixedClock(now), nil, nil, rt, nil)
	if err := svc.Sweep(context.Background(), now); err != nil {
		t.Fatalf("Sweep() err = %v", err)
	}
	if batchInstCalls.Load() != 1 {
		t.Fatalf("ListInstancesAnyStateByTenantAndIDs calls = %d, want 1", batchInstCalls.Load())
	}
	if markCalls.Load() != numPending {
		t.Fatalf("mark revoked calls = %d, want %d", markCalls.Load(), numPending)
	}
	if maxInFlight.Load() < 2 || maxInFlight.Load() > breakGlassSweepConcurrency {
		t.Fatalf("maxInFlight = %d, want in [2, %d]", maxInFlight.Load(), breakGlassSweepConcurrency)
	}
}

type concurrentBreakGlassRuntime struct {
	delay       time.Duration
	inFlight    *atomic.Int32
	maxInFlight *atomic.Int32
}

func (c *concurrentBreakGlassRuntime) IssueBreakGlassPairing(context.Context, sqlc.AgentInstance, []string, string) (runtimeagent.Pairing, error) {
	return runtimeagent.Pairing{}, nil
}

func (c *concurrentBreakGlassRuntime) RevokeBreakGlassSessions(context.Context, sqlc.AgentInstance, string) error {
	cur := c.inFlight.Add(1)
	for {
		prev := c.maxInFlight.Load()
		if cur <= prev || c.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer c.inFlight.Add(-1)
	time.Sleep(c.delay)
	return nil
}

func (c *concurrentBreakGlassRuntime) AbortBreakGlassPairing(context.Context, sqlc.AgentInstance, string) error {
	return nil
}
