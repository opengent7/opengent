package nodeagent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakeProvider 记录调用；Ensure 可注入失败与延迟。
type fakeProvider struct {
	mu        sync.Mutex
	instances map[string]string
	calls     []string
	ensureErr error
	list      func(context.Context) ([]docker.Status, error)
	delay     time.Duration
	active    int
	maxActive map[string]int
	// ensureBlock 中有对应实例时，Ensure 等到该 channel 关闭才返回。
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
		return docker.Status{InstanceID: id, State: st}, nil
	}
	return docker.Status{InstanceID: id, State: docker.StateMissing}, nil
}

func (f *fakeProvider) List(ctx context.Context) ([]docker.Status, error) {
	if f.list != nil {
		return f.list(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []docker.Status
	for id, st := range f.instances {
		out = append(out, docker.Status{InstanceID: id, State: st})
	}
	return out, nil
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

// sink 收集 Agent 发送的消息。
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

	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{
		Stop: &tunnelv1.StopInstance{OperationId: "op_2", InstanceId: "ins_1", GraceSeconds: 5},
	}})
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

	// 快照持锁期间，结束的操作必须等快照发送完再回报，其他实例的操作仍可执行。
	a.HandleControl(context.Background(), ensureMsg("op_fast", "ins_fast"))
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.instances["ins_fast"] == docker.StateRunning
	})
	select {
	case m := <-s.ch:
		t.Fatalf("operation reported while the reconcile guard was held: %v", m)
	case <-time.After(20 * time.Millisecond):
	}
	guard.Unlock()
	if r := next(t, s.ch).GetResult(); r.GetOperationId() != "op_fast" || !r.GetOk() {
		t.Fatalf("fast result: %v", r)
	}
	if st := next(t, s.ch).GetStatus(); st.GetInstanceId() != "ins_fast" {
		t.Fatalf("fast status: %v", st)
	}

	close(release)
	if r := next(t, s.ch).GetResult(); r.GetOperationId() != "op_slow" || !r.GetOk() {
		t.Fatalf("slow result: %v", r)
	}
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
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if strings.HasPrefix(call, "ensure:") {
			t.Fatalf("provider Ensure called after guard failure: %v", f.calls)
		}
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
	r := a.Reconcile(context.Background())
	if len(r.GetInstances()) != 2 {
		t.Fatalf("reconcile: %v", r)
	}
	hb := a.Heartbeat()
	if hb.GetRunningInstances() != 2 || hb.GetUsed().GetCpuMillis() != 1500 {
		t.Fatalf("heartbeat: %v", hb)
	}
	a.SetFirewallHealth(func() FirewallHealth {
		return FirewallHealth{Healthy: false, IncidentID: "incident-1", TransitionSequence: 7}
	})
	hb = a.Heartbeat()
	if hb.GetHostFirewall().GetHealthy() || hb.GetHostFirewall().GetIncidentId() != "incident-1" ||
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
	// 轮换后重新加载得到新证书。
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
