package nodeagent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeProvider struct {
	mu          sync.Mutex
	instances   map[string]string
	calls       []string
	ensureErr   error
	detail      string
	list        func(context.Context) ([]docker.Status, error)
	delay       time.Duration
	active      int
	maxActive   map[string]int
	ensureBlock map[string]chan struct{}
}

func newFake() *fakeProvider {
	return &fakeProvider{instances: map[string]string{}, maxActive: map[string]int{}}
}

func (f *fakeProvider) enter(id string) func() {
	f.mu.Lock()
	f.active++
	if f.active > f.maxActive[id] {
		f.maxActive[id] = f.active
	}
	f.mu.Unlock()
	time.Sleep(f.delay)
	return func() { f.mu.Lock(); f.active--; f.mu.Unlock() }
}

func (f *fakeProvider) record(c string) { f.mu.Lock(); f.calls = append(f.calls, c); f.mu.Unlock() }

func (f *fakeProvider) Ensure(ctx context.Context, s docker.Spec) error {
	defer f.enter(s.InstanceID)()
	if block, ok := f.ensureBlock[s.InstanceID]; ok {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.record("ensure:" + s.InstanceID + ":" + s.TenantID + ":" + s.Image)
	if f.ensureErr != nil {
		return f.ensureErr
	}
	f.mu.Lock()
	f.instances[s.InstanceID] = docker.StateRunning
	f.mu.Unlock()
	return nil
}

func (f *fakeProvider) Stop(_ context.Context, id string, grace time.Duration) error {
	defer f.enter(id)()
	f.record("stop:" + id + ":" + grace.String())
	f.mu.Lock()
	f.instances[id] = docker.StateStopped
	f.mu.Unlock()
	return nil
}

func (f *fakeProvider) Delete(_ context.Context, id string, _ bool) error {
	f.record("delete:" + id)
	f.mu.Lock()
	delete(f.instances, id)
	f.mu.Unlock()
	return nil
}

func (f *fakeProvider) Status(_ context.Context, id string) (docker.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if st, ok := f.instances[id]; ok {
		return docker.Status{InstanceID: id, State: st, Detail: f.detail}, nil
	}
	return docker.Status{InstanceID: id, State: docker.StateMissing, Detail: f.detail}, nil
}

func (f *fakeProvider) List(ctx context.Context) ([]docker.Status, error) {
	if f.list != nil {
		return f.list(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []docker.Status
	for id, st := range f.instances {
		out = append(out, docker.Status{InstanceID: id, State: st, Detail: f.detail})
	}
	return out, nil
}

func (f *fakeProvider) stateOf(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.instances[id]
}

func (f *fakeProvider) setState(id, st string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if st == "" {
		delete(f.instances, id)
		return
	}
	f.instances[id] = st
}

func (f *fakeProvider) setDetail(d string) {
	f.mu.Lock()
	f.detail = d
	f.mu.Unlock()
}

func (f *fakeProvider) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeProvider) stopCallsFor(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeProvider) assertState(t *testing.T, id, want, desc string) {
	t.Helper()
	if got := f.stateOf(id); got != want {
		t.Fatalf("%s: state=%q, want %q", desc, got, want)
	}
}

func TestReconcileHonorsContextAndDoesNotReturnEmptySnapshotOnFailure(t *testing.T) {
	f := newFake()
	f.list = func(ctx context.Context) ([]docker.Status, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	a := New(f, "test", quiet)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if got := a.Reconcile(ctx); got != nil {
		t.Fatalf("reconcile after List cancellation = %v, want nil", got)
	}
}

func (f *fakeProvider) Dial(context.Context, string, uint32) (net.Conn, error) {
	return nil, docker.ErrNotFound
}

func (f *fakeProvider) Info(context.Context) (docker.Capacity, error) {
	return docker.Capacity{CPUMillis: 4000, MemoryBytes: 8 << 30, SandboxRuntimes: []string{"runc", "runsc"}, CgroupVersion: "2", Kernel: "6.8", DockerRootDir: "/"}, nil
}

func (f *fakeProvider) RunningUsage(context.Context) (int64, int64, int, error) {
	return 1500, 1 << 30, 2, nil
}

func (f *fakeProvider) ExternalUsage(context.Context) (int64, int64, error) {
	return 500, 1 << 29, nil
}

type sink struct{ ch chan *tunnelv1.AgentMessage }

func (s sink) Send(_ context.Context, m *tunnelv1.AgentMessage) error { s.ch <- m; return nil }

func next(t *testing.T, ch chan *tunnelv1.AgentMessage) *tunnelv1.AgentMessage {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a message")
		return nil
	}
}

func ensureMsg(op, id string) *tunnelv1.ControlMessage {
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op, InstanceId: id, TenantId: "tnt_1", Image: "runtime@sha256:x",
		Limits: &tunnelv1.Resources{CpuMillis: 1000, MemoryBytes: 1 << 30},
	}}}
}

func ensureOp(op, id, img string, seq uint64) *tunnelv1.ControlMessage {
	if img == "" {
		img = "img:1"
	}
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op, InstanceId: id, TenantId: "tnt_1", Image: img, FenceSeq: seq,
	}}}
}

func stopOp(op, id, expectedRun string, durable bool, seq uint64) *tunnelv1.ControlMessage {
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: op, InstanceId: id, GraceSeconds: 5,
		ExpectedRunOpId: expectedRun, RequireDurableStopAck: durable, FenceSeq: seq,
	}}}
}

func deleteOp(op, id string, seq uint64) *tunnelv1.ControlMessage {
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{
		OperationId: op, InstanceId: id, FenceSeq: seq,
	}}}
}

type nodeHarness struct {
	t   *testing.T
	a   *Agent
	ch  chan *tunnelv1.AgentMessage
	dir string
}

func newNodeHarness(t *testing.T, prov Provider, stateDir string) *nodeHarness {
	t.Helper()
	a := New(prov, "test", quiet)
	if stateDir != "" {
		a.SetStateDir(stateDir)
	}
	ch := make(chan *tunnelv1.AgentMessage, 32)
	a.SetSender(sink{ch: ch})
	return &nodeHarness{t: t, a: a, ch: ch, dir: stateDir}
}

func (h *nodeHarness) reload(prov Provider) *nodeHarness {
	h.t.Helper()
	return newNodeHarness(h.t, prov, h.dir)
}

func (h *nodeHarness) drain() {
	for len(h.ch) > 0 {
		<-h.ch
	}
}

func (h *nodeHarness) disconnect() { h.a.SetSender(nil) }
func (h *nodeHarness) reconnect()  { h.a.SetSender(sink{ch: h.ch}) }

func (h *nodeHarness) exec(msg *tunnelv1.ControlMessage) {
	h.drain()
	h.a.HandleControl(context.Background(), msg)
	h.a.Wait()
}

func (h *nodeHarness) run(msg *tunnelv1.ControlMessage) *tunnelv1.OperationResult {
	h.t.Helper()
	h.exec(msg)
	return next(h.t, h.ch).GetResult()
}

func (h *nodeHarness) reconcileOne(desc string) *tunnelv1.InstanceStatus {
	h.t.Helper()
	rep := h.a.Reconcile(context.Background())
	if rep == nil || len(rep.GetInstances()) != 1 {
		h.t.Fatalf("%s: Reconcile = %+v, want 1 instance", desc, rep)
	}
	return rep.GetInstances()[0]
}

func (h *nodeHarness) expectNoConfirmNoAcks(desc string) {
	h.t.Helper()
	assertStopNotConfirmed(h.t, h.reconcileOne(desc), desc)
	if len(h.ch) != 0 {
		h.t.Fatalf("%s: emitted %d acks, want 0", desc, len(h.ch))
	}
}

func mustBegin(t *testing.T, ops *opTracker, inst, kind, op string, seq uint64) {
	t.Helper()
	if err := ops.begin(inst, kind, op, seq); err != nil {
		t.Fatalf("ops.begin(%s,%s,%s): %v", inst, kind, op, err)
	}
}

func mustWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertNotStopped(t *testing.T, p *faultyStatusStopFakeProvider, inst, desc string) {
	t.Helper()
	if p.getStopCalls() != 0 || p.stateOf(inst) != docker.StateRunning {
		t.Fatalf("%s: stopCalls=%d state=%q, want 0/running", desc, p.getStopCalls(), p.stateOf(inst))
	}
}

func assertNoFailedOp(t *testing.T, ch chan *tunnelv1.AgentMessage, opID, desc string) {
	t.Helper()
	for len(ch) > 0 {
		if r := (<-ch).GetResult(); r != nil && r.GetOperationId() == opID && !r.GetOk() {
			t.Fatalf("%s: leaked non-Ok result %+v", desc, r)
		}
	}
}

func assertResOK(t *testing.T, res *tunnelv1.OperationResult, wantOpID, desc string) {
	t.Helper()
	if res == nil || !res.GetOk() || (wantOpID != "" && res.GetOperationId() != wantOpID) {
		t.Fatalf("%s = %+v, want Ok=true op=%q", desc, res, wantOpID)
	}
}

func assertResErr(t *testing.T, res *tunnelv1.OperationResult, wantCode, desc string) {
	t.Helper()
	if res == nil || res.GetOk() || res.GetErrorCode() != wantCode {
		t.Fatalf("%s = %+v, want Ok=false code=%s", desc, res, wantCode)
	}
}

func assertStopConfirmed(t *testing.T, st *tunnelv1.InstanceStatus, wantState, wantAttempt, desc string) {
	t.Helper()
	tag, ok := provider.StopAttemptConfirmed(st.GetDetail())
	if (wantState != "" && st.GetState() != wantState) || !ok || tag != wantAttempt {
		t.Fatalf("%s = %+v, want state=%q [stopped_attempt=%s]", desc, st, wantState, wantAttempt)
	}
}

func assertStopNotConfirmed(t *testing.T, st *tunnelv1.InstanceStatus, desc string) {
	t.Helper()
	if tag, ok := provider.StopAttemptConfirmed(st.GetDetail()); ok {
		t.Fatalf("%s: must NOT confirm stopped_attempt, got tag=%q detail=%q", desc, tag, st.GetDetail())
	}
}

func makeULIDOpAt(ms uint64, fill byte) string {
	var u ulid.ULID
	_ = u.SetTime(ms)
	for i := 6; i < len(u); i++ {
		u[i] = fill
	}
	return "op_" + strings.ToLower(u.String())
}

func newOrderedOps(n int) []string {
	out := make([]string, n)
	for i := range n {
		if i > 0 {
			time.Sleep(2 * time.Millisecond)
		}
		out[i] = ids.New(ids.Operation)
	}
	return out
}

func newBlockerFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "not-a-dir")
	mustWriteFile(t, p, []byte("x"))
	return p
}

func TestOperationsReportResultAndStatus(t *testing.T) {
	f := newFake()
	a := New(f, "test", quiet)
	s := sink{ch: make(chan *tunnelv1.AgentMessage, 16)}
	a.SetSender(s)

	a.HandleControl(context.Background(), ensureMsg("op_1", "ins_1"))
	if r := next(t, s.ch).GetResult(); r.GetOperationId() != "op_1" || !r.GetOk() {
		t.Fatalf("result: %v", r)
	}
	if st := next(t, s.ch).GetStatus(); st.GetInstanceId() != "ins_1" || st.GetState() != docker.StateRunning {
		t.Fatalf("status: %v", st)
	}

	a.HandleControl(context.Background(), stopOp("op_2", "ins_1", "", false, 0))
	next(t, s.ch)
	if st := next(t, s.ch).GetStatus(); st.GetState() != docker.StateStopped {
		t.Fatalf("after stop: %v", st)
	}
	f.ensureErr = errors.New("pull failed")
	a.HandleControl(context.Background(), ensureMsg("op_3", "ins_2"))
	if r := next(t, s.ch).GetResult(); r.GetOk() || r.GetErrorCode() != "PROVIDER_ERROR" || r.GetMessage() == "" {
		t.Fatalf("failed result: %v", r)
	}
	a.Wait()
	if f.calls[0] != "ensure:ins_1:tnt_1:runtime@sha256:x" || f.calls[1] != "stop:ins_1:5s" {
		t.Fatalf("calls: %v", f.calls)
	}
}

func TestOperationsOnSameInstanceAreSerialized(t *testing.T) {
	f := newFake()
	f.delay = 30 * time.Millisecond
	a := New(f, "test", quiet)
	for range 4 {
		a.HandleControl(context.Background(), ensureMsg("op", "ins_x"))
	}
	a.Wait()
	if f.maxActive["ins_x"] != 1 {
		t.Fatalf("operations on one instance overlapped: max concurrency %d", f.maxActive["ins_x"])
	}
}

func TestSlowOperationDoesNotBlockReconcileOrOtherInstances(t *testing.T) {
	f := newFake()
	release := make(chan struct{})
	f.ensureBlock = map[string]chan struct{}{"ins_slow": release}
	a := New(f, "test", quiet)
	s := sink{ch: make(chan *tunnelv1.AgentMessage, 16)}
	a.SetSender(s)

	a.HandleControl(context.Background(), ensureMsg("op_slow", "ins_slow"))
	guard := a.ReconcileGuard()
	locked := make(chan struct{})
	go func() { guard.Lock(); close(locked) }()
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("reconcile guard waited for an in-flight provider call")
	}

	a.HandleControl(context.Background(), ensureMsg("op_fast", "ins_fast"))
	waitFor(t, func() bool { return f.stateOf("ins_fast") == docker.StateRunning })
	select {
	case m := <-s.ch:
		t.Fatalf("operation reported while the reconcile guard was held: %v", m)
	case <-time.After(20 * time.Millisecond):
	}
	guard.Unlock()
	assertResOK(t, next(t, s.ch).GetResult(), "op_fast", "fast result")
	if st := next(t, s.ch).GetStatus(); st.GetInstanceId() != "ins_fast" {
		t.Fatalf("fast status: %v", st)
	}

	close(release)
	assertResOK(t, next(t, s.ch).GetResult(), "op_slow", "slow result")
	a.Wait()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for condition")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestEnsureGuardBlocksProviderStart(t *testing.T) {
	f := newFake()
	a := New(f, "test", quiet)
	s := sink{ch: make(chan *tunnelv1.AgentMessage, 4)}
	a.SetSender(s)
	a.SetEnsureGuard(func(context.Context) error { return errors.New("nft unavailable") })

	a.HandleControl(context.Background(), ensureMsg("op_guard", "ins_guard"))
	if r := next(t, s.ch).GetResult(); r.GetOk() || r.GetErrorCode() != "HOST_FIREWALL_UNHEALTHY" ||
		!strings.Contains(r.GetMessage(), "verify before starting instance") {
		t.Fatalf("guard result: %v", r)
	}
	a.Wait()
	if f.stopCallsFor("ensure:") != 0 {
		t.Fatalf("provider Ensure called after guard failure: %v", f.calls)
	}
}

func TestEnsureGateSerializesContainmentBeforeStart(t *testing.T) {
	healthy := true
	gate := NewEnsureGate(func(context.Context) error {
		if !healthy {
			return errors.New("nft unavailable")
		}
		return nil
	})
	contained := make(chan struct{})
	release := make(chan struct{})
	go func() {
		_ = gate.Exclusive(func() error {
			healthy = false
			close(contained)
			<-release
			return nil
		})
	}()
	<-contained
	started := false
	done := make(chan error, 1)
	go func() { done <- gate.Run(context.Background(), func() error { started = true; return nil }) }()
	select {
	case err := <-done:
		t.Fatalf("Ensure passed containment before it completed: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrHostFirewallUnhealthy) || started {
		t.Fatalf("Ensure after containment = %v, started=%v", err, started)
	}
}

func TestReconcileHeartbeatAndNodeInfo(t *testing.T) {
	f := newFake()
	f.instances["ins_a"] = docker.StateRunning
	f.instances["ins_b"] = docker.StateStopped
	a := New(f, "1.2.3", quiet)
	if r := a.Reconcile(context.Background()); len(r.GetInstances()) != 2 {
		t.Fatalf("reconcile: %v", r)
	}
	if hb := a.Heartbeat(); hb.GetRunningInstances() != 2 || hb.GetUsed().GetCpuMillis() != 1500 {
		t.Fatalf("heartbeat: %v", hb)
	}
	a.SetFirewallHealth(func() FirewallHealth {
		return FirewallHealth{Healthy: false, IncidentID: "incident-1", TransitionSequence: 7}
	})
	if hb := a.Heartbeat(); hb.GetHostFirewall().GetHealthy() || hb.GetHostFirewall().GetIncidentId() != "incident-1" ||
		hb.GetHostFirewall().GetTransitionSequence() != 7 {
		t.Fatalf("firewall heartbeat: %v", hb.GetHostFirewall())
	}
	n := a.NodeInfo()
	if n.GetAgentVersion() != "1.2.3" || n.GetCapacity().GetCpuMillis() != 4000 || len(n.GetSandboxRuntimes()) != 2 || n.GetFormFactor() == "" ||
		n.GetCapacity().GetDiskBytes() <= 0 || n.GetExternal().GetCpuMillis() != 500 || n.GetExternal().GetMemoryBytes() != 1<<29 {
		t.Fatalf("node info: %v", n)
	}
}

func TestReportFirewallHealthSendsExactQueuedTransition(t *testing.T) {
	a := New(newFake(), "test", quiet)
	s := sink{ch: make(chan *tunnelv1.AgentMessage, 1)}
	a.SetSender(s)
	a.SetFirewallHealth(func() FirewallHealth { return FirewallHealth{Healthy: true, IncidentID: "current"} })
	want := FirewallHealth{Healthy: false, IncidentID: "failed-episode", TransitionSequence: 9}
	if err := a.ReportFirewallHealth(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	hb := next(t, s.ch).GetHeartbeat()
	if hb.GetHostFirewall().GetHealthy() || hb.GetHostFirewall().GetIncidentId() != want.IncidentID ||
		hb.GetHostFirewall().GetTransitionSequence() != want.TransitionSequence ||
		hb.GetRunningInstances() != 2 {
		t.Fatalf("reported firewall heartbeat: %v", hb)
	}
}

func TestStateRoundTripAndRenewal(t *testing.T) {
	dir := t.TempDir()
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	key, csr, _ := pki.NewKeyAndCSR("h")
	nodeID := ids.New(ids.Node)
	leaf, _ := ca.SignNode(csr, nodeID, time.Hour)
	e := &tunnel.Enrollment{
		NodeID: nodeID, TargetID: "tgt_1", CA: ca.Certificate(),
		Cert: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf},
	}
	if err := Save(dir, State{NodeID: nodeID, TargetID: "tgt_1", HubAddr: "hub:8444", ServerName: "localhost"}, e); err != nil {
		t.Fatal(err)
	}
	st, gotCA, store, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.NodeID != nodeID || st.HubAddr != "hub:8444" || !gotCA.Equal(ca.Certificate()) {
		t.Fatalf("state: %+v", st)
	}
	c, err := store.Certificate()
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := pki.NodeIDFromCertificate(mustParse(t, c.Certificate[0])); id != nodeID {
		t.Fatalf("stored certificate identity: %s", id)
	}
	key2, csr2, _ := pki.NewKeyAndCSR("h")
	leaf2, _ := ca.SignNode(csr2, nodeID, 48*time.Hour)
	if err := store.Replace(tls.Certificate{Certificate: [][]byte{leaf2.Raw}, PrivateKey: key2, Leaf: leaf2}); err != nil {
		t.Fatal(err)
	}
	c2, _ := store.Certificate()
	if mustParse(t, c2.Certificate[0]).NotAfter.Before(time.Now().Add(47 * time.Hour)) {
		t.Fatal("renewed certificate was not stored")
	}
	if _, _, _, err := Load(t.TempDir()); err == nil {
		t.Fatal("loading an empty state dir must fail")
	}
}

func mustParse(t *testing.T, der []byte) *x509.Certificate {
	t.Helper()
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNodeAgentRejectsDuplicateAndStaleStopAfterEnsure(t *testing.T) {
	f := newFake()
	h := newNodeHarness(t, f, t.TempDir())
	const instID = "ins_fence_1"

	h.exec(ensureOp("op_boot.1", instID, "", 0))
	h.exec(stopOp("op_r1.1", instID, "", false, 0))
	h.exec(ensureOp("op_r1.2", instID, "", 0))
	h.exec(stopOp("op_r1.1", instID, "", false, 0))
	if st, sc := f.stateOf(instID), f.stopCallsFor("stop:"+instID+":"); st != docker.StateRunning || sc != 1 {
		t.Fatalf("after Stop(.1)->Ensure(.2)->Stop(.1): state=%q stopCalls=%d, want running and 1", st, sc)
	}

	h.exec(ensureOp("op_r2.2", instID, "", 0))
	assertResErr(t, h.run(stopOp("op_r2.1", instID, "", false, 0)), provider.CodeStaleStop, "out-of-order stale Stop")
	if st, sc := f.stateOf(instID), f.stopCallsFor("stop:"+instID+":"); st != docker.StateRunning || sc != 1 {
		t.Fatalf("after Ensure(.2)->Stop(.1): state=%q stopCalls=%d, want running and 1", st, sc)
	}

	h2 := h.reload(f)
	h2.exec(stopOp("op_r1.1", instID, "", false, 0))
	f.assertState(t, instID, docker.StateRunning, "restarted node agent duplicate Stop(.1)")
}

func TestNodeAgentReplaysLostStopResultAndTagsReconcileOnReconnect(t *testing.T) {
	f := newFake()
	const instID = "ins_replay_1"
	f.setState(instID, docker.StateRunning)
	h := newNodeHarness(t, f, t.TempDir())
	h.disconnect()
	h.exec(stopOp("op_lost.1", instID, "", false, 0))

	h2 := h.reload(f)
	assertStopConfirmed(t, h2.reconcileOne("reconnect"), docker.StateStopped, "op_lost.1", "reconcile stopped instance")
	assertResOK(t, next(t, h2.ch).GetResult(), "op_lost.1", "replayed result on reconnect")
}

func TestNodeAgentCrossOpStaleStopRejected(t *testing.T) {
	f := newFake()
	h := newNodeHarness(t, f, t.TempDir())

	const inst1 = "ins_cross_1"
	h.exec(ensureOp("op_new.1", inst1, "", 0))
	assertResErr(t, h.run(stopOp("op_prev.1", inst1, "op_old", false, 0)), provider.CodeStaleStop, "cross-op Stop with stale ExpectedRunOpId")
	f.assertState(t, inst1, docker.StateRunning, "inst1")

	const inst2 = "ins_cross_2"
	opOlder := ids.New(ids.Operation)
	time.Sleep(3 * time.Millisecond)
	opNewer := ids.New(ids.Operation)
	h.exec(ensureOp(opNewer+".1", inst2, "", 0))
	assertResErr(t, h.run(stopOp(opOlder+".1", inst2, "", false, 0)), provider.CodeStaleStop, "cross-op Stop predating ULID Ensure")
	f.assertState(t, inst2, docker.StateRunning, "inst2")
	if f.stopCallsFor("stop:") != 0 {
		t.Fatalf("Provider.Stop must not be called for cross-op stale stops, got calls=%v", f.calls)
	}
}

type ambiguousStopProvider struct {
	*fakeProvider
	stopErr   error
	statusErr error
}

func (p *ambiguousStopProvider) Stop(ctx context.Context, id string, grace time.Duration) error {
	_ = p.fakeProvider.Stop(ctx, id, grace)
	return p.stopErr
}

func (p *ambiguousStopProvider) Status(ctx context.Context, id string) (docker.Status, error) {
	if p.statusErr != nil {
		return docker.Status{}, p.statusErr
	}
	return p.fakeProvider.Status(ctx, id)
}

func TestNodeAgentStopAmbiguousTimeoutAndStatePersistFailure(t *testing.T) {
	base := newFake()
	const inst1 = "ins_ambig_1"
	base.instances[inst1] = docker.StateRunning
	ambProv := &ambiguousStopProvider{
		fakeProvider: base,
		stopErr:      context.DeadlineExceeded,
		statusErr:    errors.New("docker socket temporarily unavailable"),
	}
	h := newNodeHarness(t, ambProv, t.TempDir())
	h.disconnect()
	h.exec(stopOp("op_ambig.1", inst1, "", false, 0))

	ambProv.statusErr = nil
	hRestart := h.reload(ambProv)
	assertStopConfirmed(t, hRestart.reconcileOne("restarted"), docker.StateStopped, "op_ambig.1", "reconciled stopped instance")
	assertResOK(t, next(t, hRestart.ch).GetResult(), "op_ambig.1", "reconciled replayed result")

	f2 := newFake()
	const inst2 = "ins_persist_fail"
	f2.instances[inst2] = docker.StateRunning
	hFail := newNodeHarness(t, f2, newBlockerFile(t))
	assertResErr(t, hFail.run(stopOp("op_pf.1", inst2, "", false, 0)), provider.CodeStopNotDispatched, "Stop under state persist failure")
	if f2.stateOf(inst2) != docker.StateRunning || f2.callCount() != 0 {
		t.Fatalf("Provider.Stop must NOT run when state WAL write fails: state=%q calls=%v", f2.stateOf(inst2), f2.calls)
	}
}

func TestNodeAgentV32FencingCorruptWALEvictionAndPendingReconcile(t *testing.T) {
	ctx := context.Background()

	// 1. DurableStopAck advertisement & late Ensure / stale Stop fencing.
	f := newFake()
	h := newNodeHarness(t, f, t.TempDir())
	if !h.a.NodeInfo().GetDurableStopAck() {
		t.Fatal("upgraded nodeagent NodeInfo must advertise DurableStopAck=true")
	}
	const inst1 = "ins_late_ensure"
	ops := newOrderedOps(3)
	op1, op2, op3 := ops[0], ops[1], ops[2]
	h.exec(ensureOp(op1+".1", inst1, "", 0))
	h.exec(ensureOp(op2+".1", inst1, "", 0))
	assertResErr(t, h.run(ensureOp(op1+".1", inst1, "", 0)), "ATTEMPT_SUPERSEDED", "late Ensure(op1.1) after Ensure(op2.1)")
	assertResErr(t, h.run(stopOp(op3+".1", inst1, op1, false, 0)), provider.CodeStaleStop, "stale Stop(expected=op1)")
	f.assertState(t, inst1, docker.StateRunning, "after rejected late Ensure + stale Stop")
	assertResOK(t, h.run(stopOp(op3+".2", inst1, op2, false, 0)), "", "valid Stop(expected=op2)")
	assertResErr(t, h.run(ensureOp(op2+".1", inst1, "", 0)), "ATTEMPT_SUPERSEDED", "late Ensure(op2.1) after Stop")
	time.Sleep(2 * time.Millisecond)
	op4 := ids.New(ids.Operation)
	assertResOK(t, h.run(stopOp(op4+".2", inst1, op4, false, 0)), "", "same-op rollback Stop(op4.2)")
	assertResErr(t, h.run(ensureOp(op4+".1", inst1, "", 0)), "ATTEMPT_SUPERSEDED", "delayed Ensure(op4.1) after rollback Stop(op4.2)")

	// 2. Corrupt WAL payloads fail closed without touching container or modifying file.
	for _, tc := range []struct {
		name, inst, op, expected string
		payload                  []byte
	}{
		{"invalid_json", "ins_corrupt_wal", "op_corrupt.1", "", []byte("{corrupted-json-wal")},
		{"null_record", "ins_null_rec", "op_null.1", "", []byte(`{"instances":{"ins_null_rec":null},"order":["ins_null_rec"]}`)},
		{"top_level_null", "ins_top_null", "op_top_null.1", "op_wrong", []byte("null\n")},
	} {
		cDir := t.TempDir()
		cPath := filepath.Join(cDir, opStateFileName)
		mustWriteFile(t, cPath, tc.payload)
		fc := newFake()
		fc.instances[tc.inst] = docker.StateRunning
		hc := newNodeHarness(t, fc, cDir)
		assertResErr(t, hc.run(stopOp(tc.op, tc.inst, tc.expected, false, 0)), provider.CodeStopNotDispatched, tc.name)
		if fc.stateOf(tc.inst) != docker.StateRunning || fc.callCount() != 0 {
			t.Fatalf("%s: corrupted WAL mutated container: state=%q calls=%v", tc.name, fc.stateOf(tc.inst), fc.calls)
		}
		if got, err := os.ReadFile(cPath); err != nil || string(got) != string(tc.payload) {
			t.Fatalf("%s: corrupted WAL file modified or lost: err=%v content=%q", tc.name, err, string(got))
		}
	}

	// 3. Capacity pressure, failed eviction rollback, and deleted-slot eviction + tombstone reload.
	genOps := newOrderedOps(2)
	opOldGen, opNewGen := genOps[0], genOps[1]
	fCap := newFake()
	hCap := newNodeHarness(t, fCap, t.TempDir())
	fCap.instances["ins_cap_0000"] = docker.StateRunning
	mustBegin(t, hCap.a.ops, "ins_cap_0000", "ensure", opNewGen+".1", 1)
	for i := 1; i < maxTrackedInstances; i++ {
		id := fmt.Sprintf("ins_cap_%04d", i)
		hCap.a.ops.instances[id] = &instanceOpRecord{
			LastEnsureOpBase: opNewGen, LastOpBase: opNewGen,
			MaxAttemptByOp: map[string]int64{opNewGen: 1}, OpOrder: []string{opNewGen},
		}
		hCap.a.ops.order = append(hCap.a.ops.order, id)
	}
	if err := hCap.a.ops.persistLocked(); err != nil {
		t.Fatalf("persist 4096 live instances: %v", err)
	}
	if err := hCap.a.ops.begin("ins_cap_4096", "ensure", opNewGen+".1", 1); !errors.Is(err, errOpTrackerCapacityExceeded) {
		t.Fatalf("4097th insert with 4096 live instances must fail closed, got %v", err)
	}
	hCapR := hCap.reload(fCap)
	assertResErr(t, hCapR.run(stopOp(opOldGen+".1", "ins_cap_0000", opOldGen, false, 0)), provider.CodeStaleStop, "stale Stop on live instance 0 after WAL reload")
	fCap.assertState(t, "ins_cap_0000", docker.StateRunning, "live instance 0 after capacity pressure")

	capRec0 := hCapR.a.ops.instances["ins_cap_0000"]
	capRec0.Deleted, capRec0.PendingResult, capRec0.PendingStopOpID = true, nil, ""
	origPath := hCapR.a.ops.statePath
	hCapR.a.ops.statePath = filepath.Join(newBlockerFile(t), opStateFileName)
	if err := hCapR.a.ops.begin("ins_cap_4096", "stop", opNewGen+".2", 1); err == nil {
		t.Fatal("expected persist failure on 4097th instance evicting deleted slot")
	}
	if len(hCapR.a.ops.instances) != maxTrackedInstances || len(hCapR.a.ops.order) != maxTrackedInstances {
		t.Fatalf("tracker sizes after failed eviction rollback = (%d, %d), want (%d, %d)",
			len(hCapR.a.ops.instances), len(hCapR.a.ops.order), maxTrackedInstances, maxTrackedInstances)
	}
	if rec := hCapR.a.ops.instances["ins_cap_0000"]; rec == nil || rec.LastEnsureOpBase != opNewGen {
		t.Fatalf("evicted deleted instance ins_cap_0000 not restored on WAL failure: %+v", rec)
	}
	if _, hasTomb := hCapR.a.ops.deletedTombstones["ins_cap_0000"]; hasTomb {
		t.Fatal("failed eviction rollback must remove inserted tombstone for ins_cap_0000")
	}
	if _, exists := hCapR.a.ops.instances["ins_cap_4096"]; exists {
		t.Fatal("failed 4097th instance must not remain in tracker map")
	}
	hCapR.a.ops.statePath = origPath
	if err := hCapR.a.ops.begin("ins_cap_4096", "ensure", opNewGen+".2", 1); err != nil {
		t.Fatalf("4097th insert with deleted slot available should succeed, got %v", err)
	}
	if _, stillPresent := hCapR.a.ops.instances["ins_cap_0000"]; stillPresent {
		t.Fatal("deleted ins_cap_0000 should have been evicted to admit ins_cap_4096")
	}
	if hCapR.a.ops.instances["ins_cap_0001"] == nil {
		t.Fatal("live ins_cap_0001 must remain tracked after evicting deleted ins_cap_0000")
	}

	// 4. Pending stop overrides last stop on restart Reconcile.
	fRec := newFake()
	const instRec = "ins_pending_over_last"
	fRec.instances[instRec] = docker.StateRunning
	hRec := newNodeHarness(t, fRec, t.TempDir())
	hRec.disconnect()
	hRec.exec(stopOp("op_seq.3", instRec, "", false, 0))
	mustBegin(t, hRec.a.ops, instRec, "stop", "op_seq.4", 0)
	hRec2 := hRec.reload(fRec)
	assertStopConfirmed(t, hRec2.reconcileOne("pending over last"), "", "op_seq.4", "Reconcile stopped_attempt")
	assertResOK(t, next(t, hRec2.ch).GetResult(), "op_seq.4", "Reconcile replayed result")

	// 5. Delayed pre-Stop Ensure B after acknowledged Stop C.
	fOrd := newFake()
	const instOrd = "ins_delayed_ensure_after_stop"
	ordOps := newOrderedOps(3)
	hOrd := newNodeHarness(t, fOrd, t.TempDir())
	hOrd.exec(ensureOp(ordOps[0]+".1", instOrd, "", 0))
	hOrd.exec(stopOp(ordOps[2]+".1", instOrd, ordOps[0], false, 0))
	hOrd2 := hOrd.reload(fOrd)
	assertResErr(t, hOrd2.run(ensureOp(ordOps[1]+".1", instOrd, "", 0)), "ATTEMPT_SUPERSEDED", "pre-Stop Ensure B after Stop C")
	fOrd.assertState(t, instOrd, docker.StateStopped, "after rejected delayed Ensure B")

	// 6. Same-node rebuild: Ensure .1 -> Delete .2 -> Ensure .3, reject stale .1.
	fRB := newFake()
	hRB := newNodeHarness(t, fRB, t.TempDir())
	opRB, instRB := ids.New(ids.Operation), "ins_rebuild_same_node"
	hRB.exec(ensureOp(opRB+".1", instRB, "img:1", 0))
	hRB.exec(deleteOp(opRB+".2", instRB, 0))
	assertResOK(t, hRB.run(ensureOp(opRB+".3", instRB, "img:2", 0)), "", "replacement Ensure .3")
	fRB.assertState(t, instRB, docker.StateRunning, "rebuilt container")
	assertResErr(t, hRB.run(ensureOp(opRB+".1", instRB, "img:1", 0)), "ATTEMPT_SUPERSEDED", "stale Ensure .1 after rebuild .3")

	// 7. Rollback/reupgrade runtime token change fences stale Stop and permits user Stop.
	fRoll := newFaultyFake()
	const instRoll = "ins_rollback_reupgrade"
	opRollA, opRollB, opRollStale, opRollUserStop := ids.New(ids.Operation), ids.New(ids.Operation), ids.New(ids.Operation), ids.New(ids.Operation)
	fRoll.tokens[instRoll] = "ctr-A@2026-12-06T10:00:00Z"
	hRoll := newNodeHarness(t, fRoll, t.TempDir())
	hRoll.exec(ensureOp(opRollA+".1", instRoll, "", 0))
	fRoll.setState(instRoll, docker.StateRunning)
	fRoll.setToken(instRoll, "ctr-B@2026-12-06T10:05:00Z")
	hRoll2 := hRoll.reload(fRoll)
	assertResErr(t, hRoll2.run(stopOp(opRollStale+".1", instRoll, opRollA, false, 0)), provider.CodeStaleStop, "stale Stop(expected=A) after N-1 started B")
	assertResOK(t, hRoll2.run(stopOp(opRollUserStop+".1", instRoll, opRollB, false, 0)), "", "user Stop(expected=B) after N-1 rollback")
	fRoll.assertState(t, instRoll, docker.StateStopped, "post-rollback user Stop")

	// 8. Same-millisecond fence sequence & cross-replica Stop ordering.
	nowMS := uint64(time.Now().UTC().UnixMilli()) //nolint:gosec // 当前时间戳必为正数
	fSameMs := newFake()
	const instSameMs = "ins_same_ms_fence"
	msA, msB, msC := makeULIDOpAt(nowMS, 0x10), makeULIDOpAt(nowMS, 0x90), makeULIDOpAt(nowMS, 0x50)
	hMs := newNodeHarness(t, fSameMs, t.TempDir())
	hMs.exec(ensureOp(msA+".1", instSameMs, "", 1))
	hMs.exec(stopOp(msC+".1", instSameMs, msA, false, 3))
	hMs2 := hMs.reload(fSameMs)
	assertResErr(t, hMs2.run(ensureOp(msB+".1", instSameMs, "", 2)), "ATTEMPT_SUPERSEDED", "same-ms delayed Ensure B(seq=2) after Stop C(seq=3)")
	fSameMs.assertState(t, instSameMs, docker.StateStopped, "after rejected same-ms Ensure B")

	opHigh, opLow := makeULIDOpAt(nowMS, 0xee), makeULIDOpAt(nowMS, 0x01)
	if opLow >= opHigh {
		t.Fatalf("test setup invariant: want %q < %q", opLow, opHigh)
	}
	for _, tc := range []struct {
		name, instance string
		seq1, seq2     uint64
	}{
		{"with_fence_seq", "ins_same_ms_xrep_fenced", 1, 2},
		{"legacy_zero_fence_seq", "ins_same_ms_xrep_legacy", 0, 0},
	} {
		fXR := newFake()
		hXR := newNodeHarness(t, fXR, t.TempDir())
		hXR.exec(ensureOp(opHigh+".1", tc.instance, "", tc.seq1))
		assertResOK(t, hXR.run(stopOp(opLow+".1", tc.instance, opHigh, false, tc.seq2)), "", tc.name+" same-ms cross-replica Stop")
		fXR.assertState(t, tc.instance, docker.StateStopped, tc.name)
	}

	// 9. Reload evicted capacity WAL: purged tombstone blocks replayed Ensure, never-seen earlier ULID allowed.
	hEvR := hCap.reload(fCap)
	fCap.setState("ins_cap_0000", "")
	assertResErr(t, hEvR.run(ensureOp(opNewGen+".1", "ins_cap_0000", "", 1)), "ATTEMPT_SUPERSEDED", "replayed Ensure on evicted purged instance")
	fCap.assertState(t, "ins_cap_0000", "", "purged instance must NOT be recreated")
	capRec1 := hEvR.a.ops.instances["ins_cap_0001"]
	capRec1.Deleted, capRec1.PendingResult, capRec1.PendingStopOpID = true, nil, ""
	assertResOK(t, hEvR.run(ensureOp(opOldGen+".1", "ins_never_seen_earlier_op", "", 1)), "", "first Ensure for never-seen unrelated instance")
	fCap.assertState(t, "ins_never_seen_earlier_op", docker.StateRunning, "never-seen unrelated instance")

	// 10. Late Delete .2 after replacement Ensure .3 (fenced & legacy seq=0).
	for _, tc := range []struct {
		name, inst        string
		s1, s2, s3, sLate uint64
	}{
		{"fenced", "ins_late_delete_fenced", 1, 2, 3, 2},
		{"legacy_seq0", "ins_late_delete_seq0", 0, 0, 0, 0},
	} {
		fLD := newFake()
		hLD := newNodeHarness(t, fLD, t.TempDir())
		opLD := ids.New(ids.Operation)
		hLD.exec(ensureOp(opLD+".1", tc.inst, "img:1", tc.s1))
		hLD.exec(deleteOp(opLD+".2", tc.inst, tc.s2))
		hLD.exec(ensureOp(opLD+".3", tc.inst, "img:2", tc.s3))
		callsBefore := fLD.callCount()
		assertResErr(t, hLD.run(deleteOp(opLD+".2", tc.inst, tc.sLate)), "ATTEMPT_SUPERSEDED", tc.name+" late Delete .2")
		if fLD.stateOf(tc.inst) != docker.StateRunning || fLD.callCount() != callsBefore {
			t.Fatalf("%s: late Delete .2 mutated replacement container: state=%q calls=%d want %d", tc.name, fLD.stateOf(tc.inst), fLD.callCount(), callsBefore)
		}
	}

	// 11. Protected Stop preflight Status error & empty expected_run_op_id.
	fP4 := newFaultyFake()
	hP4 := newNodeHarness(t, fP4, t.TempDir())
	const instP4 = "ins_protected_inspect_err"
	opP4Ensure := ids.New(ids.Operation)
	fP4.tokens[instP4] = "ctr-p4"
	hP4.exec(ensureOp(opP4Ensure+".1", instP4, "", 1))
	fP4.setErrs(context.DeadlineExceeded, nil)
	assertResErr(t, hP4.run(stopOp(ids.New(ids.Operation)+".1", instP4, opP4Ensure, true, 2)), provider.CodeStopNotDispatched, "protected Stop pre-Stop Status error")
	assertNotStopped(t, fP4, instP4, "protected Stop pre-Stop Status error")
	fP4.setErrs(nil, nil)
	assertResErr(t, hP4.run(stopOp(ids.New(ids.Operation)+".1", instP4, "", true, 3)), provider.CodeStopNotDispatched, "protected Stop empty expected_run_op_id")
	if fP4.getStopCalls() != 0 {
		t.Fatalf("protected Stop empty expected_run_op_id stopCalls=%d, want 0", fP4.getStopCalls())
	}

	// 12. Post-Ensure Inspect failure recovery with immutable container ID, and missing WAL token replacement (non-ID provider).
	fP5 := newIDAwareFake()
	hP5 := newNodeHarness(t, fP5, t.TempDir())
	const instP5 = "ins_post_ensure_inspect_fail"
	p5Ops := newOrderedOps(2)
	opP5A, opP5B := p5Ops[0], p5Ops[1]
	fP5.tokens[instP5] = "ctr-A"
	hP5.exec(ensureOp(opP5A+".1", instP5, "img:1", 1))
	fP5.setToken(instP5, "ctr-B")
	fP5.setErrs(errors.New("persistent docker inspect timeout"), nil)
	hP5.exec(ensureOp(opP5B+".1", instP5, "img:2", 2))
	assertResErr(t, hP5.run(stopOp(ids.New(ids.Operation)+".1", instP5, opP5B, true, 3)), provider.CodeStopNotDispatched, "protected Stop persistent Inspect error")
	assertNotStopped(t, fP5.faultyStatusStopFakeProvider, instP5, "protected Stop persistent Inspect error")
	fP5.setErrs(nil, nil)
	assertResOK(t, hP5.run(stopOp(ids.New(ids.Operation)+".1", instP5, opP5B, true, 4)), "", "Stop(expected=B) after Inspect recovered")
	if fP5.getStopCalls() != 1 || fP5.lastStoppedCID() != "ctr-B" || fP5.stateOf(instP5) != docker.StateStopped {
		t.Fatalf("Stop(expected=B) must stop ctr-B: stopCalls=%d lastCID=%q state=%q", fP5.getStopCalls(), fP5.lastStoppedCID(), fP5.stateOf(instP5))
	}

	fP5NoID := newFaultyFake()
	hP5NoID := newNodeHarness(t, fP5NoID, t.TempDir())
	const instP5NoID = "ins_missing_token_replaced"
	fP5NoID.tokens[instP5NoID] = "ctr-B"
	fP5NoID.statusErr = errors.New("inspect failed after ensure B")
	hP5NoID.exec(ensureOp(opP5B+".1", instP5NoID, "img:2", 1))
	fP5NoID.setToken(instP5NoID, "ctr-C")
	fP5NoID.setErrs(nil, nil)
	assertResErr(t, hP5NoID.run(stopOp(ids.New(ids.Operation)+".1", instP5NoID, opP5B, true, 2)), provider.CodeStopNotDispatched, "unrecorded WAL token against replacement C")
	assertNotStopped(t, fP5NoID, instP5NoID, "replacement container C when WAL lacked B ID")

	// 13. Stop TIMEOUT followed by successful retry .2.
	fP6 := newFaultyFake()
	hP6 := newNodeHarness(t, fP6, t.TempDir())
	const instP6 = "ins_stop_timeout_retry"
	opP6Ensure, opP6Stop := ids.New(ids.Operation), ids.New(ids.Operation)
	fP6.tokens[instP6] = "ctr-p6"
	hP6.exec(ensureOp(opP6Ensure+".1", instP6, "", 1))
	fP6.setErrs(nil, context.DeadlineExceeded)
	assertResErr(t, hP6.run(stopOp(opP6Stop+".1", instP6, opP6Ensure, true, 2)), "TIMEOUT", "first timed-out Stop")
	fP6.assertState(t, instP6, docker.StateRunning, "after timed-out Stop")
	fP6.setErrs(nil, nil)
	assertResOK(t, hP6.run(stopOp(opP6Stop+".2", instP6, opP6Ensure, true, 3)), "", "retry Stop(.2)")
	if fP6.getStopCalls() != 2 || fP6.stateOf(instP6) != docker.StateStopped {
		t.Fatalf("after Stop(.2) retry: stopCalls=%d state=%q, want (2, stopped)", fP6.getStopCalls(), fP6.stateOf(instP6))
	}

	// 14. Non-terminal Docker states withhold confirmation; exited confirms and replays.
	for _, transientDetail := range []string{"created", "paused", "restarting"} {
		fNT := newFake()
		instNT := "ins_non_terminal_" + transientDetail
		fNT.instances[instNT] = docker.StateRunning
		fNT.list = func(context.Context) ([]docker.Status, error) {
			return []docker.Status{{InstanceID: instNT, State: docker.StateStopped, Detail: transientDetail}}, nil
		}
		hNT := newNodeHarness(t, fNT, t.TempDir())
		mustBegin(t, hNT.a.ops, instNT, "stop", "op_nt.1", 1)
		hNT.expectNoConfirmNoAcks(transientDetail)
		if hNT.a.ops.instances[instNT].PendingStopOpID != "op_nt.1" {
			t.Fatalf("%s: PendingStopOpID = %q, want op_nt.1", transientDetail, hNT.a.ops.instances[instNT].PendingStopOpID)
		}
		fNT.list = func(context.Context) ([]docker.Status, error) {
			return []docker.Status{{InstanceID: instNT, State: docker.StateStopped, Detail: "exited (exit 0)"}}, nil
		}
		assertStopConfirmed(t, hNT.reconcileOne(transientDetail+"->exited"), "", "op_nt.1", transientDetail+"->exited")
		assertResOK(t, next(t, hNT.ch).GetResult(), "op_nt.1", transientDetail+"->exited replay")
	}

	// 15. Full tombstone boundary (4096 deleted + 65536 tombstones): rollback & eviction.
	fTomb := newFake()
	hTomb1 := newNodeHarness(t, fTomb, t.TempDir())
	for i := range maxTrackedInstances {
		id := fmt.Sprintf("ins_del_active_%04d", i)
		hTomb1.a.ops.instances[id] = &instanceOpRecord{
			Deleted: true, MaxFenceSeq: uint64(100000 + i), LastOpBase: opNewGen,
			MaxAttemptByOp: map[string]int64{opNewGen: 1}, OpOrder: []string{opNewGen},
		}
		hTomb1.a.ops.order = append(hTomb1.a.ops.order, id)
	}
	for i := range maxDeletedTombstones {
		id := fmt.Sprintf("ins_tomb_%05d", i)
		hTomb1.a.ops.deletedTombstones[id] = deletedTombstone{MaxFenceSeq: uint64(i + 1), LastOpBase: opNewGen, LastAttempt: 1}
	}
	if err := hTomb1.a.ops.persistLocked(); err != nil {
		t.Fatalf("persist full tombstone boundary WAL: %v", err)
	}
	hTomb2 := hTomb1.reload(fTomb)
	origTombPath := hTomb2.a.ops.statePath
	hTomb2.a.ops.statePath = filepath.Join(newBlockerFile(t), opStateFileName)
	if err := hTomb2.a.ops.begin("ins_brand_new_fail", "ensure", opNewGen+".1", 1); err == nil {
		t.Fatal("expected persist failure during full tombstone eviction")
	}
	if len(hTomb2.a.ops.deletedTombstones) != maxDeletedTombstones || len(hTomb2.a.ops.tombstoneOrder) != maxDeletedTombstones {
		t.Fatalf("tombstone rollback sizes = (%d, %d), want (%d, %d)",
			len(hTomb2.a.ops.deletedTombstones), len(hTomb2.a.ops.tombstoneOrder), maxDeletedTombstones, maxDeletedTombstones)
	}
	if _, keptOldest := hTomb2.a.ops.deletedTombstones["ins_tomb_00000"]; !keptOldest {
		t.Fatal("failed WAL write rollback must restore popped oldest tombstone ins_tomb_00000")
	}
	hTomb2.a.ops.statePath = origTombPath
	assertResOK(t, hTomb2.run(ensureOp(opOldGen+".1", "ins_brand_new_after_cap", "", 1)), "", "first Ensure at full tombstone cap")
	fTomb.assertState(t, "ins_brand_new_after_cap", docker.StateRunning, "new instance at cap")
	if len(hTomb2.a.ops.deletedTombstones) != maxDeletedTombstones || len(hTomb2.a.ops.tombstoneOrder) != maxDeletedTombstones {
		t.Fatalf("post-eviction tombstone count = (%d, %d), want (%d, %d)",
			len(hTomb2.a.ops.deletedTombstones), len(hTomb2.a.ops.tombstoneOrder), maxDeletedTombstones, maxDeletedTombstones)
	}
	assertResErr(t, hTomb2.run(ensureOp(opNewGen+".1", "ins_del_active_0000", "", 100000)), "ATTEMPT_SUPERSEDED", "replayed Ensure on evicted deleted instance")

	// 16. Missing container with pending stop confirms StateMissing and clears PendingStopOpID.
	fMiss := newFake()
	const instMiss = "ins_missing_after_pending_stop"
	hMiss1 := newNodeHarness(t, fMiss, t.TempDir())
	mustBegin(t, hMiss1.a.ops, instMiss, "stop", "op_miss.1", 5)
	hMiss2 := hMiss1.reload(fMiss)
	assertStopConfirmed(t, hMiss2.reconcileOne("missing pending stop"), docker.StateMissing, "op_miss.1", "missing container reconcile")
	assertResOK(t, next(t, hMiss2.ch).GetResult(), "op_miss.1", "Reconcile replayed result for missing container")
	if hMiss2.a.ops.instances[instMiss].PendingStopOpID != "" {
		t.Fatalf("PendingStopOpID not cleared after missing confirmation: %q", hMiss2.a.ops.instances[instMiss].PendingStopOpID)
	}

	// 17. WAL dir sync failures: transient restore vs persistent uncertain commit.
	fSync := newIDAwareFake()
	hSync := newNodeHarness(t, fSync, t.TempDir())
	const instSync = "ins_wal_dir_sync"
	opSyncEnsure := ids.New(ids.Operation)
	fSync.tokens[instSync] = "ctr-sync"
	hSync.exec(ensureOp(opSyncEnsure+".1", instSync, "", 1))
	var dirSyncCalls int
	hSync.a.ops.syncDirFn = func(string) error {
		dirSyncCalls++
		if dirSyncCalls == 1 {
			return errors.New("injected transient fsync dir EIO")
		}
		return nil
	}
	assertResErr(t, hSync.run(stopOp(ids.New(ids.Operation)+".1", instSync, opSyncEnsure, true, 2)), provider.CodeStopNotDispatched, "transient WAL dir sync fail")
	if dirSyncCalls != 5 || fSync.getStopCalls() != 0 || fSync.stateOf(instSync) != docker.StateRunning {
		t.Fatalf("transient WAL dir sync failure: dirSyncCalls=%d stopCalls=%d state=%q", dirSyncCalls, fSync.getStopCalls(), fSync.stateOf(instSync))
	}
	if hSync.a.ops.corrupted || len(hSync.a.ops.pendingStopInstanceIDs()) != 0 {
		t.Fatalf("after durable WAL restore: corrupted=%v pending=%v", hSync.a.ops.corrupted, hSync.a.ops.pendingStopInstanceIDs())
	}
	if pend := hSync.reload(fSync).a.ops.pendingStopInstanceIDs(); len(pend) != 0 {
		t.Fatalf("restarted node after durable WAL restore has pending stops: %v", pend)
	}

	dirSyncCalls = 0
	hSync.a.ops.syncDirFn = func(string) error {
		dirSyncCalls++
		return errors.New("injected persistent fsync dir EIO")
	}
	assertResErr(t, hSync.run(stopOp(ids.New(ids.Operation)+".1", instSync, opSyncEnsure, true, 3)), "STATE_PERSIST_ERROR", "persistent WAL dir sync fail")
	if dirSyncCalls != 2 || fSync.getStopCalls() != 0 || fSync.stateOf(instSync) != docker.StateRunning {
		t.Fatalf("persistent WAL dir sync failure: dirSyncCalls=%d stopCalls=%d state=%q", dirSyncCalls, fSync.getStopCalls(), fSync.stateOf(instSync))
	}
	if !hSync.a.ops.corrupted {
		t.Fatal("persistent post-rename dir sync failure must latch corrupted=true")
	}
	hSyncR2 := hSync.reload(fSync)
	if pend := hSyncR2.a.ops.pendingStopInstanceIDs(); len(pend) != 0 {
		t.Fatalf("restarted node after persistent dir sync failure loaded undispatched stop: %v", pend)
	}
	fSync.setState(instSync, docker.StateStopped)
	hSyncR2.expectNoConfirmNoAcks("persistent dir sync restart")

	// 18. Post-rename sync + read-only restore failure (.tx rollback on RO vs RW restart).
	txFailDir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(txFailDir, 0o700) }) //nolint:gosec // 恢复测试临时目录权限
	fTxFail := newIDAwareFake()
	hTxFail := newNodeHarness(t, fTxFail, txFailDir)
	const instTxFail = "ins_tx_restore_fail"
	opTxEnsure := ids.New(ids.Operation)
	fTxFail.tokens[instTxFail] = "ctr-tx-fail"
	hTxFail.exec(ensureOp(opTxEnsure+".1", instTxFail, "", 1))
	var txSyncCount int
	hTxFail.a.ops.syncDirFn = func(dir string) error {
		txSyncCount++
		if txSyncCount == 1 {
			return nil
		}
		_ = os.Chmod(dir, 0o500) //nolint:gosec // 测试注入只读目录故障
		return errors.New("injected post-rename dir sync EIO with read-only dir")
	}
	assertResErr(t, hTxFail.run(stopOp(ids.New(ids.Operation)+".1", instTxFail, opTxEnsure, true, 2)), "STATE_PERSIST_ERROR", "post-rename sync + restore fail")
	assertNotStopped(t, fTxFail.faultyStatusStopFakeProvider, instTxFail, "post-rename sync + restore fail")
	fTxFail.setState(instTxFail, docker.StateStopped)
	hTxRO := hTxFail.reload(fTxFail)
	if !hTxRO.a.ops.corrupted || len(hTxRO.a.ops.pendingStopInstanceIDs()) != 0 {
		t.Fatalf("restarted node with uncommitted .tx on RO dir: corrupted=%v pending=%v", hTxRO.a.ops.corrupted, hTxRO.a.ops.pendingStopInstanceIDs())
	}
	hTxRO.expectNoConfirmNoAcks("RO restart")
	if err := os.Chmod(txFailDir, 0o700); err != nil { //nolint:gosec // 恢复测试临时目录权限
		t.Fatal(err)
	}
	hTxRW := hTxFail.reload(fTxFail)
	if hTxRW.a.ops.corrupted || len(hTxRW.a.ops.pendingStopInstanceIDs()) != 0 {
		t.Fatalf("restarted node after .tx rollback on RW dir: corrupted=%v pending=%v", hTxRW.a.ops.corrupted, hTxRW.a.ops.pendingStopInstanceIDs())
	}
	hTxRW.expectNoConfirmNoAcks("RW restart")

	// 19. No name fallback when expected_run_op_id lacks exact container binding.
	fNF := newIDAwareFake()
	hNF := newNodeHarness(t, fNF, "")
	const instNF = "ins_no_name_fallback"
	opNFRunA, opNFRunB := makeULIDOpAt(nowMS, 0x10), makeULIDOpAt(nowMS+10, 0x20)
	opNFStop1, opNFStop2 := makeULIDOpAt(nowMS+20, 0x30), makeULIDOpAt(nowMS+30, 0x40)
	fNF.tokens[instNF] = "ctr-run-A"
	hNF.exec(ensureOp(opNFRunA+".1", instNF, "", 1))
	assertResErr(t, hNF.run(stopOp(opNFStop1+".1", instNF, opNFRunB, true, 2)), provider.CodeStopNotDispatched, "unbound newer expected_run_op_id same token")
	fNF.setToken(instNF, "ctr-run-B")
	assertResErr(t, hNF.run(stopOp(opNFStop2+".1", instNF, opNFRunB, true, 3)), provider.CodeStopNotDispatched, "unbound newer expected_run_op_id after token change")
	if fNF.getStopCalls() != 0 || fNF.lastStoppedCID() != "" || fNF.stateOf(instNF) != docker.StateRunning {
		t.Fatalf("protected Stop without binding mutated state: stopCalls=%d lastCID=%q state=%q", fNF.getStopCalls(), fNF.lastStoppedCID(), fNF.stateOf(instNF))
	}

	// 20. STALE_STOP retires PendingStopOpID & never promotes; retiring rejected .2 restores unresolved .1.
	fStale := newIDAwareFake()
	hStale := newNodeHarness(t, fStale, t.TempDir())
	const instStale = "ins_stale_stop_no_promote"
	opStaleEnsure, opStaleAttempt := makeULIDOpAt(nowMS, 0x50), makeULIDOpAt(nowMS+10, 0x51)
	fStale.tokens[instStale] = "ctr-stale"
	hStale.exec(ensureOp(opStaleEnsure+".1", instStale, "", 1))
	fStale.setErrs(nil, fmt.Errorf("%w: container ctr-stale replaced by ctr-new", provider.ErrStaleStop))
	assertResErr(t, hStale.run(stopOp(opStaleAttempt+".1", instStale, opStaleEnsure, true, 2)), provider.CodeStaleStop, "StopContainer ErrStaleStop")
	if pend := hStale.a.ops.pendingStopInstanceIDs(); len(pend) != 0 {
		t.Fatalf("STALE_STOP must retire PendingStopOpID, got %v", pend)
	}
	fStale.setState(instStale, docker.StateStopped)
	hStaleR := hStale.reload(fStale)
	assertStopNotConfirmed(t, hStaleR.reconcileOne("after STALE_STOP"), "Reconcile after STALE_STOP")
	for _, item := range hStaleR.a.ops.snapshotReplay(true) {
		if item.res.GetOperationId() == opStaleAttempt+".1" && (item.res.GetOk() || item.res.GetErrorCode() != provider.CodeStaleStop) {
			t.Fatalf("replayed result after Reconcile = %+v, want Ok=false %s", item.res, provider.CodeStaleStop)
		}
	}
	tPrior := newOpTracker()
	for _, step := range []struct {
		op  string
		seq uint64
		res *tunnelv1.OperationResult
	}{
		{"op_prior.1", 10, &tunnelv1.OperationResult{OperationId: "op_prior.1", Ok: false, ErrorCode: "TIMEOUT", Message: "deadline exceeded"}},
		{"op_prior.2", 11, &tunnelv1.OperationResult{OperationId: "op_prior.2", Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "rejected"}},
	} {
		if err := tPrior.begin("ins_prior", "stop", step.op, step.seq); err != nil {
			t.Fatal(err)
		}
		if err := tPrior.record("ins_prior", "stop", step.op, step.seq, step.res); err != nil {
			t.Fatal(err)
		}
	}
	if got := tPrior.instances["ins_prior"].PendingStopOpID; got != "op_prior.1" {
		t.Fatalf("retiring rejected .2 must restore unresolved .1, got PendingStopOpID=%q", got)
	}
	assertResErr(t, tPrior.completedStop("ins_prior", "op_prior.2"), provider.CodeStopNotDispatched, "completedStop(.2)")
	if tag, prom := tPrior.reconcileStopped("ins_prior", docker.StateStopped, "exited", ""); tag != "op_prior.1" || prom == nil || !prom.GetOk() || prom.GetOperationId() != "op_prior.1" {
		t.Fatalf("reconcileStopped must certify preserved .1, got tag=%q promoted=%+v", tag, prom)
	}

	// 21. Systemd deactivating/inactive/unknown/failed terminal confirmation rules.
	sshDir := t.TempDir()
	const instSSH = "ins_ssh_systemd"
	hSSH1 := newNodeHarness(t, newFake(), sshDir)
	mustBegin(t, hSSH1.a.ops, instSSH, "stop", "op_ssh_restart.1", 1)
	fSSH := newFake()
	fSSH.detail = "deactivating"
	fSSH.instances[instSSH] = docker.StateStopped
	hSSH2 := newNodeHarness(t, fSSH, sshDir)
	hSSH2.expectNoConfirmNoAcks("systemd deactivating")
	if hSSH2.a.ops.instances[instSSH].PendingStopOpID != "op_ssh_restart.1" {
		t.Fatalf("systemd deactivating must stay pending: %q", hSSH2.a.ops.instances[instSSH].PendingStopOpID)
	}
	fSSH.setDetail("inactive")
	assertStopConfirmed(t, hSSH2.reconcileOne("systemd inactive"), "", "op_ssh_restart.1", "systemd inactive")
	assertResOK(t, next(t, hSSH2.ch).GetResult(), "op_ssh_restart.1", "systemd inactive replay")
	mustBegin(t, hSSH2.a.ops, instSSH, "stop", "op_ssh_failed.1", 2)
	fSSH.setDetail("unknown")
	assertStopNotConfirmed(t, hSSH2.reconcileOne("unknown detail"), "unknown detail")
	fSSH.setDetail("failed")
	assertStopConfirmed(t, hSSH2.reconcileOne("systemd failed"), "", "op_ssh_failed.1", "systemd failed")
	assertResOK(t, next(t, hSSH2.ch).GetResult(), "op_ssh_failed.1", "systemd failed replay")

	// 22. Reconcile shared deadline budget and tight-budget partial scan retention.
	fBudget := &budgetObservingProvider{fakeProvider: newFake()}
	aBudget := New(fBudget, "test", quiet)
	for _, id := range []string{"ins_budget_1", "ins_budget_2", "ins_budget_3"} {
		mustBegin(t, aBudget.ops, id, "stop", "op_"+id+".1", 1)
	}
	budgetCtx, budgetCancel := context.WithTimeout(ctx, 4*time.Second)
	wantDeadline, _ := budgetCtx.Deadline()
	_ = aBudget.Reconcile(budgetCtx)
	budgetCancel()
	fBudget.mu.Lock()
	if len(fBudget.statusDeadlines) != 3 {
		fBudget.mu.Unlock()
		t.Fatalf("expected 3 missing status checks within 4s budget, got %d", len(fBudget.statusDeadlines))
	}
	for i, dl := range fBudget.statusDeadlines {
		if dl.After(wantDeadline) {
			fBudget.mu.Unlock()
			t.Fatalf("missing inspection #%d deadline %v extended past %v", i, dl, wantDeadline)
		}
	}
	fBudget.mu.Unlock()

	fSlowBudget := &budgetObservingProvider{fakeProvider: newFake(), listDelay: 40 * time.Millisecond, statusDelay: 90 * time.Millisecond}
	aSlowBudget := New(fSlowBudget, "test", quiet)
	for _, id := range []string{"ins_slow_1", "ins_slow_2", "ins_slow_3"} {
		mustBegin(t, aSlowBudget.ops, id, "stop", "op_"+id+".1", 1)
	}
	tightCtx, tightCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	_ = aSlowBudget.Reconcile(tightCtx)
	tightCancel()
	fSlowBudget.mu.Lock()
	inspectedFirstPass := len(fSlowBudget.statusOrder)
	fSlowBudget.listDelay, fSlowBudget.statusDelay = 0, 0
	fSlowBudget.mu.Unlock()
	if inspectedFirstPass >= 3 {
		t.Fatalf("exhausted reconcile budget must stop early, inspected=%d want < 3", inspectedFirstPass)
	}
	if len(aSlowBudget.ops.pendingStopInstanceIDs()) == 0 {
		t.Fatal("uninspected pending stop entries must be retained for next reconcile pass")
	}
	_ = aSlowBudget.Reconcile(ctx)
	if still := aSlowBudget.ops.pendingStopInstanceIDs(); len(still) != 0 {
		t.Fatalf("next reconcile pass must drain all retained pending stops, remaining=%v", still)
	}

	// 23. In-flight Stop is not certified prematurely during concurrent Reconcile.
	inFlightStarted, inFlightRelease := make(chan struct{}), make(chan struct{})
	fInFlight := &blockingStopProvider{
		idAwareFakeProvider: newIDAwareFake(),
		started:             inFlightStarted,
		release:             inFlightRelease,
		errOut:              fmt.Errorf("%w: container replaced during stop", provider.ErrStaleStop),
	}
	hIF := newNodeHarness(t, fInFlight, "")
	const instIF = "ins_inflight_stop_guard"
	opIFEnsure, opIFStop := makeULIDOpAt(nowMS, 0x60), makeULIDOpAt(nowMS+10, 0x61)
	fInFlight.tokens[instIF] = "ctr-if-1"
	hIF.exec(ensureOp(opIFEnsure+".1", instIF, "", 1))
	hIF.drain()
	hIF.a.HandleControl(ctx, stopOp(opIFStop+".1", instIF, opIFEnsure, true, 2))
	<-inFlightStarted
	fInFlight.setState(instIF, docker.StateStopped)
	hIF.a.ReconcileGuard().Lock()
	hIF.expectNoConfirmNoAcks("during in-flight Stop")
	hIF.a.ReconcileGuard().Unlock()
	close(inFlightRelease)
	hIF.a.Wait()
	assertResErr(t, next(t, hIF.ch).GetResult(), provider.CodeStaleStop, "in-flight Stop after ErrStaleStop")
	if got := hIF.a.ops.instances[instIF].LastStoppedOpID; got != "" {
		t.Fatalf("LastStoppedOpID after ErrStaleStop = %q, want empty", got)
	}

	// 24. Replay of rejected Stop .1 (same process & post-restart) stays rejected; fresh .2 succeeds.
	fRR := newIDAwareFake()
	hRR := newNodeHarness(t, fRR, t.TempDir())
	const instRR = "ins_replay_rejected_stop"
	opRREnsure, opRRStop := makeULIDOpAt(nowMS, 0x70), makeULIDOpAt(nowMS+10, 0x71)
	fRR.tokens[instRR] = "ctr-rr-1"
	hRR.exec(ensureOp(opRREnsure+".1", instRR, "", 1))
	fRR.setErrs(errors.New("transient inspect failure"), nil)
	assertResErr(t, hRR.run(stopOp(opRRStop+".1", instRR, opRREnsure, true, 2)), provider.CodeStopNotDispatched, "preflight Status failure Stop")
	fRR.setErrs(nil, nil)
	assertResErr(t, hRR.run(stopOp(opRRStop+".1", instRR, opRREnsure, true, 2)), provider.CodeStopNotDispatched, "same-process replay of rejected .1")
	hRR2 := hRR.reload(fRR)
	assertResErr(t, hRR2.run(stopOp(opRRStop+".1", instRR, opRREnsure, true, 2)), provider.CodeStopNotDispatched, "post-restart replay of rejected .1")
	assertNotStopped(t, fRR.faultyStatusStopFakeProvider, instRR, "replaying rejected .1")
	assertResOK(t, hRR2.run(stopOp(opRRStop+".2", instRR, opRREnsure, true, 3)), "", "fresh attempt .2 after rejected .1")

	// 25. Exited replacement container cannot confirm original Stop TIMEOUT.
	fRepl := newIDAwareFake()
	hRepl := newNodeHarness(t, fRepl, "")
	const instRepl = "ins_replacement_cannot_confirm"
	opReplEnsure, opReplStop := makeULIDOpAt(nowMS, 0x80), makeULIDOpAt(nowMS+10, 0x81)
	fRepl.tokens[instRepl] = "ctr-old"
	hRepl.exec(ensureOp(opReplEnsure+".1", instRepl, "", 1))
	fRepl.setErrs(nil, context.DeadlineExceeded)
	fRepl.setOnStop(func() {
		fRepl.setState(instRepl, docker.StateStopped)
		fRepl.setToken(instRepl, "ctr-new")
	})
	assertResErr(t, hRepl.run(stopOp(opReplStop+".1", instRepl, opReplEnsure, true, 2)), "TIMEOUT", "Stop TIMEOUT with exited replacement")
	if stMsg := next(t, hRepl.ch).GetStatus(); stMsg == nil {
		t.Fatal("expected Status message after reportOperation")
	} else {
		assertStopNotConfirmed(t, stMsg, "reportOperation on exited replacement ctr-new")
	}
	if lr := hRepl.a.ops.instances[instRepl].LastResult; lr == nil || lr.Ok {
		t.Fatalf("LastResult must remain TIMEOUT on replacement ctr-new: %+v", lr)
	}
	assertStopNotConfirmed(t, hRepl.reconcileOne("exited replacement ctr-new"), "Reconcile with exited replacement ctr-new")

	// 26. Post-Provider record() failure on STALE_STOP latches corrupted=true without leaking or overwriting WAL.
	postFailDir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(postFailDir, 0o700) }) //nolint:gosec // 恢复测试临时目录权限
	fPostFail := newIDAwareFake()
	hPostFail := newNodeHarness(t, fPostFail, postFailDir)
	const instPF = "ins_post_record_fail"
	opPFEnsure, opPFStop := makeULIDOpAt(nowMS, 0x90), makeULIDOpAt(nowMS+10, 0x91)
	fPostFail.tokens[instPF] = "ctr-pf-old"
	hPostFail.exec(ensureOp(opPFEnsure+".1", instPF, "", 1))
	fPostFail.setErrs(nil, fmt.Errorf("%w: replaced by ctr-pf-new", provider.ErrStaleStop))
	fPostFail.setOnStop(func() {
		fPostFail.setToken(instPF, "ctr-pf-new")
		fPostFail.setState(instPF, docker.StateStopped)
		_ = os.Chmod(postFailDir, 0o500) //nolint:gosec // 测试注入只读目录令 record() 落盘失败
	})
	assertResErr(t, hPostFail.run(stopOp(opPFStop+".1", instPF, opPFEnsure, true, 2)), "STATE_PERSIST_ERROR", "post-Provider record() fail on STALE_STOP")
	if !hPostFail.a.ops.corrupted {
		t.Fatal("post-Provider record() failure on definitive stop rejection must latch corrupted=true")
	}
	if leak := hPostFail.a.ops.snapshotReplay(true); len(leak) != 0 {
		t.Fatalf("corrupted tracker leaked unpersisted STALE_STOP via snapshotReplay: %+v", leak)
	}
	if leak := hPostFail.a.ops.completedStop(instPF, opPFStop+".1"); leak != nil {
		t.Fatalf("corrupted tracker leaked unpersisted STALE_STOP via completedStop: %+v", leak)
	}
	_ = os.Chmod(postFailDir, 0o700) //nolint:gosec // 恢复测试临时目录权限
	walBeforeMark, err := os.ReadFile(filepath.Join(postFailDir, opStateFileName))
	if err != nil {
		t.Fatal(err)
	}
	hPostFail.a.ops.markDelivered(instPF, &tunnelv1.OperationResult{OperationId: opPFStop + ".1", Ok: false, ErrorCode: provider.CodeStaleStop})
	walAfterMark, err := os.ReadFile(filepath.Join(postFailDir, opStateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(walAfterMark) != string(walBeforeMark) {
		t.Fatal("markDelivered must NOT overwrite WAL on disk while corrupted=true")
	}
	hPostFail.reload(fPostFail).expectNoConfirmNoAcks("post-record fail restart")

	// 27. Legacy d5f8b65e WAL normalizes stale PendingStopOpID on load.
	legacyDir := t.TempDir()
	const legacyWAL = `{
  "instances": {
    "ins_legacy_stale": {
      "max_attempt_by_op": {"op_legacy_stale": 1},
      "op_order": ["op_legacy_stale"],
      "max_fence_seq": 2,
      "last_op_base": "op_legacy_stale",
      "pending_stop_op_id": "op_legacy_stale.1",
      "pending_result": {"operation_id": "op_legacy_stale.1", "ok": false, "error_code": "STALE_STOP", "message": "replaced"},
      "last_result": {"operation_id": "op_legacy_stale.1", "ok": false, "error_code": "STALE_STOP", "message": "replaced"}
    }
  },
  "order": ["ins_legacy_stale"]
}`
	mustWriteFile(t, filepath.Join(legacyDir, opStateFileName), []byte(legacyWAL))
	hLegacy := newNodeHarness(t, newFake(), legacyDir)
	if hLegacy.a.ops.corrupted || hLegacy.a.ops.instances["ins_legacy_stale"].PendingStopOpID != "" {
		t.Fatalf("loading d5f8b65e WAL failed to normalize: corrupted=%v pending=%q", hLegacy.a.ops.corrupted, hLegacy.a.ops.instances["ins_legacy_stale"].PendingStopOpID)
	}
	if rep := hLegacy.a.Reconcile(ctx); rep == nil || len(rep.GetInstances()) != 0 {
		t.Fatalf("Reconcile(missing) on normalized d5f8b65e WAL = %+v, want 0", rep)
	}
	assertResErr(t, next(t, hLegacy.ch).GetResult(), provider.CodeStaleStop, "normalized d5f8b65e WAL replay")

	// 28. Round-robin cursor prevents starvation across reconcile passes.
	fStarve := &starvationFakeProvider{
		fakeProvider: newFake(),
		hangIDs:      map[string]bool{"ins_rr_1": true, "ins_rr_2": true, "ins_rr_3": true},
		hangDur:      40 * time.Millisecond,
		counts:       map[string]int{},
	}
	hStarve := newNodeHarness(t, fStarve, "")
	hStarve.a.reconcileBudget = 115 * time.Millisecond
	for _, id := range []string{"ins_rr_1", "ins_rr_2", "ins_rr_3", "ins_rr_4"} {
		mustBegin(t, hStarve.a.ops, id, "stop", "op_"+id+".1", 1)
	}
	_ = hStarve.a.Reconcile(ctx)
	fStarve.mu.Lock()
	c1, c2, c3, c4Before := fStarve.counts["ins_rr_1"], fStarve.counts["ins_rr_2"], fStarve.counts["ins_rr_3"], fStarve.counts["ins_rr_4"]
	fStarve.mu.Unlock()
	if c1 == 0 || c2 == 0 || c3 == 0 || c4Before != 0 {
		t.Fatalf("pass 1 expected first 3 inspected and 4th deferred: counts=(%d,%d,%d,%d)", c1, c2, c3, c4Before)
	}
	stRR2 := hStarve.reconcileOne("pass 2 round-robin")
	fStarve.mu.Lock()
	c4After := fStarve.counts["ins_rr_4"]
	fStarve.mu.Unlock()
	if c4After != 1 || stRR2.GetInstanceId() != "ins_rr_4" {
		t.Fatalf("pass 2 must inspect and confirm ins_rr_4: count=%d st=%+v", c4After, stRR2)
	}
	if hStarve.a.ops.instances["ins_rr_4"].PendingStopOpID != "" {
		t.Fatalf("ins_rr_4 PendingStopOpID not cleared: %q", hStarve.a.ops.instances["ins_rr_4"].PendingStopOpID)
	}
	assertResOK(t, next(t, hStarve.ch).GetResult(), "op_ins_rr_4.1", "pass 2 ReplayResults")

	// 29. Unpersisted preflight rejection + protected Stop while corrupted=true.
	unpDir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(unpDir, 0o700) }) //nolint:gosec // 恢复测试临时目录权限
	fUnp := newIDAwareFake()
	hUnp := newNodeHarness(t, fUnp, unpDir)
	const instUnp = "ins_unpersisted_rej"
	opUnpEnsure, opUnpStop := makeULIDOpAt(nowMS, 0xA0), makeULIDOpAt(nowMS+10, 0xA1)
	fUnp.tokens[instUnp] = "ctr-unp"
	hUnp.exec(ensureOp(opUnpEnsure+".1", instUnp, "", 1))
	fUnp.setErrs(errors.New("transient inspect failure"), nil)
	if err := os.Chmod(unpDir, 0o500); err != nil { //nolint:gosec // 测试注入只读目录
		t.Fatal(err)
	}
	assertResErr(t, hUnp.run(stopOp(opUnpStop+".1", instUnp, opUnpEnsure, true, 2)), "STATE_PERSIST_ERROR", "preflight fail + WAL write fail")
	assertResErr(t, hUnp.run(stopOp(opUnpStop+".1", instUnp, opUnpEnsure, true, 2)), "STATE_PERSIST_ERROR", "same-process replay after failed persist")
	_ = os.Chmod(unpDir, 0o700) //nolint:gosec // 恢复测试临时目录权限
	assertResErr(t, hTxRO.run(stopOp(makeULIDOpAt(nowMS+20, 0xA2)+".1", instTxFail, opTxEnsure, true, 4)), "STATE_PERSIST_ERROR", "protected Stop while corrupted=true")

	// 30. Protected Stop against deleted tombstone & disconnected pre-dispatch rejection replay.
	fTombStop := newIDAwareFake()
	hTombStop := newNodeHarness(t, fTombStop, "")
	const instTS = "ins_tomb_stop"
	hTombStop.a.ops.deletedTombstones[instTS] = deletedTombstone{MaxFenceSeq: 100, LastOpBase: makeULIDOpAt(nowMS, 0xB0), LastAttempt: 1}
	hTombStop.a.ops.tombstoneOrder = []string{instTS}
	fTombStop.setErrs(errors.New("status unavailable"), nil)
	assertResErr(t, hTombStop.run(stopOp(makeULIDOpAt(nowMS+1, 0xB1)+".1", instTS, makeULIDOpAt(nowMS, 0xB0), true, 100)), provider.CodeStaleStop, "protected Stop against deleted tombstone")
	if _, resurrected := hTombStop.a.ops.instances[instTS]; resurrected {
		t.Fatal("deleted tombstone must NOT be resurrected into active instances")
	}
	if _, stillTomb := hTombStop.a.ops.deletedTombstones[instTS]; !stillTomb {
		t.Fatal("deleted tombstone must remain intact")
	}

	fDisc := newIDAwareFake()
	hDisc := newNodeHarness(t, fDisc, "")
	hDisc.disconnect()
	const instDisc = "ins_disc_rej"
	opDiscEnsure, opDiscStop := makeULIDOpAt(nowMS, 0xB2), makeULIDOpAt(nowMS+10, 0xB3)
	fDisc.tokens[instDisc] = "ctr-disc"
	hDisc.exec(ensureOp(opDiscEnsure+".1", instDisc, "", 1))
	fDisc.setErrs(errors.New("inspect transient error"), nil)
	hDisc.exec(stopOp(opDiscStop+".1", instDisc, opDiscEnsure, true, 2))
	hDisc.reconnect()
	hDisc.a.ReplayResults(ctx, false)
	if replayed := next(t, hDisc.ch).GetResult(); replayed == nil || replayed.GetOk() || replayed.GetOperationId() != opDiscStop+".1" || replayed.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("replayed disconnected pre-dispatch rejection = %+v, want %s for %s.1", replayed, provider.CodeStopNotDispatched, opDiscStop)
	}

	// 31. N-1 empty expectedRunOpID after container replacement & unprotected newer-run Stop.
	fLegacyStop := newIDAwareFake()
	hLegacyStop := newNodeHarness(t, fLegacyStop, "")
	const instLS = "ins_empty_expected_reconcile"
	opLSA, opLSB := makeULIDOpAt(nowMS, 0xC0), makeULIDOpAt(nowMS+10, 0xC1)
	fLegacyStop.tokens[instLS] = "ctr-A"
	hLegacyStop.exec(ensureOp(opLSA+".1", instLS, "", 1))
	fLegacyStop.setToken(instLS, "ctr-B")
	assertResOK(t, hLegacyStop.run(stopOp(opLSB+".1", instLS, "", false, 2)), "", "N-1 Stop empty expectedRunOpID")
	if cid := fLegacyStop.lastStoppedCID(); cid != "" {
		t.Fatalf("N-1 Stop after ctr-A->ctr-B called StopContainer with stale %q", cid)
	}

	fUnpB := newIDAwareFake()
	hUnpB := newNodeHarness(t, fUnpB, "")
	const instUB = "ins_unprot_newer_run"
	opUBA, opUBB, opUBStop := makeULIDOpAt(nowMS, 0xC2), makeULIDOpAt(nowMS+10, 0xC3), makeULIDOpAt(nowMS+20, 0xC4)
	fUnpB.tokens[instUB] = "ctr-old-A"
	hUnpB.exec(ensureOp(opUBA+".1", instUB, "", 1))
	fUnpB.setToken(instUB, "ctr-new-B")
	fUnpB.setErrs(errors.New("transient inspect failure"), context.DeadlineExceeded)
	hUnpB.exec(stopOp(opUBStop+".1", instUB, opUBB, false, 2))
	fUnpB.setErrs(nil, context.DeadlineExceeded)
	fUnpB.setState(instUB, docker.StateStopped)
	assertStopConfirmed(t, hUnpB.reconcileOne("unprotected newer-run Stop"), "", opUBStop+".1", "unprotected Stop for run B")

	// 32. Stage-3 commitTx failure rollback & corrupted tracker dirty-memory isolation.
	fStg3 := newIDAwareFake()
	hStg3 := newNodeHarness(t, fStg3, t.TempDir())
	const instStg3 = "ins_tx_stage3"
	opStg3Ensure, opStg3Stop := makeULIDOpAt(nowMS, 0xD0), makeULIDOpAt(nowMS+10, 0xD1)
	fStg3.tokens[instStg3] = "ctr-stg3"
	hStg3.exec(ensureOp(opStg3Ensure+".1", instStg3, "", 1))
	stg3Syncs := 0
	hStg3.a.ops.syncDirFn = func(string) error {
		stg3Syncs++
		if stg3Syncs >= 3 {
			return errors.New("injected restore syncDir EIO")
		}
		return nil
	}
	hStg3.a.ops.commitTxFn = func(txPath string) error {
		fh, err := os.OpenFile(txPath, os.O_WRONLY, 0o600) //nolint:gosec // 测试目录
		if err != nil {
			return err
		}
		_, _ = fh.WriteAt([]byte{'1'}, 0)
		_, _ = fh.WriteAt([]byte{'0'}, 0)
		_ = fh.Close()
		return errors.New("injected stage-3 f.Sync EIO")
	}
	assertResErr(t, hStg3.run(stopOp(opStg3Stop+".1", instStg3, opStg3Ensure, true, 2)), "STATE_PERSIST_ERROR", "stage-3 commit failure")
	if !hStg3.a.ops.isCorrupted() {
		t.Fatal("stage-3 failure with un-synced restore must latch corrupted=true")
	}
	hStg3R := hStg3.reload(fStg3)
	if hStg3R.a.ops.isCorrupted() {
		t.Fatalf("restarted node after stage-3 rollback failed to recover: err=%v", hStg3R.a.ops.corruptErr)
	}
	if pend := hStg3R.a.ops.pendingStopInstanceIDs(); len(pend) != 0 {
		t.Fatalf("restarted node resurrected uncommitted PendingStopOpID: %v", pend)
	}
	if prev, stale, _, _ := hStg3.a.ops.checkStop(instStg3, opStg3Stop+".1", opStg3Ensure, 2); prev != nil || stale {
		t.Fatalf("corrupted tracker checkStop leaked dirty memory: prev=%v stale=%v", prev, stale)
	}
	if stale, _ := hStg3.a.ops.checkEnsure(instStg3, makeULIDOpAt(nowMS-5, 0xCF)+".1", 1); stale {
		t.Fatal("corrupted tracker checkEnsure must not reject using dirty memory")
	}
	if stale, _ := hStg3.a.ops.checkDelete(instStg3, makeULIDOpAt(nowMS-5, 0xCE)+".1", 1); stale {
		t.Fatal("corrupted tracker checkDelete must not reject using dirty memory")
	}
	if hStg3.a.ops.hasRuntimeToken(instStg3) || hStg3.a.ops.runtimeTokenFor(instStg3, opStg3Ensure) != "" {
		t.Fatal("corrupted tracker must not expose dirty runtime token")
	}

	// 33. STALE_STOP never clobbers undelivered Ensure PendingResult or delivered LastResult.
	hSC := newNodeHarness(t, newFake(), "")
	hSC.disconnect()
	const instSC = "ins_stale_no_clobber"
	opSC1, opSC2, opSC3 := makeULIDOpAt(nowMS, 0xD2), makeULIDOpAt(nowMS+5, 0xD3), makeULIDOpAt(nowMS+10, 0xD4)
	hSC.exec(ensureOp(opSC2+".1", instSC, "", 20))
	hSC.exec(stopOp(opSC3+".1", instSC, opSC1, true, 21))
	if got := hSC.a.ops.snapshotReplay(false); len(got) != 1 || got[0].res.GetOperationId() != opSC2+".1" || !got[0].res.GetOk() {
		t.Fatalf("STALE_STOP clobbered undelivered Ensure PendingResult: %+v", got)
	}
	hSC.a.ops.markDelivered(instSC, &tunnelv1.OperationResult{OperationId: opSC2 + ".1", Ok: true})
	hSC.exec(stopOp(opSC1+".1", instSC, opSC1, true, 5))
	if got := hSC.a.ops.snapshotReplay(true); len(got) != 1 || got[0].res.GetOperationId() != opSC2+".1" || !got[0].res.GetOk() {
		t.Fatalf("old STALE_STOP clobbered delivered LastResult: %+v", got)
	}

	// 34. Pre-dispatch rejection with post-rename syncDir failure does not leak across restart.
	fPreTx := newIDAwareFake()
	hPreTx := newNodeHarness(t, fPreTx, t.TempDir())
	const instPT = "ins_pre_tx_rollback"
	opPTEns, opPTStop := makeULIDOpAt(nowMS, 0xD5), makeULIDOpAt(nowMS+10, 0xD6)
	fPreTx.tokens[instPT] = "ctr-pt"
	hPreTx.exec(ensureOp(opPTEns+".1", instPT, "", 1))
	fPreTx.setErrs(errors.New("preflight inspect failed"), nil)
	preSyncs := 0
	hPreTx.a.ops.syncDirFn = func(string) error {
		preSyncs++
		if preSyncs == 2 {
			return errors.New("injected post-rename syncDir error")
		}
		return nil
	}
	assertResErr(t, hPreTx.run(stopOp(opPTStop+".1", instPT, opPTEns, true, 2)), "STATE_PERSIST_ERROR", "pre-dispatch rejection post-rename syncDir fail")
	if prev := hPreTx.reload(fPreTx).a.ops.completedStop(instPT, opPTStop+".1"); prev != nil {
		t.Fatalf("restarted node leaked rolled-back pre-dispatch rejection: %+v", prev)
	}

	// 35. Same-stop retry .2 preserves LastStoppedToken; older STALE_STOP fence does not clobber newer LastResult.
	fRS := newIDAwareFake()
	hRS := newNodeHarness(t, fRS, "")
	const instRS = "ins_same_stop_retry"
	opRSEns, opRSStop := makeULIDOpAt(nowMS, 0xE0), makeULIDOpAt(nowMS+10, 0xE1)
	fRS.tokens[instRS] = "ctr-rs-1"
	hRS.exec(ensureOp(opRSEns+".1", instRS, "", 1))
	assertResOK(t, hRS.run(stopOp(opRSStop+".1", instRS, opRSEns, false, 2)), "", "first stop op.1")
	assertResOK(t, hRS.run(stopOp(opRSStop+".2", instRS, opRSEns, false, 3)), opRSStop+".2", "retried same stop op.2")
	if got := hRS.a.ops.instances[instRS].LastStoppedToken; got != "ctr-rs-1" {
		t.Fatalf("retried same stop LastStoppedToken = %q, want ctr-rs-1", got)
	}

	fFR := newIDAwareFake()
	hFR := newNodeHarness(t, fFR, "")
	hFR.disconnect()
	const instFR = "ins_result_fence"
	opFRA, opFRB, opFRS1, opFRS2 := makeULIDOpAt(nowMS, 0xE2), makeULIDOpAt(nowMS+5, 0xE3), makeULIDOpAt(nowMS+10, 0xE4), makeULIDOpAt(nowMS+50, 0xE5)
	fFR.tokens[instFR] = "ctr-fr"
	hFR.exec(ensureOp(opFRB+".1", instFR, "", 20))
	hFR.a.ops.markDelivered(instFR, &tunnelv1.OperationResult{OperationId: opFRB + ".1", Ok: true})
	fFR.setErrs(errors.New("inspect transient error"), nil)
	hFR.exec(stopOp(opFRS2+".1", instFR, opFRB, true, 25))
	hFR.a.ops.markDelivered(instFR, &tunnelv1.OperationResult{OperationId: opFRS2 + ".1", Ok: false, ErrorCode: provider.CodeStopNotDispatched})
	fFR.setErrs(nil, nil)
	hFR.exec(stopOp(opFRS1+".1", instFR, opFRA, true, 22))
	if got := hFR.a.ops.snapshotReplay(true); len(got) != 1 || got[0].res.GetOperationId() != opFRS2+".1" {
		t.Fatalf("older STALE_STOP (fence=22) clobbered newer LastResult (fence=25): %+v", got)
	}

	// 36. Top-level null .tx latches corrupted=true without deleting main WAL.
	nullTxDir := t.TempDir()
	aNullTx := New(newFake(), "test", quiet)
	aNullTx.SetStateDir(nullTxDir)
	mustBegin(t, aNullTx.ops, "ins_keep_wal", "ensure", makeULIDOpAt(nowMS, 0xE6)+".1", 7)
	mustWriteFile(t, filepath.Join(nullTxDir, opStateFileName+".tx"), []byte("null"))
	aNullTxReload := New(newFake(), "test", quiet)
	aNullTxReload.SetStateDir(nullTxDir)
	if !aNullTxReload.ops.isCorrupted() {
		t.Fatal("top-level null in .tx must latch corrupted=true")
	}
	if _, err := os.Stat(filepath.Join(nullTxDir, opStateFileName)); err != nil {
		t.Fatalf("intact main WAL was deleted on null .tx: %v", err)
	}

	// 37. R4: same-stop retry validation, transient Status non-caching, persist rollback, multi-phase & markDelivered guards.
	fR4 := newIDAwareFake()
	hR4 := newNodeHarness(t, fR4, t.TempDir())
	const instR4 = "ins_r4_same_stop"
	opR4Ens, opR4Stop := makeULIDOpAt(nowMS, 0xF0), makeULIDOpAt(nowMS+10, 0xF1)
	fR4.tokens[instR4] = "ctr-r4"
	hR4.exec(ensureOp(opR4Ens+".1", instR4, "", 10))
	hR4.exec(stopOp(opR4Stop+".1", instR4, opR4Ens, true, 20))
	assertResErr(t, hR4.run(stopOp(opR4Stop+".2", instR4, "", true, 21)), provider.CodeStopNotDispatched, "protected same-stop retry empty ExpectedRunOpId")
	fR4.setErrs(errors.New("temporary docker socket hiccup"), nil)
	if r := hR4.run(stopOp(opR4Stop+".3", instR4, opR4Ens, true, 22)); r == nil || r.GetOk() || r.GetErrorCode() == provider.CodeStaleStop || r.GetErrorCode() == provider.CodeStopNotDispatched {
		t.Fatalf("same-stop retry transient Status error = %+v, want retryable non-definitive error", r)
	}
	if cached := hR4.a.ops.completedStop(instR4, opR4Stop+".3"); cached != nil {
		t.Fatalf("transient Status error on same-stop retry must NOT be cached: %+v", cached)
	}
	fR4.setErrs(nil, nil)
	r4SyncCalls := 0
	hR4.a.ops.syncDirFn = func(string) error {
		r4SyncCalls++
		if r4SyncCalls == 1 {
			return errors.New("transient stage-1 syncDir error")
		}
		return nil
	}
	resR4Persist := hR4.run(stopOp(opR4Stop+".4", instR4, opR4Ens, true, 23))
	hR4.a.ops.syncDirFn = nil
	assertResErr(t, resR4Persist, "STATE_PERSIST_ERROR", "same-stop retry failed persist")
	if hR4.a.ops.instances[instR4].LastStoppedOpID != opR4Stop+".1" || hR4.a.ops.completedStop(instR4, opR4Stop+".4") != nil {
		t.Fatalf("failed recordCompletedSameStop leaked state: lastStopped=%q completed=%v",
			hR4.a.ops.instances[instR4].LastStoppedOpID, hR4.a.ops.completedStop(instR4, opR4Stop+".4"))
	}
	const instM = "ins_r4_multiphase"
	opM := makeULIDOpAt(nowMS+20, 0xF2)
	fR4.setToken(instM, "ctr-m")
	hR4.exec(ensureOp(opM+".1", instM, "", 30))
	hR4.disconnect()
	fR4.setErrs(errors.New("preflight inspect failed"), nil)
	hR4.exec(stopOp(opM+".2", instM, opM, true, 31))
	if pr := hR4.a.ops.instances[instM].PendingResult; pr == nil || pr.OperationID != opM+".2" || pr.ErrorCode != provider.CodeStopNotDispatched {
		t.Fatalf("multi-phase same-op Stop opM.2 rejection dropped from PendingResult: %+v", pr)
	}
	const instMD = "ins_r4_mark_delivered"
	opMD := makeULIDOpAt(nowMS+30, 0xF3)
	mustBegin(t, hR4.a.ops, instMD, "stop", opMD+".1", 40)
	if _, prom := hR4.a.ops.reconcileStopped(instMD, docker.StateMissing, "", ""); prom == nil || !prom.GetOk() {
		t.Fatalf("reconcileStopped failed to promote missing stop: %+v", prom)
	}
	if gotFence := hR4.a.ops.instances[instMD].PendingResult.FenceSeq; gotFence != 40 {
		t.Fatalf("N5: reconcileStopped dropped FenceSeq: got %d, want 40", gotFence)
	}
	hR4.a.ops.markDelivered(instMD, &tunnelv1.OperationResult{OperationId: opMD + ".1", Ok: false, ErrorCode: "TIMEOUT"})
	if pr := hR4.a.ops.instances[instMD].PendingResult; pr == nil || !pr.Ok {
		t.Fatalf("N6: stale TIMEOUT markDelivered wiped promoted Ok=true PendingResult: %+v", pr)
	}
	hR4.a.ops.markDelivered(instMD, &tunnelv1.OperationResult{OperationId: opMD + ".1", Ok: true})
	if pr := hR4.a.ops.instances[instMD].PendingResult; pr != nil {
		t.Fatalf("matching Ok=true markDelivered should clear PendingResult, got %+v", pr)
	}

	// 38. R5: replaced-container same-stop retry, checkStop-before-Status, and CompletedStops pinning.
	fR5 := newIDAwareFake()
	hR5 := newNodeHarness(t, fR5, "")
	const instR5 = "ins_r5_replaced"
	opR5Ens, opR5Stop := makeULIDOpAt(nowMS, 0xF4), makeULIDOpAt(nowMS+10, 0xF5)
	fR5.tokens[instR5] = "ctr-r5-1"
	hR5.exec(ensureOp(opR5Ens+".1", instR5, "", 10))
	hR5.exec(stopOp(opR5Stop+".1", instR5, "", false, 20))
	fR5.setState(instR5, docker.StateRunning)
	fR5.setToken(instR5, "ctr-r5-2")
	stopsBeforeR5 := fR5.getStopCalls()
	assertResErr(t, hR5.run(stopOp(opR5Stop+".2", instR5, "", false, 21)), provider.CodeStaleStop, "R5-1 replaced-container same-stop retry")
	if fR5.getStopCalls() != stopsBeforeR5 || fR5.stateOf(instR5) != docker.StateRunning {
		t.Fatalf("R5-1: replaced container was stopped: stopCalls=%d->%d state=%q", stopsBeforeR5, fR5.getStopCalls(), fR5.stateOf(instR5))
	}
	const instR5B = "ins_r5_checkstop_first"
	opR5BE1, opR5BE2, opR5BS := makeULIDOpAt(nowMS, 0xF6), makeULIDOpAt(nowMS+5, 0xF7), makeULIDOpAt(nowMS+10, 0xF8)
	fR5.setToken(instR5B, "ctr-r5b-2")
	hR5.disconnect()
	hR5.exec(ensureOp(opR5BE2+".1", instR5B, "", 30))
	fR5.setErrs(errors.New("transient inspect failure"), nil)
	hR5.exec(stopOp(opR5BS+".1", instR5B, opR5BE1, true, 31))
	if pr := hR5.a.ops.instances[instR5B].PendingResult; pr == nil || pr.OperationID != opR5BE2+".1" || !pr.Ok {
		t.Fatalf("R5-2: stale protected Stop during Status error clobbered PendingResult: %+v", pr)
	}
	assertResErr(t, hR5.a.ops.completedStop(instR5B, opR5BS+".1"), provider.CodeStaleStop, "R5-2 WAL-stale protected Stop")
	recR5 := hR5.a.ops.instances[instR5]
	for i := range maxStopsPerInstance + 2 {
		opFill := fmt.Sprintf("op_fill_%03d.1", i)
		putCompletedStopLocked(recR5, opFill, storedResult{OperationID: opFill, Ok: false, ErrorCode: provider.CodeStaleStop})
	}
	if sr, ok := recR5.CompletedStops[opR5Stop+".1"]; !ok || !sr.Ok {
		t.Fatalf("R5-4: putCompletedStopLocked evicted active LastStoppedOpID %s.1", opR5Stop)
	}

	// 39. R6-R11 regression suite sharing fR6/hR6.
	fR6 := newIDAwareFake()
	hR6 := newNodeHarness(t, fR6, t.TempDir())

	// R6-2: replaced-container op.2 STALE_STOP replaces PendingResult while op.1 stays pinned.
	const instR6A = "ins_r6_same_op_retry"
	opR6AE, opR6AS := makeULIDOpAt(nowMS, 0xA1), makeULIDOpAt(nowMS+5, 0xA2)
	fR6.setToken(instR6A, "ctr-r6a-1")
	hR6.exec(ensureOp(opR6AE+".1", instR6A, "", 10))
	hR6.disconnect()
	hR6.exec(stopOp(opR6AS+".1", instR6A, opR6AE, true, 11))
	fR6.setState(instR6A, docker.StateRunning)
	fR6.setToken(instR6A, "ctr-r6a-2")
	hR6.exec(stopOp(opR6AS+".2", instR6A, opR6AE, true, 12))
	if pr := hR6.a.ops.instances[instR6A].PendingResult; pr == nil || pr.OperationID != opR6AS+".2" || pr.Ok || pr.ErrorCode != provider.CodeStaleStop {
		t.Fatalf("R6-2: replaced-container op.2 STALE_STOP did not replace PendingResult: %+v", pr)
	}
	if sr, ok := hR6.a.ops.instances[instR6A].CompletedStops[opR6AS+".1"]; !ok || !sr.Ok {
		t.Fatalf("R6-2: op.1 must remain pinned in CompletedStops: ok=%v sr=%+v", ok, sr)
	}

	// R6-3: retry Stop S1.2 after N-1 same-CID Ensure B with transient stop error on .1.
	const instR6B = "ins_r6_same_cid_n1"
	opR6BEA, opR6BEB, opR6BS1 := makeULIDOpAt(nowMS, 0xB1), makeULIDOpAt(nowMS+5, 0xB2), makeULIDOpAt(nowMS+10, 0xB3)
	fR6.setToken(instR6B, "ctr-r6b-same")
	hR6.reconnect()
	hR6.exec(ensureOp(opR6BEA+".1", instR6B, "", 10))
	fR6.setErrs(nil, errors.New("transient stop failure"))
	hR6.exec(stopOp(opR6BS1+".1", instR6B, opR6BEB, false, 11))
	fR6.setErrs(nil, nil)
	assertResOK(t, hR6.run(stopOp(opR6BS1+".2", instR6B, opR6BEB, false, 12)), opR6BS1+".2", "R6-3 retry Stop S1.2")

	// R6-4: user Stop for clock-skewed N-1 replaced container.
	const instR6C = "ins_r6_skewed_n1"
	opR6CEA, opR6CEB, opR6CS := makeULIDOpAt(nowMS+20, 0xC1), makeULIDOpAt(nowMS+15, 0xC2), makeULIDOpAt(nowMS+25, 0xC3)
	fR6.setToken(instR6C, "ctr-r6c-1")
	hR6.exec(ensureOp(opR6CEA+".1", instR6C, "", 10))
	fR6.setToken(instR6C, "ctr-r6c-2")
	assertResOK(t, hR6.run(stopOp(opR6CS+".1", instR6C, opR6CEB, false, 11)), opR6CS+".1", "R6-4 clock-skewed N-1 Stop")

	// R6-1: Reconcile must not leak OperationResult ahead of ReconcileReport before reconcileMu.Unlock().
	listStarted, listRelease := make(chan struct{}), make(chan struct{})
	hOrdR6 := newNodeHarness(t, &blockingListProvider{fakeProvider: newFake(), started: listStarted, release: listRelease}, t.TempDir())
	recDone := make(chan *tunnelv1.ReconcileReport, 1)
	var preUnlockSent int
	go func() {
		hOrdR6.a.ReconcileGuard().Lock()
		rep := hOrdR6.a.Reconcile(ctx)
		preUnlockSent = len(hOrdR6.ch)
		hOrdR6.a.ReconcileGuard().Unlock()
		recDone <- rep
	}()
	<-listStarted
	opOrdEnsure := makeULIDOpAt(nowMS+30, 0xD1) + ".1"
	hOrdR6.a.HandleControl(ctx, ensureOp(opOrdEnsure, "ins_r6_order", "", 1))
	waitFor(t, func() bool {
		hOrdR6.a.ops.mu.Lock()
		defer hOrdR6.a.ops.mu.Unlock()
		rec := hOrdR6.a.ops.instances["ins_r6_order"]
		return rec != nil && rec.PendingResult != nil && rec.PendingResult.OperationID == opOrdEnsure
	})
	close(listRelease)
	if rep := <-recDone; rep == nil {
		t.Fatal("R6-1: Reconcile returned nil report")
	}
	if preUnlockSent != 0 {
		t.Fatalf("R6-1: Reconcile leaked %d result(s) before reconcileMu.Unlock()", preUnlockSent)
	}
	hOrdR6.a.Wait()
	seenOpOrd := 0
	for len(hOrdR6.ch) > 0 {
		if r := (<-hOrdR6.ch).GetResult(); r != nil && r.GetOperationId() == opOrdEnsure {
			seenOpOrd++
		}
	}
	if seenOpOrd != 1 {
		t.Fatalf("R6-1: expected opOrdEnsure delivered once, got %d", seenOpOrd)
	}

	// R7-P1-1: unconfirmed pending-stop TIMEOUT with Status failure not leaked by snapshotReplay/OnConnected; Reconcile promotes Ok.
	const instR7A = "ins_r7_pending_stop_no_poison"
	opR7AE, opR7AS := makeULIDOpAt(nowMS+40, 0xE1), makeULIDOpAt(nowMS+45, 0xE2)
	fR6.setToken(instR7A, "ctr-r7a-1")
	hR6.reconnect()
	hR6.exec(ensureOp(opR7AE+".1", instR7A, "", 10))
	hR6.disconnect()
	fR6.setErrs(nil, context.DeadlineExceeded)
	fR6.setOnStop(func() { fR6.setStatusErr(errors.New("transient inspect failure")) })
	hR6.exec(stopOp(opR7AS+".1", instR7A, opR7AE, true, 11))
	fR6.setOnStop(nil)
	for _, item := range hR6.a.ops.snapshotReplay(true) {
		if item.instanceID == instR7A {
			t.Fatalf("R7-P1-1: snapshotReplay(true) leaked unconfirmed pending-stop error: %+v", item.res)
		}
	}
	fR6.setErrs(nil, nil)
	fR6.setState(instR7A, docker.StateStopped)
	hR6.drain()
	hR6.reconnect()
	hR6.a.OnConnected()
	hR6.a.Wait()
	assertNoFailedOp(t, hR6.ch, opR7AS+".1", "R7-P1-1 OnConnected")
	if rep := hR6.a.Reconcile(ctx); rep == nil {
		t.Fatal("R7-P1-1: Reconcile returned nil")
	}
	if !channelHasOK(hR6.ch, opR7AS+".1") {
		t.Fatal("R7-P1-1: Reconcile did not promote and replay Ok=true for stopped container")
	}

	// R7-P1-2: user Stop for clock-skewed N-1 Ensure after prior Stop.
	const instR7B = "ins_r7_post_stop_skew_n1"
	opR7BEA, opR7BS1, opR7BEB, opR7BS2 := makeULIDOpAt(nowMS+60, 0xE3), makeULIDOpAt(nowMS+62, 0xE4), makeULIDOpAt(nowMS+55, 0xE5), makeULIDOpAt(nowMS+65, 0xE6)
	fR6.setToken(instR7B, "ctr-r7b-1")
	hR6.exec(ensureOp(opR7BEA+".1", instR7B, "", 10))
	hR6.exec(stopOp(opR7BS1+".1", instR7B, opR7BEA, false, 11))
	fR6.setState(instR7B, docker.StateRunning)
	fR6.setToken(instR7B, "ctr-r7b-2")
	assertResOK(t, hR6.run(stopOp(opR7BS2+".1", instR7B, opR7BEB, false, 12)), opR7BS2+".1", "R7-P1-2 skewed N-1 Stop after prior Stop")

	// R7-P2-2: higher-attempt .2 STALE_STOP clears PendingStopOpID and records replayable STALE_STOP.
	const instR7C = "ins_r7_pending_higher_attempt"
	opR7CE, opR7CS := makeULIDOpAt(nowMS+70, 0xE7), makeULIDOpAt(nowMS+75, 0xE8)
	fR6.setToken(instR7C, "ctr-r7c-1")
	hR6.exec(ensureOp(opR7CE+".1", instR7C, "", 10))
	fR6.setErrs(nil, context.DeadlineExceeded)
	hR6.exec(stopOp(opR7CS+".1", instR7C, opR7CE, true, 11))
	hR6.disconnect()
	fR6.setErrs(nil, nil)
	fR6.setToken(instR7C, "ctr-r7c-2")
	hR6.exec(stopOp(opR7CS+".2", instR7C, opR7CE, true, 12))
	if rec := hR6.a.ops.instances[instR7C]; rec == nil || rec.PendingStopOpID != "" || rec.PendingResult == nil ||
		rec.PendingResult.OperationID != opR7CS+".2" || rec.PendingResult.ErrorCode != provider.CodeStaleStop {
		t.Fatalf("R7-P2-2: expected cleared PendingStopOpID and replayable op.2 STALE_STOP, got rec=%+v", rec)
	}

	// R7-P2-3: reportOperation delivers even when op ctx is already expired.
	expiredCtx, expiredCancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer expiredCancel()
	hR6.drain()
	hR6.reconnect()
	hR6.a.reportOperation(expiredCtx, instR7B, &tunnelv1.OperationResult{OperationId: opR7BS2 + ".1", Ok: true})
	assertResOK(t, next(t, hR6.ch).GetResult(), opR7BS2+".1", "R7-P2-3 reportOperation on expired ctx")

	// R8-1a/1b: reportOperation upgrades stale TIMEOUT to promoted Ok=true (live Status & Status-down completedStop).
	const instR8A = "ins_r8_report_upgrade"
	opR8AE, opR8AS := makeULIDOpAt(nowMS+80, 0xF1), makeULIDOpAt(nowMS+85, 0xF2)
	fR6.setToken(instR8A, "ctr-r8a-1")
	hR6.exec(ensureOp(opR8AE+".1", instR8A, "", 10))
	hR6.disconnect()
	fR6.setErrs(nil, context.DeadlineExceeded)
	fR6.setOnStop(func() { fR6.setStatusErr(errors.New("transient inspect error during post-stop")) })
	hR6.exec(stopOp(opR8AS+".1", instR8A, opR8AE, true, 11))
	fR6.setOnStop(nil)
	fR6.setErrs(nil, nil)
	fR6.setState(instR8A, docker.StateStopped)
	hR6.drain()
	hR6.reconnect()
	staleTimeoutRes := &tunnelv1.OperationResult{OperationId: opR8AS + ".1", Ok: false, ErrorCode: "TIMEOUT", Message: "stale"}
	hR6.a.reportOperation(ctx, instR8A, staleTimeoutRes)
	assertResOK(t, next(t, hR6.ch).GetResult(), opR8AS+".1", "R8-1a reportOperation upgraded TIMEOUT")
	hR6.drain()
	fR6.setStatusErr(errors.New("status down"))
	hR6.a.reportOperation(ctx, instR8A, staleTimeoutRes)
	assertResOK(t, next(t, hR6.ch).GetResult(), opR8AS+".1", "R8-1b reportOperation upgraded via completedStop")
	fR6.setStatusErr(nil)

	// R8-2: delayed unfenced N-1 Ensure cannot restart stopped instance.
	const instR8B = "ins_r8_retire_n1_run"
	opR8BEB, opR8BS := makeULIDOpAt(nowMS+95, 0xF3), makeULIDOpAt(nowMS+90, 0xF4)
	fR6.setState(instR8B, docker.StateRunning)
	fR6.setToken(instR8B, "ctr-r8b-1")
	hR6.exec(stopOp(opR8BS+".1", instR8B, opR8BEB, false, 10))
	assertResErr(t, hR6.run(ensureOp(opR8BEB+".1", instR8B, "", 0)), "ATTEMPT_SUPERSEDED", "R8-2 delayed unfenced N-1 Ensure")

	// R9-P1: reportOperation withholds unconfirmed TIMEOUT while Status failed; Reconcile promotes Ok after recovery.
	const instR9A = "ins_r9_status_err_withhold"
	opR9AE, opR9AS := makeULIDOpAt(nowMS+100, 0xF5), makeULIDOpAt(nowMS+105, 0xF6)
	fR6.setToken(instR9A, "ctr-r9a-1")
	hR6.reconnect()
	hR6.exec(ensureOp(opR9AE+".1", instR9A, "", 10))
	fR6.setErrs(nil, context.DeadlineExceeded)
	fR6.setOnStop(func() { fR6.setStatusErr(errors.New("docker daemon temporarily down")) })
	hR6.exec(stopOp(opR9AS+".1", instR9A, opR9AE, true, 11))
	assertNoFailedOp(t, hR6.ch, opR9AS+".1", "R9-P1 reportOperation")
	fR6.setOnStop(nil)
	fR6.setErrs(nil, nil)
	fR6.setState(instR9A, docker.StateStopped)
	if rep := hR6.a.Reconcile(ctx); rep == nil {
		t.Fatal("R9-P1: Reconcile returned nil")
	}
	if !channelHasOK(hR6.ch, opR9AS+".1") {
		t.Fatal("R9-P1: Reconcile did not promote and replay Ok=true after daemon recovered")
	}

	// R9-P2: user Stop after same-op rollback + N-1 skewed Ensure.
	const instR9B = "ins_r9_same_op_rollback"
	opR9BX, opR9BY, opR9BZ := makeULIDOpAt(nowMS+120, 0xF7), makeULIDOpAt(nowMS+115, 0xF8), makeULIDOpAt(nowMS+125, 0xF9)
	fR6.setToken(instR9B, "ctr-r9b-1")
	hR6.exec(ensureOp(opR9BX+".1", instR9B, "", 10))
	hR6.exec(stopOp(opR9BX+".2", instR9B, opR9BX, false, 11))
	fR6.setState(instR9B, docker.StateRunning)
	fR6.setToken(instR9B, "ctr-r9b-2")
	assertResOK(t, hR6.run(stopOp(opR9BZ+".1", instR9B, opR9BY, false, 12)), opR9BZ+".1", "R9-P2 Stop after same-op rollback + N-1 skewed Ensure")

	// R10-P2-1 & R10-P2-2: strictly newer fenceSeq Stop after N-1 same-CID skewed Ensure; STOP_NOT_DISPATCHED keeps Deleted=false.
	const instR10A = "ins_r10_reuse_cid_skew"
	opR10AX, opR10AY, opR10AZ := makeULIDOpAt(nowMS+140, 0xA3), makeULIDOpAt(nowMS+130, 0xA4), makeULIDOpAt(nowMS+145, 0xA5)
	fR6.setToken(instR10A, "ctr-r10-same")
	hR6.exec(ensureOp(opR10AX+".1", instR10A, "", 10))
	assertResOK(t, hR6.run(stopOp(opR10AZ+".1", instR10A, opR10AY, false, 13)), opR10AZ+".1", "R10-P2-1 Stop with strictly newer fenceSeq")

	const instR10B = "ins_r10_stop_not_dispatched_live"
	opR10BS := makeULIDOpAt(nowMS+150, 0xA6) + ".1"
	if err := hR6.a.ops.recordPreDispatchStopRejection(instR10B, opR10BS, 50, &tunnelv1.OperationResult{
		OperationId: opR10BS, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "status err",
	}); err != nil {
		t.Fatal(err)
	}
	if rec := hR6.a.ops.instances[instR10B]; rec == nil || rec.Deleted {
		t.Fatalf("R10-P2-2: STOP_NOT_DISPATCHED on upgraded live instance set Deleted=true: %+v", rec)
	}

	// R11-P1 & R11-P2: Reconcile repeatedly re-emits StateMissing [stopped_attempt=...]; STOP_NOT_DISPATCHED clears pre-existing Deleted=true.
	const instR11A = "ins_r11_missing_reemit"
	opR11AE, opR11AS := makeULIDOpAt(nowMS+160, 0xB7), makeULIDOpAt(nowMS+165, 0xB8)
	fR6.setToken(instR11A, "ctr-r11a-1")
	hR6.reconnect()
	hR6.exec(ensureOp(opR11AE+".1", instR11A, "", 10))
	hR6.exec(stopOp(opR11AS+".1", instR11A, opR11AE, true, 11))
	hR6.drain()
	fR6.setState(instR11A, "")
	for round := 1; round <= 2; round++ {
		rep := hR6.a.Reconcile(ctx)
		if rep == nil {
			t.Fatalf("R11-P1 round %d: Reconcile returned nil", round)
		}
		foundTag := false
		for _, st := range rep.GetInstances() {
			if st.GetInstanceId() == instR11A {
				if att, ok := provider.StopAttemptConfirmed(st.GetDetail()); ok && att == opR11AS+".1" && st.GetState() == docker.StateMissing {
					foundTag = true
				}
			}
		}
		if !foundTag {
			t.Fatalf("R11-P1 round %d: Reconcile omitted StateMissing [stopped_attempt=%s.1]", round, opR11AS)
		}
	}

	const instR11B = "ins_r11_preexisting_deleted"
	opR11BD, opR11BS := makeULIDOpAt(nowMS+170, 0xB9)+".1", makeULIDOpAt(nowMS+175, 0xBA)+".1"
	if err := hR6.a.ops.record(instR11B, "delete", opR11BD, 10, &tunnelv1.OperationResult{OperationId: opR11BD, Ok: true}); err != nil {
		t.Fatal(err)
	}
	if !hR6.a.ops.instances[instR11B].Deleted {
		t.Fatal("precondition: expected Deleted=true after Delete")
	}
	if err := hR6.a.ops.recordPreDispatchStopRejection(instR11B, opR11BS, 12, &tunnelv1.OperationResult{
		OperationId: opR11BS, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "missing container token",
	}); err != nil {
		t.Fatal(err)
	}
	if hR6.a.ops.instances[instR11B].Deleted {
		t.Fatal("R11-P2: STOP_NOT_DISPATCHED on pre-existing Deleted=true record must clear Deleted=false")
	}
}

func channelHasOK(ch chan *tunnelv1.AgentMessage, opID string) bool {
	found := false
	for len(ch) > 0 {
		if r := (<-ch).GetResult(); r != nil && r.GetOperationId() == opID && r.GetOk() {
			found = true
		}
	}
	return found
}

type blockingListProvider struct {
	*fakeProvider
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *blockingListProvider) List(ctx context.Context) ([]docker.Status, error) {
	p.once.Do(func() { close(p.started) })
	select {
	case <-p.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return p.fakeProvider.List(ctx)
}

type blockingStopProvider struct {
	*idAwareFakeProvider
	started chan struct{}
	release chan struct{}
	errOut  error
}

func (p *blockingStopProvider) StopContainer(_ context.Context, _, expectedContainerID string, _ time.Duration) error {
	p.mu.Lock()
	p.stopCalls++
	p.lastStoppedContainerID = expectedContainerID
	p.mu.Unlock()
	close(p.started)
	<-p.release
	return p.errOut
}

type starvationFakeProvider struct {
	*fakeProvider
	hangIDs map[string]bool
	hangDur time.Duration
	counts  map[string]int
}

func (p *starvationFakeProvider) Status(ctx context.Context, id string) (docker.Status, error) {
	p.mu.Lock()
	p.counts[id]++
	hang, dur := p.hangIDs[id], p.hangDur
	p.mu.Unlock()
	if hang {
		select {
		case <-time.After(dur):
			return docker.Status{}, context.DeadlineExceeded
		case <-ctx.Done():
			return docker.Status{}, ctx.Err()
		}
	}
	return p.fakeProvider.Status(ctx, id)
}

type budgetObservingProvider struct {
	*fakeProvider
	listDelay       time.Duration
	statusDelay     time.Duration
	statusDeadlines []time.Time
	statusOrder     []string
}

func waitDelay(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *budgetObservingProvider) List(ctx context.Context) ([]docker.Status, error) {
	p.mu.Lock()
	d := p.listDelay
	p.mu.Unlock()
	if err := waitDelay(ctx, d); err != nil {
		return nil, err
	}
	return p.fakeProvider.List(ctx)
}

func (p *budgetObservingProvider) Status(ctx context.Context, id string) (docker.Status, error) {
	dl, ok := ctx.Deadline()
	p.mu.Lock()
	if ok {
		p.statusDeadlines = append(p.statusDeadlines, dl)
	}
	p.statusOrder = append(p.statusOrder, id)
	d := p.statusDelay
	p.mu.Unlock()
	if err := waitDelay(ctx, d); err != nil {
		return docker.Status{}, err
	}
	return p.fakeProvider.Status(ctx, id)
}

type idAwareFakeProvider struct {
	*faultyStatusStopFakeProvider
	lastStoppedContainerID string
}

func newIDAwareFake() *idAwareFakeProvider {
	return &idAwareFakeProvider{faultyStatusStopFakeProvider: newFaultyFake()}
}

func (p *idAwareFakeProvider) lastStoppedCID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastStoppedContainerID
}

func (p *idAwareFakeProvider) EnsureWithID(ctx context.Context, spec docker.Spec) (string, error) {
	if err := p.Ensure(ctx, spec); err != nil {
		return "", err
	}
	p.mu.Lock()
	cid := p.tokens[spec.InstanceID]
	p.mu.Unlock()
	return cid, nil
}

func (p *idAwareFakeProvider) StopContainer(ctx context.Context, instanceID, expectedContainerID string, grace time.Duration) error {
	p.mu.Lock()
	p.lastStoppedContainerID = expectedContainerID
	p.mu.Unlock()
	return p.Stop(ctx, instanceID, grace)
}

type faultyStatusStopFakeProvider struct {
	*fakeProvider
	tokens    map[string]string
	statusErr error
	stopErr   error
	stopCalls int
	onStop    func()
}

func newFaultyFake() *faultyStatusStopFakeProvider {
	return &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}
}

func (p *faultyStatusStopFakeProvider) setToken(id, tok string) {
	p.mu.Lock()
	p.tokens[id] = tok
	p.mu.Unlock()
}

func (p *faultyStatusStopFakeProvider) setErrs(statusErr, stopErr error) {
	p.mu.Lock()
	p.statusErr, p.stopErr = statusErr, stopErr
	p.mu.Unlock()
}

func (p *faultyStatusStopFakeProvider) setStatusErr(err error) {
	p.mu.Lock()
	p.statusErr = err
	p.mu.Unlock()
}

func (p *faultyStatusStopFakeProvider) setOnStop(fn func()) {
	p.mu.Lock()
	p.onStop = fn
	p.mu.Unlock()
}

func (p *faultyStatusStopFakeProvider) getStopCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopCalls
}

func (p *faultyStatusStopFakeProvider) Status(ctx context.Context, id string) (docker.Status, error) {
	p.mu.Lock()
	serr, tok := p.statusErr, p.tokens[id]
	p.mu.Unlock()
	if serr != nil {
		return docker.Status{}, serr
	}
	st, err := p.fakeProvider.Status(ctx, id)
	if err != nil {
		return st, err
	}
	st.RuntimeToken = tok
	return st, nil
}

func (p *faultyStatusStopFakeProvider) List(ctx context.Context) ([]docker.Status, error) {
	list, err := p.fakeProvider.List(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	for i := range list {
		list[i].RuntimeToken = p.tokens[list[i].InstanceID]
	}
	p.mu.Unlock()
	return list, nil
}

func (p *faultyStatusStopFakeProvider) Stop(ctx context.Context, id string, grace time.Duration) error {
	p.mu.Lock()
	p.stopCalls++
	serr, hook := p.stopErr, p.onStop
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	if serr != nil {
		return serr
	}
	return p.fakeProvider.Stop(ctx, id, grace)
}
