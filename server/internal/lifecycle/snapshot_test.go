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

func TestRestoreSnapshotPrefersTheRequestedSnapshot(t *testing.T) {
	op := sqlc.Operation{SnapshotID: pgtype.Text{String: "snp_pre", Valid: true}}
	if restoreSnapshotID(op) != "snp_pre" {
		t.Fatal("rebuild restores its pre-rebuild snapshot by default")
	}
	op.RestoreSnapshotID = pgtype.Text{String: "snp_old", Valid: true}
	if restoreSnapshotID(op) != "snp_old" {
		t.Fatal("rebuild restores the requested snapshot")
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
	snap   sqlc.Snapshot
	phases []string
}

func (s *snapshotEgressTestStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s))
}

func (s *snapshotEgressTestStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s), nil)
}

func (s *snapshotEgressTestStore) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(query, "SetSnapshotFormat"),
		strings.Contains(query, "PinInstanceRecovery"):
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
	case strings.Contains(query, "GetSnapshotByID"),
		strings.Contains(query, "GetSnapshot"),
		strings.Contains(query, "StartSnapshotUpload"):
		return snapshotScanRow{snap: s.snap}
	case strings.Contains(query, "LatestAvailableSnapshotV2"):
		return reliabilityRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "LockSnapshotInstance"):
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
		action    string // "upload" or "restore"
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
