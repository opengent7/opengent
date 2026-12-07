package lifecycle

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type recordingProvider struct {
	ensures []provider.EnsureRequest
	stops   []provider.StopRequest
	deletes []provider.DeleteRequest
	dials   []uint32
	caps    provider.Capabilities
}

func (p *recordingProvider) Ensure(_ context.Context, r provider.EnsureRequest) error {
	p.ensures = append(p.ensures, r)
	return nil
}

func (p *recordingProvider) Stop(_ context.Context, r provider.StopRequest) error {
	p.stops = append(p.stops, r)
	return nil
}

func (p *recordingProvider) Delete(_ context.Context, r provider.DeleteRequest) error {
	p.deletes = append(p.deletes, r)
	return nil
}

func (p *recordingProvider) Dial(_ context.Context, _ provider.Instance, port uint32) (net.Conn, error) {
	p.dials = append(p.dials, port)
	return nil, errors.New("unreachable in tests")
}

func (p *recordingProvider) Capabilities() provider.Capabilities { return p.caps }

func TestControllerDispatchesThroughTheInstancesProvider(t *testing.T) {
	c, st, _ := drainController(t, nil)
	rec := &recordingProvider{}
	var chosen []string
	c.o.ProviderFor = func(_ context.Context, inst sqlc.AgentInstance) Provider {
		chosen = append(chosen, inst.ID)
		return rec
	}
	inst := sqlc.AgentInstance{
		ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true},
		Image: "img@sha256:1", CpuMillis: 500, MemoryBytes: 1 << 30, SandboxRuntime: "runc",
	}
	op := sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Type: OpDelete}
	if _, err := c.sendDelete(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if len(rec.deletes) != 1 || rec.deletes[0].AttemptID != "op_test.1" ||
		rec.deletes[0].Instance != (provider.Instance{ID: "ins_test", TenantID: "tnt_test", NodeID: "nod_test"}) {
		t.Fatalf("deletes = %+v", rec.deletes)
	}
	if len(st.phases) != 1 || st.phases[0] != phaseAwaitDelete {
		t.Fatalf("phases = %v, want [%s]", st.phases, phaseAwaitDelete)
	}
	if _, err := c.drainBeforeStop(context.Background(), sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Phase: phaseDrainBeforeStop}, inst); err != nil {
		t.Fatal(err)
	}
	if len(rec.dials) == 0 || rec.dials[0] != runtimeagent.ControlPort {
		t.Fatalf("dials = %v, want the Runtime Agent control port", rec.dials)
	}
	if len(chosen) < 2 {
		t.Fatalf("ProviderFor consulted %d times", len(chosen))
	}
}

func TestEnsureCarriesInstanceIdentityBootstrapForAllTargets(t *testing.T) {
	c, _, _ := drainController(t, nil)
	issued := 0
	unconfigured := false
	c.o.TunnelBootstrap = func(_ context.Context, inst sqlc.AgentInstance, tunnel bool) (map[string]string, error) {
		if unconfigured {
			return nil, ErrIdentityUnconfigured
		}
		issued++
		env := map[string]string{"OPENGENT_TUNNEL_TOKEN": "ogi_" + inst.ID}
		if tunnel {
			env["OPENGENT_INSTANCE_TUNNEL"] = "1"
		}
		return env, nil
	}
	inst := sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", Image: "img@sha256:1"}
	op := sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Type: OpStart}

	nodeTarget := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return nodeTarget }
	if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if env := nodeTarget.ensures[0].Env; env["OPENGENT_TUNNEL_TOKEN"] != "ogi_ins_test" || env["OPENGENT_INSTANCE_TUNNEL"] != "" || issued != 1 {
		t.Fatalf("node target env = %v", env)
	}
	unconfigured = true
	if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if len(nodeTarget.ensures) != 2 || nodeTarget.ensures[1].Env["OPENGENT_TUNNEL_TOKEN"] != "" {
		t.Fatalf("node target must start without identity when enrollment is unconfigured: %v", nodeTarget.ensures)
	}
	unconfigured = false

	sandbox := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessInstanceTunnel}}
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return sandbox }
	for range 2 {
		if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
	}
	env := sandbox.ensures[0].Env
	if env["OPENGENT_TUNNEL_TOKEN"] != "ogi_ins_test" || env["OPENGENT_INSTANCE_TUNNEL"] != "1" || env["OPENGENT_INSTANCE_ID"] != "ins_test" || issued != 3 {
		t.Fatalf("instance tunnel env = %v, tokens issued %d (one per attempt)", env, issued)
	}

	for _, bootstrap := range []bool{true, false} {
		unconfigured = bootstrap
		if !bootstrap {
			c.o.TunnelBootstrap = nil
		}
		before := len(sandbox.ensures)
		if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
		if len(sandbox.ensures) != before {
			t.Fatal("ensure was sent without a bootstrap token")
		}
	}
}

func TestWithdrawForCancelAdvancesCommandSequenceAndSkipsLiveRevoke(t *testing.T) {
	c, st, _ := drainController(t, nil)
	rec := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return rec }

	inst := sqlc.AgentInstance{
		ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true},
		Image: "img@sha256:1", SessionRevokeVersion: 3, DesiredState: "running",
	}
	op := sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Type: OpWake}
	if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if len(rec.ensures) != 1 || rec.ensures[0].AttemptID != "op_test.1" {
		t.Fatalf("ensures = %+v, want op_test.1", rec.ensures)
	}
	st.withdraw = WithdrawCancel
	st.phaseAttempts = 0
	withdrawingOp := sqlc.Operation{
		ID: "op_test", TenantID: "tnt_test", Type: OpWake, Phase: phaseStop,
		Attempts: 1, PhaseAttempts: 0, WithdrawReason: WithdrawCancel,
	}
	if _, err := c.sendStop(context.Background(), withdrawingOp, inst); err != nil {
		t.Fatal(err)
	}
	if len(rec.dials) != 0 {
		t.Fatalf("withdrawing an unconfigured instance must not dial Runtime Agent for session revoke: dials=%v", rec.dials)
	}
	if len(rec.stops) != 1 || rec.stops[0].AttemptID != "op_test.2" {
		t.Fatalf("stops = %+v, want op_test.2 without reusing op_test.1", rec.stops)
	}
}

func TestLegacyCancelWithdrawalIsRecognizedOnRollingUpgrade(t *testing.T) {
	inst := sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", State: "waking", DesiredState: "running"}
	legacyCancelOp := sqlc.Operation{
		ID: "op_legacy", TenantID: "tnt_test", Type: OpWake, Phase: phaseAwaitStop,
		CancelRequestedAt: pgtype.Timestamptz{Valid: true}, WithdrawReason: "",
	}
	if got := effectiveWithdrawReason(legacyCancelOp, inst); got != WithdrawCancel {
		t.Fatalf("legacy cancel withdrawal reason = %q, want %q", got, WithdrawCancel)
	}
	policyStopInst := inst
	policyStopInst.DesiredState = "stopped"
	if got := effectiveWithdrawReason(legacyCancelOp, policyStopInst); got != "" {
		t.Fatalf("policy stop must not be misclassified as cancel withdrawal: got %q", got)
	}
}

func TestUnschedulableWithdrawPersistenceAndLegacyTruncation(t *testing.T) {
	c, st, _ := drainController(t, nil)
	c.o.MaxAttempts = 3
	rec := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return rec }

	inst := sqlc.AgentInstance{
		ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true},
		Image: "img@sha256:1", State: "starting", DesiredState: "running",
	}
	longDiag := "UNSCHEDULABLE: " + strings.Repeat("0/50 nodes are available: Insufficient memory. ", 12)
	if len(longDiag) > 500 {
		longDiag = longDiag[:500]
	}
	op := sqlc.Operation{
		ID: "op_legacy_unsched", TenantID: "tnt_test", Type: OpStart, Phase: phaseAwaitEnsure,
		Attempts: 1, PhaseAttempts: 1, NodeResult: "error", NodeError: longDiag,
	}
	if _, err := c.awaitNode(context.Background(), op, inst, c.o.EnsureTimeout, phaseEnsure, c.ensured); err != nil {
		t.Fatal(err)
	}
	if st.withdraw != WithdrawUnschedulable || len(st.phases) == 0 || st.phases[len(st.phases)-1] != phaseStop {
		t.Fatalf("legacy unschedulable must enter phaseStop with WithdrawUnschedulable: withdraw=%q phases=%v", st.withdraw, st.phases)
	}

	st.phases = nil
	st.withdraw = ""
	op2 := sqlc.Operation{
		ID: "op_withdraw_fail", TenantID: "tnt_test", Type: OpStart, Phase: phaseAwaitEnsure,
		Attempts: 1, PhaseAttempts: 1, NodeResult: "error",
		NodeError: provider.CodeUnschedulableWithdrawFailed + ": withdraw the unscheduled pod: apiserver down",
	}
	if _, err := c.awaitNode(context.Background(), op2, inst, c.o.EnsureTimeout, phaseEnsure, c.ensured); err != nil {
		t.Fatal(err)
	}
	if st.withdraw != WithdrawUnschedulable {
		t.Fatalf("withdraw = %q, want %q", st.withdraw, WithdrawUnschedulable)
	}
	for attempt := int32(1); attempt <= 5; attempt++ {
		stopOp := sqlc.Operation{
			ID: "op_withdraw_fail", TenantID: "tnt_test", Type: OpStart, Phase: phaseAwaitStop,
			Attempts: 1 + attempt, PhaseAttempts: attempt, WithdrawReason: WithdrawUnschedulable,
			WithdrawMessage: op2.NodeError, NodeResult: "error", NodeError: "PROVIDER_ERROR: apiserver still down",
		}
		n, err := c.awaitNode(context.Background(), stopOp, inst, c.o.StopTimeout, phaseStop, c.stopped)
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		if n.done {
			t.Fatalf("attempt %d must keep retrying Stop until confirmed, not finish early", attempt)
		}
	}
	if len(rec.ensures) != 0 {
		t.Fatalf("Ensure must never be re-sent after schedule timeout: %v", rec.ensures)
	}
}

func TestPreDispatchBootstrapFailureDoesNotAdvanceAttempts(t *testing.T) {
	c, st, _ := drainController(t, nil)
	c.o.MaxAttempts = 3
	rec := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessInstanceTunnel}}
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return rec }
	c.o.TunnelBootstrap = func(context.Context, sqlc.AgentInstance, bool) (map[string]string, error) {
		return nil, errors.New("ca temporarily unavailable")
	}

	inst := sqlc.AgentInstance{
		ID: "ins_sbx", TenantID: "tnt_test", TargetID: pgtype.Text{String: "tgt_sbx", Valid: true},
		Image: "img@sha256:1", State: "provisioning",
	}
	op := sqlc.Operation{ID: "op_create", TenantID: "tnt_test", Type: OpCreate, Phase: phaseEnsure}
	if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if st.attempts != 0 || st.phaseAttempts != 1 || len(rec.ensures) != 0 {
		t.Fatalf("pre-dispatch failure must not increment attempts or call Ensure: attempts=%d phaseAttempts=%d ensures=%d",
			st.attempts, st.phaseAttempts, len(rec.ensures))
	}
}

func TestOpStartAllowsCreateDataWhenNeverEnsured(t *testing.T) {
	c, st, _ := drainController(t, nil)
	rec := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return rec }

	inst := sqlc.AgentInstance{
		ID: "ins_pre_ensure_stop", TenantID: "tnt_test", TargetID: pgtype.Text{String: "tgt_sbx", Valid: true},
		Image: "img@sha256:1", State: "starting",
	}
	op := sqlc.Operation{ID: "op_start_1", TenantID: "tnt_test", Type: OpStart, Phase: phaseEnsure}

	// Never ensured before (e.g. stopped during OpCreate before Ensure was dispatched) -> AllowCreateData=true.
	st.hasEnsureHistory = false
	if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if len(rec.ensures) != 1 || !rec.ensures[0].AllowCreateData {
		t.Fatalf("OpStart with !hasEnsureHistory: AllowCreateData = %v, want true", rec.ensures[0].AllowCreateData)
	}

	// Previously ensured -> AllowCreateData=false (never silently recreate empty sandbox).
	st.hasEnsureHistory = true
	if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if len(rec.ensures) != 2 || rec.ensures[1].AllowCreateData {
		t.Fatalf("OpStart with hasEnsureHistory: AllowCreateData = %v, want false", rec.ensures[1].AllowCreateData)
	}

	// Existing SandboxImage or ActualState -> AllowCreateData=false even if history query would say false.
	st.hasEnsureHistory = false
	instWithSandbox := inst
	instWithSandbox.SandboxImage = pgtype.Text{String: "img@sha256:1", Valid: true}
	if _, err := c.sendEnsure(context.Background(), op, instWithSandbox); err != nil {
		t.Fatal(err)
	}
	if len(rec.ensures) != 3 || rec.ensures[2].AllowCreateData {
		t.Fatalf("OpStart with SandboxImage: AllowCreateData = %v, want false", rec.ensures[2].AllowCreateData)
	}
}

type lockRaceStore struct {
	lockedInst sqlc.AgentInstance
	lockedOp   sqlc.Operation
	withdrew   bool
	lockOrder  []string
}

func (*lockRaceStore) WithScope(context.Context, store.Scope, func(*sqlc.Queries) error) error {
	return errors.New("unexpected scope")
}

func (s *lockRaceStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s), nil)
}

func (*lockRaceStore) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected exec")
}

func (*lockRaceStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query")
}

func (s *lockRaceStore) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "LockInstance"):
		s.lockOrder = append(s.lockOrder, "instance")
		return instScanRow{inst: s.lockedInst}
	case strings.Contains(query, "LockOperation"):
		s.lockOrder = append(s.lockOrder, "operation")
		return opScanRow{op: s.lockedOp}
	case strings.Contains(query, "WithdrawOperation"):
		s.withdrew = true
		return reliabilityRow{}
	default:
		return reliabilityRow{err: errors.New("unexpected query: " + query)}
	}
}

type instScanRow struct{ inst sqlc.AgentInstance }

func (r instScanRow) Scan(dest ...any) error {
	setStr := func(idx int, val string) {
		if idx < len(dest) {
			if p, ok := dest[idx].(*string); ok {
				*p = val
			}
		}
	}
	setStr(0, r.inst.ID)
	setStr(1, r.inst.TenantID)
	setStr(17, r.inst.ActualDetail)
	return nil
}

type opScanRow struct{ op sqlc.Operation }

func (r opScanRow) Scan(dest ...any) error {
	setStr := func(idx int, val string) {
		if idx < len(dest) {
			if p, ok := dest[idx].(*string); ok {
				*p = val
			}
		}
	}
	setStr(0, r.op.ID)
	setStr(1, r.op.TenantID)
	setStr(3, r.op.InstanceID)
	setStr(4, r.op.Type)
	setStr(5, r.op.Status)
	setStr(6, r.op.Phase)
	setStr(12, r.op.NodeResult)
	if len(dest) > 30 {
		if p, ok := dest[30].(*pgtype.Timestamptz); ok {
			*p = r.op.CancelRequestedAt
		}
	}
	return nil
}

func TestCancelWaitingReChecksStateUnderLock(t *testing.T) {
	staleInst := sqlc.AgentInstance{
		ID: "ins_race", TenantID: "tnt_test",
		ActualDetail: "Pending: " + provider.DetailWaitingForScheduling + "0/1 nodes available",
	}
	staleOp := sqlc.Operation{
		ID: "op_race", TenantID: "tnt_test", InstanceID: "ins_race", Type: OpWake,
		Status: OpStatusRunning, Phase: phaseAwaitEnsure, NodeResult: "",
		CancelRequestedAt: pgtype.Timestamptz{Valid: true},
	}

	t.Run("node reported Ensure ok between step read and cancel lock", func(t *testing.T) {
		freshOp := staleOp
		freshOp.NodeResult = "ok"
		st := &lockRaceStore{lockedInst: staleInst, lockedOp: freshOp}
		c, _, _ := drainController(t, nil)
		c.o.Store = st
		handled, n, err := c.cancelWaiting(context.Background(), staleOp, staleInst)
		if err != nil {
			t.Fatal(err)
		}
		if st.withdrew {
			t.Fatal("must not withdraw after Ensure already reported ok")
		}
		if !handled || n.done {
			t.Fatalf("expected immediate re-step (handled=true, done=false), got handled=%v next=%+v", handled, n)
		}
		if strings.Join(st.lockOrder, "->") != "instance->operation" {
			t.Fatalf("lock order = %v, want instance->operation", st.lockOrder)
		}
	})

	t.Run("pod left scheduling wait between step read and cancel lock", func(t *testing.T) {
		freshInst := staleInst
		freshInst.ActualDetail = "Pending: ContainerCreating"
		st := &lockRaceStore{lockedInst: freshInst, lockedOp: staleOp}
		c, _, _ := drainController(t, nil)
		c.o.Store = st
		handled, _, err := c.cancelWaiting(context.Background(), staleOp, staleInst)
		if err != nil {
			t.Fatal(err)
		}
		if st.withdrew || handled {
			t.Fatalf("must not withdraw once pod left scheduling wait: withdrew=%v handled=%v", st.withdrew, handled)
		}
		if strings.Join(st.lockOrder, "->") != "instance->operation" {
			t.Fatalf("lock order = %v, want instance->operation", st.lockOrder)
		}
	})
}

func TestWaitingUnschedulableEnsureTimeoutEntersWithdrawAndPendingRevokeStopKeepsRetrying(t *testing.T) {
	c, st, _ := drainController(t, nil)
	c.o.MaxAttempts = 2
	c.o.EnsureTimeout = 0
	rec := &recordingProvider{}
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return rec }

	inst := sqlc.AgentInstance{
		ID: "ins_k8s_to", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_k8s", Valid: true},
		State: "starting", DesiredState: "running",
		ActualDetail: "Pending: " + provider.DetailWaitingForScheduling + "0/2 nodes available",
	}
	op := sqlc.Operation{
		ID: "op_k8s_to", TenantID: "tnt_test", InstanceID: "ins_k8s_to", Type: OpStart,
		Status: OpStatusRunning, Phase: phaseAwaitEnsure, Attempts: 1, PhaseAttempts: 1,
		WaitingReason: WaitingUnschedulable, WaitingMessage: "0/2 nodes available",
		PhaseStartedAt: pgtype.Timestamptz{Time: timeNow().Add(-10 * c.o.PollInterval), Valid: true},
	}
	n, err := c.awaitNode(context.Background(), op, inst, 0, phaseEnsure, c.ensured)
	if err != nil || n.done {
		t.Fatalf("unschedulable ensure timeout must enter stop withdrawal, got next=%+v err=%v", n, err)
	}
	if st.withdraw != WithdrawUnschedulable || len(st.phases) == 0 || st.phases[len(st.phases)-1] != phaseStop {
		t.Fatalf("expected WithdrawUnschedulable -> phaseStop, got withdraw=%q phases=%v", st.withdraw, st.phases)
	}

	legacyRevokeStop := sqlc.Operation{
		ID: "op_legacy_rev", TenantID: "tnt_test", InstanceID: "ins_k8s_to", Type: OpWake,
		Status: OpStatusRunning, Phase: phaseAwaitStopPendingRevoke, Attempts: 5, PhaseAttempts: 5,
		CancelRequestedAt: pgtype.Timestamptz{Valid: true},
		NodeResult:        "error", NodeError: "TIMEOUT: deadline exceeded",
	}
	n, err = c.awaitNode(context.Background(), legacyRevokeStop, inst, c.o.StopTimeout, phaseStopWithPendingRevoke, c.stopped)
	if err != nil || n.done {
		t.Fatalf("legacy cancel withdraw with pending session revoke must keep retrying Stop: next=%+v err=%v", n, err)
	}
	if st.phases[len(st.phases)-1] != phaseStopWithPendingRevoke {
		t.Fatalf("expected retry phase %s, got %v", phaseStopWithPendingRevoke, st.phases)
	}
}

func TestReconnectUnschedulableFailedDoesNotClearWaitingOrRedispatchEnsure(t *testing.T) {
	t.Run("attempt-tagged Failed unschedulable status immediately enters persistent withdrawal when final result was lost", func(t *testing.T) {
		c, st, _ := drainController(t, nil)
		c.o.EnsureTimeout = 15 * time.Minute
		rec := &recordingProvider{}
		c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return rec }

		inst := sqlc.AgentInstance{
			ID: "ins_r43_new", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_k8s", Valid: true},
			State: "starting", DesiredState: "running",
			ActualState:  "failed",
			ActualDetail: "Failed: [attempt=op_r43_new.1] unschedulable: 0/3 nodes are available",
		}
		op := sqlc.Operation{
			ID: "op_r43_new", TenantID: "tnt_test", InstanceID: "ins_r43_new", Type: OpStart,
			Status: OpStatusRunning, Phase: phaseAwaitEnsure, Attempts: 1, PhaseAttempts: 1,
			WaitingReason:  WaitingUnschedulable,
			WaitingMessage: "0/3 nodes are available",
			PhaseStartedAt: pgtype.Timestamptz{Time: timeNow(), Valid: true},
		}
		n, err := c.awaitNode(context.Background(), op, inst, c.o.EnsureTimeout, phaseEnsure, c.ensured)
		if err != nil || n.done {
			t.Fatalf("attempt-tagged unschedulable failure must enter withdrawal immediately, got next=%+v err=%v", n, err)
		}
		if st.withdraw != WithdrawUnschedulable || len(st.phases) == 0 || st.phases[len(st.phases)-1] != phaseStop {
			t.Fatalf("expected WithdrawUnschedulable -> phaseStop, got withdraw=%q phases=%v", st.withdraw, st.phases)
		}
	})

	t.Run("legacy untagged Failed unschedulable status preserves WaitingUnschedulable until EnsureTimeout withdraws", func(t *testing.T) {
		c, st, _ := drainController(t, nil)
		c.o.EnsureTimeout = 15 * time.Minute
		rec := &recordingProvider{}
		c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return rec }

		inst := sqlc.AgentInstance{
			ID: "ins_r43_leg", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_k8s", Valid: true},
			State: "starting", DesiredState: "running",
			ActualState:  "failed",
			ActualDetail: "Failed: unschedulable: 0/3 nodes are available",
		}
		op := sqlc.Operation{
			ID: "op_r43_leg", TenantID: "tnt_test", InstanceID: "ins_r43_leg", Type: OpStart,
			Status: OpStatusRunning, Phase: phaseAwaitEnsure, Attempts: 1, PhaseAttempts: 1,
			WaitingReason:  WaitingUnschedulable,
			WaitingMessage: "0/3 nodes are available",
			PhaseStartedAt: pgtype.Timestamptz{Time: timeNow(), Valid: true},
		}
		n, err := c.awaitNode(context.Background(), op, inst, c.o.EnsureTimeout, phaseEnsure, c.ensured)
		if err != nil || n.done {
			t.Fatalf("poll before timeout: next=%+v err=%v", n, err)
		}
		for _, r := range st.waitingReasons {
			if r == "" {
				t.Fatalf("legacy Failed: unschedulable must not clear WaitingUnschedulable: %v", st.waitingReasons)
			}
		}

		op.PhaseStartedAt = pgtype.Timestamptz{Time: timeNow().Add(-20 * time.Minute), Valid: true}
		n, err = c.awaitNode(context.Background(), op, inst, c.o.EnsureTimeout, phaseEnsure, c.ensured)
		if err != nil || n.done {
			t.Fatalf("timeout poll: next=%+v err=%v", n, err)
		}
		if st.withdraw != WithdrawUnschedulable || len(st.phases) == 0 || st.phases[len(st.phases)-1] != phaseStop {
			t.Fatalf("expected WithdrawUnschedulable -> phaseStop (never phaseEnsure), got withdraw=%q phases=%v", st.withdraw, st.phases)
		}
	})

	t.Run("Stopped with withdrawn_attempt finishes operation with NO_CAPACITY when final result was lost", func(t *testing.T) {
		c, st, _ := drainController(t, nil)
		c.o.EnsureTimeout = 15 * time.Minute
		rec := &recordingProvider{}
		c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return rec }

		inst := sqlc.AgentInstance{
			ID: "ins_r52", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_k8s", Valid: true},
			State: "starting", DesiredState: "running",
			ActualState:  "stopped",
			ActualDetail: "Stopped: [withdrawn_attempt=op_r52.1]",
		}
		op := sqlc.Operation{
			ID: "op_r52", TenantID: "tnt_test", InstanceID: "ins_r52", Type: OpStart,
			Status: OpStatusRunning, Phase: phaseAwaitEnsure, Attempts: 1, PhaseAttempts: 1,
			WaitingReason:  WaitingUnschedulable,
			WaitingMessage: "0/2 nodes available: Insufficient cpu",
			PhaseStartedAt: pgtype.Timestamptz{Time: timeNow(), Valid: true},
		}
		n, err := c.awaitNode(context.Background(), op, inst, c.o.EnsureTimeout, phaseEnsure, c.ensured)
		if err != nil || !n.done {
			t.Fatalf("withdrawn_attempt must finish operation immediately with NO_CAPACITY, got next=%+v err=%v", n, err)
		}
		if st.finishedCode != ReasonNoCapacity || len(st.phases) != 0 {
			t.Fatalf("expected ReasonNoCapacity without entering phaseEnsure, got code=%q phases=%v", st.finishedCode, st.phases)
		}
	})

	t.Run("Pod that already finished scheduling before EnsureTimeout expires uses fresh waiting reason and is not withdrawn as unschedulable", func(t *testing.T) {
		c, st, _ := drainController(t, nil)
		c.o.EnsureTimeout = 15 * time.Minute
		c.o.MaxAttempts = 3
		rec := &recordingProvider{}
		c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return rec }

		inst := sqlc.AgentInstance{
			ID: "ins_r113", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_k8s", Valid: true},
			State: "starting", DesiredState: "running",
			ActualState:  "stopped",
			ActualDetail: "Pending: starting",
		}
		op := sqlc.Operation{
			ID: "op_r113", TenantID: "tnt_test", InstanceID: "ins_r113", Type: OpStart,
			Status: OpStatusRunning, Phase: phaseAwaitEnsure, Attempts: 1, PhaseAttempts: 1,
			WaitingReason:  WaitingUnschedulable,
			WaitingMessage: "0/2 nodes are available",
			PhaseStartedAt: pgtype.Timestamptz{Time: timeNow().Add(-20 * time.Minute), Valid: true},
		}
		n, err := c.awaitNode(context.Background(), op, inst, c.o.EnsureTimeout, phaseEnsure, c.ensured)
		if err != nil || n.done {
			t.Fatalf("expected normal timeout retry into phaseEnsure, got next=%+v err=%v", n, err)
		}
		if st.withdraw != "" {
			t.Fatalf("scheduled Pod was wrongly withdrawn with withdraw_reason=%q", st.withdraw)
		}
		if len(st.waitingReasons) == 0 || st.waitingReasons[len(st.waitingReasons)-1] != "" {
			t.Fatalf("expected waiting_reason cleared to empty, got %v", st.waitingReasons)
		}
		if len(st.phases) == 0 || st.phases[len(st.phases)-1] != phaseEnsure {
			t.Fatalf("expected retry into %s (not phaseStop), got phases=%v", phaseEnsure, st.phases)
		}
	})
}
