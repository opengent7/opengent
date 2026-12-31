package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSegmentPlanCoversTheDisk(t *testing.T) {
	for _, disk := range []int64{0, 1 << 30, 20 << 30, 200 << 30, 2 << 40} {
		size, count := SegmentPlan(disk)
		if size < snapshot.DefaultSegmentSize || count > 4002 {
			t.Fatalf("disk %d: segment %d × %d", disk, size, count)
		}
		if int64(size)*int64(count) < disk+disk/4 {
			t.Fatalf("disk %d: %d × %d does not cover 1.25× the disk", disk, size, count)
		}
	}
}

func TestIsValidSnapshotPackName(t *testing.T) {
	cases := []struct {
		name   string
		snapID string
		want   bool
	}{
		{"snp_1-pack0.bin", "snp_1", true},
		{"snp_1-0001_ab-cd", "snp_1", true},
		{"snp_1-", "snp_1", false},
		{"snp_1-../escape", "snp_1", false},
		{"snp_1-a/b", "snp_1", false},
		{`snp_1-a\b`, "snp_1", false},
		{"snp_1-pack..bin", "snp_1", false},
		{"snp_2-pack0", "snp_1", false},
		{"snp_1-pack 0", "snp_1", false},
		{"snp_1-" + strings.Repeat("a", 123), "snp_1", false},
		{"snp_1-pack0", "", false},
	}
	for _, tc := range cases {
		if got := isValidSnapshotPackName(tc.name, tc.snapID); got != tc.want {
			t.Fatalf("isValidSnapshotPackName(%q, %q) = %v, want %v", tc.name, tc.snapID, got, tc.want)
		}
	}
}

func TestSnapshotResumeState(t *testing.T) {
	for _, tc := range []struct {
		resume, desired string
		want            domain.InstanceState
	}{
		{"stopped", "stopped", domain.StateStopped},
		{"failed", "running", domain.StateStopped},
		{"hibernated", "hibernated", domain.StateHibernated},
		{"running", "hibernated", domain.StateHibernated},
		{"running", "stopped", domain.StateStopped},
	} {
		got := snapshotResumeState(sqlc.Operation{ResumeState: tc.resume}, sqlc.AgentInstance{DesiredState: tc.desired})
		if got != tc.want {
			t.Errorf("resume %s desired %s = %s, want %s", tc.resume, tc.desired, got, tc.want)
		}
	}
}

type recordingSnapshotEgressSyncer struct {
	record func(string)
	err    error
}

func (*recordingSnapshotEgressSyncer) SyncEgress(context.Context, time.Time) error { return nil }

func (*recordingSnapshotEgressSyncer) NotifyEgressExpiry(context.Context, string, string, time.Time) error {
	return nil
}

func (r *recordingSnapshotEgressSyncer) SyncNodeEgressNow(_ context.Context, nodeID string, _ time.Time) error {
	r.record("sync_node:" + nodeID)
	return r.err
}

func (r *recordingSnapshotEgressSyncer) SyncTunnelInstanceEgressNow(_ context.Context, tenantID, projectID, instanceID string, _ time.Time) error {
	r.record("sync_tunnel:" + tenantID + "/" + projectID + "/" + instanceID)
	return r.err
}

type fakeSnapshotStorage struct{}

func (fakeSnapshotStorage) UploadURLs(_ context.Context, _, _ string, count int, _ time.Duration) ([]string, error) {
	urls := make([]string, count)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://storage.test/upload/%d", i)
	}
	return urls, nil
}

func (fakeSnapshotStorage) DownloadURLs(_ context.Context, _, _ string, count int, _ time.Duration) ([]string, error) {
	urls := make([]string, count)
	for i := range urls {
		urls[i] = fmt.Sprintf("https://storage.test/download/%d", i)
	}
	return urls, nil
}

func (fakeSnapshotStorage) PresignKeys(_ context.Context, _ string, keys []string, _ bool, _ time.Duration) ([]string, error) {
	urls := make([]string, len(keys))
	for i, k := range keys {
		urls[i] = "https://storage.test/" + k
	}
	return urls, nil
}

func (fakeSnapshotStorage) DeleteKeys(context.Context, string, []string) error { return nil }

func (fakeSnapshotStorage) ListKeys(context.Context, string, string) ([]string, error) {
	return nil, nil
}

func (fakeSnapshotStorage) WrapKey(_, _ string, key []byte) ([]byte, error) { return key, nil }

func (fakeSnapshotStorage) UnwrapKey(_, _ string, wrapped []byte) ([]byte, error) {
	if len(wrapped) == 0 {
		return make([]byte, snapshot.KeySize), nil
	}
	return wrapped, nil
}

type snapshotEgressTestStore struct {
	snap       sqlc.Snapshot
	grant      *sqlc.SnapshotRestoreGrant
	phases     []string
	failedMsgs []string
}

func (s *snapshotEgressTestStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s))
}

func (s *snapshotEgressTestStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s), nil)
}

func (s *snapshotEgressTestStore) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "SetSnapshotFormat"),
		strings.Contains(query, "PinInstanceRecovery"),
		strings.Contains(query, "CancelSnapshotRestoreGrants"),
		strings.Contains(query, "UpdateInstanceState"),
		strings.Contains(query, "FailOperation"),
		strings.Contains(query, "FailSnapshot"),
		strings.Contains(query, "audit_logs"),
		strings.Contains(query, "UPDATE operations"),
		strings.Contains(query, "UPDATE agent_instances"):
		for _, a := range args {
			if msg, ok := a.(string); ok && strings.Contains(msg, "cross-instance") {
				s.failedMsgs = append(s.failedMsgs, msg)
			}
			if txt, ok := a.(pgtype.Text); ok && txt.Valid && strings.Contains(txt.String, "cross-instance") {
				s.failedMsgs = append(s.failedMsgs, txt.String)
			}
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	default:
		return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
	}
}

func (s *snapshotEgressTestStore) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "ListSnapshotPacks") {
		return &emptySnapshotRows{}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}

func (s *snapshotEgressTestStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "GetSnapshotRestoreGrant"):
		if s.grant == nil {
			return reliabilityRow{err: pgx.ErrNoRows}
		}
		return restoreGrantScanRow{grant: *s.grant}
	case strings.Contains(query, "GetSnapshotByID"),
		strings.Contains(query, "GetSnapshot"),
		strings.Contains(query, "StartSnapshotUpload"):
		return snapshotScanRow{snap: s.snap}
	case strings.Contains(query, "LatestAvailableSnapshotV2"):
		return reliabilityRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "LockSnapshotInstance"),
		strings.Contains(query, "LockInstance"),
		strings.Contains(query, "FailOperation"),
		strings.Contains(query, "FinishOperation"):
		for _, a := range args {
			if msg, ok := a.(string); ok && strings.Contains(msg, "cross-instance") {
				s.failedMsgs = append(s.failedMsgs, msg)
			}
			if txt, ok := a.(pgtype.Text); ok && txt.Valid && strings.Contains(txt.String, "cross-instance") {
				s.failedMsgs = append(s.failedMsgs, txt.String)
			}
		}
		return reliabilityRow{}
	case strings.Contains(query, "GetInstanceRecovery"):
		return recoveryScanRow{snapshotID: s.snap.ID}
	case strings.Contains(query, "SetOperationPhase"):
		if len(args) > 0 {
			if phase, ok := args[0].(string); ok {
				s.phases = append(s.phases, phase)
			}
		}
		return reliabilityRow{}
	default:
		return reliabilityRow{err: errors.New("unexpected query row: " + query)}
	}
}

type snapshotScanRow struct{ snap sqlc.Snapshot }

func (r snapshotScanRow) Scan(dest ...any) error {
	vals := []any{
		r.snap.ID, r.snap.TenantID, r.snap.ProjectID, r.snap.InstanceID, r.snap.OwnerID,
		r.snap.Type, r.snap.Status, r.snap.ObjectKey, r.snap.SizeBytes, r.snap.WrappedKey,
		r.snap.RuntimeVersionID, r.snap.OperationID, r.snap.Error, r.snap.CreatedBy,
		r.snap.CreatedAt, r.snap.UpdatedAt, r.snap.CompletedAt, r.snap.ExpiresAt,
		r.snap.Segments, r.snap.FormatVersion, r.snap.IndexBytes, r.snap.ReferencedBytes,
		r.snap.PresignState, r.snap.MaxUploadUrlExpiresAt, r.snap.ObjectCleanupPending,
		r.snap.DeleteAfterCleanup, r.snap.UploadQuiescedAt, r.snap.CaptureRuntimeTrack,
		r.snap.SourceBootEpoch, r.snap.SourceTargetID, r.snap.SourceDataGeneration,
		r.snap.QuiescedCaptureVerified,
	}
	if len(dest) != len(vals) {
		return errors.New("unexpected snapshot scan column count")
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(vals[i]))
	}
	return nil
}

type recoveryScanRow struct{ snapshotID string }

func (r recoveryScanRow) Scan(dest ...any) error {
	if len(dest) >= 4 {
		if ptr, ok := dest[3].(*pgtype.Text); ok {
			*ptr = pgtype.Text{String: r.snapshotID, Valid: true}
		}
	}
	return nil
}

type emptySnapshotRows struct{}

func (*emptySnapshotRows) Close()                                       {}
func (*emptySnapshotRows) Err() error                                   { return nil }
func (*emptySnapshotRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*emptySnapshotRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*emptySnapshotRows) RawValues() [][]byte                          { return nil }
func (*emptySnapshotRows) Conn() *pgx.Conn                              { return nil }
func (*emptySnapshotRows) TypeMap() *pgtype.Map                         { return nil }
func (*emptySnapshotRows) Next() bool                                   { return false }
func (*emptySnapshotRows) Values() ([]any, error)                       { return nil, nil }
func (*emptySnapshotRows) Scan(...any) error                            { return nil }

type dialingProvider struct {
	caps provider.Capabilities
	addr string
}

func (*dialingProvider) Ensure(context.Context, provider.EnsureRequest) error { return nil }
func (*dialingProvider) Stop(context.Context, provider.StopRequest) error     { return nil }
func (*dialingProvider) Delete(context.Context, provider.DeleteRequest) error { return nil }
func (p *dialingProvider) Capabilities() provider.Capabilities                { return p.caps }
func (p *dialingProvider) Dial(ctx context.Context, _ provider.Instance, _ uint32) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", p.addr)
}

func TestSnapshotUploadAndRestoreSyncEgressBeforeAgentCall(t *testing.T) {
	const (
		tenantID   = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
		projectID  = "prj_1"
		instanceID = "ins_1"
		nodeID     = "nod_1"
		snapshotID = "snp_1"
	)
	key := make([]byte, snapshot.KeySize)

	cases := []struct {
		name      string
		action    string
		format    int
		tunneled  bool
		syncErr   error
		wantSync  string
		wantAgent string
		wantPhase string
	}{
		{
			name: "upload v1 node", action: "upload", format: snapshot.FormatV1,
			wantSync: "sync_node:" + nodeID, wantAgent: "agent:/v1/snapshot", wantPhase: phaseAwaitSnapshot,
		},
		{
			name: "upload v2 node", action: "upload", format: snapshot.FormatV2,
			wantSync: "sync_node:" + nodeID, wantAgent: "agent:/v1/snapshot", wantPhase: phaseAwaitSnapshot,
		},
		{
			name: "upload v1 tunnel", action: "upload", format: snapshot.FormatV1, tunneled: true,
			wantSync: "sync_tunnel:" + tenantID + "/" + projectID + "/" + instanceID, wantAgent: "agent:/v1/snapshot", wantPhase: phaseAwaitSnapshot,
		},
		{
			name: "upload v2 tunnel best-effort on sync error", action: "upload", format: snapshot.FormatV2, tunneled: true,
			syncErr:  errors.New("temporary sync failure"),
			wantSync: "sync_tunnel:" + tenantID + "/" + projectID + "/" + instanceID, wantAgent: "agent:/v1/snapshot", wantPhase: phaseAwaitSnapshot,
		},
		{
			name: "restore v1 node", action: "restore", format: snapshot.FormatV1,
			wantSync: "sync_node:" + nodeID, wantAgent: "agent:/v1/restore", wantPhase: phaseAwaitRestore,
		},
		{
			name: "restore v2 node best-effort on sync error", action: "restore", format: snapshot.FormatV2,
			syncErr:  errors.New("temporary sync failure"),
			wantSync: "sync_node:" + nodeID, wantAgent: "agent:/v1/restore", wantPhase: phaseAwaitRestore,
		},
		{
			name: "restore v1 tunnel", action: "restore", format: snapshot.FormatV1, tunneled: true,
			wantSync: "sync_tunnel:" + tenantID + "/" + projectID + "/" + instanceID, wantAgent: "agent:/v1/restore", wantPhase: phaseAwaitRestore,
		},
		{
			name: "restore v2 tunnel", action: "restore", format: snapshot.FormatV2, tunneled: true,
			wantSync: "sync_tunnel:" + tenantID + "/" + projectID + "/" + instanceID, wantAgent: "agent:/v1/restore", wantPhase: phaseAwaitRestore,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu     sync.Mutex
				events []string
				logs   strings.Builder
			)
			record := func(ev string) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/status":
					w.Header().Set("Content-Type", "application/json")
					if tc.format == snapshot.FormatV2 {
						_, _ = w.Write([]byte(`{"restore_protocol":"` + runtimeagent.RestoreProtocolStagedV1 + `","snapshot_formats":[1,2]}`))
					} else {
						_, _ = w.Write([]byte(`{"restore_protocol":"` + runtimeagent.RestoreProtocolStagedV1 + `","snapshot_formats":[1]}`))
					}
				case "/v1/snapshot", "/v1/restore":
					record("agent:" + r.URL.Path)
					w.WriteHeader(http.StatusAccepted)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			snap := sqlc.Snapshot{
				ID:            snapshotID,
				TenantID:      tenantID,
				ProjectID:     projectID,
				InstanceID:    instanceID,
				Status:        "pending",
				ObjectKey:     "tenants/" + tenantID + "/snapshots/" + snapshotID,
				WrappedKey:    key,
				Segments:      1,
				FormatVersion: int32(tc.format), //nolint:gosec // test format constant (1 or 2)
			}
			if tc.action == "restore" {
				snap.Status = "available"
			}
			st := &snapshotEgressTestStore{snap: snap}
			caps := provider.Capabilities{Access: provider.AccessNodeTunnel}
			inst := sqlc.AgentInstance{
				ID:               instanceID,
				TenantID:         tenantID,
				ProjectID:        projectID,
				DiskBytes:        1 << 30,
				SnapshotKey:      key,
				TunnelCertSerial: "serial_1",
			}
			if tc.tunneled {
				caps.Access = provider.AccessInstanceTunnel
				if tc.format == snapshot.FormatV1 {
					inst.TunnelCertSerial = ""
				}
			} else {
				inst.NodeID = pgtype.Text{String: nodeID, Valid: true}
			}

			c := NewController(Options{
				Logger:       slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})),
				Store:        st,
				Snapshots:    fakeSnapshotStorage{},
				PlatformCert: srv.TLS.Certificates[0],
				ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
					return &dialingProvider{caps: caps, addr: srv.Listener.Addr().String()}
				},
			})
			syncer := &recordingSnapshotEgressSyncer{record: record, err: tc.syncErr}
			c.SetEgressSyncer(syncer)

			op := sqlc.Operation{
				ID:         "op_1",
				TenantID:   tenantID,
				InstanceID: instanceID,
				SnapshotID: pgtype.Text{String: snapshotID, Valid: true},
			}
			var err error
			if tc.action == "upload" {
				_, err = c.startSnapshotUpload(context.Background(), op, inst)
			} else {
				_, err = c.startRestore(context.Background(), op, inst)
			}
			if err != nil {
				t.Fatalf("%s returned error: %v", tc.action, err)
			}
			wantEvents := []string{tc.wantSync, tc.wantAgent}
			if !reflect.DeepEqual(events, wantEvents) {
				t.Fatalf("events = %v, want %v", events, wantEvents)
			}
			if !reflect.DeepEqual(st.phases, []string{tc.wantPhase}) {
				t.Fatalf("phases = %v, want [%s]", st.phases, tc.wantPhase)
			}
			if tc.syncErr != nil && !strings.Contains(logs.String(), "level=WARN") {
				t.Fatalf("expected warning log on best-effort egress sync failure, got %q", logs.String())
			}
		})
	}
}

type restoreGrantScanRow struct{ grant sqlc.SnapshotRestoreGrant }

func (r restoreGrantScanRow) Scan(dest ...any) error {
	vals := []any{
		r.grant.ID, r.grant.TenantID, r.grant.OwnerID, r.grant.SourceSnapshotID,
		r.grant.SourceInstanceID, r.grant.DestInstanceID, r.grant.OperationID,
		r.grant.Scope, r.grant.ReadOnly, r.grant.ExpiresAt, r.grant.ConsumedAt,
		r.grant.CancelledAt, r.grant.CreatedAt, r.grant.UpdatedAt,
	}
	if len(dest) != len(vals) {
		return fmt.Errorf("unexpected restore grant column count: got %d want %d", len(dest), len(vals))
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(vals[i]))
	}
	return nil
}

func TestCrossInstanceRestoreRejectsLegacyRuntimeAgent(t *testing.T) {
	const (
		tenantID   = "tnt_cross_1"
		projectID  = "prj_cross_1"
		ownerID    = "usr_cross_1"
		srcInstID  = "ins_source_a"
		dstInstID  = "ins_dest_b"
		snapshotID = "snp_cross_1"
	)
	key := make([]byte, 32)
	snap := sqlc.Snapshot{
		ID:            snapshotID,
		TenantID:      tenantID,
		ProjectID:     projectID,
		InstanceID:    srcInstID,
		OwnerID:       ownerID,
		Status:        "available",
		ObjectKey:     "tenants/" + tenantID + "/snapshots/" + snapshotID,
		WrappedKey:    key,
		Segments:      1,
		FormatVersion: snapshot.FormatV1,
	}
	grant := &sqlc.SnapshotRestoreGrant{
		ID:               "grt_1",
		TenantID:         tenantID,
		OwnerID:          ownerID,
		SourceSnapshotID: snapshotID,
		SourceInstanceID: srcInstID,
		DestInstanceID:   dstInstID,
		OperationID:      "op_cross_1",
		Scope:            "restore",
		ExpiresAt:        pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	}
	inst := sqlc.AgentInstance{
		ID:        dstInstID,
		TenantID:  tenantID,
		ProjectID: projectID,
		OwnerID:   ownerID,
		NodeID:    pgtype.Text{String: "node_1", Valid: true},
	}
	op := sqlc.Operation{
		ID:         "op_cross_1",
		TenantID:   tenantID,
		InstanceID: dstInstID,
		SnapshotID: pgtype.Text{String: snapshotID, Valid: true},
	}

	var restoreCalled bool
	legacySrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/status":
			_, _ = w.Write([]byte(`{"restore_protocol":"` + runtimeagent.RestoreProtocolStagedV1 + `"}`))
		case "/v1/restore":
			if r.Method == http.MethodPost {
				restoreCalled = true
				w.WriteHeader(http.StatusAccepted)
				return
			}
			_, _ = w.Write([]byte(`{"snapshot_id":"` + snapshotID + `","state":"succeeded","restore_protocol":"` + runtimeagent.RestoreProtocolStagedV1 + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer legacySrv.Close()

	st1 := &snapshotEgressTestStore{snap: snap, grant: grant}
	c := NewController(Options{
		Logger:       slog.New(slog.DiscardHandler),
		Store:        st1,
		Snapshots:    fakeSnapshotStorage{},
		PlatformCert: legacySrv.TLS.Certificates[0],
		ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
			return &dialingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}, addr: legacySrv.Listener.Addr().String()}
		},
	})
	if _, err := c.startRestore(context.Background(), op, inst); err != nil {
		t.Fatalf("startRestore unexpected error: %v", err)
	}
	if restoreCalled {
		t.Fatal("legacy agent without cross_instance_sanitize must never receive POST /v1/restore")
	}
	if len(st1.failedMsgs) == 0 {
		t.Fatalf("expected startRestore to fail closed with cross-instance message, got phases=%v failed=%v", st1.phases, st1.failedMsgs)
	}

	st2 := &snapshotEgressTestStore{snap: snap, grant: grant}
	c2 := NewController(Options{
		Logger:       slog.New(slog.DiscardHandler),
		Store:        st2,
		Snapshots:    fakeSnapshotStorage{},
		PlatformCert: legacySrv.TLS.Certificates[0],
		ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
			return &dialingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}, addr: legacySrv.Listener.Addr().String()}
		},
	})
	if _, err := c2.awaitRestore(context.Background(), op, inst); err != nil {
		t.Fatalf("awaitRestore unexpected error: %v", err)
	}
	if len(st2.failedMsgs) == 0 {
		t.Fatalf("expected awaitRestore to fail closed without cross_instance_sanitized receipt, got phases=%v", st2.phases)
	}
}

type snapshotPackRows struct {
	packs []sqlc.SnapshotPack
	idx   int
}

func (*snapshotPackRows) Close()                                       {}
func (*snapshotPackRows) Err() error                                   { return nil }
func (*snapshotPackRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (*snapshotPackRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*snapshotPackRows) RawValues() [][]byte                          { return nil }
func (*snapshotPackRows) Conn() *pgx.Conn                              { return nil }
func (*snapshotPackRows) TypeMap() *pgtype.Map                         { return nil }
func (*snapshotPackRows) Values() ([]any, error)                       { return nil, nil }
func (r *snapshotPackRows) Next() bool {
	if r.idx >= len(r.packs) {
		return false
	}
	r.idx++
	return true
}

func (r *snapshotPackRows) Scan(dest ...any) error {
	p := r.packs[r.idx-1]
	vals := []any{
		p.ID, p.TenantID, p.ProjectID, p.InstanceID, p.OwnerID,
		p.ObjectKey, p.SizeBytes, p.CreatedAt, p.UpdatedAt, p.Deleting,
	}
	if len(dest) != len(vals) {
		return fmt.Errorf("unexpected snapshot_pack scan column count: got %d want %d", len(dest), len(vals))
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(vals[i]))
	}
	return nil
}

type insertedPackRecord struct {
	ID         string
	TenantID   string
	ProjectID  string
	InstanceID string
	OwnerID    string
	ObjectKey  string
	SizeBytes  int64
}

type completeV2FakeDB struct {
	snap          sqlc.Snapshot
	existingPacks []sqlc.SnapshotPack
	sqlDelay      time.Duration

	failBatchAtCall    int
	batchErr           error
	failRefBatchAtCall int
	refBatchErr        error
	zeroRowRefPack     string

	totalQueries      int
	singleInsertCalls int
	batchInsertCalls  int
	batchChunkSizes   []int
	insertedPacks     []insertedPackRecord
	packRefCalls      []string
	packRefBatchCalls int
	packRefChunkSizes []int
	completeCalls     int
	completedSize     int64
	completedIndex    int64
	completedRefBytes int64
	completedSegments int32
}

func (db *completeV2FakeDB) resetCounters() {
	db.totalQueries = 0
	db.singleInsertCalls = 0
	db.batchInsertCalls = 0
	db.batchChunkSizes = db.batchChunkSizes[:0]
	db.insertedPacks = db.insertedPacks[:0]
	db.packRefCalls = db.packRefCalls[:0]
	db.packRefBatchCalls = 0
	db.packRefChunkSizes = db.packRefChunkSizes[:0]
	db.completeCalls = 0
}

func (db *completeV2FakeDB) delay() {
	if db.sqlDelay > 0 {
		time.Sleep(db.sqlDelay)
	}
}

func (db *completeV2FakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	db.totalQueries++
	db.delay()
	switch {
	case strings.Contains(query, "CreateSnapshotPacksBatch"):
		db.batchInsertCalls++
		if db.failBatchAtCall > 0 && db.batchInsertCalls == db.failBatchAtCall {
			return pgconn.CommandTag{}, db.batchErr
		}
		ids := args[0].([]string)
		tenantID := args[1].(string)
		projectID := args[2].(string)
		instanceID := args[3].(string)
		ownerID := args[4].(string)
		objectKeys := args[5].([]string)
		sizeBytes := args[6].([]int64)
		if len(ids) != len(objectKeys) || len(ids) != len(sizeBytes) {
			return pgconn.CommandTag{}, fmt.Errorf("mismatched batch arg lengths: ids=%d keys=%d sizes=%d", len(ids), len(objectKeys), len(sizeBytes))
		}
		db.batchChunkSizes = append(db.batchChunkSizes, len(ids))
		for i := range ids {
			db.insertedPacks = append(db.insertedPacks, insertedPackRecord{
				ID:         ids[i],
				TenantID:   tenantID,
				ProjectID:  projectID,
				InstanceID: instanceID,
				OwnerID:    ownerID,
				ObjectKey:  objectKeys[i],
				SizeBytes:  sizeBytes[i],
			})
		}
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", len(ids))), nil
	case strings.Contains(query, "CreateSnapshotPackRefsBatch"):
		db.packRefBatchCalls++
		if db.failRefBatchAtCall > 0 && db.packRefBatchCalls == db.failRefBatchAtCall {
			return pgconn.CommandTag{}, db.refBatchErr
		}
		packIDs := args[2].([]string)
		db.packRefChunkSizes = append(db.packRefChunkSizes, len(packIDs))
		db.packRefCalls = append(db.packRefCalls, packIDs...)
		affected := len(packIDs)
		if db.zeroRowRefPack != "" {
			for _, id := range packIDs {
				if id == db.zeroRowRefPack {
					affected--
				}
			}
		}
		return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", affected)), nil
	case strings.Contains(query, "CreateSnapshotPackRef"):
		packID := args[2].(string)
		db.packRefCalls = append(db.packRefCalls, packID)
		if db.zeroRowRefPack != "" && packID == db.zeroRowRefPack {
			return pgconn.NewCommandTag("INSERT 0 0"), nil
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "CreateSnapshotPack :exec"):
		db.singleInsertCalls++
		db.insertedPacks = append(db.insertedPacks, insertedPackRecord{
			ID:         args[0].(string),
			TenantID:   args[1].(string),
			ProjectID:  args[2].(string),
			InstanceID: args[3].(string),
			OwnerID:    args[4].(string),
			ObjectKey:  args[5].(string),
			SizeBytes:  args[6].(int64),
		})
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
	}
}

func (db *completeV2FakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	db.totalQueries++
	db.delay()
	if strings.Contains(query, "ListInstanceSnapshotPacks") {
		return &snapshotPackRows{packs: db.existingPacks}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (db *completeV2FakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.totalQueries++
	db.delay()
	switch {
	case strings.Contains(query, "LockSnapshotInstance"):
		return reliabilityRow{}
	case strings.Contains(query, "LockSnapshot"):
		return snapshotScanRow{snap: db.snap}
	case strings.Contains(query, "CompleteSnapshotV2"):
		db.completeCalls++
		db.completedSize = args[0].(int64)
		db.completedIndex = args[1].(int64)
		db.completedRefBytes = args[2].(int64)
		db.completedSegments = args[3].(int32)
		return snapshotScanRow{snap: db.snap}
	default:
		return reliabilityRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

func makeNewPacksFixture(snapID string, count int) ([]snapshot.PackInfo, []string, int64) {
	newPacks := make([]snapshot.PackInfo, count)
	refNames := make([]string, count)
	var totalBytes int64
	for i := range count {
		name := fmt.Sprintf("%s-%05d", snapID, i)
		size := int64(1024 + i)
		newPacks[i] = snapshot.PackInfo{Name: name, Size: size}
		refNames[i] = name
		totalBytes += size
	}
	return newPacks, refNames, totalBytes
}

func TestCompleteSnapshotV2BatchPackInserts(t *testing.T) {
	const (
		tenantID   = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
		projectID  = "prj_snap_batch"
		instanceID = "ins_snap_batch"
		ownerID    = "usr_snap_batch"
		snapshotID = "snp_batch_1"
		indexBytes = int64(4096)
	)
	inst := sqlc.AgentInstance{ID: instanceID, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID}
	snap := sqlc.Snapshot{
		ID: snapshotID, TenantID: tenantID, ProjectID: projectID, InstanceID: instanceID, OwnerID: ownerID, Status: "uploading",
	}
	wantPrefix := "tenants/" + tenantID + "/instances/" + instanceID + "/packs"

	t.Run("zero new packs referencing existing pack", func(t *testing.T) {
		db := &completeV2FakeDB{
			snap: snap,
			existingPacks: []sqlc.SnapshotPack{
				{ID: "snp_prev-00000", TenantID: tenantID, InstanceID: instanceID, SizeBytes: 8192},
				{ID: "snp_prev-deleting", TenantID: tenantID, InstanceID: instanceID, SizeBytes: 999, Deleting: true},
			},
		}
		st := runtimeagent.JobStatus{
			Packs:      []string{"snp_prev-00000"},
			IndexBytes: indexBytes,
		}
		if err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st); err != nil {
			t.Fatalf("completeSnapshotV2: %v", err)
		}
		if db.batchInsertCalls != 0 || db.singleInsertCalls != 0 {
			t.Fatalf("insert calls = batch:%d single:%d, want 0/0", db.batchInsertCalls, db.singleInsertCalls)
		}
		if len(db.packRefCalls) != 1 || db.packRefCalls[0] != "snp_prev-00000" {
			t.Fatalf("packRefCalls = %v, want [snp_prev-00000]", db.packRefCalls)
		}
		if db.completeCalls != 1 || db.completedSize != indexBytes || db.completedRefBytes != 8192+indexBytes || db.completedSegments != 0 {
			t.Fatalf("complete args: calls=%d size=%d ref=%d seg=%d", db.completeCalls, db.completedSize, db.completedRefBytes, db.completedSegments)
		}
	})

	t.Run("one new pack", func(t *testing.T) {
		db := &completeV2FakeDB{snap: snap}
		newPacks, refs, totalBytes := makeNewPacksFixture(snapshotID, 1)
		st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
		if err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st); err != nil {
			t.Fatalf("completeSnapshotV2: %v", err)
		}
		if db.batchInsertCalls != 1 || db.singleInsertCalls != 0 {
			t.Fatalf("insert calls = batch:%d single:%d, want 1/0", db.batchInsertCalls, db.singleInsertCalls)
		}
		if !reflect.DeepEqual(db.batchChunkSizes, []int{1}) {
			t.Fatalf("batchChunkSizes = %v, want [1]", db.batchChunkSizes)
		}
		want := insertedPackRecord{
			ID:         snapshotID + "-00000",
			TenantID:   tenantID,
			ProjectID:  projectID,
			InstanceID: instanceID,
			OwnerID:    ownerID,
			ObjectKey:  wantPrefix + "/" + snapshotID + "-00000",
			SizeBytes:  1024,
		}
		if len(db.insertedPacks) != 1 || db.insertedPacks[0] != want {
			t.Fatalf("insertedPacks = %+v, want [%+v]", db.insertedPacks, want)
		}
		if db.completedSize != totalBytes+indexBytes || db.completedRefBytes != totalBytes+indexBytes || db.completedSegments != 1 {
			t.Fatalf("complete args: size=%d ref=%d seg=%d", db.completedSize, db.completedRefBytes, db.completedSegments)
		}
	})

	t.Run("200 new packs in single batch query", func(t *testing.T) {
		db := &completeV2FakeDB{snap: snap}
		newPacks, refs, totalBytes := makeNewPacksFixture(snapshotID, 200)
		st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
		if err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st); err != nil {
			t.Fatalf("completeSnapshotV2: %v", err)
		}
		if db.batchInsertCalls != 1 || db.singleInsertCalls != 0 {
			t.Fatalf("insert calls = batch:%d single:%d, want 1/0", db.batchInsertCalls, db.singleInsertCalls)
		}
		if !reflect.DeepEqual(db.batchChunkSizes, []int{200}) {
			t.Fatalf("batchChunkSizes = %v, want [200]", db.batchChunkSizes)
		}
		if len(db.insertedPacks) != 200 {
			t.Fatalf("insertedPacks len = %d, want 200", len(db.insertedPacks))
		}
		if len(db.packRefCalls) != 200 || db.packRefBatchCalls != 1 || !reflect.DeepEqual(db.packRefChunkSizes, []int{200}) {
			t.Fatalf("packRefs = len:%d batchCalls:%d chunks:%v, want len:200 batchCalls:1 chunks:[200]",
				len(db.packRefCalls), db.packRefBatchCalls, db.packRefChunkSizes)
		}
		if db.completedSize != totalBytes+indexBytes || db.completedRefBytes != totalBytes+indexBytes || db.completedSegments != 200 {
			t.Fatalf("complete args: size=%d ref=%d seg=%d", db.completedSize, db.completedRefBytes, db.completedSegments)
		}
	})

	t.Run("chunking at 500, 501, and 1001 new packs", func(t *testing.T) {
		for _, tc := range []struct {
			count      int
			wantChunks []int
		}{
			{count: 500, wantChunks: []int{500}},
			{count: 501, wantChunks: []int{500, 1}},
			{count: 1001, wantChunks: []int{500, 500, 1}},
		} {
			db := &completeV2FakeDB{snap: snap}
			newPacks, refs, totalBytes := makeNewPacksFixture(snapshotID, tc.count)
			st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
			if err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st); err != nil {
				t.Fatalf("count=%d completeSnapshotV2: %v", tc.count, err)
			}
			if db.batchInsertCalls != len(tc.wantChunks) || db.singleInsertCalls != 0 {
				t.Fatalf("count=%d insert calls = batch:%d single:%d, want %d/0", tc.count, db.batchInsertCalls, db.singleInsertCalls, len(tc.wantChunks))
			}
			if !reflect.DeepEqual(db.batchChunkSizes, tc.wantChunks) {
				t.Fatalf("count=%d batchChunkSizes = %v, want %v", tc.count, db.batchChunkSizes, tc.wantChunks)
			}
			if len(db.insertedPacks) != tc.count {
				t.Fatalf("count=%d insertedPacks len = %d, want %d", tc.count, len(db.insertedPacks), tc.count)
			}
			if db.insertedPacks[tc.count-1].ID != fmt.Sprintf("%s-%05d", snapshotID, tc.count-1) {
				t.Fatalf("count=%d last inserted ID = %q", tc.count, db.insertedPacks[tc.count-1].ID)
			}
			if db.completedSize != totalBytes+indexBytes || int(db.completedSegments) != tc.count {
				t.Fatalf("count=%d complete args: size=%d seg=%d", tc.count, db.completedSize, db.completedSegments)
			}
		}
	})

	t.Run("duplicate name within NewPacks rejected with zero inserts", func(t *testing.T) {
		newPacks, refs, _ := makeNewPacksFixture(snapshotID, 510)
		newPacks[505].Name = newPacks[0].Name
		db := &completeV2FakeDB{snap: snap}
		st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
		err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st)
		if !errors.Is(err, errSnapshotResult) || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("err = %v, want errSnapshotResult 'already exists'", err)
		}
		if db.batchInsertCalls != 0 || db.singleInsertCalls != 0 || len(db.packRefCalls) != 0 || db.completeCalls != 0 {
			t.Fatalf("expected 0 writes on duplicate NewPacks, got batch=%d single=%d refs=%d complete=%d",
				db.batchInsertCalls, db.singleInsertCalls, len(db.packRefCalls), db.completeCalls)
		}
	})

	t.Run("conflict with existing pack name rejected with zero inserts", func(t *testing.T) {
		newPacks, refs, _ := makeNewPacksFixture(snapshotID, 10)
		db := &completeV2FakeDB{
			snap: snap,
			existingPacks: []sqlc.SnapshotPack{
				{ID: newPacks[5].Name, TenantID: tenantID, InstanceID: instanceID, SizeBytes: 123},
			},
		}
		st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
		err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st)
		if !errors.Is(err, errSnapshotResult) || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("err = %v, want errSnapshotResult 'already exists'", err)
		}
		if db.batchInsertCalls != 0 || db.singleInsertCalls != 0 || len(db.packRefCalls) != 0 || db.completeCalls != 0 {
			t.Fatalf("expected 0 writes on existing pack conflict, got batch=%d single=%d refs=%d complete=%d",
				db.batchInsertCalls, db.singleInsertCalls, len(db.packRefCalls), db.completeCalls)
		}
	})

	t.Run("conflict with deleting existing pack across chunk boundary returns retriable error with zero inserts", func(t *testing.T) {
		newPacks, refs, _ := makeNewPacksFixture(snapshotID, 501)
		db := &completeV2FakeDB{
			snap: snap,
			existingPacks: []sqlc.SnapshotPack{
				{ID: newPacks[500].Name, TenantID: tenantID, InstanceID: instanceID, SizeBytes: 456, Deleting: true},
			},
		}
		st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
		err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st)
		if err == nil {
			t.Fatal("expected error for conflict with deleting existing pack, got nil")
		}
		if errors.Is(err, errSnapshotResult) || errors.Is(err, domain.ErrInvalidState) {
			t.Fatalf("err = %v, want retriable non-errSnapshotResult error", err)
		}
		if !strings.Contains(err.Error(), "being deleted") {
			t.Fatalf("err = %v, want message mentioning 'being deleted'", err)
		}
		if db.batchInsertCalls != 0 || db.singleInsertCalls != 0 || len(db.packRefCalls) != 0 || db.completeCalls != 0 {
			t.Fatalf("expected 0 writes on deleting pack conflict, got batch=%d single=%d refs=%d complete=%d",
				db.batchInsertCalls, db.singleInsertCalls, len(db.packRefCalls), db.completeCalls)
		}

		refOnlyDB := &completeV2FakeDB{
			snap: snap,
			existingPacks: []sqlc.SnapshotPack{
				{ID: "snp_prev-deleting", TenantID: tenantID, InstanceID: instanceID, SizeBytes: 456, Deleting: true},
			},
		}
		refErr := completeSnapshotV2(context.Background(), sqlc.New(refOnlyDB), inst, snap, runtimeagent.JobStatus{
			Packs: []string{"snp_prev-deleting"},
		})
		if !errors.Is(refErr, errSnapshotResult) || !strings.Contains(refErr.Error(), "unknown pack") {
			t.Fatalf("referencing deleting pack err = %v, want errSnapshotResult 'unknown pack'", refErr)
		}
	})

	t.Run("invalid pack prefix or negative size rejected with zero inserts", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			bad  snapshot.PackInfo
		}{
			{name: "wrong prefix", bad: snapshot.PackInfo{Name: "other-00001", Size: 100}},
			{name: "negative size", bad: snapshot.PackInfo{Name: snapshotID + "-00001", Size: -1}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := &completeV2FakeDB{snap: snap}
				st := runtimeagent.JobStatus{
					NewPacks: []snapshot.PackInfo{
						{Name: snapshotID + "-00000", Size: 100},
						tc.bad,
					},
					Packs: []string{snapshotID + "-00000"},
				}
				err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st)
				if !errors.Is(err, errSnapshotResult) || !strings.Contains(err.Error(), "unexpected new pack") {
					t.Fatalf("err = %v, want errSnapshotResult 'unexpected new pack'", err)
				}
				if db.batchInsertCalls != 0 || db.singleInsertCalls != 0 || len(db.packRefCalls) != 0 || db.completeCalls != 0 {
					t.Fatalf("expected 0 writes on invalid pack, got batch=%d single=%d refs=%d complete=%d",
						db.batchInsertCalls, db.singleInsertCalls, len(db.packRefCalls), db.completeCalls)
				}
			})
		}
	})

	t.Run("DB error propagation on first and second batch chunks", func(t *testing.T) {
		dbErr := errors.New("simulated postgres insert failure")
		for _, tc := range []struct {
			name       string
			packCount  int
			failAtCall int
		}{
			{name: "first chunk error", packCount: 20, failAtCall: 1},
			{name: "second chunk error", packCount: 600, failAtCall: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				newPacks, refs, _ := makeNewPacksFixture(snapshotID, tc.packCount)
				db := &completeV2FakeDB{snap: snap, failBatchAtCall: tc.failAtCall, batchErr: dbErr}
				st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
				err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st)
				if !errors.Is(err, dbErr) {
					t.Fatalf("err = %v, want %v", err, dbErr)
				}
				if db.batchInsertCalls != tc.failAtCall {
					t.Fatalf("batchInsertCalls = %d, want %d", db.batchInsertCalls, tc.failAtCall)
				}
				if len(db.packRefCalls) != 0 || db.completeCalls != 0 {
					t.Fatalf("expected no pack refs or completion after batch error, got refs=%d complete=%d", len(db.packRefCalls), db.completeCalls)
				}
			})
		}
	})

	t.Run("CreateSnapshotPackRefsBatch short-row detection preserved", func(t *testing.T) {
		newPacks, refs, _ := makeNewPacksFixture(snapshotID, 3)
		db := &completeV2FakeDB{snap: snap, zeroRowRefPack: refs[1]}
		st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
		err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st)
		if !errors.Is(err, errSnapshotResult) || !strings.Contains(err.Error(), "is no longer available") {
			t.Fatalf("err = %v, want errSnapshotResult 'is no longer available'", err)
		}
		if db.completeCalls != 0 {
			t.Fatalf("completeCalls = %d, want 0", db.completeCalls)
		}
	})

	t.Run("CreateSnapshotPackRefsBatch deduplicates, sorts ascending, chunks at 500, and propagates errors", func(t *testing.T) {
		newPacks, refs, totalBytes := makeNewPacksFixture(snapshotID, 5)
		unsortedWithDups := []string{refs[4], refs[1], refs[3], refs[1], refs[0], refs[2], refs[4]}
		db := &completeV2FakeDB{snap: snap}
		st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: unsortedWithDups, IndexBytes: indexBytes}
		if err := completeSnapshotV2(context.Background(), sqlc.New(db), inst, snap, st); err != nil {
			t.Fatalf("completeSnapshotV2 unsorted/dups: %v", err)
		}
		if db.packRefBatchCalls != 1 || !reflect.DeepEqual(db.packRefCalls, refs) {
			t.Fatalf("packRefCalls = %v (batchCalls=%d), want sorted deduplicated %v (1 call)", db.packRefCalls, db.packRefBatchCalls, refs)
		}
		if db.completedRefBytes != totalBytes+indexBytes {
			t.Fatalf("completedRefBytes = %d, want %d (must not double-count duplicate refs)", db.completedRefBytes, totalBytes+indexBytes)
		}

		new4k, refs4k, total4k := makeNewPacksFixture(snapshotID, 4000)
		db4k := &completeV2FakeDB{snap: snap}
		if err := completeSnapshotV2(context.Background(), sqlc.New(db4k), inst, snap, runtimeagent.JobStatus{
			NewPacks: new4k, Packs: refs4k, IndexBytes: indexBytes,
		}); err != nil {
			t.Fatalf("completeSnapshotV2 4000: %v", err)
		}
		if db4k.packRefBatchCalls != 8 || len(db4k.packRefCalls) != 4000 {
			t.Fatalf("4000 refs: batchCalls=%d totalRefs=%d, want 8/4000", db4k.packRefBatchCalls, len(db4k.packRefCalls))
		}
		if db4k.completedRefBytes != total4k+indexBytes {
			t.Fatalf("4000 completedRefBytes = %d, want %d", db4k.completedRefBytes, total4k+indexBytes)
		}

		dbUnk := &completeV2FakeDB{snap: snap}
		errUnk := completeSnapshotV2(context.Background(), sqlc.New(dbUnk), inst, snap, runtimeagent.JobStatus{
			NewPacks: newPacks,
			Packs:    []string{refs[0], "snp_unknown-99999"},
		})
		if !errors.Is(errUnk, errSnapshotResult) || !strings.Contains(errUnk.Error(), "unknown pack") {
			t.Fatalf("unknown pack err = %v, want errSnapshotResult 'unknown pack'", errUnk)
		}
		if dbUnk.packRefBatchCalls != 0 || dbUnk.completeCalls != 0 {
			t.Fatalf("expected 0 ref calls and 0 complete calls on unknown pack, got refs=%d complete=%d", dbUnk.packRefBatchCalls, dbUnk.completeCalls)
		}

		refErr := errors.New("simulated ref batch failure")
		new600, refs600, _ := makeNewPacksFixture(snapshotID, 600)
		dbRefErr := &completeV2FakeDB{snap: snap, failRefBatchAtCall: 2, refBatchErr: refErr}
		err2 := completeSnapshotV2(context.Background(), sqlc.New(dbRefErr), inst, snap, runtimeagent.JobStatus{
			NewPacks: new600, Packs: refs600, IndexBytes: indexBytes,
		})
		if !errors.Is(err2, refErr) {
			t.Fatalf("2nd ref chunk err = %v, want %v", err2, refErr)
		}
		if dbRefErr.packRefBatchCalls != 2 || dbRefErr.completeCalls != 0 {
			t.Fatalf("2nd ref chunk calls = %d complete = %d, want 2/0", dbRefErr.packRefBatchCalls, dbRefErr.completeCalls)
		}
	})
}

func BenchmarkCompleteSnapshotV2_200NewPacks(b *testing.B) {
	const (
		tenantID   = "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
		projectID  = "prj_snap_bench"
		instanceID = "ins_snap_bench"
		ownerID    = "usr_snap_bench"
		snapshotID = "snp_bench_200"
		packCount  = 200
		indexBytes = int64(4096)
		sqlRTT     = 50 * time.Microsecond
	)
	inst := sqlc.AgentInstance{ID: instanceID, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID}
	snap := sqlc.Snapshot{
		ID: snapshotID, TenantID: tenantID, ProjectID: projectID, InstanceID: instanceID, OwnerID: ownerID, Status: "uploading",
	}
	newPacks, refs, _ := makeNewPacksFixture(snapshotID, packCount)
	st := runtimeagent.JobStatus{NewPacks: newPacks, Packs: refs, IndexBytes: indexBytes}
	ctx := context.Background()

	completeSequentialBaseline := func(q *sqlc.Queries) error {
		if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		current, err := q.LockSnapshot(ctx, sqlc.LockSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: snap.ID})
		if err != nil {
			return err
		}
		if current.Status != "pending" && current.Status != "uploading" {
			return fmt.Errorf("%w: the snapshot is no longer being created", errSnapshotResult)
		}
		prefix, err := packsPrefix(inst.TenantID, inst.ID)
		if err != nil {
			return err
		}
		existing, err := q.ListInstanceSnapshotPacks(ctx, sqlc.ListInstanceSnapshotPacksParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if err != nil {
			return err
		}
		sizes := make(map[string]int64, len(existing))
		for _, p := range existing {
			if !p.Deleting {
				sizes[p.ID] = p.SizeBytes
			}
		}
		var added int64
		for _, p := range st.NewPacks {
			if !strings.HasPrefix(p.Name, snap.ID+"-") || p.Size < 0 {
				return fmt.Errorf("%w: unexpected new pack %q", errSnapshotResult, p.Name)
			}
			if _, dup := sizes[p.Name]; dup {
				return fmt.Errorf("%w: pack %q already exists", errSnapshotResult, p.Name)
			}
			if err := q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{
				ID: p.Name, TenantID: inst.TenantID, ProjectID: snap.ProjectID, InstanceID: inst.ID, OwnerID: snap.OwnerID,
				ObjectKey: prefix + "/" + p.Name, SizeBytes: p.Size,
			}); err != nil {
				return err
			}
			sizes[p.Name] = p.Size
			added += p.Size
		}
		var referenced int64
		for _, name := range st.Packs {
			size, ok := sizes[name]
			if !ok {
				return fmt.Errorf("%w: the snapshot references an unknown pack %q", errSnapshotResult, name)
			}
			n, err := q.CreateSnapshotPackRef(ctx, sqlc.CreateSnapshotPackRefParams{TenantID: inst.TenantID, SnapshotID: snap.ID, PackID: name})
			if err != nil {
				return err
			}
			if n != 1 {
				return fmt.Errorf("%w: pack %q is no longer available", errSnapshotResult, name)
			}
			referenced += size
		}
		_, err = q.CompleteSnapshotV2(ctx, sqlc.CompleteSnapshotV2Params{
			TenantID: inst.TenantID, ID: snap.ID, SizeBytes: added + st.IndexBytes, IndexBytes: st.IndexBytes,
			ReferencedBytes: referenced + st.IndexBytes, Segments: int32(min(len(st.NewPacks), 1<<30)), //nolint:gosec // bounded
		})
		return err
	}

	b.Run("Before_Sequential", func(b *testing.B) {
		db := &completeV2FakeDB{snap: snap, sqlDelay: sqlRTT}
		q := sqlc.New(db)
		var packInsertQueries, totalQueries int64
		b.ResetTimer()
		for range b.N {
			db.resetCounters()
			if err := completeSequentialBaseline(q); err != nil {
				b.Fatal(err)
			}
			packInsertQueries += int64(db.singleInsertCalls)
			totalQueries += int64(db.totalQueries)
		}
		b.ReportMetric(float64(packInsertQueries)/float64(b.N), "pack_insert_queries/op")
		b.ReportMetric(float64(totalQueries)/float64(b.N), "total_sql_queries/op")
	})

	b.Run("After_Batched", func(b *testing.B) {
		db := &completeV2FakeDB{snap: snap, sqlDelay: sqlRTT}
		q := sqlc.New(db)
		var packInsertQueries, totalQueries int64
		b.ResetTimer()
		for range b.N {
			db.resetCounters()
			if err := completeSnapshotV2(ctx, q, inst, snap, st); err != nil {
				b.Fatal(err)
			}
			packInsertQueries += int64(db.batchInsertCalls)
			totalQueries += int64(db.totalQueries)
		}
		b.ReportMetric(float64(packInsertQueries)/float64(b.N), "pack_insert_queries/op")
		b.ReportMetric(float64(totalQueries)/float64(b.N), "total_sql_queries/op")
	})
}
