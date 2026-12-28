//go:build integration

package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestManagedCapabilityRevocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, logger := startQueueDB(t)
	receipt, load := seedPolicyInstance(t, db)
	base := load()
	scope := store.Scope{TenantID: base.TenantID}
	exec := func(query string, args ...any) error {
		return db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, query, args...)
			return err
		})
	}
	tighten := func() error {
		return db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			rows, err := q.SetInstanceCapabilityDesired(ctx, sqlc.SetInstanceCapabilityDesiredParams{
				TenantID: base.TenantID, ID: base.ID, Revision: 9, Digest: make([]byte, 32), Grants: []string{}, Revoke: true,
			})
			if err == nil && rows != 1 {
				return errors.New("missing capability update")
			}
			return err
		})
	}
	want := domain.CapabilityRevocation{
		RunOpID: receipt.RunOpID, BootEpoch: receipt.BootEpoch, ConfigSeq: receipt.ConfigSeq,
		PolicyGeneration: receipt.PolicyGeneration, CapabilityRevision: receipt.CapabilityRevision,
	}
	var revokes, activities, drains, builds atomic.Int32
	var offline, fail, busy, delayedProxy, alreadyRevoked atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/status":
			if offline.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			st := runtimeagent.StatusResponse{
				Ready: true, RuntimeRunning: true, ConfigApplied: true, ManagedPolicy: true, ManagedProjectionVersion: domain.ManagedProjectionVersion,
				DrainRunID: receipt.RunOpID, AppliedPolicyRunOpID: receipt.RunOpID, OgInitBootEpoch: receipt.BootEpoch,
				ObservedConfigSeq: receipt.ConfigSeq, CredentialProxy: runtimeagent.CredentialProxyReady, Undrain: true, PolicyReceipt: &receipt,
			}
			if delayedProxy.Load() {
				st.CredentialProxy = runtimeagent.CredentialProxyPending
			}
			if alreadyRevoked.Load() {
				st.ConfigApplied = false
				st.PolicyReceipt = nil
			}
			_ = json.NewEncoder(w).Encode(st)
		case "/v1/capabilities/revoke":
			var got domain.CapabilityRevocation
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got != want || r.Method != http.MethodPost {
				t.Errorf("revocation request %v, err=%v method=%s", got, err, r.Method)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			revokes.Add(1)
			if fail.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(got)
		case "/v1/activity":
			if revokes.Load() == 0 {
				t.Error("activity check preceded revocation")
			}
			activities.Add(1)
			activity := runtimeagent.Activity{Known: true}
			if busy.Load() {
				activity.ActiveRuns = 1
			}
			_ = json.NewEncoder(w).Encode(activity)
		case "/v1/drain":
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if revokes.Load() == 0 {
				t.Error("drain preceded revocation")
			}
			drains.Add(1)
			_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{RuntimeRunning: true, Settled: true})
		default:
			t.Errorf("unexpected runtime request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	ctrl := NewController(Options{Store: db, Logger: logger, Nodes: nodes, PlatformCert: server.TLS.Certificates[0]})
	if _, _, err := NewQueue(db.Pool(), ctrl, 0, logger); err != nil {
		t.Fatal(err)
	}
	t.Run("replayed cold receipt cannot clear withdrawal", func(t *testing.T) {
		err := db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET capability_revocation_pending=true, policy_remote_pending=true WHERE id=$1`, base.ID); err != nil {
				return err
			}
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: base.TenantID, ID: base.ID})
			if err != nil {
				return err
			}
			return ctrl.confirmPolicyReceiptTx(ctx, q, &cur, &receipt, true)
		})
		if !errors.Is(err, errManagedPolicyReceiptUnavailable) {
			t.Fatalf("same-sequence cold acknowledgement: %v", err)
		}
	})
	syncOne := func() error { return ctrl.syncCapabilities(ctx, base.TenantID, base.ID) }
	ctrl.SetCapabilitySource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (*runtimeagent.Capabilities, error) {
		if builds.Add(1) == 2 {
			if err := tighten(); err != nil {
				return nil, err
			}
			return nil, runtimeagent.ErrStaleCapabilities
		}
		return &runtimeagent.Capabilities{Revision: 8}, nil
	})
	if err := exec(`UPDATE agent_instances SET pinned=true, last_ensure_op_id=runtime_run_op_id WHERE id=$1`, base.ID); err != nil {
		t.Fatal(err)
	}
	if err := exec(`UPDATE target_nodes SET durable_stop_ack=true WHERE id=$1`, base.NodeID.String); err != nil {
		t.Fatal(err)
	}
	if !ctrl.providerStopGenerationFenced(ctx, load()) {
		t.Fatal("test setup lacks safe stop")
	}
	if err := syncOne(); !errors.Is(err, errManagedPolicyReceiptUnavailable) || revokes.Load() != 0 || !load().CapabilityRestartRequiredAt.Valid || load().PolicyRemotePending {
		t.Fatalf("addition should only defer: %v", err)
	}
	fail.Store(true)
	var statusErr *runtimeagent.StatusError
	if err := syncOne(); !errors.As(err, &statusErr) || statusErr.Code != http.StatusServiceUnavailable || !errors.Is(err, runtimeagent.ErrStaleCapabilities) || revokes.Load() != 1 || builds.Load() != 2 {
		t.Fatalf("tightening during pending addition: err=%v builds=%d revocations=%d", err, builds.Load(), revokes.Load())
	}
	fail.Store(false)
	if got := load(); !got.CapabilityRevocationPending || !got.PolicyRemotePending || got.PolicyGeneration != 2 || got.CapabilitySyncRevision != 7 {
		t.Fatal("failed revocation advanced or cleared the current run")
	}
	if err := db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		rows, err := q.RevokeCapabilityGrants(ctx, sqlc.RevokeCapabilityGrantsParams{
			TenantID: base.TenantID, InstanceID: base.ID, Keys: []string{"mcp:removed"}, RetainedProjects: []string{},
		})
		if err == nil && rows != 1 {
			return errors.New("expected one revoked instance")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Run("offline keeps restart warning and retries", func(t *testing.T) {
		if err := exec(`UPDATE agent_instances SET pinned=false, capability_restart_required_at=NULL WHERE id=$1`, base.ID); err != nil {
			t.Fatal(err)
		}
		offline.Store(true)
		t.Cleanup(func() { offline.Store(false) })
		revokes.Store(0)
		err := syncOne()
		got := load()
		var unavailable *runtimeagent.StatusError
		if !errors.As(err, &unavailable) || unavailable.Code != http.StatusServiceUnavailable || revokes.Load() != 0 ||
			!got.CapabilityRestartRequiredAt.Valid || !got.PolicyRemotePending || !got.CapabilityRevocationPending || got.State != "running" {
			t.Fatalf("offline: err=%v revocations=%d restart=%v state=%s", err, revokes.Load(), got.CapabilityRestartRequiredAt.Valid, got.State)
		}
	})
	t.Run("unrunnable policy still revokes", func(t *testing.T) {
		if err := exec(`UPDATE tenants SET t3_policy='{"allowed_clients":["remote"]}' WHERE id=$1`, base.TenantID); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := exec(`UPDATE tenants SET t3_policy='{}' WHERE id=$1`, base.TenantID); err != nil {
				t.Error(err)
			}
		})
		revokes.Store(0)
		if err := syncOne(); !errors.Is(err, errManagedPolicyNotRunnable) || revokes.Load() != 1 || !load().PolicyRemotePending {
			t.Fatalf("unrunnable policy: err=%v revocations=%d", err, revokes.Load())
		}
	})
	pinAfterDrain := func(t *testing.T) {
		restarting := load()
		if restarting.State != "restarting" {
			t.Fatal("expected idle restart")
		}
		var op sqlc.Operation
		err := db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			active, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: base.TenantID, InstanceID: base.ID})
			if err != nil {
				return err
			}
			op, err = q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: base.TenantID, ID: active.ID, Phase: phaseStop})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := exec(`UPDATE agent_instances SET pinned=true WHERE id=$1`, base.ID); err != nil {
			t.Fatal(err)
		}
		dispatched := false
		n, err := ctrl.sendWithHolderGuard(ctx, op, restarting, phaseStop, phaseAwaitStop, true, func(context.Context, Provider, string, uint64) error {
			dispatched = true
			return nil
		})
		got := load()
		if err != nil || !n.done || dispatched || got.State != "running" || !got.Pinned || !got.CapabilityRevocationPending ||
			!got.PolicyRemotePending || !got.CapabilityRestartRequiredAt.Valid || got.CapabilityPlatformRestartedAt.Valid {
			t.Fatalf("pinned stop dispatched=%v next=%+v err=%v state=%s", dispatched, n, err, got.State)
		}
	}
	for _, tc := range []struct {
		name                               string
		pinned, active, unfenced, cooldown bool
		proxyPending, revoked, idle        bool
		wantActivity                       int32
	}{
		{name: "pinned retry", pinned: true},
		{name: "proxy pending", pinned: true, proxyPending: true},
		{name: "lost response", pinned: true, revoked: true},
		{name: "active", active: true, wantActivity: 1},
		{name: "unfenced", unfenced: true},
		{name: "cooldown", cooldown: true},
		{name: "idle", idle: true, wantActivity: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := exec(`UPDATE agent_instances SET pinned=$2, last_ensure_op_id=CASE WHEN $3 THEN NULL ELSE runtime_run_op_id END,
				capability_platform_restarted_at=CASE WHEN $4 THEN now() ELSE NULL END, capability_restart_required_at=NULL WHERE id=$1`,
				base.ID, tc.pinned, tc.unfenced, tc.cooldown); err != nil {
				t.Fatal(err)
			}
			busy.Store(tc.active)
			delayedProxy.Store(tc.proxyPending)
			alreadyRevoked.Store(tc.revoked)
			revokes.Store(0)
			activities.Store(0)
			drains.Store(0)
			err := syncOne()
			got := load()
			wantDrains := int32(0)
			if tc.idle {
				wantDrains = 1
			}
			if (err == nil) != tc.idle || revokes.Load() != 1 || activities.Load() != tc.wantActivity || drains.Load() != wantDrains ||
				!got.CapabilityRevocationPending || !got.PolicyRemotePending || got.CapabilitySyncRevision != 7 || got.PolicyReceiptSeq != 8 ||
				got.PolicyGeneration != 3 || got.CapabilityDesiredRevision != 9 || !got.CapabilityRestartRequiredAt.Valid ||
				(got.State == "restarting") != tc.idle {
				t.Fatalf("err=%v revoke=%d activity=%d drains=%d pending=%v/%v restart=%v state=%s", err, revokes.Load(), activities.Load(), drains.Load(),
					got.CapabilityRevocationPending, got.PolicyRemotePending, got.CapabilityRestartRequiredAt.Valid, got.State)
			}
			if tc.idle {
				t.Run("pinned after drain before first stop", pinAfterDrain)
			}
		})
	}
}
