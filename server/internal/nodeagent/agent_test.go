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

// TestNodeAgentRejectsDuplicateAndStaleStopAfterEnsure 覆盖 v29 P1-4：
//  1. 按 Stop(.1) → Ensure(.2) → Stop(.1) 交付时，迟到的重复 Stop(.1) 绝不再次停掉已恢复的容器；
//  2. 乱序交付 Ensure(.2) → Stop(.1) 时，旧尝试 Stop(.1) 直接返回 STALE_STOP 且不调用 Provider.Stop；
//  3. 节点状态目录重启重载后，仍拒绝迟到的旧 Stop(.1)。
func TestNodeAgentRejectsDuplicateAndStaleStopAfterEnsure(t *testing.T) {
	f := newFake()
	stateDir := t.TempDir()
	a := New(f, "test", quiet)
	a.SetStateDir(stateDir)
	ch := make(chan *tunnelv1.AgentMessage, 32)
	a.SetSender(sink{ch: ch})

	ctx := context.Background()
	instID := "ins_fence_1"
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_boot.1", InstanceId: instID, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()

	// Stop(op_r1.1) -> Ensure(op_r1.2) -> duplicate Stop(op_r1.1)
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_r1.1", InstanceId: instID, GraceSeconds: 5,
	}}})
	a.Wait()
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_r1.2", InstanceId: instID, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_r1.1", InstanceId: instID, GraceSeconds: 5,
	}}})
	a.Wait()

	f.mu.Lock()
	state1 := f.instances[instID]
	stopCalls1 := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "stop:"+instID+":") {
			stopCalls1++
		}
	}
	f.mu.Unlock()
	if state1 != docker.StateRunning || stopCalls1 != 1 {
		t.Fatalf("after Stop(.1)->Ensure(.2)->Stop(.1): state=%q stopCalls=%d, want running and 1", state1, stopCalls1)
	}

	// 乱序 Ensure(op_r2.2) -> delayed Stop(op_r2.1)
	for len(ch) > 0 {
		<-ch
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_r2.2", InstanceId: instID, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()
	for len(ch) > 0 {
		<-ch
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_r2.1", InstanceId: instID, GraceSeconds: 5,
	}}})
	a.Wait()
	resMsg := next(t, ch)
	if res := resMsg.GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("out-of-order stale Stop result = %+v, want error %s", res, provider.CodeStaleStop)
	}
	f.mu.Lock()
	state2 := f.instances[instID]
	stopCalls2 := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "stop:"+instID+":") {
			stopCalls2++
		}
	}
	f.mu.Unlock()
	if state2 != docker.StateRunning || stopCalls2 != 1 {
		t.Fatalf("after Ensure(.2)->Stop(.1): state=%q stopCalls=%d, want running and 1", state2, stopCalls2)
	}

	// Node Agent 重启重载状态目录后，迟到的 op_r1.1 仍被拒绝。
	a2 := New(f, "test", quiet)
	a2.SetStateDir(stateDir)
	a2.SetSender(sink{ch: ch})
	a2.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_r1.1", InstanceId: instID, GraceSeconds: 5,
	}}})
	a2.Wait()
	f.mu.Lock()
	state3 := f.instances[instID]
	f.mu.Unlock()
	if state3 != docker.StateRunning {
		t.Fatalf("restarted node agent must still reject duplicate Stop(.1): state=%q, want running", state3)
	}
}

// TestNodeAgentReplaysLostStopResultAndTagsReconcileOnReconnect 覆盖 v29 P1-3：
// 断线期间完成的 Stop 不会永久丢失回执：重连对账会重放未送达的 OperationResult，
// 并在 ReconcileReport 的已停止实例 detail 中写入与本次 Stop 绑定的 [stopped_attempt=<op>.<n>] 标签。
func TestNodeAgentReplaysLostStopResultAndTagsReconcileOnReconnect(t *testing.T) {
	f := newFake()
	stateDir := t.TempDir()
	a := New(f, "test", quiet)
	a.SetStateDir(stateDir)

	ctx := context.Background()
	instID := "ins_replay_1"
	f.mu.Lock()
	f.instances[instID] = docker.StateRunning
	f.mu.Unlock()

	// 隧道断线（sender=nil）期间完成 Stop(op_lost.1)。
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_lost.1", InstanceId: instID, GraceSeconds: 5,
	}}})
	a.Wait()

	// 模拟 Node Agent 重启后重连：从 stateDir 恢复待重放结果与停止确认标签。
	a2 := New(f, "test", quiet)
	a2.SetStateDir(stateDir)
	ch := make(chan *tunnelv1.AgentMessage, 16)
	a2.SetSender(sink{ch: ch})

	rep := a2.Reconcile(ctx)
	if rep == nil || len(rep.GetInstances()) != 1 {
		t.Fatalf("Reconcile report = %+v, want 1 instance", rep)
	}
	gotInst := rep.GetInstances()[0]
	attemptID, ok := provider.StopAttemptConfirmed(gotInst.GetDetail())
	if gotInst.GetState() != docker.StateStopped || !ok || attemptID != "op_lost.1" {
		t.Fatalf("reconcile stopped instance = %+v, want stopped with [stopped_attempt=op_lost.1]", gotInst)
	}
	replayed := next(t, ch)
	if res := replayed.GetResult(); res == nil || !res.GetOk() || res.GetOperationId() != "op_lost.1" {
		t.Fatalf("replayed result on reconnect = %+v, want ok for op_lost.1", res)
	}
}

// TestNodeAgentCrossOpStaleStopRejected 覆盖 v30 P1-3：
// 新 operation 的 Ensure 完成后，前一 operation 的 Stop 首次到达时（无论携带 ExpectedRunOpId 或按 ULID 时间戳），
// 节点必须拒绝调用 Provider.Stop 并返回 STALE_STOP，实例保持 running。
func TestNodeAgentCrossOpStaleStopRejected(t *testing.T) {
	f := newFake()
	a := New(f, "test", quiet)
	a.SetStateDir(t.TempDir())
	ch := make(chan *tunnelv1.AgentMessage, 32)
	a.SetSender(sink{ch: ch})
	ctx := context.Background()

	// 1) 通过 ExpectedRunOpId 跨 operation 拒绝旧 Stop。
	inst1 := "ins_cross_1"
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_new.1", InstanceId: inst1, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()
	for len(ch) > 0 {
		<-ch
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_prev.1", InstanceId: inst1, GraceSeconds: 5, ExpectedRunOpId: "op_old",
	}}})
	a.Wait()
	res1 := next(t, ch).GetResult()
	if res1 == nil || res1.GetOk() || res1.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("cross-op Stop with stale ExpectedRunOpId = %+v, want %s", res1, provider.CodeStaleStop)
	}
	f.mu.Lock()
	if f.instances[inst1] != docker.StateRunning {
		f.mu.Unlock()
		t.Fatalf("inst1 state = %q, want running", f.instances[inst1])
	}
	f.mu.Unlock()

	// 2) 未携带 ExpectedRunOpId 时，按 ULID 时间戳同样拒绝早于最新 Ensure 的跨 operation Stop。
	inst2 := "ins_cross_2"
	opOlder := ids.New(ids.Operation)
	time.Sleep(3 * time.Millisecond)
	opNewer := ids.New(ids.Operation)
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opNewer + ".1", InstanceId: inst2, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()
	for len(ch) > 0 {
		<-ch
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opOlder + ".1", InstanceId: inst2, GraceSeconds: 5,
	}}})
	a.Wait()
	res2 := next(t, ch).GetResult()
	if res2 == nil || res2.GetOk() || res2.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("cross-op Stop predating ULID Ensure = %+v, want %s", res2, provider.CodeStaleStop)
	}
	f.mu.Lock()
	if f.instances[inst2] != docker.StateRunning {
		f.mu.Unlock()
		t.Fatalf("inst2 state = %q, want running", f.instances[inst2])
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "stop:") {
			f.mu.Unlock()
			t.Fatalf("Provider.Stop must not be called for cross-op stale stops, got calls=%v", f.calls)
		}
	}
	f.mu.Unlock()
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

// TestNodeAgentStopAmbiguousTimeoutAndStatePersistFailure 覆盖 v30 P1-6：
//  1. Provider 实际停机后返回 TIMEOUT（甚至紧随的 Status 也失败）且节点重启，重启后的 Reconcile 必须依据变更前持久化的 PendingStopOpID
//     将真实停机对账升级为 Ok 回执并输出 [stopped_attempt=<op>.<n>] 标签；
//  2. 状态文件写入失败时，Stop 在调用 Provider 前 fail-closed 拒绝并返回 STOP_NOT_DISPATCHED，不触碰容器。
func TestNodeAgentStopAmbiguousTimeoutAndStatePersistFailure(t *testing.T) {
	ctx := context.Background()

	// 1) Provider 停机后返回 TIMEOUT 且 Status 也报错 -> 重启后 Reconcile 仍恢复 Ok 回执与确认标签。
	base := newFake()
	inst1 := "ins_ambig_1"
	base.instances[inst1] = docker.StateRunning
	ambProv := &ambiguousStopProvider{
		fakeProvider: base,
		stopErr:      context.DeadlineExceeded,
		statusErr:    errors.New("docker socket temporarily unavailable"),
	}
	stateDir := t.TempDir()
	a := New(ambProv, "test", quiet)
	a.SetStateDir(stateDir)
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_ambig.1", InstanceId: inst1, GraceSeconds: 5,
	}}})
	a.Wait()

	// 节点重启，Docker 恢复可读（容器已 stopped），重连对账升级 PendingStopOpID 为 Ok + 标签。
	ambProv.statusErr = nil
	aRestarted := New(ambProv, "test", quiet)
	aRestarted.SetStateDir(stateDir)
	ch := make(chan *tunnelv1.AgentMessage, 16)
	aRestarted.SetSender(sink{ch: ch})
	rep := aRestarted.Reconcile(ctx)
	if rep == nil || len(rep.GetInstances()) != 1 {
		t.Fatalf("restarted Reconcile = %+v, want 1 instance", rep)
	}
	got := rep.GetInstances()[0]
	attemptID, ok := provider.StopAttemptConfirmed(got.GetDetail())
	if got.GetState() != docker.StateStopped || !ok || attemptID != "op_ambig.1" {
		t.Fatalf("reconciled stopped instance = %+v, want [stopped_attempt=op_ambig.1]", got)
	}
	replayed := next(t, ch).GetResult()
	if replayed == nil || !replayed.GetOk() || replayed.GetOperationId() != "op_ambig.1" {
		t.Fatalf("reconciled replayed result = %+v, want Ok=true for op_ambig.1", replayed)
	}

	// 2) 状态文件写入失败（stateDir 指向一个普通文件路径，无法创建子文件）：Stop 在变更前 fail-closed，绝不调用 Provider.Stop。
	blockerFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f2 := newFake()
	inst2 := "ins_persist_fail"
	f2.instances[inst2] = docker.StateRunning
	aFail := New(f2, "test", quiet)
	aFail.SetStateDir(blockerFile)
	ch2 := make(chan *tunnelv1.AgentMessage, 16)
	aFail.SetSender(sink{ch: ch2})
	aFail.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_pf.1", InstanceId: inst2, GraceSeconds: 5,
	}}})
	aFail.Wait()
	resFail := next(t, ch2).GetResult()
	if resFail == nil || resFail.GetOk() || resFail.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("Stop under state persist failure = %+v, want %s", resFail, provider.CodeStopNotDispatched)
	}
	f2.mu.Lock()
	if f2.instances[inst2] != docker.StateRunning || len(f2.calls) != 0 {
		f2.mu.Unlock()
		t.Fatalf("Provider.Stop must NOT run when state WAL write fails: state=%q calls=%v", f2.instances[inst2], f2.calls)
	}
	f2.mu.Unlock()
}

// TestNodeAgentV32FencingCorruptWALEvictionAndPendingReconcile 覆盖 v31 P1-5、P1-6、P2-2、P2-3、P2-4：
//  1. P1-5：迟到的旧 Ensure(op1.1) 在 Ensure(op2.1) 之后到达必须返回 ATTEMPT_SUPERSEDED 且不覆写 LastEnsureOpBase，
//     随后的过期 Stop(expected=op1) 仍被 STALE_STOP 拒绝；被 Stop 淘汰的旧 Ensure 亦无法重启已停容器；
//     同一操作的撤回/回滚 Stop（Ensure 未送达、容器已停）可正常完成并拦截后续迟到的该操作 Ensure；
//  2. P1-6：NodeInfo 声明 DurableStopAck=true；
//  3. P2-2：node-op-state.json 损坏时保留原文件不被覆盖，Stop fail-closed 返回 STOP_NOT_DISPATCHED 且不调用 Provider；
//  4. P2-3：达到 4096 实例上限时第 4097 个实例 WAL 写入失败必须完整回滚，恢复被淘汰的第 0 号实例记录；
//  5. P2-4：reconcileStopped 优先检查 PendingStopOpID（.4）而非旧 LastStoppedOpID（.3），重启后正确升级并上报 .4。
func TestNodeAgentV32FencingCorruptWALEvictionAndPendingReconcile(t *testing.T) {
	ctx := context.Background()

	// 1) P1-6: NodeInfo 声明 DurableStopAck=true
	f := newFake()
	stateDir := t.TempDir()
	a := New(f, "test", quiet)
	a.SetStateDir(stateDir)
	if !a.NodeInfo().GetDurableStopAck() {
		t.Fatal("upgraded nodeagent NodeInfo must advertise DurableStopAck=true")
	}

	// 2) P1-5: Ensure(op1.1) -> Ensure(op2.1) -> late Ensure(op1.1) rejected -> stale Stop(expected=op1) rejected
	ch := make(chan *tunnelv1.AgentMessage, 32)
	a.SetSender(sink{ch: ch})
	inst1 := "ins_late_ensure"
	op1 := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	op2 := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	op3 := ids.New(ids.Operation)

	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op1 + ".1", InstanceId: inst1, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op2 + ".1", InstanceId: inst1, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()
	for len(ch) > 0 {
		<-ch
	}
	// 迟到的旧 Ensure(op1.1) 必须被拒绝
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op1 + ".1", InstanceId: inst1, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()
	resLateEnsure := next(t, ch).GetResult()
	if resLateEnsure == nil || resLateEnsure.GetOk() || resLateEnsure.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("late Ensure(op1.1) after Ensure(op2.1) = %+v, want ATTEMPT_SUPERSEDED", resLateEnsure)
	}
	for len(ch) > 0 {
		<-ch
	}
	// 随后的过期 Stop(expected=op1) 必须仍被 STALE_STOP 拒绝，容器保持 running
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: op3 + ".1", InstanceId: inst1, GraceSeconds: 5, ExpectedRunOpId: op1,
	}}})
	a.Wait()
	resStaleStop := next(t, ch).GetResult()
	if resStaleStop == nil || resStaleStop.GetOk() || resStaleStop.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("stale Stop(expected=op1) after rejected late Ensure = %+v, want %s", resStaleStop, provider.CodeStaleStop)
	}
	f.mu.Lock()
	if f.instances[inst1] != docker.StateRunning {
		f.mu.Unlock()
		t.Fatalf("instance must remain running after rejected late Ensure + stale Stop, got %q", f.instances[inst1])
	}
	f.mu.Unlock()

	// 正常 Stop(expected=op2) 停掉容器后，迟到的 Ensure(op2.1) 不可重启容器；
	// 且随后 op4 的撤回 Stop(op4.2, expected=op4)（Ensure op4.1 从未到达）可成功完成并拦截迟到的 Ensure(op4.1)。
	for len(ch) > 0 {
		<-ch
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: op3 + ".2", InstanceId: inst1, GraceSeconds: 5, ExpectedRunOpId: op2,
	}}})
	a.Wait()
	if res := next(t, ch).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("valid Stop(expected=op2) = %+v, want Ok=true", res)
	}
	for len(ch) > 0 {
		<-ch
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op2 + ".1", InstanceId: inst1, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()
	if res := next(t, ch).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("late Ensure(op2.1) after Stop = %+v, want ATTEMPT_SUPERSEDED", res)
	}
	time.Sleep(2 * time.Millisecond)
	op4 := ids.New(ids.Operation)
	for len(ch) > 0 {
		<-ch
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: op4 + ".2", InstanceId: inst1, GraceSeconds: 5, ExpectedRunOpId: op4,
	}}})
	a.Wait()
	if res := next(t, ch).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("same-op rollback Stop(op4.2, expected=op4) after undelivered Ensure = %+v, want Ok=true", res)
	}
	for len(ch) > 0 {
		<-ch
	}
	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op4 + ".1", InstanceId: inst1, TenantId: "tnt_1", Image: "img:1",
	}}})
	a.Wait()
	if res := next(t, ch).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("delayed Ensure(op4.1) after rollback Stop(op4.2) = %+v, want ATTEMPT_SUPERSEDED", res)
	}

	// 3) P2-2: 损坏的 node-op-state.json 必须保持原样不被覆盖，且 Stop fail-closed 返回 STOP_NOT_DISPATCHED
	corruptDir := t.TempDir()
	corruptPath := filepath.Join(corruptDir, opStateFileName)
	corruptBytes := []byte("{corrupted-json-wal")
	if err := os.WriteFile(corruptPath, corruptBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	fCorrupt := newFake()
	instCorrupt := "ins_corrupt_wal"
	fCorrupt.instances[instCorrupt] = docker.StateRunning
	aCorrupt := New(fCorrupt, "test", quiet)
	aCorrupt.SetStateDir(corruptDir)
	chCorrupt := make(chan *tunnelv1.AgentMessage, 16)
	aCorrupt.SetSender(sink{ch: chCorrupt})
	aCorrupt.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_corrupt.1", InstanceId: instCorrupt, GraceSeconds: 5,
	}}})
	aCorrupt.Wait()
	resCorrupt := next(t, chCorrupt).GetResult()
	if resCorrupt == nil || resCorrupt.GetOk() || resCorrupt.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("Stop with corrupted WAL = %+v, want %s", resCorrupt, provider.CodeStopNotDispatched)
	}
	fCorrupt.mu.Lock()
	if fCorrupt.instances[instCorrupt] != docker.StateRunning || len(fCorrupt.calls) != 0 {
		fCorrupt.mu.Unlock()
		t.Fatalf("corrupted WAL must fail closed without touching container: state=%q calls=%v", fCorrupt.instances[instCorrupt], fCorrupt.calls)
	}
	fCorrupt.mu.Unlock()
	afterBytes, err := os.ReadFile(corruptPath)
	if err != nil || string(afterBytes) != string(corruptBytes) {
		t.Fatalf("corrupted WAL file was modified or lost: err=%v content=%q", err, string(afterBytes))
	}

	// 4) v32 P1-4 + v31 P2-3:
	//   a) 4096 个存活（未删除）实例满载时，第 4097 个实例必须 fail-closed 拒绝淘汰任何存活实例；
	//      WAL 重载后第 0 号实例围栏记录完好，携带旧代次的过期 Stop 仍被 STALE_STOP 拒绝且容器保持 running；
	//   b) 仅当存在已删除（Deleted=true 且无待重放结果）实例时才允许淘汰；淘汰期间若 WAL 持久化失败，必须完整恢复被淘汰的记录。
	capDir := t.TempDir()
	fCap := newFake()
	aCap := New(fCap, "test", quiet)
	aCap.SetStateDir(capDir)
	chCap := make(chan *tunnelv1.AgentMessage, 32)
	aCap.SetSender(sink{ch: chCap})
	opOldGen := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opNewGen := ids.New(ids.Operation)
	fCap.instances["ins_cap_0000"] = docker.StateRunning
	if err := aCap.ops.begin("ins_cap_0000", "ensure", opNewGen+".1", 1); err != nil {
		t.Fatalf("seed live instance 0: %v", err)
	}
	for i := 1; i < maxTrackedInstances; i++ {
		id := fmt.Sprintf("ins_cap_%04d", i)
		aCap.ops.instances[id] = &instanceOpRecord{
			LastEnsureOpBase: opNewGen,
			LastOpBase:       opNewGen,
			MaxAttemptByOp:   map[string]int64{opNewGen: 1},
			OpOrder:          []string{opNewGen},
		}
		aCap.ops.order = append(aCap.ops.order, id)
	}
	if err := aCap.ops.persistLocked(); err != nil {
		t.Fatalf("persist 4096 live instances: %v", err)
	}
	if err := aCap.ops.begin("ins_cap_4096", "ensure", opNewGen+".1", 1); !errors.Is(err, errOpTrackerCapacityExceeded) {
		t.Fatalf("4097th insert with 4096 live instances must fail closed with capacity error, got %v", err)
	}
	// 重载 WAL 后验证第 0 号存活实例未被淘汰，仍拒绝旧代次 Stop。
	aCapReload := New(fCap, "test", quiet)
	aCapReload.SetStateDir(capDir)
	chCapReload := make(chan *tunnelv1.AgentMessage, 16)
	aCapReload.SetSender(sink{ch: chCapReload})
	aCapReload.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opOldGen + ".1", InstanceId: "ins_cap_0000", GraceSeconds: 5, ExpectedRunOpId: opOldGen,
	}}})
	aCapReload.Wait()
	if res := next(t, chCapReload).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("stale Stop on live instance 0 after 4097th attempt + WAL reload = %+v, want %s", res, provider.CodeStaleStop)
	}
	fCap.mu.Lock()
	if fCap.instances["ins_cap_0000"] != docker.StateRunning {
		fCap.mu.Unlock()
		t.Fatalf("live instance 0 must remain running after capacity pressure + stale Stop, got %q", fCap.instances["ins_cap_0000"])
	}
	fCap.mu.Unlock()

	// 标记 ins_cap_0000 已删除且结果已投递：WAL 写入失败时淘汰必须完整回滚恢复 ins_cap_0000；WAL 可写时则成功淘汰已删除的 ins_cap_0000。
	aCapReload.ops.instances["ins_cap_0000"].Deleted = true
	aCapReload.ops.instances["ins_cap_0000"].PendingResult = nil
	aCapReload.ops.instances["ins_cap_0000"].PendingStopOpID = ""
	blocker := filepath.Join(t.TempDir(), "file-not-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	origPath := aCapReload.ops.statePath
	aCapReload.ops.statePath = filepath.Join(blocker, opStateFileName)
	if err := aCapReload.ops.begin("ins_cap_4096", "stop", opNewGen+".2", 1); err == nil {
		t.Fatal("expected persist failure on 4097th instance evicting deleted slot")
	}
	if len(aCapReload.ops.instances) != maxTrackedInstances || len(aCapReload.ops.order) != maxTrackedInstances {
		t.Fatalf("tracker sizes after failed eviction rollback = (%d, %d), want (%d, %d)",
			len(aCapReload.ops.instances), len(aCapReload.ops.order), maxTrackedInstances, maxTrackedInstances)
	}
	if aCapReload.ops.instances["ins_cap_0000"] == nil || aCapReload.ops.instances["ins_cap_0000"].LastEnsureOpBase != opNewGen {
		t.Fatalf("evicted deleted instance ins_cap_0000 was not restored on WAL failure: %+v", aCapReload.ops.instances["ins_cap_0000"])
	}
	if _, hasTomb := aCapReload.ops.deletedTombstones["ins_cap_0000"]; hasTomb {
		t.Fatal("failed eviction rollback must remove inserted tombstone for ins_cap_0000")
	}
	if _, exists := aCapReload.ops.instances["ins_cap_4096"]; exists {
		t.Fatal("failed 4097th instance must not remain in tracker map")
	}
	aCapReload.ops.statePath = origPath
	if err := aCapReload.ops.begin("ins_cap_4096", "ensure", opNewGen+".2", 1); err != nil {
		t.Fatalf("4097th insert with deleted slot available should succeed, got %v", err)
	}
	if _, stillPresent := aCapReload.ops.instances["ins_cap_0000"]; stillPresent {
		t.Fatal("deleted ins_cap_0000 should have been evicted to admit ins_cap_4096")
	}
	if aCapReload.ops.instances["ins_cap_0001"] == nil {
		t.Fatal("live ins_cap_0001 must remain tracked after evicting deleted ins_cap_0000")
	}

	// 5) P2-4: 已确认 .3（LastStoppedOpID=op.3）后再写入待确认 .4（PendingStopOpID=op.4）并重启，
	// Reconcile 发现容器已停机必须优先升级 .4 并输出 [stopped_attempt=op.4]，绝不被旧 .3 遮蔽。
	recDir := t.TempDir()
	fRec := newFake()
	instRec := "ins_pending_over_last"
	fRec.instances[instRec] = docker.StateRunning
	aRec1 := New(fRec, "test", quiet)
	aRec1.SetStateDir(recDir)
	aRec1.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_seq.3", InstanceId: instRec, GraceSeconds: 5,
	}}})
	aRec1.Wait()
	// 写入更新的 .4 到 PendingStopOpID（模拟 .4 在 Provider 返回 TIMEOUT 或节点崩溃前已落盘 WAL）
	if err := aRec1.ops.begin(instRec, "stop", "op_seq.4", 0); err != nil {
		t.Fatalf("persist pending op_seq.4: %v", err)
	}
	aRec2 := New(fRec, "test", quiet)
	aRec2.SetStateDir(recDir)
	chRec := make(chan *tunnelv1.AgentMessage, 16)
	aRec2.SetSender(sink{ch: chRec})
	rep := aRec2.Reconcile(ctx)
	if rep == nil || len(rep.GetInstances()) != 1 {
		t.Fatalf("Reconcile after restart = %+v, want 1 instance", rep)
	}
	gotTag, ok := provider.StopAttemptConfirmed(rep.GetInstances()[0].GetDetail())
	if !ok || gotTag != "op_seq.4" {
		t.Fatalf("Reconcile stopped_attempt = (%q, %v), want (op_seq.4, true)", gotTag, ok)
	}
	replayed4 := next(t, chRec).GetResult()
	if replayed4 == nil || !replayed4.GetOk() || replayed4.GetOperationId() != "op_seq.4" {
		t.Fatalf("Reconcile replayed result = %+v, want Ok=true for op_seq.4", replayed4)
	}

	// 6) v32 P1-5: 按顺序创建 A < B < C；节点执行 Ensure A -> Stop C -> 重载 WAL -> 首次收到迟到的 Ensure B，
	// 必须与更新的 Stop C（LastStoppedOpID / LastOpBase）比对并拒绝为 ATTEMPT_SUPERSEDED，容器保持 stopped。
	orderDir := t.TempDir()
	fOrd := newFake()
	instOrd := "ins_delayed_ensure_after_stop"
	opA := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opB := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opC := ids.New(ids.Operation)
	aOrd1 := New(fOrd, "test", quiet)
	aOrd1.SetStateDir(orderDir)
	chOrd1 := make(chan *tunnelv1.AgentMessage, 16)
	aOrd1.SetSender(sink{ch: chOrd1})
	aOrd1.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opA + ".1", InstanceId: instOrd, TenantId: "tnt_1", Image: "img:1",
	}}})
	aOrd1.Wait()
	aOrd1.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opC + ".1", InstanceId: instOrd, GraceSeconds: 5, ExpectedRunOpId: opA,
	}}})
	aOrd1.Wait()
	// 重载 WAL 后首次投递早于 Stop C 的 Ensure B：绝不可重启容器！
	aOrd2 := New(fOrd, "test", quiet)
	aOrd2.SetStateDir(orderDir)
	chOrd2 := make(chan *tunnelv1.AgentMessage, 16)
	aOrd2.SetSender(sink{ch: chOrd2})
	aOrd2.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opB + ".1", InstanceId: instOrd, TenantId: "tnt_1", Image: "img:1",
	}}})
	aOrd2.Wait()
	resDelayedB := next(t, chOrd2).GetResult()
	if resDelayedB == nil || resDelayedB.GetOk() || resDelayedB.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("first delivery of pre-Stop Ensure B after acknowledged Stop C = %+v, want ATTEMPT_SUPERSEDED", resDelayedB)
	}
	fOrd.mu.Lock()
	if fOrd.instances[instOrd] != docker.StateStopped {
		fOrd.mu.Unlock()
		t.Fatalf("instance after rejected delayed Ensure B = %q, want stopped", fOrd.instances[instOrd])
	}
	fOrd.mu.Unlock()

	// 7) v32 P2-1: 语法合法但结构损坏的 WAL（含 null 实例记录）必须在加载阶段报错锁存损坏并保留原文件，
	// 随后 Stop 必须 fail-closed 返回 STOP_NOT_DISPATCHED 且绝不 panic 或停掉容器。
	nullDir := t.TempDir()
	nullPath := filepath.Join(nullDir, opStateFileName)
	nullPayload := []byte(`{"instances":{"ins_null_rec":null},"order":["ins_null_rec"]}`)
	if err := os.WriteFile(nullPath, nullPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	fNull := newFake()
	fNull.instances["ins_null_rec"] = docker.StateRunning
	aNull := New(fNull, "test", quiet)
	aNull.SetStateDir(nullDir)
	chNull := make(chan *tunnelv1.AgentMessage, 16)
	aNull.SetSender(sink{ch: chNull})
	aNull.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_null.1", InstanceId: "ins_null_rec", GraceSeconds: 5,
	}}})
	aNull.Wait()
	resNull := next(t, chNull).GetResult()
	if resNull == nil || resNull.GetOk() || resNull.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("Stop under structurally corrupt null-record WAL = %+v, want %s", resNull, provider.CodeStopNotDispatched)
	}
	fNull.mu.Lock()
	if fNull.instances["ins_null_rec"] != docker.StateRunning || len(fNull.calls) != 0 {
		fNull.mu.Unlock()
		t.Fatalf("structurally corrupt WAL must fail closed without panic or stopping container: state=%q calls=%v", fNull.instances["ins_null_rec"], fNull.calls)
	}
	fNull.mu.Unlock()
	preservedNull, err := os.ReadFile(nullPath)
	if err != nil || string(preservedNull) != string(nullPayload) {
		t.Fatalf("structurally corrupt WAL file was modified or lost: err=%v content=%q", err, string(preservedNull))
	}

	// 8) v33 P2-8: 顶层为 "null" 的 WAL 绝不可被当成空状态，必须锁存损坏并保留原文件，后续 Stop fail-closed。
	topNullDir := t.TempDir()
	topNullPath := filepath.Join(topNullDir, opStateFileName)
	topNullBytes := []byte("null\n")
	if err := os.WriteFile(topNullPath, topNullBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	fTopNull := newFake()
	fTopNull.instances["ins_top_null"] = docker.StateRunning
	aTopNull := New(fTopNull, "test", quiet)
	aTopNull.SetStateDir(topNullDir)
	chTopNull := make(chan *tunnelv1.AgentMessage, 16)
	aTopNull.SetSender(sink{ch: chTopNull})
	aTopNull.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: "op_top_null.1", InstanceId: "ins_top_null", GraceSeconds: 5, ExpectedRunOpId: "op_wrong",
	}}})
	aTopNull.Wait()
	if res := next(t, chTopNull).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("Stop under top-level null WAL = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	fTopNull.mu.Lock()
	if fTopNull.instances["ins_top_null"] != docker.StateRunning || len(fTopNull.calls) != 0 {
		fTopNull.mu.Unlock()
		t.Fatalf("top-level null WAL must fail closed without stopping container: state=%q calls=%v", fTopNull.instances["ins_top_null"], fTopNull.calls)
	}
	fTopNull.mu.Unlock()
	if afterTopNull, err := os.ReadFile(topNullPath); err != nil || string(afterTopNull) != string(topNullBytes) {
		t.Fatalf("top-level null WAL was modified or lost: err=%v content=%q", err, string(afterTopNull))
	}

	// 9) v33 P1-4: 已停止实例带快照在同一节点重建（同一 op ID：Ensure .1 -> Delete .2 -> Ensure .3）：
	// Delete .2 绝不可把本操作 ID 标为已淘汰，替换容器 Ensure .3 必须成功启动，同时旧 Ensure .1 仍被拒绝。
	rbDir := t.TempDir()
	fRB := newFake()
	aRB := New(fRB, "test", quiet)
	aRB.SetStateDir(rbDir)
	chRB := make(chan *tunnelv1.AgentMessage, 32)
	aRB.SetSender(sink{ch: chRB})
	opRB := ids.New(ids.Operation)
	instRB := "ins_rebuild_same_node"
	aRB.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opRB + ".1", InstanceId: instRB, TenantId: "tnt_1", Image: "img:1",
	}}})
	aRB.Wait()
	aRB.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{
		OperationId: opRB + ".2", InstanceId: instRB,
	}}})
	aRB.Wait()
	for len(chRB) > 0 {
		<-chRB
	}
	aRB.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opRB + ".3", InstanceId: instRB, TenantId: "tnt_1", Image: "img:2",
	}}})
	aRB.Wait()
	if res := next(t, chRB).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("replacement Ensure .3 after same-op Ensure .1 -> Delete .2 = %+v, want Ok=true", res)
	}
	fRB.mu.Lock()
	if fRB.instances[instRB] != docker.StateRunning {
		fRB.mu.Unlock()
		t.Fatalf("rebuilt container state = %q, want running", fRB.instances[instRB])
	}
	fRB.mu.Unlock()
	for len(chRB) > 0 {
		<-chRB
	}
	aRB.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opRB + ".1", InstanceId: instRB, TenantId: "tnt_1", Image: "img:1",
	}}})
	aRB.Wait()
	if res := next(t, chRB).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("stale Ensure .1 after rebuild Ensure .3 = %+v, want ATTEMPT_SUPERSEDED", res)
	}

	// 10) v33 P1-5: 节点回滚 N-1 后旧版 Agent 执行 Ensure B（未写 WAL，磁盘 WAL 仍停在 A），升级回 v34 后：
	//   a) 无 RuntimeToken 的替身 Provider：控制面发来合法用户 Stop(expected=B)（B > A）必须成功停机；
	//   b) 带 RuntimeToken 的 Docker Provider：tokA -> tokB 变化时，淘汰旧代次 A（拒绝 stale Stop(expected=A)）且放行合法 Stop(expected=B)。
	rollDir := t.TempDir()
	fRoll := &tokenFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}
	instRoll := "ins_rollback_reupgrade"
	opRollA := ids.New(ids.Operation)
	opRollB := ids.New(ids.Operation)
	opRollStale := ids.New(ids.Operation)
	opRollUserStop := ids.New(ids.Operation)
	fRoll.tokens[instRoll] = "ctr-A@2026-12-06T10:00:00Z"
	aRoll1 := New(fRoll, "test", quiet)
	aRoll1.SetStateDir(rollDir)
	chRoll1 := make(chan *tunnelv1.AgentMessage, 16)
	aRoll1.SetSender(sink{ch: chRoll1})
	aRoll1.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opRollA + ".1", InstanceId: instRoll, TenantId: "tnt_1", Image: "img:1",
	}}})
	aRoll1.Wait()
	// 模拟 N-1 Agent 在节点回滚期间启动了新容器代次 B（不更新磁盘 WAL，仅容器 RuntimeToken 变为 ctr-B）。
	fRoll.mu.Lock()
	fRoll.instances[instRoll] = docker.StateRunning
	fRoll.tokens[instRoll] = "ctr-B@2026-12-06T10:05:00Z"
	fRoll.mu.Unlock()
	// 重新启动新版 v34 Agent 加载旧 WAL（记录的仍是 A + ctr-A）：
	aRoll2 := New(fRoll, "test", quiet)
	aRoll2.SetStateDir(rollDir)
	chRoll2 := make(chan *tunnelv1.AgentMessage, 16)
	aRoll2.SetSender(sink{ch: chRoll2})
	// 携带旧代次 A 的过期 Stop 必须因 RuntimeToken 变化淘汰 A 而被 STALE_STOP 拒绝！
	aRoll2.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opRollStale + ".1", InstanceId: instRoll, GraceSeconds: 5, ExpectedRunOpId: opRollA,
	}}})
	aRoll2.Wait()
	if res := next(t, chRoll2).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("stale Stop(expected=A) after N-1 started container B = %+v, want %s", res, provider.CodeStaleStop)
	}
	for len(chRoll2) > 0 {
		<-chRoll2
	}
	// 携带真实运行代次 B 的合法用户 Stop 必须成功停掉容器 B！
	aRoll2.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opRollUserStop + ".1", InstanceId: instRoll, GraceSeconds: 5, ExpectedRunOpId: opRollB,
	}}})
	aRoll2.Wait()
	if res := next(t, chRoll2).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("legitimate user Stop(expected=B) after N-1 rollback/reupgrade = %+v, want Ok=true", res)
	}
	fRoll.mu.Lock()
	if fRoll.instances[instRoll] != docker.StateStopped {
		fRoll.mu.Unlock()
		t.Fatalf("container after post-rollback user Stop = %q, want stopped", fRoll.instances[instRoll])
	}
	fRoll.mu.Unlock()

	// 11) v33 P2-6 + v34 P2-9: 同一毫秒内按 PostgreSQL 事务单调 fence_seq 定序：
	//   a) Ensure A(seq=1) -> Stop C(seq=3) -> 重载 WAL -> 首次收到迟到 Ensure B(seq=2)（同毫秒）必须被 fence_seq 拒绝；
	//   b) 跨控制面副本同毫秒构造：后签发的 Stop ULID 字典序小于先签发的 Ensure ULID（later_id_sorts_earlier=true），
	//      无论携带 fence_seq=2 还是混部降级 fence_seq=0，合法 Stop 均必须成功，绝不被随机熵段误判 STALE_STOP。
	sameMsDir := t.TempDir()
	fSameMs := newFake()
	instSameMs := "ins_same_ms_fence"
	msTS := uint64(time.Now().UTC().UnixMilli())
	makeSameMsOp := func(fill byte) string {
		var u ulid.ULID
		_ = u.SetTime(msTS)
		for i := 6; i < len(u); i++ {
			u[i] = fill
		}
		return "op_" + strings.ToLower(u.String())
	}
	msA := makeSameMsOp(0x10)
	msB := makeSameMsOp(0x90) // 字典序甚至晚于 msC，但权威 fence_seq=2 < 3！
	msC := makeSameMsOp(0x50)
	aMs1 := New(fSameMs, "test", quiet)
	aMs1.SetStateDir(sameMsDir)
	aMs1.SetSender(sink{ch: make(chan *tunnelv1.AgentMessage, 16)})
	aMs1.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: msA + ".1", InstanceId: instSameMs, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aMs1.Wait()
	aMs1.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: msC + ".1", InstanceId: instSameMs, GraceSeconds: 5, ExpectedRunOpId: msA, FenceSeq: 3,
	}}})
	aMs1.Wait()
	aMs2 := New(fSameMs, "test", quiet)
	aMs2.SetStateDir(sameMsDir)
	chMs2 := make(chan *tunnelv1.AgentMessage, 16)
	aMs2.SetSender(sink{ch: chMs2})
	aMs2.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: msB + ".1", InstanceId: instSameMs, TenantId: "tnt_1", Image: "img:1", FenceSeq: 2,
	}}})
	aMs2.Wait()
	if res := next(t, chMs2).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("same-ms delayed Ensure B(seq=2) after Stop C(seq=3) = %+v, want ATTEMPT_SUPERSEDED", res)
	}
	fSameMs.mu.Lock()
	if fSameMs.instances[instSameMs] != docker.StateStopped {
		fSameMs.mu.Unlock()
		t.Fatalf("container after rejected same-ms Ensure B = %q, want stopped", fSameMs.instances[instSameMs])
	}
	fSameMs.mu.Unlock()

	// b) 跨副本同毫秒：Ensure(opHigh) 后由另一副本签发 opLow < opHigh 的合法 Stop（both fenced & legacy fenceSeq=0）。
	opHigh := makeSameMsOp(0xee)
	opLow := makeSameMsOp(0x01)
	if opLow >= opHigh {
		t.Fatalf("test setup invariant: want %q < %q", opLow, opHigh)
	}
	for _, tc := range []struct {
		name     string
		seq1     uint64
		seq2     uint64
		instance string
	}{
		{name: "with_fence_seq", seq1: 1, seq2: 2, instance: "ins_same_ms_xrep_fenced"},
		{name: "legacy_zero_fence_seq", seq1: 0, seq2: 0, instance: "ins_same_ms_xrep_legacy"},
	} {
		fXR := newFake()
		aXR := New(fXR, "test", quiet)
		aXR.SetStateDir(t.TempDir())
		chXR := make(chan *tunnelv1.AgentMessage, 16)
		aXR.SetSender(sink{ch: chXR})
		aXR.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
			OperationId: opHigh + ".1", InstanceId: tc.instance, TenantId: "tnt_1", Image: "img:1", FenceSeq: tc.seq1,
		}}})
		aXR.Wait()
		for len(chXR) > 0 {
			<-chXR
		}
		aXR.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId: opLow + ".1", InstanceId: tc.instance, GraceSeconds: 5, ExpectedRunOpId: opHigh, FenceSeq: tc.seq2,
		}}})
		aXR.Wait()
		if res := next(t, chXR).GetResult(); res == nil || !res.GetOk() {
			t.Fatalf("%s: same-ms cross-replica Stop(%q < %q) = %+v, want Ok=true", tc.name, opLow, opHigh, res)
		}
		fXR.mu.Lock()
		if fXR.instances[tc.instance] != docker.StateStopped {
			fXR.mu.Unlock()
			t.Fatalf("%s: container state = %q, want stopped", tc.name, fXR.instances[tc.instance])
		}
		fXR.mu.Unlock()
	}

	// 12) v33 P2-7 + v34 P2-8: 满载 4096 淘汰已删除实例后（按实例隔离的 deletedTombstones 持久化）：
	//   a) 重载 WAL 再重放已淘汰删除实例 ins_cap_0000 的原 Ensure，必须命中墓碑并拒绝为 ATTEMPT_SUPERSEDED；
	//   b) 首次投递一个从未在该节点执行过的无关实例 ins_never_seen（即使其 opOldGen ULID 早于 ins_cap_0000 的 opNewGen），
	//      绝不可被其他已淘汰实例误伤，必须成功启动！
	aEvictedReload := New(fCap, "test", quiet)
	aEvictedReload.SetStateDir(capDir)
	chEvicted := make(chan *tunnelv1.AgentMessage, 16)
	aEvictedReload.SetSender(sink{ch: chEvicted})
	fCap.mu.Lock()
	delete(fCap.instances, "ins_cap_0000")
	fCap.mu.Unlock()
	aEvictedReload.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opNewGen + ".1", InstanceId: "ins_cap_0000", TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aEvictedReload.Wait()
	if res := next(t, chEvicted).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("replayed original Ensure on evicted purged instance = %+v, want ATTEMPT_SUPERSEDED", res)
	}
	fCap.mu.Lock()
	if st := fCap.instances["ins_cap_0000"]; st != "" {
		fCap.mu.Unlock()
		t.Fatalf("purged instance must NOT be recreated by replayed Ensure, got state=%q", st)
	}
	fCap.mu.Unlock()
	// 腾出 1 个已删除槽位，验证从未见过的无关实例 ins_never_seen 携带更早的 opOldGen ULID 可以正常首次创建！
	aEvictedReload.ops.instances["ins_cap_0001"].Deleted = true
	aEvictedReload.ops.instances["ins_cap_0001"].PendingResult = nil
	aEvictedReload.ops.instances["ins_cap_0001"].PendingStopOpID = ""
	for len(chEvicted) > 0 {
		<-chEvicted
	}
	aEvictedReload.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opOldGen + ".1", InstanceId: "ins_never_seen_earlier_op", TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aEvictedReload.Wait()
	if res := next(t, chEvicted).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("first Ensure for never-seen unrelated instance with earlier ULID = %+v, want Ok=true", res)
	}
	fCap.mu.Lock()
	if fCap.instances["ins_never_seen_earlier_op"] != docker.StateRunning {
		fCap.mu.Unlock()
		t.Fatalf("never-seen unrelated instance state = %q, want running", fCap.instances["ins_never_seen_earlier_op"])
	}
	fCap.mu.Unlock()

	// 13) v34 P1-1: 重建完成后（Ensure .1 -> Delete .2 -> Ensure .3），迟到的 Delete .2 必须被拒绝为 ATTEMPT_SUPERSEDED，
	// 绝不可调用 Provider.Delete 删除替换容器（同时覆盖带 fence_seq 与混部 fence_seq=0 两条路径）。
	for _, tc := range []struct {
		name              string
		s1, s2, s3, sLate uint64
		inst              string
	}{
		{name: "fenced", s1: 1, s2: 2, s3: 3, sLate: 2, inst: "ins_late_delete_fenced"},
		{name: "legacy_seq0", s1: 0, s2: 0, s3: 0, sLate: 0, inst: "ins_late_delete_seq0"},
	} {
		fLD := newFake()
		aLD := New(fLD, "test", quiet)
		aLD.SetStateDir(t.TempDir())
		chLD := make(chan *tunnelv1.AgentMessage, 32)
		aLD.SetSender(sink{ch: chLD})
		opLD := ids.New(ids.Operation)
		aLD.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
			OperationId: opLD + ".1", InstanceId: tc.inst, TenantId: "tnt_1", Image: "img:1", FenceSeq: tc.s1,
		}}})
		aLD.Wait()
		aLD.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{
			OperationId: opLD + ".2", InstanceId: tc.inst, FenceSeq: tc.s2,
		}}})
		aLD.Wait()
		aLD.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
			OperationId: opLD + ".3", InstanceId: tc.inst, TenantId: "tnt_1", Image: "img:2", FenceSeq: tc.s3,
		}}})
		aLD.Wait()
		for len(chLD) > 0 {
			<-chLD
		}
		fLD.mu.Lock()
		callsBeforeLateDel := len(fLD.calls)
		fLD.mu.Unlock()
		aLD.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{
			OperationId: opLD + ".2", InstanceId: tc.inst, FenceSeq: tc.sLate,
		}}})
		aLD.Wait()
		if res := next(t, chLD).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
			t.Fatalf("%s: late Delete .2 after replacement Ensure .3 = %+v, want ATTEMPT_SUPERSEDED", tc.name, res)
		}
		fLD.mu.Lock()
		if fLD.instances[tc.inst] != docker.StateRunning || len(fLD.calls) != callsBeforeLateDel {
			fLD.mu.Unlock()
			t.Fatalf("%s: late Delete .2 mutated replacement container! state=%q calls=%d want %d",
				tc.name, fLD.instances[tc.inst], len(fLD.calls), callsBeforeLateDel)
		}
		fLD.mu.Unlock()
	}

	// 14) v34 P1-4 + P1-3 防御: 受保护的 Stop（RequireDurableStopAck=true）在 Stop 前读取容器身份失败（Status 返回错误）
	// 或缺失 expected_run_op_id 时，必须 fail-closed 返回 STOP_NOT_DISPATCHED，0 次 Provider.Stop 调用且容器保持 running。
	fP4 := &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}
	aP4 := New(fP4, "test", quiet)
	aP4.SetStateDir(t.TempDir())
	chP4 := make(chan *tunnelv1.AgentMessage, 32)
	aP4.SetSender(sink{ch: chP4})
	instP4 := "ins_protected_inspect_err"
	opP4Ensure := ids.New(ids.Operation)
	fP4.tokens[instP4] = "ctr-p4"
	aP4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opP4Ensure + ".1", InstanceId: instP4, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aP4.Wait()
	for len(chP4) > 0 {
		<-chP4
	}
	fP4.mu.Lock()
	fP4.statusErr = context.DeadlineExceeded
	fP4.mu.Unlock()
	opP4Stop := ids.New(ids.Operation)
	aP4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opP4Stop + ".1", InstanceId: instP4, GraceSeconds: 5,
		ExpectedRunOpId: opP4Ensure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aP4.Wait()
	if res := next(t, chP4).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("protected Stop when pre-Stop Status fails = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	fP4.mu.Lock()
	if fP4.stopCalls != 0 || fP4.instances[instP4] != docker.StateRunning {
		fP4.mu.Unlock()
		t.Fatalf("protected Stop with Inspect error must NOT stop container: stopCalls=%d state=%q", fP4.stopCalls, fP4.instances[instP4])
	}
	fP4.statusErr = nil
	fP4.mu.Unlock()
	for len(chP4) > 0 {
		<-chP4
	}
	aP4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: ids.New(ids.Operation) + ".1", InstanceId: instP4, GraceSeconds: 5,
		ExpectedRunOpId: "", RequireDurableStopAck: true, FenceSeq: 3,
	}}})
	aP4.Wait()
	if res := next(t, chP4).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("protected Stop with empty expected_run_op_id = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	fP4.mu.Lock()
	if fP4.stopCalls != 0 {
		fP4.mu.Unlock()
		t.Fatalf("protected Stop with empty expected_run_op_id called Provider.Stop %d times, want 0", fP4.stopCalls)
	}
	fP4.mu.Unlock()

	// 15) v34 P1-5 + v35 P1-1 + v36 P1-2:
	//   a) 生产等价路径（实现 EnsureWithID + StopContainer 的 Provider，如 *docker.Provider）：
	//      Ensure B 直接从 EnsureWithID 获取并持久化不可变容器 ID ctr-B（即使 post-Ensure Status Inspect 报错亦不丢失）：
	//      - Inspect 持续报错时受保护 Stop fail-closed 返回 STOP_NOT_DISPATCHED，0 次 Stop；
	//      - 若同名容器已被替换为 ctr-C，Inspect 恢复后受保护 Stop 返回 STALE_STOP，0 次 Stop；
	//      - 当容器仍为 ctr-B 时，StopContainer 收到精确不可变容器 ID "ctr-B" 并成功停机；
	//   b) 退化路径（未实现 EnsureWithID 且 post-Ensure Inspect 失败导致 WAL 缺少 B 的容器 ID）：
	//      即便后续 Inspect 恢复并返回同名替换容器 ctr-C，受保护 Stop 绝不可停止未知实体，必须 fail-closed 返回 STOP_NOT_DISPATCHED，0 次 Stop！
	fP5 := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aP5 := New(fP5, "test", quiet)
	aP5.SetStateDir(t.TempDir())
	chP5 := make(chan *tunnelv1.AgentMessage, 32)
	aP5.SetSender(sink{ch: chP5})
	instP5 := "ins_post_ensure_inspect_fail"
	opP5A := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opP5B := ids.New(ids.Operation)
	fP5.tokens[instP5] = "ctr-A"
	aP5.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opP5A + ".1", InstanceId: instP5, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aP5.Wait()
	// Ensure B 期间新容器 ID 变为 ctr-B，但 post-Ensure Status Inspect 持续报错：EnsureWithID 仍直接记录了 ctr-B！
	fP5.mu.Lock()
	fP5.tokens[instP5] = "ctr-B"
	fP5.statusErr = errors.New("persistent docker inspect timeout")
	fP5.mu.Unlock()
	aP5.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opP5B + ".1", InstanceId: instP5, TenantId: "tnt_1", Image: "img:2", FenceSeq: 2,
	}}})
	aP5.Wait()
	for len(chP5) > 0 {
		<-chP5
	}
	// Branch (a1): Inspect 持续报错时，受保护 Stop 必须 fail-closed 返回 STOP_NOT_DISPATCHED，0 次 Stop 调用。
	aP5.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: ids.New(ids.Operation) + ".1", InstanceId: instP5, GraceSeconds: 5,
		ExpectedRunOpId: opP5B, RequireDurableStopAck: true, FenceSeq: 3,
	}}})
	aP5.Wait()
	if res := next(t, chP5).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("protected Stop while post-Ensure Inspect keeps failing = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	fP5.mu.Lock()
	if fP5.stopCalls != 0 || fP5.instances[instP5] != docker.StateRunning {
		fP5.mu.Unlock()
		t.Fatalf("protected Stop with persistent Inspect error must NOT stop container: stopCalls=%d state=%q", fP5.stopCalls, fP5.instances[instP5])
	}
	// Branch (a2): Inspect 恢复正常且容器仍为 ctr-B -> StopContainer 收到精确不可变 ID "ctr-B" 并成功停机！
	fP5.statusErr = nil
	fP5.mu.Unlock()
	for len(chP5) > 0 {
		<-chP5
	}
	aP5.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: ids.New(ids.Operation) + ".1", InstanceId: instP5, GraceSeconds: 5,
		ExpectedRunOpId: opP5B, RequireDurableStopAck: true, FenceSeq: 4,
	}}})
	aP5.Wait()
	if res := next(t, chP5).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("Stop(expected=B) after Inspect recovered = %+v, want Ok=true", res)
	}
	fP5.mu.Lock()
	if fP5.stopCalls != 1 || fP5.lastStoppedContainerID != "ctr-B" || fP5.instances[instP5] != docker.StateStopped {
		fP5.mu.Unlock()
		t.Fatalf("Stop(expected=B) must stop exact immutable ID ctr-B: stopCalls=%d lastCID=%q state=%q",
			fP5.stopCalls, fP5.lastStoppedContainerID, fP5.instances[instP5])
	}
	fP5.mu.Unlock()

	// Branch (b): 未实现 EnsureWithID 的 Provider 在 Ensure B 后 Inspect 失败（WAL 无 B 的容器 ID），
	// 随后容器被替换为 ctr-C 且 Inspect 恢复返回 ctr-C -> 受保护 Stop(expected=B) 必须 fail-closed 拒收，0 次 Stop！
	fP5NoID := &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}
	aP5NoID := New(fP5NoID, "test", quiet)
	aP5NoID.SetStateDir(t.TempDir())
	chP5NoID := make(chan *tunnelv1.AgentMessage, 32)
	aP5NoID.SetSender(sink{ch: chP5NoID})
	instP5NoID := "ins_missing_token_replaced"
	fP5NoID.tokens[instP5NoID] = "ctr-B"
	fP5NoID.statusErr = errors.New("inspect failed after ensure B")
	aP5NoID.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opP5B + ".1", InstanceId: instP5NoID, TenantId: "tnt_1", Image: "img:2", FenceSeq: 1,
	}}})
	aP5NoID.Wait()
	fP5NoID.mu.Lock()
	fP5NoID.tokens[instP5NoID] = "ctr-C" // 同名容器已被替换为 C！
	fP5NoID.statusErr = nil
	fP5NoID.mu.Unlock()
	for len(chP5NoID) > 0 {
		<-chP5NoID
	}
	aP5NoID.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: ids.New(ids.Operation) + ".1", InstanceId: instP5NoID, GraceSeconds: 5,
		ExpectedRunOpId: opP5B, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aP5NoID.Wait()
	if res := next(t, chP5NoID).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("protected Stop with unrecorded WAL token against replacement container C = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	fP5NoID.mu.Lock()
	if fP5NoID.stopCalls != 0 || fP5NoID.instances[instP5NoID] != docker.StateRunning {
		fP5NoID.mu.Unlock()
		t.Fatalf("replacement container C was stopped when WAL lacked B's container ID: stopCalls=%d state=%q", fP5NoID.stopCalls, fP5NoID.instances[instP5NoID])
	}
	fP5NoID.mu.Unlock()

	// 16) v34 P1-6: 首次 Stop(.1) 返回 TIMEOUT 且容器仍在运行，绝不可提前淘汰 LastEnsureOpBase；
	// 控制面按原运行代次重试 Stop(.2) 必须成功停机，绝不返回 STALE_STOP。
	fP6 := &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}
	aP6 := New(fP6, "test", quiet)
	aP6.SetStateDir(t.TempDir())
	chP6 := make(chan *tunnelv1.AgentMessage, 32)
	aP6.SetSender(sink{ch: chP6})
	instP6 := "ins_stop_timeout_retry"
	opP6Ensure := ids.New(ids.Operation)
	opP6Stop := ids.New(ids.Operation)
	fP6.tokens[instP6] = "ctr-p6"
	aP6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opP6Ensure + ".1", InstanceId: instP6, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aP6.Wait()
	for len(chP6) > 0 {
		<-chP6
	}
	fP6.mu.Lock()
	fP6.stopErr = context.DeadlineExceeded
	fP6.mu.Unlock()
	aP6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opP6Stop + ".1", InstanceId: instP6, GraceSeconds: 5,
		ExpectedRunOpId: opP6Ensure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aP6.Wait()
	if res := next(t, chP6).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "TIMEOUT" {
		t.Fatalf("first timed-out Stop = %+v, want TIMEOUT", res)
	}
	fP6.mu.Lock()
	if fP6.instances[instP6] != docker.StateRunning {
		fP6.mu.Unlock()
		t.Fatalf("container should still be running after timed-out Stop, got %q", fP6.instances[instP6])
	}
	fP6.stopErr = nil
	fP6.mu.Unlock()
	for len(chP6) > 0 {
		<-chP6
	}
	aP6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opP6Stop + ".2", InstanceId: instP6, GraceSeconds: 5,
		ExpectedRunOpId: opP6Ensure, RequireDurableStopAck: true, FenceSeq: 3,
	}}})
	aP6.Wait()
	if res := next(t, chP6).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("retry Stop(.2) after TIMEOUT while container remained running = %+v, want Ok=true", res)
	}
	fP6.mu.Lock()
	if fP6.stopCalls != 2 || fP6.instances[instP6] != docker.StateStopped {
		fP6.mu.Unlock()
		t.Fatalf("after Stop(.2) retry: stopCalls=%d state=%q, want (2, stopped)", fP6.stopCalls, fP6.instances[instP6])
	}
	fP6.mu.Unlock()

	// 17) v35 P1-2 + v36 P2-5: 容器处于 created、paused 或 restarting 非终态时，即便 Provider.List 返回 StateStopped+Detail="created"/"paused"/"restarting"，
	// Node Agent 的 Reconcile 与对账绝不可升级 PendingStopOpID 或签发 [stopped_attempt] 标签；
	// 仅当容器真正进入 stopped + exited 时才升级为 Ok:true 并附带标签。
	for _, transientDetail := range []string{"created", "paused", "restarting"} {
		fNonTerm := newFake()
		instNT := "ins_non_terminal_" + transientDetail
		fNonTerm.instances[instNT] = docker.StateRunning
		fNonTerm.list = func(context.Context) ([]docker.Status, error) {
			return []docker.Status{{InstanceID: instNT, State: docker.StateStopped, Detail: transientDetail}}, nil
		}
		aNT := New(fNonTerm, "test", quiet)
		aNT.SetStateDir(t.TempDir())
		chNT := make(chan *tunnelv1.AgentMessage, 16)
		aNT.SetSender(sink{ch: chNT})
		if err := aNT.ops.begin(instNT, "stop", "op_nt.1", 1); err != nil {
			t.Fatal(err)
		}
		repNT := aNT.Reconcile(ctx)
		if repNT == nil || len(repNT.GetInstances()) != 1 {
			t.Fatalf("%s: unexpected reconcile report %+v", transientDetail, repNT)
		}
		if _, tagged := provider.StopAttemptConfirmed(repNT.GetInstances()[0].GetDetail()); tagged {
			t.Fatalf("%s: non-terminal state MUST NOT emit stopped_attempt tag: %q", transientDetail, repNT.GetInstances()[0].GetDetail())
		}
		if len(chNT) != 0 {
			t.Fatalf("%s: non-terminal state MUST NOT promote PendingStopOpID to Ok replay, got %d msgs", transientDetail, len(chNT))
		}
		if aNT.ops.instances[instNT].PendingStopOpID != "op_nt.1" {
			t.Fatalf("%s: PendingStopOpID should remain pending, got %q", transientDetail, aNT.ops.instances[instNT].PendingStopOpID)
		}
		// 容器真正 exited 后，Reconcile 必须立即升级 PendingStopOpID 为 Ok:true 并附带标签。
		fNonTerm.list = func(context.Context) ([]docker.Status, error) {
			return []docker.Status{{InstanceID: instNT, State: docker.StateStopped, Detail: "exited (exit 0)"}}, nil
		}
		repExited := aNT.Reconcile(ctx)
		tag, ok := provider.StopAttemptConfirmed(repExited.GetInstances()[0].GetDetail())
		if !ok || tag != "op_nt.1" {
			t.Fatalf("%s -> exited: want [stopped_attempt=op_nt.1], got detail=%q", transientDetail, repExited.GetInstances()[0].GetDetail())
		}
		if promoted := next(t, chNT).GetResult(); promoted == nil || !promoted.GetOk() || promoted.GetOperationId() != "op_nt.1" {
			t.Fatalf("%s -> exited: promoted replay = %+v, want Ok=true op_nt.1", transientDetail, promoted)
		}
	}

	// 18) v35 P2-6: 满载容量边界（0 个存活实例、4096 个已删除记录、65536 个删除墓碑，含无 tombstone_order 的 v35 WAL 重载）：
	// 节点重启后首次接收全新实例 Ensure 必须成功（FIFO 淘汰最旧墓碑并迁入 1 条已删除记录），同时仍拦截较新墓碑的旧命令重放，
	// 且若 WAL 写入失败必须完整回滚 tombstone 与 tombstoneOrder。
	tombDir := t.TempDir()
	fTomb := newFake()
	aTomb1 := New(fTomb, "test", quiet)
	aTomb1.SetStateDir(tombDir)
	for i := 0; i < maxTrackedInstances; i++ {
		id := fmt.Sprintf("ins_del_active_%04d", i)
		aTomb1.ops.instances[id] = &instanceOpRecord{
			Deleted:        true,
			MaxFenceSeq:    uint64(100000 + i),
			LastOpBase:     opNewGen,
			MaxAttemptByOp: map[string]int64{opNewGen: 1},
			OpOrder:        []string{opNewGen},
		}
		aTomb1.ops.order = append(aTomb1.ops.order, id)
	}
	for i := 0; i < maxDeletedTombstones; i++ {
		id := fmt.Sprintf("ins_tomb_%05d", i)
		aTomb1.ops.deletedTombstones[id] = deletedTombstone{
			MaxFenceSeq: uint64(i + 1),
			LastOpBase:  opNewGen,
			LastAttempt: 1,
		}
	}
	// 故意不填充 tombstoneOrder（模拟从 v35 WAL 升级加载），持久化后由新实例重载。
	if err := aTomb1.ops.persistLocked(); err != nil {
		t.Fatalf("persist full tombstone boundary WAL: %v", err)
	}
	aTomb2 := New(fTomb, "test", quiet)
	aTomb2.SetStateDir(tombDir)
	chTomb2 := make(chan *tunnelv1.AgentMessage, 16)
	aTomb2.SetSender(sink{ch: chTomb2})
	// 先验证 WAL 写入失败时的原子回滚（不丢弃最旧墓碑，也不错乱顺序）。
	tombBlocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(tombBlocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	origTombPath := aTomb2.ops.statePath
	aTomb2.ops.statePath = filepath.Join(tombBlocker, opStateFileName)
	if err := aTomb2.ops.begin("ins_brand_new_fail", "ensure", opNewGen+".1", 1); err == nil {
		t.Fatal("expected persist failure during full tombstone eviction")
	}
	if len(aTomb2.ops.deletedTombstones) != maxDeletedTombstones || len(aTomb2.ops.tombstoneOrder) != maxDeletedTombstones {
		t.Fatalf("tombstone rollback sizes = (%d, %d), want (%d, %d)",
			len(aTomb2.ops.deletedTombstones), len(aTomb2.ops.tombstoneOrder), maxDeletedTombstones, maxDeletedTombstones)
	}
	if _, keptOldest := aTomb2.ops.deletedTombstones["ins_tomb_00000"]; !keptOldest {
		t.Fatal("failed WAL write rollback must restore popped oldest tombstone ins_tomb_00000")
	}
	aTomb2.ops.statePath = origTombPath

	// WAL 正常可写时：空节点（0 存活、4096 已删除、65536 墓碑）接收全新实例 Ensure 必须成功！
	aTomb2.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opOldGen + ".1", InstanceId: "ins_brand_new_after_cap", TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aTomb2.Wait()
	if res := next(t, chTomb2).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("first Ensure on empty node at 4096 deleted + 65536 tombstones = %+v, want Ok=true", res)
	}
	fTomb.mu.Lock()
	if fTomb.instances["ins_brand_new_after_cap"] != docker.StateRunning {
		fTomb.mu.Unlock()
		t.Fatalf("new instance state = %q, want running", fTomb.instances["ins_brand_new_after_cap"])
	}
	fTomb.mu.Unlock()
	if len(aTomb2.ops.deletedTombstones) != maxDeletedTombstones || len(aTomb2.ops.tombstoneOrder) != maxDeletedTombstones {
		t.Fatalf("post-eviction tombstone count = (%d, %d), want (%d, %d)",
			len(aTomb2.ops.deletedTombstones), len(aTomb2.ops.tombstoneOrder), maxDeletedTombstones, maxDeletedTombstones)
	}
	// 刚淘汰进墓碑的 ins_del_active_0000 以及较新墓碑 ins_tomb_65535 仍必须拦住旧 Ensure 重放。
	for len(chTomb2) > 0 {
		<-chTomb2
	}
	aTomb2.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opNewGen + ".1", InstanceId: "ins_del_active_0000", TenantId: "tnt_1", Image: "img:1", FenceSeq: 100000,
	}}})
	aTomb2.Wait()
	if res := next(t, chTomb2).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("replayed Ensure on newly-evicted deleted instance = %+v, want ATTEMPT_SUPERSEDED", res)
	}

	// 19) v36 P1-3: 节点重启后，WAL 保留 PendingStopOpID 但目标容器已从 Docker List 中消失（Status 返回 missing）：
	// Reconcile 必须单独 Inspect 该实例，把明确的 missing 升级为对应尝试的 Ok:true 回执立即重放，并在对账状态上附带 [stopped_attempt] 标签。
	missDir := t.TempDir()
	fMiss := newFake()
	instMiss := "ins_missing_after_pending_stop"
	aMiss1 := New(fMiss, "test", quiet)
	aMiss1.SetStateDir(missDir)
	if err := aMiss1.ops.begin(instMiss, "stop", "op_miss.1", 5); err != nil {
		t.Fatalf("persist pending stop for missing container: %v", err)
	}
	// 容器已消失（不在 fMiss.instances 中，因此 List 返回空且 Status 返回 StateMissing）。
	aMiss2 := New(fMiss, "test", quiet)
	aMiss2.SetStateDir(missDir)
	chMiss := make(chan *tunnelv1.AgentMessage, 16)
	aMiss2.SetSender(sink{ch: chMiss})
	repMiss := aMiss2.Reconcile(ctx)
	if repMiss == nil || len(repMiss.GetInstances()) != 1 {
		t.Fatalf("Reconcile for missing container with pending stop = %+v, want 1 tagged missing status", repMiss)
	}
	missSt := repMiss.GetInstances()[0]
	if tag, ok := provider.StopAttemptConfirmed(missSt.GetDetail()); missSt.GetState() != docker.StateMissing || !ok || tag != "op_miss.1" {
		t.Fatalf("missing container reconcile status = %+v, want missing + [stopped_attempt=op_miss.1]", missSt)
	}
	if replayedMiss := next(t, chMiss).GetResult(); replayedMiss == nil || !replayedMiss.GetOk() || replayedMiss.GetOperationId() != "op_miss.1" {
		t.Fatalf("Reconcile replayed result for missing container = %+v, want Ok=true op_miss.1", replayedMiss)
	}
	if aMiss2.ops.instances[instMiss].PendingStopOpID != "" {
		t.Fatalf("PendingStopOpID must be cleared after missing confirmation, got %q", aMiss2.ops.instances[instMiss].PendingStopOpID)
	}

	// 20) v36 P2-7 + v37 P2-5: WAL 持久化必须在 Rename 前同步临时文件、在 Rename 后同步父目录；
	//   a) 瞬态目录同步失败（第 1 次失败，恢复旧 WAL 后第 2 次成功）：旧 WAL 被持久恢复，内存与磁盘均回滚且不锁存损坏，
	//      受保护 Stop fail-closed 返回 STOP_NOT_DISPATCHED、0 次 Provider.Stop，重启前后均无待确认 Stop；
	//   b) 持续目录同步失败（提交与恢复的目录同步均失败）：锁存不确定提交（corrupted=true），返回 STATE_PERSIST_ERROR（绝不回报 STOP_NOT_DISPATCHED），
	//      0 次 Provider.Stop，且恢复 Rename 已移除未派发的 PendingStopOpID，重启后 Reconcile 0 次误确认。
	syncDir := t.TempDir()
	fSync := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aSync := New(fSync, "test", quiet)
	aSync.SetStateDir(syncDir)
	chSync := make(chan *tunnelv1.AgentMessage, 16)
	aSync.SetSender(sink{ch: chSync})
	instSync := "ins_wal_dir_sync"
	opSyncEnsure := ids.New(ids.Operation)
	fSync.tokens[instSync] = "ctr-sync"
	aSync.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opSyncEnsure + ".1", InstanceId: instSync, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aSync.Wait()
	for len(chSync) > 0 {
		<-chSync
	}
	var dirSyncCalls int
	aSync.ops.syncDirFn = func(string) error {
		dirSyncCalls++
		if dirSyncCalls == 1 {
			return errors.New("injected transient fsync dir EIO")
		}
		return nil
	}
	aSync.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: ids.New(ids.Operation) + ".1", InstanceId: instSync, GraceSeconds: 5,
		ExpectedRunOpId: opSyncEnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aSync.Wait()
	if res := next(t, chSync).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("protected Stop when transient WAL dir sync fails (durably restored) = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	fSync.mu.Lock()
	if dirSyncCalls != 5 || fSync.stopCalls != 0 || fSync.instances[instSync] != docker.StateRunning {
		fSync.mu.Unlock()
		t.Fatalf("transient WAL dir sync failure must restore WAL and block Provider.Stop: dirSyncCalls=%d stopCalls=%d state=%q",
			dirSyncCalls, fSync.stopCalls, fSync.instances[instSync])
	}
	fSync.mu.Unlock()
	if aSync.ops.corrupted || len(aSync.ops.pendingStopInstanceIDs()) != 0 {
		t.Fatalf("after durable WAL restore: corrupted=%v pending=%v, want false & empty", aSync.ops.corrupted, aSync.ops.pendingStopInstanceIDs())
	}
	aSyncRestart1 := New(fSync, "test", quiet)
	aSyncRestart1.SetStateDir(syncDir)
	if pend := aSyncRestart1.ops.pendingStopInstanceIDs(); len(pend) != 0 {
		t.Fatalf("restarted node after durable WAL restore must have 0 pending stops, got %v", pend)
	}
	for len(chSync) > 0 {
		<-chSync
	}

	// (20b) 持续目录同步失败：绝不回报 STOP_NOT_DISPATCHED（按不确定提交锁存 corrupted），且重启后无未派发 PendingStopOpID。
	dirSyncCalls = 0
	aSync.ops.syncDirFn = func(string) error {
		dirSyncCalls++
		return errors.New("injected persistent fsync dir EIO")
	}
	aSync.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: ids.New(ids.Operation) + ".1", InstanceId: instSync, GraceSeconds: 5,
		ExpectedRunOpId: opSyncEnsure, RequireDurableStopAck: true, FenceSeq: 3,
	}}})
	aSync.Wait()
	if res := next(t, chSync).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("protected Stop when persistent WAL dir sync fails = %+v, want STATE_PERSIST_ERROR (uncertain commit)", res)
	}
	fSync.mu.Lock()
	if dirSyncCalls != 2 || fSync.stopCalls != 0 || fSync.instances[instSync] != docker.StateRunning {
		fSync.mu.Unlock()
		t.Fatalf("persistent WAL dir sync failure must block Provider.Stop: dirSyncCalls=%d stopCalls=%d state=%q",
			dirSyncCalls, fSync.stopCalls, fSync.instances[instSync])
	}
	fSync.mu.Unlock()
	if !aSync.ops.corrupted {
		t.Fatal("persistent post-rename dir sync failure must latch corrupted=true (uncertain commit)")
	}
	aSyncRestart2 := New(fSync, "test", quiet)
	aSyncRestart2.SetStateDir(syncDir)
	chSyncR2 := make(chan *tunnelv1.AgentMessage, 8)
	aSyncRestart2.SetSender(sink{ch: chSyncR2})
	if pend := aSyncRestart2.ops.pendingStopInstanceIDs(); len(pend) != 0 {
		t.Fatalf("restarted node after persistent dir sync failure must NOT load undispatched stop, got %v", pend)
	}
	fSync.mu.Lock()
	fSync.instances[instSync] = docker.StateStopped
	fSync.mu.Unlock()
	repSyncR2 := aSyncRestart2.Reconcile(ctx)
	if repSyncR2 == nil || len(repSyncR2.GetInstances()) != 1 {
		t.Fatalf("reconcile after persistent dir sync restart = %+v", repSyncR2)
	}
	if tag, ok := provider.StopAttemptConfirmed(repSyncR2.GetInstances()[0].GetDetail()); ok {
		t.Fatalf("reconcile after persistent dir sync failure must NOT certify undispatched stop, got tag=%q", tag)
	}
	if len(chSyncR2) != 0 {
		t.Fatalf("reconcile after persistent dir sync failure must emit 0 replay acks, got %d", len(chSyncR2))
	}

	// (20c) v38 P2-5: 主 WAL Rename 后目录同步失败且目录变只读导致恢复写同时失败：
	//       实时节点回报 STATE_PERSIST_ERROR、0 次 Provider.Stop；.tx 回滚备份仍留盘，
	//       重启时目录仍只读则锁存 corrupted=true（0 次确认），恢复可写后重启自动回滚旧 WAL（0 次确认）。
	txFailDir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(txFailDir, 0o700) }) //nolint:gosec // 恢复测试临时目录权限
	fTxFail := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aTxFail := New(fTxFail, "test", quiet)
	aTxFail.SetStateDir(txFailDir)
	chTxFail := make(chan *tunnelv1.AgentMessage, 16)
	aTxFail.SetSender(sink{ch: chTxFail})
	instTxFail := "ins_tx_restore_fail"
	opTxEnsure := ids.New(ids.Operation)
	fTxFail.tokens[instTxFail] = "ctr-tx-fail"
	aTxFail.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opTxEnsure + ".1", InstanceId: instTxFail, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aTxFail.Wait()
	for len(chTxFail) > 0 {
		<-chTxFail
	}
	var txSyncCount int
	aTxFail.ops.syncDirFn = func(dir string) error {
		txSyncCount++
		if txSyncCount == 1 {
			return nil // Phase 1 (.tx 备份同步) 成功
		}
		// Phase 2（主 WAL Rename 后）目录同步失败且目录变为只读，令紧随其后的恢复写也失败！
		_ = os.Chmod(dir, 0o500) //nolint:gosec // 测试注入只读目录故障
		return errors.New("injected post-rename dir sync EIO with read-only dir")
	}
	aTxFail.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: ids.New(ids.Operation) + ".1", InstanceId: instTxFail, GraceSeconds: 5,
		ExpectedRunOpId: opTxEnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aTxFail.Wait()
	if res := next(t, chTxFail).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("protected Stop when post-rename sync + restore write both fail = %+v, want STATE_PERSIST_ERROR", res)
	}
	fTxFail.mu.Lock()
	if fTxFail.stopCalls != 0 || fTxFail.instances[instTxFail] != docker.StateRunning {
		fTxFail.mu.Unlock()
		t.Fatalf("post-rename sync + restore failure must NOT call Provider.Stop: stopCalls=%d state=%q", fTxFail.stopCalls, fTxFail.instances[instTxFail])
	}
	fTxFail.instances[instTxFail] = docker.StateStopped
	fTxFail.mu.Unlock()
	// 重启 #1（目录仍为只读 0500）：发现未提交 .tx 且无法恢复，必须锁存 corrupted=true，Reconcile 0 次误确认。
	aTxRO := New(fTxFail, "test", quiet)
	aTxRO.SetStateDir(txFailDir)
	chTxRO := make(chan *tunnelv1.AgentMessage, 8)
	aTxRO.SetSender(sink{ch: chTxRO})
	if !aTxRO.ops.corrupted || len(aTxRO.ops.pendingStopInstanceIDs()) != 0 {
		t.Fatalf("restarted node with uncommitted .tx on read-only dir: corrupted=%v pending=%v, want true & empty",
			aTxRO.ops.corrupted, aTxRO.ops.pendingStopInstanceIDs())
	}
	repTxRO := aTxRO.Reconcile(ctx)
	if repTxRO == nil || len(repTxRO.GetInstances()) != 1 {
		t.Fatalf("reconcile on read-only restart = %+v", repTxRO)
	}
	if tag, ok := provider.StopAttemptConfirmed(repTxRO.GetInstances()[0].GetDetail()); ok || len(chTxRO) != 0 {
		t.Fatalf("read-only restart must NOT resurrect undispatched stop: tag=%q acks=%d", tag, len(chTxRO))
	}
	// 重启 #2（运维恢复目录写权限 0700）：自动从 .tx 回滚旧 WAL 并清理 .tx，0 次误确认且无 PendingStopOpID。
	if err := os.Chmod(txFailDir, 0o700); err != nil { //nolint:gosec // 恢复测试临时目录权限
		t.Fatal(err)
	}
	aTxRW := New(fTxFail, "test", quiet)
	aTxRW.SetStateDir(txFailDir)
	chTxRW := make(chan *tunnelv1.AgentMessage, 8)
	aTxRW.SetSender(sink{ch: chTxRW})
	if aTxRW.ops.corrupted || len(aTxRW.ops.pendingStopInstanceIDs()) != 0 {
		t.Fatalf("restarted node after .tx rollback on writable dir: corrupted=%v pending=%v, want false & empty",
			aTxRW.ops.corrupted, aTxRW.ops.pendingStopInstanceIDs())
	}
	repTxRW := aTxRW.Reconcile(ctx)
	if repTxRW == nil || len(repTxRW.GetInstances()) != 1 {
		t.Fatalf("reconcile after .tx rollback = %+v", repTxRW)
	}
	if tag, ok := provider.StopAttemptConfirmed(repTxRW.GetInstances()[0].GetDetail()); ok || len(chTxRW) != 0 {
		t.Fatalf("writable restart after .tx rollback must NOT certify undispatched stop: tag=%q acks=%d", tag, len(chTxRW))
	}

	// 21) v37 P1-1: 受保护 Docker Stop 在最终派发点必须具备 expected_run_op_id -> 不可变容器 ID 的精确绑定，
	//     即使 WAL 中曾记录更早代次令牌且 reconcileRuntimeToken 清除了旧令牌（或 expectedRunOpID 晚于旧令牌），
	//     也绝不可回退到按可变容器名执行的 Provider.Stop（0 次 Stop、0 次 StopContainer）。
	makeULIDOpAt := func(ms uint64, fill byte) string {
		var u ulid.ULID
		_ = u.SetTime(ms)
		for i := 6; i < len(u); i++ {
			u[i] = fill
		}
		return "op_" + strings.ToLower(u.String())
	}
	nowMS := uint64(time.Now().UTC().UnixMilli()) //nolint:gosec // 当前时间戳必为正数
	fNoFallback := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aNoFallback := New(fNoFallback, "test", quiet)
	chNoFallback := make(chan *tunnelv1.AgentMessage, 16)
	aNoFallback.SetSender(sink{ch: chNoFallback})
	instNF := "ins_no_name_fallback"
	opNFRunA := makeULIDOpAt(nowMS, 0x10)
	opNFRunB := makeULIDOpAt(nowMS+10, 0x20)
	opNFStop1 := makeULIDOpAt(nowMS+20, 0x30)
	opNFStop2 := makeULIDOpAt(nowMS+30, 0x40)
	fNoFallback.tokens[instNF] = "ctr-run-A"
	aNoFallback.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opNFRunA + ".1", InstanceId: instNF, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aNoFallback.Wait()
	for len(chNoFallback) > 0 {
		<-chNoFallback
	}
	// Sub-case (a): 实机容器仍为 ctr-run-A，但受保护 Stop 声明 expectedRunOpID = opNFRunB（WAL 无 B 的容器 ID 绑定）-> fail-closed 拒收，0 次停机。
	aNoFallback.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opNFStop1 + ".1", InstanceId: instNF, GraceSeconds: 5,
		ExpectedRunOpId: opNFRunB, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aNoFallback.Wait()
	if res := next(t, chNoFallback).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("protected Stop with unbound newer expected_run_op_id (same token) = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	for len(chNoFallback) > 0 {
		<-chNoFallback
	}
	// Sub-case (b): 实机容器已被外部/旧版替换为 ctr-run-B -> reconcileRuntimeToken 清除 ctr-run-A -> runtimeTokenFor(inst, B)=="" ->
	// 最终派发点必须 fail-closed 返回 STOP_NOT_DISPATCHED，绝不回退按容器名 Stop，ctr-run-B 保持运行！
	fNoFallback.mu.Lock()
	fNoFallback.tokens[instNF] = "ctr-run-B"
	fNoFallback.mu.Unlock()
	aNoFallback.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opNFStop2 + ".1", InstanceId: instNF, GraceSeconds: 5,
		ExpectedRunOpId: opNFRunB, RequireDurableStopAck: true, FenceSeq: 3,
	}}})
	aNoFallback.Wait()
	if res := next(t, chNoFallback).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("protected Stop after reconcile cleared old token = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	fNoFallback.mu.Lock()
	if fNoFallback.stopCalls != 0 || fNoFallback.lastStoppedContainerID != "" || fNoFallback.instances[instNF] != docker.StateRunning {
		fNoFallback.mu.Unlock()
		t.Fatalf("protected Stop without exact run->container binding must make 0 stop calls: stopCalls=%d lastCID=%q state=%q",
			fNoFallback.stopCalls, fNoFallback.lastStoppedContainerID, fNoFallback.instances[instNF])
	}
	fNoFallback.mu.Unlock()

	// 22) v37 P1-2: 明确拒收的 Stop（STALE_STOP / STOP_NOT_DISPATCHED）必须在同一 WAL 写入中持久化拒收结果并撤回匹配的 PendingStopOpID，
	//     防止后续 Reconcile 观察到 exited 把 STALE_STOP 反转成 Ok=true；同时保留更早一次真正未决的 Stop（如 TIMEOUT）以便后续对账收敛。
	staleDir := t.TempDir()
	fStale := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aStale := New(fStale, "test", quiet)
	aStale.SetStateDir(staleDir)
	chStale := make(chan *tunnelv1.AgentMessage, 16)
	aStale.SetSender(sink{ch: chStale})
	instStale := "ins_stale_stop_no_promote"
	opStaleEnsure := makeULIDOpAt(nowMS, 0x50)
	opStaleAttempt := makeULIDOpAt(nowMS+10, 0x51)
	fStale.tokens[instStale] = "ctr-stale"
	aStale.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opStaleEnsure + ".1", InstanceId: instStale, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aStale.Wait()
	for len(chStale) > 0 {
		<-chStale
	}
	// (22a) 单次 StopContainer 返回 ErrStaleStop：必须清除 PendingStopOpID，后续 exited 对账绝不升级为 Ok=true 也不写 stopped_attempt 标签。
	fStale.mu.Lock()
	fStale.stopErr = fmt.Errorf("%w: container ctr-stale replaced by ctr-new", provider.ErrStaleStop)
	fStale.mu.Unlock()
	aStale.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opStaleAttempt + ".1", InstanceId: instStale, GraceSeconds: 5,
		ExpectedRunOpId: opStaleEnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aStale.Wait()
	if res := next(t, chStale).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("StopContainer ErrStaleStop result = %+v, want %s", res, provider.CodeStaleStop)
	}
	for len(chStale) > 0 {
		<-chStale
	}
	if pend := aStale.ops.pendingStopInstanceIDs(); len(pend) != 0 {
		t.Fatalf("STALE_STOP must retire its matching PendingStopOpID, got %v", pend)
	}
	// 容器随后 exited，节点重启后对账绝不能把 STALE_STOP 反转为 Ok=true。
	fStale.mu.Lock()
	fStale.instances[instStale] = docker.StateStopped
	fStale.mu.Unlock()
	aStaleReload := New(fStale, "test", quiet)
	aStaleReload.SetStateDir(staleDir)
	chStaleReload := make(chan *tunnelv1.AgentMessage, 16)
	aStaleReload.SetSender(sink{ch: chStaleReload})
	repStale := aStaleReload.Reconcile(ctx)
	if repStale == nil || len(repStale.GetInstances()) != 1 {
		t.Fatalf("Reconcile after STALE_STOP = %+v", repStale)
	}
	if tag, ok := provider.StopAttemptConfirmed(repStale.GetInstances()[0].GetDetail()); ok {
		t.Fatalf("Reconcile must NOT tag definitively rejected STALE_STOP as stopped_attempt, got %q", tag)
	}
	for _, item := range aStaleReload.ops.snapshotReplay(true) {
		if item.res.GetOperationId() == opStaleAttempt+".1" && (item.res.GetOk() || item.res.GetErrorCode() != provider.CodeStaleStop) {
			t.Fatalf("replayed result after Reconcile = %+v, want Ok=false %s", item.res, provider.CodeStaleStop)
		}
	}
	// (22b) 更早一次真正未决的 Stop（.1 超时）随后紧跟 .2 返回 ErrStopNotDispatched：.2 撤回自身同时保留 .1，容器退出后对账确认 .1。
	tPrior := newOpTracker()
	if err := tPrior.begin("ins_prior", "stop", "op_prior.1", 10); err != nil {
		t.Fatal(err)
	}
	if err := tPrior.record("ins_prior", "stop", "op_prior.1", 10, &tunnelv1.OperationResult{
		OperationId: "op_prior.1", Ok: false, ErrorCode: "TIMEOUT", Message: "deadline exceeded",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tPrior.begin("ins_prior", "stop", "op_prior.2", 11); err != nil {
		t.Fatal(err)
	}
	if err := tPrior.record("ins_prior", "stop", "op_prior.2", 11, &tunnelv1.OperationResult{
		OperationId: "op_prior.2", Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "rejected",
	}); err != nil {
		t.Fatal(err)
	}
	if got := tPrior.instances["ins_prior"].PendingStopOpID; got != "op_prior.1" {
		t.Fatalf("retiring rejected .2 must restore genuinely unresolved .1, got PendingStopOpID=%q", got)
	}
	if prev := tPrior.completedStop("ins_prior", "op_prior.2"); prev == nil || prev.GetOk() || prev.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("completedStop(.2) = %+v, want cached %s", prev, provider.CodeStopNotDispatched)
	}
	tagPrior, promotedPrior := tPrior.reconcileStopped("ins_prior", docker.StateStopped, "exited", "")
	if tagPrior != "op_prior.1" || promotedPrior == nil || !promotedPrior.GetOk() || promotedPrior.GetOperationId() != "op_prior.1" {
		t.Fatalf("reconcileStopped must certify preserved .1, got tag=%q promoted=%+v", tagPrior, promotedPrior)
	}

	// 23) v37 P1-3: SSH（systemd）实例在节点重启后的停机确认：deactivating 仍为过渡态不得确认，inactive 为终态必须确认并重放 Ok=true。
	sshDir := t.TempDir()
	aSSH1 := New(newFake(), "test", quiet)
	aSSH1.SetStateDir(sshDir)
	instSSH := "ins_ssh_systemd"
	if err := aSSH1.ops.begin(instSSH, "stop", "op_ssh_restart.1", 1); err != nil {
		t.Fatalf("persist pending ssh stop: %v", err)
	}
	fSSH := &detailFakeProvider{fakeProvider: newFake(), detail: "deactivating"}
	fSSH.instances[instSSH] = docker.StateStopped
	aSSH2 := New(fSSH, "test", quiet)
	aSSH2.SetStateDir(sshDir)
	chSSH := make(chan *tunnelv1.AgentMessage, 16)
	aSSH2.SetSender(sink{ch: chSSH})
	repSSHDeact := aSSH2.Reconcile(ctx)
	if repSSHDeact == nil || len(repSSHDeact.GetInstances()) != 1 {
		t.Fatalf("Reconcile during systemd deactivating = %+v", repSSHDeact)
	}
	if tag, ok := provider.StopAttemptConfirmed(repSSHDeact.GetInstances()[0].GetDetail()); ok {
		t.Fatalf("systemd deactivating must NOT confirm stop, got tag=%q", tag)
	}
	if aSSH2.ops.instances[instSSH].PendingStopOpID != "op_ssh_restart.1" || len(chSSH) != 0 {
		t.Fatalf("systemd deactivating must leave stop pending with 0 acks: pending=%q sent=%d",
			aSSH2.ops.instances[instSSH].PendingStopOpID, len(chSSH))
	}
	fSSH.mu.Lock()
	fSSH.detail = "inactive"
	fSSH.mu.Unlock()
	repSSHInactive := aSSH2.Reconcile(ctx)
	if repSSHInactive == nil || len(repSSHInactive.GetInstances()) != 1 {
		t.Fatalf("Reconcile after systemd inactive = %+v", repSSHInactive)
	}
	if tag, ok := provider.StopAttemptConfirmed(repSSHInactive.GetInstances()[0].GetDetail()); !ok || tag != "op_ssh_restart.1" {
		t.Fatalf("systemd inactive must confirm stop tag op_ssh_restart.1, got detail=%q", repSSHInactive.GetInstances()[0].GetDetail())
	}
	if replayedSSH := next(t, chSSH).GetResult(); replayedSSH == nil || !replayedSSH.GetOk() || replayedSSH.GetOperationId() != "op_ssh_restart.1" {
		t.Fatalf("systemd inactive Reconcile replayed result = %+v, want Ok=true op_ssh_restart.1", replayedSSH)
	}
	// (23b) SSH（systemd）TimeoutStopSec/SIGKILL 或非零退出进入 ActiveState=failed 终态也必须确认停机，而 unknown 不得确认。
	if err := aSSH2.ops.begin(instSSH, "stop", "op_ssh_failed.1", 2); err != nil {
		t.Fatal(err)
	}
	fSSH.mu.Lock()
	fSSH.detail = "unknown"
	fSSH.mu.Unlock()
	repSSHUnknown := aSSH2.Reconcile(ctx)
	if repSSHUnknown == nil || len(repSSHUnknown.GetInstances()) != 1 {
		t.Fatalf("Reconcile during unknown detail = %+v", repSSHUnknown)
	}
	if tag, ok := provider.StopAttemptConfirmed(repSSHUnknown.GetInstances()[0].GetDetail()); ok {
		t.Fatalf("unknown detail must NOT confirm stop, got tag=%q", tag)
	}
	fSSH.mu.Lock()
	fSSH.detail = "failed"
	fSSH.mu.Unlock()
	repSSHFailed := aSSH2.Reconcile(ctx)
	if repSSHFailed == nil || len(repSSHFailed.GetInstances()) != 1 {
		t.Fatalf("Reconcile after systemd failed = %+v", repSSHFailed)
	}
	if tag, ok := provider.StopAttemptConfirmed(repSSHFailed.GetInstances()[0].GetDetail()); !ok || tag != "op_ssh_failed.1" {
		t.Fatalf("systemd failed terminal state must confirm stop tag op_ssh_failed.1, got detail=%q", repSSHFailed.GetInstances()[0].GetDetail())
	}
	if replayedSSHFailed := next(t, chSSH).GetResult(); replayedSSHFailed == nil || !replayedSSHFailed.GetOk() || replayedSSHFailed.GetOperationId() != "op_ssh_failed.1" {
		t.Fatalf("systemd failed Reconcile replayed result = %+v, want Ok=true op_ssh_failed.1", replayedSSHFailed)
	}

	// 24) v37 P2-6: Reconcile 对缺失待确认 Stop 实例的补查必须共享统一截止时间，不得在剩余 4s 时再延长 6s；
	//     预算耗尽时立即停止扫描，未检查的实例留在 WAL 中交由下一轮对账继续确认。
	fBudget := &budgetObservingProvider{fakeProvider: newFake(), statusDelay: 0}
	aBudget := New(fBudget, "test", quiet)
	for _, id := range []string{"ins_budget_1", "ins_budget_2", "ins_budget_3"} {
		if err := aBudget.ops.begin(id, "stop", "op_"+id+".1", 1); err != nil {
			t.Fatal(err)
		}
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
			t.Fatalf("missing inspection #%d deadline %v extended past shared reconcile deadline %v", i, dl, wantDeadline)
		}
	}
	fBudget.mu.Unlock()

	// 预算在第一个慢 Status 耗尽时：停止检查剩余缺失实例，保留它们在 WAL 中等待下一轮对账完成。
	fSlowBudget := &budgetObservingProvider{fakeProvider: newFake(), listDelay: 40 * time.Millisecond, statusDelay: 90 * time.Millisecond}
	aSlowBudget := New(fSlowBudget, "test", quiet)
	for _, id := range []string{"ins_slow_1", "ins_slow_2", "ins_slow_3"} {
		if err := aSlowBudget.ops.begin(id, "stop", "op_"+id+".1", 1); err != nil {
			t.Fatal(err)
		}
	}
	tightCtx, tightCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	_ = aSlowBudget.Reconcile(tightCtx)
	tightCancel()
	fSlowBudget.mu.Lock()
	inspectedFirstPass := len(fSlowBudget.statusOrder)
	fSlowBudget.mu.Unlock()
	if inspectedFirstPass >= 3 {
		t.Fatalf("exhausted reconcile budget must stop scanning early, inspected=%d want < 3", inspectedFirstPass)
	}
	remaining := aSlowBudget.ops.pendingStopInstanceIDs()
	if len(remaining) == 0 {
		t.Fatal("uninspected pending stop entries must be retained in WAL for next reconcile pass")
	}
	// 下一轮充足预算对账将剩余条目全部收敛完成。
	fSlowBudget.mu.Lock()
	fSlowBudget.listDelay = 0
	fSlowBudget.statusDelay = 0
	fSlowBudget.mu.Unlock()
	_ = aSlowBudget.Reconcile(ctx)
	if still := aSlowBudget.ops.pendingStopInstanceIDs(); len(still) != 0 {
		t.Fatalf("next reconcile pass must drain all retained pending stops, remaining=%v", still)
	}

	// 25) v38 P1-1: 在途 Stop 执行期间（StopContainer 尚未返回），并发 Reconcile 即使观察到 exited 也绝不能抢先确认 Ok=true 或写 LastStoppedOpID；
	//     随后 StopContainer 返回 ErrStaleStop 时，仅产生一条 STALE_STOP 结果且 LastStoppedOpID 为空。
	inFlightStarted := make(chan struct{})
	inFlightRelease := make(chan struct{})
	fInFlight := &blockingStopProvider{
		idAwareFakeProvider: &idAwareFakeProvider{
			faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}},
		},
		started: inFlightStarted,
		release: inFlightRelease,
		errOut:  fmt.Errorf("%w: container replaced during stop", provider.ErrStaleStop),
	}
	aInFlight := New(fInFlight, "test", quiet)
	chInFlight := make(chan *tunnelv1.AgentMessage, 16)
	aInFlight.SetSender(sink{ch: chInFlight})
	instIF := "ins_inflight_stop_guard"
	opIFEnsure := makeULIDOpAt(nowMS, 0x60)
	opIFStop := makeULIDOpAt(nowMS+10, 0x61)
	fInFlight.tokens[instIF] = "ctr-if-1"
	aInFlight.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opIFEnsure + ".1", InstanceId: instIF, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aInFlight.Wait()
	for len(chInFlight) > 0 {
		<-chInFlight
	}
	aInFlight.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opIFStop + ".1", InstanceId: instIF, GraceSeconds: 5,
		ExpectedRunOpId: opIFEnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	<-inFlightStarted
	fInFlight.mu.Lock()
	fInFlight.instances[instIF] = docker.StateStopped
	fInFlight.mu.Unlock()
	aInFlight.ReconcileGuard().Lock()
	repIF := aInFlight.Reconcile(ctx)
	aInFlight.ReconcileGuard().Unlock()
	if repIF == nil || len(repIF.GetInstances()) != 1 {
		t.Fatalf("Reconcile during in-flight Stop = %+v", repIF)
	}
	if tag, ok := provider.StopAttemptConfirmed(repIF.GetInstances()[0].GetDetail()); ok {
		t.Fatalf("Reconcile must NOT certify in-flight Stop before Provider returns, got tag=%q", tag)
	}
	if len(chInFlight) != 0 {
		t.Fatalf("Reconcile during in-flight Stop must emit 0 replay results, got %d", len(chInFlight))
	}
	close(inFlightRelease)
	aInFlight.Wait()
	if res := next(t, chInFlight).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("in-flight Stop after ErrStaleStop = %+v, want %s", res, provider.CodeStaleStop)
	}
	if got := aInFlight.ops.instances[instIF].LastStoppedOpID; got != "" {
		t.Fatalf("LastStoppedOpID after ErrStaleStop = %q, want empty", got)
	}

	// 26) v38 P1-2: 派发前明确拒收的 Stop（例如瞬态 preflight Status 错误 -> STOP_NOT_DISPATCHED）必须持久缓存到 CompletedStops：
	//     Status 恢复后重放完全相同的 opID（含 Node Agent 重启后）必须返回缓存的 STOP_NOT_DISPATCHED 且 0 次 Provider.Stop；
	//     新尝试 .2 则正常执行停机。
	replayRejDir := t.TempDir()
	fReplayRej := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aReplayRej := New(fReplayRej, "test", quiet)
	aReplayRej.SetStateDir(replayRejDir)
	chReplayRej := make(chan *tunnelv1.AgentMessage, 16)
	aReplayRej.SetSender(sink{ch: chReplayRej})
	instRR := "ins_replay_rejected_stop"
	opRREnsure := makeULIDOpAt(nowMS, 0x70)
	opRRStop := makeULIDOpAt(nowMS+10, 0x71)
	fReplayRej.tokens[instRR] = "ctr-rr-1"
	aReplayRej.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opRREnsure + ".1", InstanceId: instRR, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aReplayRej.Wait()
	for len(chReplayRej) > 0 {
		<-chReplayRej
	}
	fReplayRej.mu.Lock()
	fReplayRej.statusErr = errors.New("transient inspect failure")
	fReplayRej.mu.Unlock()
	aReplayRej.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opRRStop + ".1", InstanceId: instRR, GraceSeconds: 5,
		ExpectedRunOpId: opRREnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aReplayRej.Wait()
	if res := next(t, chReplayRej).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("preflight Status failure Stop = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	for len(chReplayRej) > 0 {
		<-chReplayRej
	}
	// Status 恢复后重放完全相同的 .1（同进程 + 重启后新进程）：均必须直接返回缓存的 STOP_NOT_DISPATCHED 且 0 次 Stop。
	fReplayRej.mu.Lock()
	fReplayRej.statusErr = nil
	fReplayRej.mu.Unlock()
	aReplayRej.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opRRStop + ".1", InstanceId: instRR, GraceSeconds: 5,
		ExpectedRunOpId: opRREnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aReplayRej.Wait()
	if res := next(t, chReplayRej).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("same-process replay of rejected .1 = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	aReplayRej2 := New(fReplayRej, "test", quiet)
	aReplayRej2.SetStateDir(replayRejDir)
	chReplayRej2 := make(chan *tunnelv1.AgentMessage, 16)
	aReplayRej2.SetSender(sink{ch: chReplayRej2})
	aReplayRej2.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opRRStop + ".1", InstanceId: instRR, GraceSeconds: 5,
		ExpectedRunOpId: opRREnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aReplayRej2.Wait()
	if res := next(t, chReplayRej2).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("post-restart replay of rejected .1 = %+v, want %s", res, provider.CodeStopNotDispatched)
	}
	fReplayRej.mu.Lock()
	if fReplayRej.stopCalls != 0 || fReplayRej.instances[instRR] != docker.StateRunning {
		fReplayRej.mu.Unlock()
		t.Fatalf("replaying rejected .1 must make 0 stop calls: stopCalls=%d state=%q", fReplayRej.stopCalls, fReplayRej.instances[instRR])
	}
	fReplayRej.mu.Unlock()
	for len(chReplayRej2) > 0 {
		<-chReplayRej2
	}
	// 全新尝试 .2 正常执行停机。
	aReplayRej2.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opRRStop + ".2", InstanceId: instRR, GraceSeconds: 5,
		ExpectedRunOpId: opRREnsure, RequireDurableStopAck: true, FenceSeq: 3,
	}}})
	aReplayRej2.Wait()
	if res := next(t, chReplayRej2).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("fresh attempt .2 after rejected .1 = %+v, want Ok=true", res)
	}

	// 27) v38 P1-3: 替换容器（ctr-new exited）绝不能在 reportOperation 或 Reconcile 中确认原容器（ctr-old）的 TIMEOUT Stop。
	fRepl := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aRepl := New(fRepl, "test", quiet)
	chRepl := make(chan *tunnelv1.AgentMessage, 16)
	aRepl.SetSender(sink{ch: chRepl})
	instRepl := "ins_replacement_cannot_confirm"
	opReplEnsure := makeULIDOpAt(nowMS, 0x80)
	opReplStop := makeULIDOpAt(nowMS+10, 0x81)
	fRepl.tokens[instRepl] = "ctr-old"
	aRepl.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opReplEnsure + ".1", InstanceId: instRepl, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aRepl.Wait()
	for len(chRepl) > 0 {
		<-chRepl
	}
	fRepl.mu.Lock()
	fRepl.stopErr = context.DeadlineExceeded
	fRepl.onStop = func() {
		// 模拟停机超时期间同名容器已换为 ctr-new 且处于 exited！
		fRepl.instances[instRepl] = docker.StateStopped
		fRepl.tokens[instRepl] = "ctr-new"
	}
	fRepl.mu.Unlock()
	aRepl.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opReplStop + ".1", InstanceId: instRepl, GraceSeconds: 5,
		ExpectedRunOpId: opReplEnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aRepl.Wait()
	if res := next(t, chRepl).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "TIMEOUT" {
		t.Fatalf("Stop TIMEOUT with exited replacement ctr-new = %+v, want TIMEOUT", res)
	}
	if stMsg := next(t, chRepl).GetStatus(); stMsg == nil {
		t.Fatal("expected Status message after reportOperation")
	} else if tag, ok := provider.StopAttemptConfirmed(stMsg.GetDetail()); ok {
		t.Fatalf("reportOperation must NOT tag exited replacement ctr-new as stopped_attempt, got tag=%q detail=%q", tag, stMsg.GetDetail())
	}
	if aRepl.ops.instances[instRepl].LastResult == nil || aRepl.ops.instances[instRepl].LastResult.Ok {
		t.Fatalf("LastResult must remain TIMEOUT (not promoted to Ok) on replacement ctr-new: %+v", aRepl.ops.instances[instRepl].LastResult)
	}
	repRepl := aRepl.Reconcile(ctx)
	if repRepl == nil || len(repRepl.GetInstances()) != 1 {
		t.Fatalf("Reconcile with exited replacement ctr-new = %+v", repRepl)
	}
	if tag, ok := provider.StopAttemptConfirmed(repRepl.GetInstances()[0].GetDetail()); ok {
		t.Fatalf("Reconcile must NOT confirm original Stop using replacement ctr-new, got tag=%q", tag)
	}

	// 28) v38 P1-4:
	//   a) Post-Provider record() 落盘失败时，绝不对外回报 STALE_STOP（改报 STATE_PERSIST_ERROR 并锁存 corrupted=true）；
	//   b) 加载 d5f8b65e 旧版 WAL（同时存在 pending_stop_op_id 与 STALE_STOP 的 last_result/pending_result）后，
	//      启动自动归一化撤回 pending_stop_op_id，Reconcile 观察 missing 绝不升级为 Ok=true。
	postFailDir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(postFailDir, 0o700) }) //nolint:gosec // 恢复测试临时目录权限
	fPostFail := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aPostFail := New(fPostFail, "test", quiet)
	aPostFail.SetStateDir(postFailDir)
	chPostFail := make(chan *tunnelv1.AgentMessage, 16)
	aPostFail.SetSender(sink{ch: chPostFail})
	instPF := "ins_post_record_fail"
	opPFEnsure := makeULIDOpAt(nowMS, 0x90)
	opPFStop := makeULIDOpAt(nowMS+10, 0x91)
	fPostFail.tokens[instPF] = "ctr-pf-old"
	aPostFail.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opPFEnsure + ".1", InstanceId: instPF, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aPostFail.Wait()
	for len(chPostFail) > 0 {
		<-chPostFail
	}
	fPostFail.mu.Lock()
	fPostFail.stopErr = fmt.Errorf("%w: replaced by ctr-pf-new", provider.ErrStaleStop)
	fPostFail.onStop = func() {
		fPostFail.tokens[instPF] = "ctr-pf-new"
		fPostFail.instances[instPF] = docker.StateStopped
		_ = os.Chmod(postFailDir, 0o500) //nolint:gosec // 测试注入只读目录令 record() 落盘失败
	}
	fPostFail.mu.Unlock()
	aPostFail.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opPFStop + ".1", InstanceId: instPF, GraceSeconds: 5,
		ExpectedRunOpId: opPFEnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aPostFail.Wait()
	if res := next(t, chPostFail).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("post-Provider record() failure on STALE_STOP = %+v, want STATE_PERSIST_ERROR", res)
	}
	if !aPostFail.ops.corrupted {
		t.Fatal("post-Provider record() failure on definitive stop rejection must latch corrupted=true")
	}
	// A1 防御：损坏态下 snapshotReplay 与 completedStop 绝不能对外泄漏未落盘的 STALE_STOP，且 markDelivered 绝不能覆写磁盘 WAL。
	if leak := aPostFail.ops.snapshotReplay(true); len(leak) != 0 {
		t.Fatalf("corrupted tracker must NOT leak unpersisted STALE_STOP via snapshotReplay, got %+v", leak)
	}
	if leak := aPostFail.ops.completedStop(instPF, opPFStop+".1"); leak != nil {
		t.Fatalf("corrupted tracker must NOT return unpersisted STALE_STOP via completedStop, got %+v", leak)
	}
	_ = os.Chmod(postFailDir, 0o700) //nolint:gosec // 恢复测试临时目录权限
	walBeforeMark, err := os.ReadFile(filepath.Join(postFailDir, opStateFileName))
	if err != nil {
		t.Fatal(err)
	}
	aPostFail.ops.markDelivered(instPF, &tunnelv1.OperationResult{OperationId: opPFStop + ".1", Ok: false, ErrorCode: provider.CodeStaleStop})
	walAfterMark, err := os.ReadFile(filepath.Join(postFailDir, opStateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(walAfterMark) != string(walBeforeMark) {
		t.Fatal("markDelivered must NOT overwrite WAL on disk while corrupted=true")
	}
	aPostFailReload := New(fPostFail, "test", quiet)
	aPostFailReload.SetStateDir(postFailDir)
	chPostReload := make(chan *tunnelv1.AgentMessage, 8)
	aPostFailReload.SetSender(sink{ch: chPostReload})
	repPostReload := aPostFailReload.Reconcile(ctx)
	if repPostReload == nil || len(repPostReload.GetInstances()) != 1 {
		t.Fatalf("reconcile after post-record failure restart = %+v", repPostReload)
	}
	if tag, ok := provider.StopAttemptConfirmed(repPostReload.GetInstances()[0].GetDetail()); ok || len(chPostReload) != 0 {
		t.Fatalf("restarted node with exited replacement ctr-pf-new must NOT certify stale stop: tag=%q acks=%d", tag, len(chPostReload))
	}

	// (28b) 真实 d5f8b65e 格式旧 WAL：pending_stop_op_id 与 STALE_STOP 并存 -> 启动加载即撤回，Reconcile(missing) 绝不发 Ok=true。
	legacyDir := t.TempDir()
	legacyWAL := `{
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
	if err := os.WriteFile(filepath.Join(legacyDir, opStateFileName), []byte(legacyWAL), 0o600); err != nil {
		t.Fatal(err)
	}
	aLegacy := New(newFake(), "test", quiet)
	aLegacy.SetStateDir(legacyDir)
	chLegacy := make(chan *tunnelv1.AgentMessage, 8)
	aLegacy.SetSender(sink{ch: chLegacy})
	if aLegacy.ops.corrupted || aLegacy.ops.instances["ins_legacy_stale"].PendingStopOpID != "" {
		t.Fatalf("loading d5f8b65e WAL must normalize stale pending stop: corrupted=%v pending=%q",
			aLegacy.ops.corrupted, aLegacy.ops.instances["ins_legacy_stale"].PendingStopOpID)
	}
	repLegacy := aLegacy.Reconcile(ctx)
	if repLegacy == nil || len(repLegacy.GetInstances()) != 0 {
		t.Fatalf("Reconcile(missing) on normalized d5f8b65e WAL = %+v, want 0 stopped/missing tags", repLegacy)
	}
	if replayed := next(t, chLegacy).GetResult(); replayed == nil || replayed.GetOk() || replayed.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("Reconcile replay on normalized d5f8b65e WAL = %+v, want Ok=false %s", replayed, provider.CodeStaleStop)
	}

	// 29) v38 P2-8: Reconcile 轮转游标防饿死：前 3 个缺失待确认实例每次超时耗尽共享预算，第 4 个实例在下一轮优先检查并立即确认 missing。
	fRR := &starvationFakeProvider{
		fakeProvider: newFake(),
		hangIDs:      map[string]bool{"ins_rr_1": true, "ins_rr_2": true, "ins_rr_3": true},
		counts:       map[string]int{},
	}
	aRR := New(fRR, "test", quiet)
	chRR := make(chan *tunnelv1.AgentMessage, 16)
	aRR.SetSender(sink{ch: chRR})
	for _, id := range []string{"ins_rr_1", "ins_rr_2", "ins_rr_3", "ins_rr_4"} {
		if err := aRR.ops.begin(id, "stop", "op_"+id+".1", 1); err != nil {
			t.Fatal(err)
		}
	}
	// Pass 1：前 3 个实例各耗时 40ms（在 115ms 扫描预算内耗尽），ins_rr_4 尚未轮到。
	aRR.reconcileBudget = 115 * time.Millisecond
	fRR.hangDur = 40 * time.Millisecond
	_ = aRR.Reconcile(ctx)
	fRR.mu.Lock()
	c1, c2, c3, c4Before := fRR.counts["ins_rr_1"], fRR.counts["ins_rr_2"], fRR.counts["ins_rr_3"], fRR.counts["ins_rr_4"]
	fRR.mu.Unlock()
	if c1 == 0 || c2 == 0 || c3 == 0 || c4Before != 0 {
		t.Fatalf("pass 1 expected first 3 inspected and 4th deferred: counts=(%d,%d,%d,%d)", c1, c2, c3, c4Before)
	}
	// Pass 2：相同 115ms 扫描预算（父会话 ctx 未过期），轮转游标必须从 ins_rr_4 起步并立即完成 missing 确认与回执重放！
	repRR2 := aRR.Reconcile(ctx)
	fRR.mu.Lock()
	c4After := fRR.counts["ins_rr_4"]
	fRR.mu.Unlock()
	if c4After != 1 {
		t.Fatalf("pass 2 must inspect ins_rr_4 via round-robin cursor (no starvation), got count=%d", c4After)
	}
	if repRR2 == nil || len(repRR2.GetInstances()) != 1 || repRR2.GetInstances()[0].GetInstanceId() != "ins_rr_4" {
		t.Fatalf("pass 2 reconcile report = %+v, want confirmed ins_rr_4", repRR2)
	}
	if aRR.ops.instances["ins_rr_4"].PendingStopOpID != "" {
		t.Fatalf("ins_rr_4 PendingStopOpID must be cleared after pass 2, got %q", aRR.ops.instances["ins_rr_4"].PendingStopOpID)
	}
	// A5 断言：即使 pass2Ctx 在随后挂起的 ins_rr_1..3 上耗尽，ReplayResults 使用父 ctx 派生预算仍须把 ins_rr_4 的 Ok=true 送达！
	if replayedRR := next(t, chRR).GetResult(); replayedRR == nil || !replayedRR.GetOk() || replayedRR.GetOperationId() != "op_ins_rr_4.1" {
		t.Fatalf("pass 2 ReplayResults after exhausted scan budget = %+v, want Ok=true op_ins_rr_4.1", replayedRR)
	}

	// 30) A2/A3 回归：
	//   a) 受保护 Stop 预检 Status 失败且 WAL 落盘也失败时，首次与同进程重放均必须报 STATE_PERSIST_ERROR（绝不从内存缓存泄漏未落盘的 STOP_NOT_DISPATCHED）；
	//   b) 处于可恢复 corrupted=true 状态（只读目录残留 .tx）时，受保护 Stop 必须报 STATE_PERSIST_ERROR 而非 STOP_NOT_DISPATCHED。
	unpersistedDir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(unpersistedDir, 0o700) }) //nolint:gosec // 恢复测试临时目录权限
	fUnp := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aUnp := New(fUnp, "test", quiet)
	aUnp.SetStateDir(unpersistedDir)
	chUnp := make(chan *tunnelv1.AgentMessage, 16)
	aUnp.SetSender(sink{ch: chUnp})
	instUnp := "ins_unpersisted_rej"
	opUnpEnsure := makeULIDOpAt(nowMS, 0xA0)
	opUnpStop := makeULIDOpAt(nowMS+10, 0xA1)
	fUnp.tokens[instUnp] = "ctr-unp"
	aUnp.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opUnpEnsure + ".1", InstanceId: instUnp, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aUnp.Wait()
	for len(chUnp) > 0 {
		<-chUnp
	}
	fUnp.mu.Lock()
	fUnp.statusErr = errors.New("transient inspect failure")
	fUnp.mu.Unlock()
	if err := os.Chmod(unpersistedDir, 0o500); err != nil { //nolint:gosec // 测试注入只读目录
		t.Fatal(err)
	}
	aUnp.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opUnpStop + ".1", InstanceId: instUnp, GraceSeconds: 5,
		ExpectedRunOpId: opUnpEnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aUnp.Wait()
	if res := next(t, chUnp).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("protected Stop with preflight failure + WAL write failure = %+v, want STATE_PERSIST_ERROR", res)
	}
	for len(chUnp) > 0 {
		<-chUnp
	}
	// 同进程立即重放同一个 opID：绝不能命中未落盘的内存缓存返回 STOP_NOT_DISPATCHED！
	aUnp.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opUnpStop + ".1", InstanceId: instUnp, GraceSeconds: 5,
		ExpectedRunOpId: opUnpEnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aUnp.Wait()
	if res := next(t, chUnp).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("same-process replay after failed rejection persist = %+v, want STATE_PERSIST_ERROR", res)
	}
	_ = os.Chmod(unpersistedDir, 0o700) //nolint:gosec // 恢复测试临时目录权限
	// (30b) 可恢复 corrupted=true（例如只读 .tx）下受保护 Stop 必须回报 STATE_PERSIST_ERROR。
	aTxRO.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: makeULIDOpAt(nowMS+20, 0xA2) + ".1", InstanceId: instTxFail, GraceSeconds: 5,
		ExpectedRunOpId: opTxEnsure, RequireDurableStopAck: true, FenceSeq: 4,
	}}})
	aTxRO.Wait()
	if res := next(t, chTxRO).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("protected Stop while corrupted=true = %+v, want STATE_PERSIST_ERROR", res)
	}

	// 31) A7 回归：
	//   a) 已淘汰进 deleted_tombstones 的实例收到受保护 Stop（即便 preflight Status 失败）必须先被墓碑拒收为 STALE_STOP，绝不复活为 Deleted=false 泄露活跃槽位；
	//   b) 隧道断开期间产生的受保护预检 STOP_NOT_DISPATCHED 写入 PendingResult，重连 ReplayResults 补发给控制面。
	fTombStop := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aTombStop := New(fTombStop, "test", quiet)
	chTombStop := make(chan *tunnelv1.AgentMessage, 16)
	aTombStop.SetSender(sink{ch: chTombStop})
	instTS := "ins_tomb_stop"
	aTombStop.ops.deletedTombstones[instTS] = deletedTombstone{MaxFenceSeq: 100, LastOpBase: makeULIDOpAt(nowMS, 0xB0), LastAttempt: 1}
	aTombStop.ops.tombstoneOrder = []string{instTS}
	fTombStop.mu.Lock()
	fTombStop.statusErr = errors.New("status unavailable")
	fTombStop.mu.Unlock()
	aTombStop.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: makeULIDOpAt(nowMS+1, 0xB1) + ".1", InstanceId: instTS, GraceSeconds: 5,
		ExpectedRunOpId: makeULIDOpAt(nowMS, 0xB0), RequireDurableStopAck: true, FenceSeq: 100,
	}}})
	aTombStop.Wait()
	if res := next(t, chTombStop).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("protected Stop against deleted tombstone = %+v, want %s", res, provider.CodeStaleStop)
	}
	if _, resurrected := aTombStop.ops.instances[instTS]; resurrected {
		t.Fatal("deleted tombstone must NOT be resurrected into active instances on protected Stop")
	}
	if _, stillTomb := aTombStop.ops.deletedTombstones[instTS]; !stillTomb {
		t.Fatal("deleted tombstone must remain intact")
	}
	// (31b) 断线时预检 STOP_NOT_DISPATCHED 落入 PendingResult，重连后 ReplayResults 补发。
	fDisc := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aDisc := New(fDisc, "test", quiet)
	instDisc := "ins_disc_rej"
	opDiscEnsure := makeULIDOpAt(nowMS, 0xB2)
	opDiscStop := makeULIDOpAt(nowMS+10, 0xB3)
	fDisc.tokens[instDisc] = "ctr-disc"
	aDisc.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opDiscEnsure + ".1", InstanceId: instDisc, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aDisc.Wait()
	aDisc.SetSender(nil) // 模拟隧道断开
	fDisc.mu.Lock()
	fDisc.statusErr = errors.New("inspect transient error")
	fDisc.mu.Unlock()
	aDisc.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opDiscStop + ".1", InstanceId: instDisc, GraceSeconds: 5,
		ExpectedRunOpId: opDiscEnsure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aDisc.Wait()
	chDisc := make(chan *tunnelv1.AgentMessage, 8)
	aDisc.SetSender(sink{ch: chDisc})
	aDisc.ReplayResults(ctx, false)
	if replayed := next(t, chDisc).GetResult(); replayed == nil || replayed.GetOk() || replayed.GetOperationId() != opDiscStop+".1" || replayed.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("replayed disconnected pre-dispatch rejection = %+v, want %s for %s.1", replayed, provider.CodeStopNotDispatched, opDiscStop)
	}

	// 32) A8 回归：
	//   a) expectedRunOpID==""（如 N-1 控制面 Stop）在容器由 ctr-A 换为 ctr-B 后，仍应通过预检 reconcileRuntimeToken 识别新容器而非卡死在旧 ctr-A；
	//   b) 非受保护 Stop（expectedRunOpID=B > A）遇瞬态 Status 失败走容器名停掉 ctr-B 后，不得绑定旧 ctr-A 阻塞 ctr-B 的对账确认。
	fLegacyStop := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aLegacyStop := New(fLegacyStop, "test", quiet)
	chLegacyStop := make(chan *tunnelv1.AgentMessage, 16)
	aLegacyStop.SetSender(sink{ch: chLegacyStop})
	instLS := "ins_empty_expected_reconcile"
	opLSA := makeULIDOpAt(nowMS, 0xC0)
	opLSB := makeULIDOpAt(nowMS+10, 0xC1)
	fLegacyStop.tokens[instLS] = "ctr-A"
	aLegacyStop.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opLSA + ".1", InstanceId: instLS, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aLegacyStop.Wait()
	for len(chLegacyStop) > 0 {
		<-chLegacyStop
	}
	fLegacyStop.mu.Lock()
	fLegacyStop.tokens[instLS] = "ctr-B"
	fLegacyStop.mu.Unlock()
	aLegacyStop.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opLSB + ".1", InstanceId: instLS, GraceSeconds: 5,
		ExpectedRunOpId: "", RequireDurableStopAck: false, FenceSeq: 2,
	}}})
	aLegacyStop.Wait()
	if res := next(t, chLegacyStop).GetResult(); res == nil || !res.GetOk() {
		t.Fatalf("N-1 Stop with empty expectedRunOpID after container replacement = %+v, want Ok=true", res)
	}
	fLegacyStop.mu.Lock()
	if fLegacyStop.lastStoppedContainerID != "" {
		fLegacyStop.mu.Unlock()
		t.Fatalf("N-1 Stop after ctr-A->ctr-B replacement must NOT call StopContainer with stale ctr-A, got %q", fLegacyStop.lastStoppedContainerID)
	}
	fLegacyStop.mu.Unlock()
	// (32b) 非受保护 Stop（expectedRunOpID=B > A）+ 瞬态 Status 失败 + Stop TIMEOUT -> 随后 ctr-B exited 必须正常确认！
	fUnpB := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aUnpB := New(fUnpB, "test", quiet)
	chUnpB := make(chan *tunnelv1.AgentMessage, 16)
	aUnpB.SetSender(sink{ch: chUnpB})
	instUB := "ins_unprot_newer_run"
	opUBA := makeULIDOpAt(nowMS, 0xC2)
	opUBB := makeULIDOpAt(nowMS+10, 0xC3)
	opUBStop := makeULIDOpAt(nowMS+20, 0xC4)
	fUnpB.tokens[instUB] = "ctr-old-A"
	aUnpB.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opUBA + ".1", InstanceId: instUB, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aUnpB.Wait()
	for len(chUnpB) > 0 {
		<-chUnpB
	}
	fUnpB.mu.Lock()
	fUnpB.tokens[instUB] = "ctr-new-B"
	fUnpB.statusErr = errors.New("transient inspect failure")
	fUnpB.stopErr = context.DeadlineExceeded
	fUnpB.mu.Unlock()
	aUnpB.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opUBStop + ".1", InstanceId: instUB, GraceSeconds: 5,
		ExpectedRunOpId: opUBB, RequireDurableStopAck: false, FenceSeq: 2,
	}}})
	aUnpB.Wait()
	for len(chUnpB) > 0 {
		<-chUnpB
	}
	fUnpB.mu.Lock()
	fUnpB.statusErr = nil
	fUnpB.instances[instUB] = docker.StateStopped
	fUnpB.mu.Unlock()
	repUB := aUnpB.Reconcile(ctx)
	if repUB == nil || len(repUB.GetInstances()) != 1 {
		t.Fatalf("Reconcile after unprotected newer-run Stop = %+v", repUB)
	}
	if tag, ok := provider.StopAttemptConfirmed(repUB.GetInstances()[0].GetDetail()); !ok || tag != opUBStop+".1" {
		t.Fatalf("unprotected Stop for run B must NOT bind stale ctr-old-A; want confirmed tag %s.1, got detail=%q", opUBStop, repUB.GetInstances()[0].GetDetail())
	}

	// 33) 第三轮 T1-P1-1：阶段 3 采用单字节 WriteAt('1', 0)+f.Sync() 提交（绝不 O_TRUNC 或 Rename 毁坏回滚备份）；
	//     当阶段 3 失败且后续恢复 syncDir 也失败时，.tx 保留完整 "0\n"+JSON 回滚备份（绝非 0 字节砖块、绝不复活未提交 PendingStopOpID）。
	txStage3Dir := t.TempDir()
	fStg3 := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aStg3 := New(fStg3, "test", quiet)
	aStg3.SetStateDir(txStage3Dir)
	chStg3 := make(chan *tunnelv1.AgentMessage, 16)
	aStg3.SetSender(sink{ch: chStg3})
	instStg3 := "ins_tx_stage3"
	opStg3Ensure := makeULIDOpAt(nowMS, 0xD0)
	opStg3Stop := makeULIDOpAt(nowMS+10, 0xD1)
	fStg3.tokens[instStg3] = "ctr-stg3"
	aStg3.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opStg3Ensure + ".1", InstanceId: instStg3, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aStg3.Wait()
	for len(chStg3) > 0 {
		<-chStg3
	}
	stg3Syncs := 0
	aStg3.ops.syncDirFn = func(string) error {
		stg3Syncs++
		// 第 1 次 syncDir（写 .tx "0\n"+JSON）与第 2 次 syncDir（写主 WAL）成功；
		// 恢复阶段（第 3 次起）syncDir 失败。
		if stg3Syncs >= 3 {
			return errors.New("injected restore syncDir EIO")
		}
		return nil
	}
	aStg3.ops.commitTxFn = func(txPath string) error {
		// 模拟阶段 3 WriteAt('1', 0) 后 f.Sync() 失败并原地写回 '0'：.tx 完整保留 "0\n"+JSON。
		f, err := os.OpenFile(txPath, os.O_WRONLY, 0o600) //nolint:gosec // 测试目录
		if err != nil {
			return err
		}
		_, _ = f.WriteAt([]byte{'1'}, 0)
		_, _ = f.WriteAt([]byte{'0'}, 0)
		_ = f.Close()
		return errors.New("injected stage-3 f.Sync EIO")
	}
	aStg3.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opStg3Stop + ".1", InstanceId: instStg3, GraceSeconds: 5,
		ExpectedRunOpId: opStg3Ensure, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aStg3.Wait()
	if res := next(t, chStg3).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("stage-3 commit failure = %+v, want STATE_PERSIST_ERROR", res)
	}
	if !aStg3.ops.isCorrupted() {
		t.Fatal("stage-3 failure with un-synced restore must latch corrupted=true")
	}
	// 同机重启：.tx 保留完整 "0\n"+JSON 回滚备份，recoverUncommittedTx 必须干净恢复至 Ensure 状态且不含未提交的 PendingStopOpID！
	aStg3Restart := New(fStg3, "test", quiet)
	aStg3Restart.SetStateDir(txStage3Dir)
	if aStg3Restart.ops.isCorrupted() {
		t.Fatalf("restarted node after stage-3 rollback should cleanly recover from 0\\n .tx, got err=%v", aStg3Restart.ops.corruptErr)
	}
	if pend := aStg3Restart.ops.pendingStopInstanceIDs(); len(pend) != 0 {
		t.Fatalf("restarted node resurrected uncommitted PendingStopOpID after stage-3 failure: %v", pend)
	}

	// 34) 第二轮 T1-P1-2：运行期 corrupted=true 时，checkEnsure / checkDelete / checkStop / hasRuntimeToken / runtimeTokenFor
	//     一律不得读取未提交脏内存返回 ATTEMPT_SUPERSEDED 或 STALE_STOP。
	if prev, stale, _, _ := aStg3.ops.checkStop(instStg3, opStg3Stop+".1", opStg3Ensure, 2); prev != nil || stale {
		t.Fatalf("corrupted tracker checkStop leaked dirty memory: prev=%v stale=%v", prev, stale)
	}
	if stale, _ := aStg3.ops.checkEnsure(instStg3, makeULIDOpAt(nowMS-5, 0xCF)+".1", 1); stale {
		t.Fatal("corrupted tracker checkEnsure must not reject using dirty memory")
	}
	if stale, _ := aStg3.ops.checkDelete(instStg3, makeULIDOpAt(nowMS-5, 0xCE)+".1", 1); stale {
		t.Fatal("corrupted tracker checkDelete must not reject using dirty memory")
	}
	if aStg3.ops.hasRuntimeToken(instStg3) || aStg3.ops.runtimeTokenFor(instStg3, opStg3Ensure) != "" {
		t.Fatal("corrupted tracker must not expose dirty runtime token")
	}

	// 35) 第二轮 T1-P1-3：
	//     a) 未送达的 Ensure op_2.1（PendingResult 非空）不得被时间戳更晚的 STALE_STOP op_3.1 覆写；
	//     b) 已送达的 Ensure op_2.1（PendingResult 为空、LastResult=op_2.1）不得被更旧的 STALE_STOP op_1.1 覆写或抢占 PendingResult。
	fStaleClob := newFake()
	aStaleClob := New(fStaleClob, "test", quiet)
	instSC := "ins_stale_no_clobber"
	opSC1 := makeULIDOpAt(nowMS, 0xD2)
	opSC2 := makeULIDOpAt(nowMS+5, 0xD3)
	opSC3 := makeULIDOpAt(nowMS+10, 0xD4)
	aStaleClob.SetSender(nil) // 模拟断线使 Ensure opSC2.1 停留在 PendingResult
	aStaleClob.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opSC2 + ".1", InstanceId: instSC, TenantId: "tnt_1", Image: "img:1", FenceSeq: 20,
	}}})
	aStaleClob.Wait()
	// opSC3.1 时间戳晚于 opSC2.1，但期望旧代次 opSC1 -> STALE_STOP，绝不能覆写未送达的 opSC2.1。
	aStaleClob.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opSC3 + ".1", InstanceId: instSC, GraceSeconds: 5,
		ExpectedRunOpId: opSC1, RequireDurableStopAck: true, FenceSeq: 21,
	}}})
	aStaleClob.Wait()
	if got := aStaleClob.ops.snapshotReplay(false); len(got) != 1 || got[0].res.GetOperationId() != opSC2+".1" || !got[0].res.GetOk() {
		t.Fatalf("STALE_STOP clobbered undelivered Ensure PendingResult: got=%+v, want %s.1 Ok=true", got, opSC2)
	}
	// 送达 opSC2.1（清除 PendingResult，保留 LastResult=opSC2.1），再发更旧的 opSC1.1 STALE_STOP（fenceSeq=5 < 20）：
	// 既不得覆写 LastResult，也不得写入 PendingResult 遮蔽半开重连的 LastResult。
	aStaleClob.ops.markDelivered(instSC, &tunnelv1.OperationResult{OperationId: opSC2 + ".1", Ok: true})
	aStaleClob.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opSC1 + ".1", InstanceId: instSC, GraceSeconds: 5,
		ExpectedRunOpId: opSC1, RequireDurableStopAck: true, FenceSeq: 5,
	}}})
	aStaleClob.Wait()
	if got := aStaleClob.ops.snapshotReplay(true); len(got) != 1 || got[0].res.GetOperationId() != opSC2+".1" || !got[0].res.GetOk() {
		t.Fatalf("old STALE_STOP clobbered delivered LastResult: got=%+v, want %s.1 Ok=true", got, opSC2)
	}

	// 36) 第二轮 T1-P2-4：recordPreDispatchStopRejection 走事务 WAL，Rename 后 syncDir 失败须干净回滚磁盘（绝不出现内存回滚而磁盘残留）。
	preTxDir := t.TempDir()
	fPreTx := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aPreTx := New(fPreTx, "test", quiet)
	aPreTx.SetStateDir(preTxDir)
	chPreTx := make(chan *tunnelv1.AgentMessage, 16)
	aPreTx.SetSender(sink{ch: chPreTx})
	instPT := "ins_pre_tx_rollback"
	opPTEns := makeULIDOpAt(nowMS, 0xD5)
	opPTStop := makeULIDOpAt(nowMS+10, 0xD6)
	fPreTx.tokens[instPT] = "ctr-pt"
	aPreTx.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opPTEns + ".1", InstanceId: instPT, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aPreTx.Wait()
	for len(chPreTx) > 0 {
		<-chPreTx
	}
	fPreTx.mu.Lock()
	fPreTx.statusErr = errors.New("preflight inspect failed")
	fPreTx.mu.Unlock()
	preSyncs := 0
	aPreTx.ops.syncDirFn = func(string) error {
		preSyncs++
		// 第 2 次 syncDir（主 WAL Rename 后）瞬态失败；随后恢复用的 syncDir（第 3、4 次）成功。
		if preSyncs == 2 {
			return errors.New("injected post-rename syncDir error")
		}
		return nil
	}
	aPreTx.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opPTStop + ".1", InstanceId: instPT, GraceSeconds: 5,
		ExpectedRunOpId: opPTEns, RequireDurableStopAck: true, FenceSeq: 2,
	}}})
	aPreTx.Wait()
	if res := next(t, chPreTx).GetResult(); res == nil || res.GetOk() || res.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("pre-dispatch rejection with post-rename syncDir failure = %+v, want STATE_PERSIST_ERROR", res)
	}
	// 重启后磁盘上绝不能残留被回滚的 STOP_NOT_DISPATCHED！
	aPreTxRestart := New(fPreTx, "test", quiet)
	aPreTxRestart.SetStateDir(preTxDir)
	if prev := aPreTxRestart.ops.completedStop(instPT, opPTStop+".1"); prev != nil {
		t.Fatalf("restarted node leaked rolled-back pre-dispatch rejection from disk: %+v", prev)
	}

	// 37) 第三轮 T1-P1-2：同一 Stop 操作 op_R.1 在节点停机成功但回执丢失/超时后，控制面重试 op_R.2（携带同 expectedRunOpID）
	//     必须经实机状态复核幂等回报 Ok=true 且保留 LastStoppedToken，绝不被自身淘汰的 LastEnsureOpBase 误拒为 STALE_STOP。
	fRetrySame := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aRetrySame := New(fRetrySame, "test", quiet)
	chRetrySame := make(chan *tunnelv1.AgentMessage, 16)
	aRetrySame.SetSender(sink{ch: chRetrySame})
	instRS := "ins_same_stop_retry"
	opRSEns := makeULIDOpAt(nowMS, 0xE0)
	opRSStop := makeULIDOpAt(nowMS+10, 0xE1)
	fRetrySame.tokens[instRS] = "ctr-rs-1"
	aRetrySame.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opRSEns + ".1", InstanceId: instRS, TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	aRetrySame.Wait()
	for len(chRetrySame) > 0 {
		<-chRetrySame
	}
	aRetrySame.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opRSStop + ".1", InstanceId: instRS, GraceSeconds: 5,
		ExpectedRunOpId: opRSEns, RequireDurableStopAck: false, FenceSeq: 2,
	}}})
	aRetrySame.Wait()
	if r1 := next(t, chRetrySame).GetResult(); r1 == nil || !r1.GetOk() {
		t.Fatalf("first stop attempt op.1 = %+v, want Ok=true", r1)
	}
	for len(chRetrySame) > 0 {
		<-chRetrySame
	}
	// 控制面超时重试同一操作 op_R.2（携带同一个 ExpectedRunOpId=opRSEns）：
	aRetrySame.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opRSStop + ".2", InstanceId: instRS, GraceSeconds: 5,
		ExpectedRunOpId: opRSEns, RequireDurableStopAck: false, FenceSeq: 3,
	}}})
	aRetrySame.Wait()
	if r2 := next(t, chRetrySame).GetResult(); r2 == nil || !r2.GetOk() || r2.GetOperationId() != opRSStop+".2" {
		t.Fatalf("retried same stop op.2 after op.1 stopped container = %+v, want Ok=true %s.2", r2, opRSStop)
	}
	if aRetrySame.ops.instances[instRS].LastStoppedToken != "ctr-rs-1" {
		t.Fatalf("retried same stop must preserve LastStoppedToken=ctr-rs-1, got %q", aRetrySame.ops.instances[instRS].LastStoppedToken)
	}

	// 38) 第三轮 T1-P1-3：storedResult 记录每条结果的 FenceSeq，防止迟到的旧 STALE_STOP（fence=22 < 25）
	//     或旧 STOP_NOT_DISPATCHED（fence=22 < 25）覆写已送达或未送达的更新结果（fence=25，尽管 MaxFenceSeq 仍为 20）。
	fFenceRes := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aFenceRes := New(fFenceRes, "test", quiet)
	instFR := "ins_result_fence"
	opFRA := makeULIDOpAt(nowMS, 0xE2)
	opFRB := makeULIDOpAt(nowMS+5, 0xE3)
	opFRS1 := makeULIDOpAt(nowMS+10, 0xE4)
	opFRS2 := makeULIDOpAt(nowMS+50, 0xE5)
	fFenceRes.tokens[instFR] = "ctr-fr"
	aFenceRes.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opFRB + ".1", InstanceId: instFR, TenantId: "tnt_1", Image: "img:1", FenceSeq: 20,
	}}})
	aFenceRes.Wait()
	aFenceRes.ops.markDelivered(instFR, &tunnelv1.OperationResult{OperationId: opFRB + ".1", Ok: true})
	fFenceRes.mu.Lock()
	fFenceRes.statusErr = errors.New("inspect transient error")
	fFenceRes.mu.Unlock()
	// 更新的 Stop opFRS2.1 (fence=25) 预检失败并送达（LastResult=opFRS2.1@25, PendingResult=nil, MaxFenceSeq=20）。
	aFenceRes.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opFRS2 + ".1", InstanceId: instFR, GraceSeconds: 5,
		ExpectedRunOpId: opFRB, RequireDurableStopAck: true, FenceSeq: 25,
	}}})
	aFenceRes.Wait()
	aFenceRes.ops.markDelivered(instFR, &tunnelv1.OperationResult{OperationId: opFRS2 + ".1", Ok: false, ErrorCode: provider.CodeStopNotDispatched})
	fFenceRes.mu.Lock()
	fFenceRes.statusErr = nil
	fFenceRes.mu.Unlock()
	// 迟到的旧 Stop opFRS1.1 (fence=22 < 25, expectedRun=opFRA) -> STALE_STOP：绝不能覆写 LastResult(opFRS2.1@25)！
	aFenceRes.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opFRS1 + ".1", InstanceId: instFR, GraceSeconds: 5,
		ExpectedRunOpId: opFRA, RequireDurableStopAck: true, FenceSeq: 22,
	}}})
	aFenceRes.Wait()
	if got := aFenceRes.ops.snapshotReplay(true); len(got) != 1 || got[0].res.GetOperationId() != opFRS2+".1" {
		t.Fatalf("older STALE_STOP (fence=22) clobbered newer LastResult (fence=25): got=%+v, want %s.1", got, opFRS2)
	}

	// 39) 第三轮 T1-P2-4：.tx 文件为顶层 JSON "null" 时必须拒收并锁存 corrupted=true，绝不可删除完好的主 WAL。
	nullTxDir := t.TempDir()
	aNullTx := New(newFake(), "test", quiet)
	aNullTx.SetStateDir(nullTxDir)
	if err := aNullTx.ops.begin("ins_keep_wal", "ensure", makeULIDOpAt(nowMS, 0xE6)+".1", 7); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nullTxDir, opStateFileName+".tx"), []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	aNullTxReload := New(newFake(), "test", quiet)
	aNullTxReload.SetStateDir(nullTxDir)
	if !aNullTxReload.ops.isCorrupted() {
		t.Fatal("top-level null in .tx must latch corrupted=true")
	}
	if _, err := os.Stat(filepath.Join(nullTxDir, opStateFileName)); err != nil {
		t.Fatalf("intact main WAL was deleted on null .tx: %v", err)
	}

	// 40) 第四轮 N1/N2/N3/N4/N5/N6 回归：
	//   a) N1: alreadyCompletedSameStop 严格核验 fenceSeq / PendingStopOpID / expectedRunOpID，迟到的同操作重试 op_S.2@22 不得覆写更新 op_New.1@25；
	//   b) N2: alreadyCompletedSameStop 遇瞬态 Status 错误返回可重试 PROVIDER_ERROR，不落入已淘汰代次的 STALE_STOP/STOP_NOT_DISPATCHED；
	//   c) N3: recordCompletedSameStop 落盘失败时回滚内存（不泄漏未落盘 op.2 且不破坏 op.1 的 PendingResult）；
	//   d) N4: 多阶段同操作 Ensure op_M.1(Ok=true) 后 Stop op_M.2 预检失败可替换 LastResult/PendingResult 供重连补发；
	//   e) N5 & N6: reconcileStopped 保留 FenceSeq；markDelivered 精确匹配 (OperationID, Ok, ErrorCode)，旧 TIMEOUT 发送绝不清除已升级的 Ok=true。
	r4Dir := t.TempDir()
	fR4 := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aR4 := New(fR4, "test", quiet)
	aR4.SetStateDir(r4Dir)
	chR4 := make(chan *tunnelv1.AgentMessage, 32)
	aR4.SetSender(sink{ch: chR4})
	instR4 := "ins_r4_same_stop"
	opR4Ens := makeULIDOpAt(nowMS, 0xF0)
	opR4Stop := makeULIDOpAt(nowMS+10, 0xF1)
	fR4.tokens[instR4] = "ctr-r4"
	aR4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR4Ens + ".1", InstanceId: instR4, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR4.Wait()
	aR4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR4Stop + ".1", InstanceId: instR4, GraceSeconds: 5,
		ExpectedRunOpId: opR4Ens, RequireDurableStopAck: true, FenceSeq: 20,
	}}})
	aR4.Wait()
	for len(chR4) > 0 {
		<-chR4
	}
	// N1: RequireDurableStopAck=true 但 ExpectedRunOpId="" 绝不能命中 alreadyCompletedSameStop 绕过 STOP_NOT_DISPATCHED！
	aR4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR4Stop + ".2", InstanceId: instR4, GraceSeconds: 5,
		ExpectedRunOpId: "", RequireDurableStopAck: true, FenceSeq: 21,
	}}})
	aR4.Wait()
	if r := next(t, chR4).GetResult(); r == nil || r.GetOk() || r.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("protected same-stop retry with empty ExpectedRunOpId = %+v, want STOP_NOT_DISPATCHED", r)
	}
	for len(chR4) > 0 {
		<-chR4
	}
	// N2: 瞬态 Status 失败时，same-stop 重试 op.3 返回可重试错误且不被缓存为 STALE_STOP / STOP_NOT_DISPATCHED。
	fR4.mu.Lock()
	fR4.statusErr = errors.New("temporary docker socket hiccup")
	fR4.mu.Unlock()
	aR4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR4Stop + ".3", InstanceId: instR4, GraceSeconds: 5,
		ExpectedRunOpId: opR4Ens, RequireDurableStopAck: true, FenceSeq: 22,
	}}})
	aR4.Wait()
	if r := next(t, chR4).GetResult(); r == nil || r.GetOk() || r.GetErrorCode() == provider.CodeStaleStop || r.GetErrorCode() == provider.CodeStopNotDispatched {
		t.Fatalf("same-stop retry with transient Status error = %+v, want retryable non-definitive error", r)
	}
	if cached := aR4.ops.completedStop(instR4, opR4Stop+".3"); cached != nil {
		t.Fatalf("transient Status error on same-stop retry must NOT be cached: %+v", cached)
	}
	for len(chR4) > 0 {
		<-chR4
	}
	// N3: recordCompletedSameStop 持久化失败时回滚内存（保留 op.1，不泄漏未落盘 op.4）。
	fR4.mu.Lock()
	fR4.statusErr = nil
	fR4.mu.Unlock()
	r4SyncCalls := 0
	aR4.ops.syncDirFn = func(string) error {
		r4SyncCalls++
		if r4SyncCalls == 1 {
			return errors.New("transient stage-1 syncDir error")
		}
		return nil
	}
	aR4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR4Stop + ".4", InstanceId: instR4, GraceSeconds: 5,
		ExpectedRunOpId: opR4Ens, RequireDurableStopAck: true, FenceSeq: 23,
	}}})
	aR4.Wait()
	aR4.ops.syncDirFn = nil
	if r := next(t, chR4).GetResult(); r == nil || r.GetOk() || r.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("same-stop retry with failed transactional persist = %+v, want STATE_PERSIST_ERROR", r)
	}
	if aR4.ops.instances[instR4].LastStoppedOpID != opR4Stop+".1" || aR4.ops.completedStop(instR4, opR4Stop+".4") != nil {
		t.Fatalf("failed recordCompletedSameStop leaked unpersisted state: lastStopped=%q completed=%v",
			aR4.ops.instances[instR4].LastStoppedOpID, aR4.ops.completedStop(instR4, opR4Stop+".4"))
	}
	// N4: 多阶段同操作 Ensure opM.1(Ok=true) 送达后，同 opBase 的 Stop opM.2 预检拒收必须进入 PendingResult/LastResult 供断线补发。
	instM := "ins_r4_multiphase"
	opM := makeULIDOpAt(nowMS+20, 0xF2)
	fR4.tokens[instM] = "ctr-m"
	aR4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opM + ".1", InstanceId: instM, TenantId: "tnt_1", Image: "img:1", FenceSeq: 30,
	}}})
	aR4.Wait()
	aR4.SetSender(nil)
	fR4.mu.Lock()
	fR4.statusErr = errors.New("preflight inspect failed")
	fR4.mu.Unlock()
	aR4.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opM + ".2", InstanceId: instM, GraceSeconds: 5,
		ExpectedRunOpId: opM, RequireDurableStopAck: true, FenceSeq: 31,
	}}})
	aR4.Wait()
	if pr := aR4.ops.instances[instM].PendingResult; pr == nil || pr.OperationID != opM+".2" || pr.ErrorCode != provider.CodeStopNotDispatched {
		t.Fatalf("multi-phase same-op Stop opM.2 rejection after Ensure opM.1(Ok=true) was dropped from PendingResult: %+v", pr)
	}
	// N6: markDelivered 仅在 (OperationID, Ok, ErrorCode) 完全一致时才清除 PendingResult，旧 TIMEOUT 发送绝不清除已升级的 Ok=true。
	instMD := "ins_r4_mark_delivered"
	opMD := makeULIDOpAt(nowMS+30, 0xF3)
	if err := aR4.ops.begin(instMD, "stop", opMD+".1", 40); err != nil {
		t.Fatal(err)
	}
	if _, prom := aR4.ops.reconcileStopped(instMD, docker.StateMissing, "", ""); prom == nil || !prom.GetOk() {
		t.Fatalf("reconcileStopped failed to promote missing stop: %+v", prom)
	}
	if gotFence := aR4.ops.instances[instMD].PendingResult.FenceSeq; gotFence != 40 {
		t.Fatalf("N5: reconcileStopped dropped FenceSeq: got %d, want 40", gotFence)
	}
	aR4.ops.markDelivered(instMD, &tunnelv1.OperationResult{OperationId: opMD + ".1", Ok: false, ErrorCode: "TIMEOUT"})
	if pr := aR4.ops.instances[instMD].PendingResult; pr == nil || !pr.Ok {
		t.Fatalf("N6: stale TIMEOUT markDelivered wiped newly promoted Ok=true PendingResult: %+v", pr)
	}
	aR4.ops.markDelivered(instMD, &tunnelv1.OperationResult{OperationId: opMD + ".1", Ok: true})
	if pr := aR4.ops.instances[instMD].PendingResult; pr != nil {
		t.Fatalf("matching Ok=true markDelivered should clear PendingResult, got %+v", pr)
	}

	// 41) 第五轮 T1-P1-1 / T1-P1-2 / T1-P2-4 回归：
	//   a) alreadyCompletedSameStop 检测到容器已更换（ctr-2 != ctr-1）时，非受保护空 expectedRunOpID 重试绝不停掉替换容器，直接报 STALE_STOP；
	//   b) WAL 已判定过期的受保护 Stop 遇瞬态 Status 错误先被 checkStop 拦下报 STALE_STOP，且绝不覆写未送达的 Ensure PendingResult；
	//   c) 连续 65 次拒收写满 maxStopsPerInstance(64) 时，活动 LastStoppedOpID 始终钉牢在 CompletedStops 中不被淘汰。
	fR5 := &idAwareFakeProvider{faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{fakeProvider: newFake(), tokens: map[string]string{}}}
	aR5 := New(fR5, "test", quiet)
	chR5 := make(chan *tunnelv1.AgentMessage, 16)
	aR5.SetSender(sink{ch: chR5})
	instR5 := "ins_r5_replaced"
	opR5Ens := makeULIDOpAt(nowMS, 0xF4)
	opR5Stop := makeULIDOpAt(nowMS+10, 0xF5)
	fR5.tokens[instR5] = "ctr-r5-1"
	aR5.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR5Ens + ".1", InstanceId: instR5, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR5.Wait()
	aR5.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR5Stop + ".1", InstanceId: instR5, GraceSeconds: 5,
		ExpectedRunOpId: "", RequireDurableStopAck: false, FenceSeq: 20,
	}}})
	aR5.Wait()
	for len(chR5) > 0 {
		<-chR5
	}
	// 容器被替换为 ctr-r5-2 并重新运行，迟到同操作重试 opR5Stop.2（ExpectedRunOpId=""）必须报 STALE_STOP 且 0 次新 Stop。
	fR5.mu.Lock()
	fR5.instances[instR5] = docker.StateRunning
	fR5.tokens[instR5] = "ctr-r5-2"
	stopsBeforeR5 := fR5.stopCalls
	fR5.mu.Unlock()
	aR5.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR5Stop + ".2", InstanceId: instR5, GraceSeconds: 5,
		ExpectedRunOpId: "", RequireDurableStopAck: false, FenceSeq: 21,
	}}})
	aR5.Wait()
	if r := next(t, chR5).GetResult(); r == nil || r.GetOk() || r.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("R5-1: replaced-container same-stop retry = %+v, want STALE_STOP", r)
	}
	fR5.mu.Lock()
	if fR5.stopCalls != stopsBeforeR5 || fR5.instances[instR5] != docker.StateRunning {
		fR5.mu.Unlock()
		t.Fatalf("R5-1: replaced container was stopped! stopCalls=%d->%d state=%q", stopsBeforeR5, fR5.stopCalls, fR5.instances[instR5])
	}
	fR5.mu.Unlock()
	// R5-2: WAL 已判定过期的受保护 Stop 遇瞬态 Status 错误先报 STALE_STOP，且保留未送达 Ensure PendingResult。
	instR5B := "ins_r5_checkstop_first"
	opR5BE1 := makeULIDOpAt(nowMS, 0xF6)
	opR5BE2 := makeULIDOpAt(nowMS+5, 0xF7)
	opR5BS := makeULIDOpAt(nowMS+10, 0xF8)
	fR5.tokens[instR5B] = "ctr-r5b-2"
	aR5.SetSender(nil)
	aR5.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR5BE2 + ".1", InstanceId: instR5B, TenantId: "tnt_1", Image: "img:1", FenceSeq: 30,
	}}})
	aR5.Wait()
	fR5.mu.Lock()
	fR5.statusErr = errors.New("transient inspect failure")
	fR5.mu.Unlock()
	aR5.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR5BS + ".1", InstanceId: instR5B, GraceSeconds: 5,
		ExpectedRunOpId: opR5BE1, RequireDurableStopAck: true, FenceSeq: 31,
	}}})
	aR5.Wait()
	if pr := aR5.ops.instances[instR5B].PendingResult; pr == nil || pr.OperationID != opR5BE2+".1" || !pr.Ok {
		t.Fatalf("R5-2: stale protected Stop during transient Status error clobbered undelivered Ensure PendingResult: %+v", pr)
	}
	if sr := aR5.ops.completedStop(instR5B, opR5BS+".1"); sr == nil || sr.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("R5-2: WAL-stale protected Stop during Status error = %+v, want STALE_STOP", sr)
	}
	// R5-4: 65 次拒收不得淘汰当前活动的 LastStoppedOpID。
	recR5 := aR5.ops.instances[instR5]
	for i := 0; i < maxStopsPerInstance+2; i++ {
		putCompletedStopLocked(recR5, fmt.Sprintf("op_fill_%03d.1", i), storedResult{OperationID: fmt.Sprintf("op_fill_%03d.1", i), Ok: false, ErrorCode: provider.CodeStaleStop})
	}
	if sr, ok := recR5.CompletedStops[opR5Stop+".1"]; !ok || !sr.Ok {
		t.Fatalf("R5-4: putCompletedStopLocked evicted active LastStoppedOpID %s.1", opR5Stop)
	}

	// 42) 第六轮 R6-1 / R6-2 / R6-3 / R6-4 回归：
	//   a) R6-2: 替换容器后的同操作重试 op.2 (STALE_STOP) 必须替换 PendingResult / LastResult 中的 op.1 (Ok=true)，
	//      使断线重连后可重放 op.2 的 STALE_STOP，同时保留 LastStoppedOpID 在 CompletedStops 中钉牢。
	fR6 := &idAwareFakeProvider{
		faultyStatusStopFakeProvider: &faultyStatusStopFakeProvider{
			fakeProvider: newFake(),
			tokens:       map[string]string{},
		},
	}
	aR6 := New(fR6, "test", quiet)
	aR6.SetStateDir(t.TempDir())
	drainR6 := func(ch chan *tunnelv1.AgentMessage) {
		for len(ch) > 0 {
			<-ch
		}
	}
	instR6A := "ins_r6_same_op_retry"
	opR6AE := makeULIDOpAt(nowMS, 0xA1)
	opR6AS := makeULIDOpAt(nowMS+5, 0xA2)
	fR6.tokens[instR6A] = "ctr-r6a-1"
	chR6 := make(chan *tunnelv1.AgentMessage, 32)
	aR6.SetSender(sink{ch: chR6})
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR6AE + ".1", InstanceId: instR6A, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	drainR6(chR6)
	aR6.SetSender(nil) // op.1 停机成功但断线未送达
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR6AS + ".1", InstanceId: instR6A, GraceSeconds: 5,
		ExpectedRunOpId: opR6AE, RequireDurableStopAck: true, FenceSeq: 11,
	}}})
	aR6.Wait()
	// 期间 N-1 替换了容器，随后 op.2 重试到达但仍断线
	fR6.mu.Lock()
	fR6.instances[instR6A] = docker.StateRunning
	fR6.tokens[instR6A] = "ctr-r6a-2"
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR6AS + ".2", InstanceId: instR6A, GraceSeconds: 5,
		ExpectedRunOpId: opR6AE, RequireDurableStopAck: true, FenceSeq: 12,
	}}})
	aR6.Wait()
	if pr := aR6.ops.instances[instR6A].PendingResult; pr == nil || pr.OperationID != opR6AS+".2" || pr.Ok || pr.ErrorCode != provider.CodeStaleStop {
		t.Fatalf("R6-2: replaced-container op.2 STALE_STOP did not replace op.1 PendingResult: %+v", pr)
	}
	if sr, ok := aR6.ops.instances[instR6A].CompletedStops[opR6AS+".1"]; !ok || !sr.Ok {
		t.Fatalf("R6-2: op.1 must remain pinned in CompletedStops, got ok=%v sr=%+v", ok, sr)
	}

	//   b) R6-3: N-1 复用原容器 ID 执行 Ensure B 后，首轮 Stop(S.1) 失败时 beginInternal 须同步推进 LastEnsureOpBase=B，
	//      使重试 Stop(S.2) 与后续 Stop(S2.1) 在零时钟偏差下不被误拒为 STALE_STOP。
	instR6B := "ins_r6_same_cid_n1"
	opR6BEA := makeULIDOpAt(nowMS, 0xB1)
	opR6BEB := makeULIDOpAt(nowMS+5, 0xB2)
	opR6BS1 := makeULIDOpAt(nowMS+10, 0xB3)
	fR6.tokens[instR6B] = "ctr-r6b-same"
	aR6.SetSender(sink{ch: chR6})
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR6BEA + ".1", InstanceId: instR6B, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	drainR6(chR6)
	// 模拟 N-1 复用相同容器 ID 执行了 opR6BEB（未写 WAL），S1.1 首次 Stop 遇瞬态错误
	fR6.mu.Lock()
	fR6.stopErr = errors.New("transient stop failure")
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR6BS1 + ".1", InstanceId: instR6B, GraceSeconds: 5,
		ExpectedRunOpId: opR6BEB, RequireDurableStopAck: false, FenceSeq: 11,
	}}})
	aR6.Wait()
	drainR6(chR6)
	fR6.mu.Lock()
	fR6.stopErr = nil
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR6BS1 + ".2", InstanceId: instR6B, GraceSeconds: 5,
		ExpectedRunOpId: opR6BEB, RequireDurableStopAck: false, FenceSeq: 12,
	}}})
	aR6.Wait()
	if r := next(t, chR6).GetResult(); r == nil || !r.GetOk() || r.GetOperationId() != opR6BS1+".2" {
		t.Fatalf("R6-3: retry Stop S1.2 after N-1 same-CID Ensure B failed: %+v", r)
	}
	drainR6(chR6)

	//   c) R6-4: 跨副本时钟偏差下（Ensure B 的 ULID 时间戳 <= LastEnsureOpBase A，容器已替换为 ctr-2），
	//      正常用户 Stop(expectedRun=B) 须经 runMismatchOnly -> Status + reconcileRuntimeToken 成功停机，不被卡死在 STALE_STOP。
	instR6C := "ins_r6_skewed_n1"
	opR6CEA := makeULIDOpAt(nowMS+20, 0xC1)
	opR6CEB := makeULIDOpAt(nowMS+15, 0xC2) // 时钟偏差导致 B 早于 A
	opR6CS := makeULIDOpAt(nowMS+25, 0xC3)
	fR6.tokens[instR6C] = "ctr-r6c-1"
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR6CEA + ".1", InstanceId: instR6C, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	drainR6(chR6)
	// N-1 替换容器为 ctr-r6c-2
	fR6.mu.Lock()
	fR6.tokens[instR6C] = "ctr-r6c-2"
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR6CS + ".1", InstanceId: instR6C, GraceSeconds: 5,
		ExpectedRunOpId: opR6CEB, RequireDurableStopAck: false, FenceSeq: 11,
	}}})
	aR6.Wait()
	if r := next(t, chR6).GetResult(); r == nil || !r.GetOk() || r.GetOperationId() != opR6CS+".1" {
		t.Fatalf("R6-4: user Stop for clock-skewed N-1 replaced container failed: %+v", r)
	}
	drainR6(chR6)

	//   d) R6-1: Reconcile() 在 prov.List 期间并发完成的 HandleControl PendingResult 绝不可抢在 ReconcileReport 之前重放。
	listStarted := make(chan struct{})
	listRelease := make(chan struct{})
	fOrdR6 := &blockingListProvider{
		fakeProvider: newFake(),
		started:      listStarted,
		release:      listRelease,
	}
	aOrdR6 := New(fOrdR6, "test", quiet)
	aOrdR6.SetStateDir(t.TempDir())
	chOrdR6 := make(chan *tunnelv1.AgentMessage, 16)
	aOrdR6.SetSender(sink{ch: chOrdR6})
	recDone := make(chan *tunnelv1.ReconcileReport, 1)
	var preUnlockSent int
	go func() {
		aOrdR6.ReconcileGuard().Lock()
		rep := aOrdR6.Reconcile(ctx)
		preUnlockSent = len(chOrdR6)
		aOrdR6.ReconcileGuard().Unlock()
		recDone <- rep
	}()
	<-listStarted
	opOrdEnsure := makeULIDOpAt(nowMS+30, 0xD1) + ".1"
	aOrdR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opOrdEnsure, InstanceId: "ins_r6_order", TenantId: "tnt_1", Image: "img:1", FenceSeq: 1,
	}}})
	// 等并发 Ensure 落盘 PendingResult（但被 reconcileMu.RLock 阻塞尚未发送）。
	deadlineOrd := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadlineOrd) {
		aOrdR6.ops.mu.Lock()
		rec := aOrdR6.ops.instances["ins_r6_order"]
		ready := rec != nil && rec.PendingResult != nil && rec.PendingResult.OperationID == opOrdEnsure
		aOrdR6.ops.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(listRelease)
	if rep := <-recDone; rep == nil {
		t.Fatal("R6-1: Reconcile returned nil report")
	}
	if preUnlockSent != 0 {
		t.Fatalf("R6-1: Reconcile leaked %d result(s) ahead of ReconcileReport before reconcileMu.Unlock()", preUnlockSent)
	}
	aOrdR6.Wait()
	seenOpOrd := 0
	for len(chOrdR6) > 0 {
		if r := (<-chOrdR6).GetResult(); r != nil && r.GetOperationId() == opOrdEnsure {
			seenOpOrd++
		}
	}
	if seenOpOrd != 1 {
		t.Fatalf("R6-1: expected opOrdEnsure delivered exactly once after ReconcileReport, got %d", seenOpOrd)
	}

	// 43) 第七轮 R7-P1-1 / R7-P1-2 / R7-P2-2 / R7-P2-3 回归：
	//   a) R7-P1-1: PendingStopOpID 仍活跃期间，snapshotReplay(true/false) 不得提前重放未核实的 TIMEOUT/PROVIDER_ERROR，
	//      避免 OnConnected / Reconcile 预算截断 / List 错误写死 PG 一次性 node_result；待 Reconcile 观察到 stopped 后再升级重放 Ok=true。
	instR7A := "ins_r7_pending_stop_no_poison"
	opR7AE := makeULIDOpAt(nowMS+40, 0xE1)
	opR7AS := makeULIDOpAt(nowMS+45, 0xE2)
	fR6.tokens[instR7A] = "ctr-r7a-1"
	aR6.SetSender(sink{ch: chR6})
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR7AE + ".1", InstanceId: instR7A, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	drainR6(chR6)
	aR6.SetSender(nil)
	fR6.mu.Lock()
	fR6.stopErr = context.DeadlineExceeded
	fR6.onStop = func() {
		fR6.mu.Lock()
		fR6.statusErr = errors.New("transient inspect failure")
		fR6.mu.Unlock()
	}
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR7AS + ".1", InstanceId: instR7A, GraceSeconds: 5,
		ExpectedRunOpId: opR7AE, RequireDurableStopAck: true, FenceSeq: 11,
	}}})
	aR6.Wait()
	fR6.mu.Lock()
	fR6.onStop = nil
	fR6.mu.Unlock()
	// 此时 PendingStopOpID=opR7AS.1 且 PendingResult=TIMEOUT：OnConnected / snapshotReplay(true) 不得重放 TIMEOUT。
	for _, item := range aR6.ops.snapshotReplay(true) {
		if item.instanceID == instR7A {
			t.Fatalf("R7-P1-1: snapshotReplay(true) leaked unconfirmed pending-stop error before Reconcile: %+v", item.res)
		}
	}
	// 容器实际已停止，恢复 Status 与发送通道后，OnConnected 不毒化，Reconcile 升级并重放 Ok=true。
	fR6.mu.Lock()
	fR6.stopErr = nil
	fR6.statusErr = nil
	fR6.instances[instR7A] = docker.StateStopped
	fR6.mu.Unlock()
	aR6.SetSender(sink{ch: chR6})
	aR6.OnConnected()
	aR6.Wait()
	for len(chR6) > 0 {
		if r := (<-chR6).GetResult(); r != nil && r.GetOperationId() == opR7AS+".1" && !r.GetOk() {
			t.Fatalf("R7-P1-1: OnConnected replayed unconfirmed TIMEOUT error: %+v", r)
		}
	}
	if rep := aR6.Reconcile(ctx); rep == nil {
		t.Fatal("R7-P1-1: Reconcile returned nil")
	}
	foundR7AOk := false
	for len(chR6) > 0 {
		if r := (<-chR6).GetResult(); r != nil && r.GetOperationId() == opR7AS+".1" && r.GetOk() {
			foundR7AOk = true
		}
	}
	if !foundR7AOk {
		t.Fatal("R7-P1-1: Reconcile did not promote and replay Ok=true for stopped container")
	}

	//   b) R7-P1-2: 先前运行 op_A 已正常 Stop（LastContainerToken 已清空但 LastEnsureOpBase 仍为已淘汰的 op_A）后，
	//      N-1 在时钟偏差下执行 Ensure(op_B) 启动新容器 ctr-2，随后用户对 op_B 发起 Stop 必须成功而非永久 STALE_STOP。
	instR7B := "ins_r7_post_stop_skew_n1"
	opR7BEA := makeULIDOpAt(nowMS+60, 0xE3)
	opR7BS1 := makeULIDOpAt(nowMS+62, 0xE4)
	opR7BEB := makeULIDOpAt(nowMS+55, 0xE5) // 时钟偏差导致 B 早于 A 与 S1
	opR7BS2 := makeULIDOpAt(nowMS+65, 0xE6)
	fR6.tokens[instR7B] = "ctr-r7b-1"
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR7BEA + ".1", InstanceId: instR7B, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR7BS1 + ".1", InstanceId: instR7B, GraceSeconds: 5,
		ExpectedRunOpId: opR7BEA, RequireDurableStopAck: false, FenceSeq: 11,
	}}})
	aR6.Wait()
	drainR6(chR6)
	// N-1 在停机后新建容器 ctr-r7b-2（对应 opR7BEB）
	fR6.mu.Lock()
	fR6.instances[instR7B] = docker.StateRunning
	fR6.tokens[instR7B] = "ctr-r7b-2"
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR7BS2 + ".1", InstanceId: instR7B, GraceSeconds: 5,
		ExpectedRunOpId: opR7BEB, RequireDurableStopAck: false, FenceSeq: 12,
	}}})
	aR6.Wait()
	if r := next(t, chR6).GetResult(); r == nil || !r.GetOk() || r.GetOperationId() != opR7BS2+".1" {
		t.Fatalf("R7-P1-2: user Stop for clock-skewed N-1 Ensure after prior Stop failed: %+v", r)
	}
	drainR6(chR6)

	//   c) R7-P2-2: PendingStopOpID=op.1 仍在途超时后，同操作更高尝试 op.2 预检拒收（STOP_NOT_DISPATCHED）允许写入 PendingResult 供断线重放，
	//      且当原容器已被替换为 ctr-2 时 reconcileRuntimeToken 同步清除陈旧 PendingStopOpID 使 op.2 STALE_STOP 可重放。
	instR7C := "ins_r7_pending_higher_attempt"
	opR7CE := makeULIDOpAt(nowMS+70, 0xE7)
	opR7CS := makeULIDOpAt(nowMS+75, 0xE8)
	fR6.tokens[instR7C] = "ctr-r7c-1"
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR7CE + ".1", InstanceId: instR7C, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	drainR6(chR6)
	fR6.mu.Lock()
	fR6.stopErr = context.DeadlineExceeded
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR7CS + ".1", InstanceId: instR7C, GraceSeconds: 5,
		ExpectedRunOpId: opR7CE, RequireDurableStopAck: true, FenceSeq: 11,
	}}})
	aR6.Wait()
	drainR6(chR6) // op.1 TIMEOUT 已送达（PendingResult=nil, PendingStopOpID=op.1）
	// 断线期间 op.2 因容器替换为 ctr-r7c-2 预检拒收 STALE_STOP
	aR6.SetSender(nil)
	fR6.mu.Lock()
	fR6.stopErr = nil
	fR6.tokens[instR7C] = "ctr-r7c-2"
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR7CS + ".2", InstanceId: instR7C, GraceSeconds: 5,
		ExpectedRunOpId: opR7CE, RequireDurableStopAck: true, FenceSeq: 12,
	}}})
	aR6.Wait()
	if rec := aR6.ops.instances[instR7C]; rec == nil || rec.PendingStopOpID != "" || rec.PendingResult == nil ||
		rec.PendingResult.OperationID != opR7CS+".2" || rec.PendingResult.ErrorCode != provider.CodeStaleStop {
		t.Fatalf("R7-P2-2: expected cleared PendingStopOpID and replayable op.2 STALE_STOP, got rec=%+v", rec)
	}

	//   d) R7-P2-3: reportOperation 传入已过期的 ctx 时仍须经 context.WithoutCancel 正常送出 OperationResult 与 Status。
	expiredCtx, expiredCancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer expiredCancel()
	aR6.SetSender(sink{ch: chR6})
	aR6.reportOperation(expiredCtx, instR7B, &tunnelv1.OperationResult{OperationId: opR7BS2 + ".1", Ok: true})
	if r := next(t, chR6).GetResult(); r == nil || !r.GetOk() || r.GetOperationId() != opR7BS2+".1" {
		t.Fatalf("R7-P2-3: reportOperation dropped result on expired op ctx: %+v", r)
	}
	drainR6(chR6)

	// 44) 第八轮 R8-1 / R8-2 回归：
	//   a) R8-1: reportOperation 须先执行 Status+reconcileStopped 及 completedStop 复核再发 OperationResult，
	//      绝不把已被本次 Status 或并发 Reconcile 升级为 Ok=true 的尝试以过期 TIMEOUT 发往控制面毒化 PG。
	instR8A := "ins_r8_report_upgrade"
	opR8AE := makeULIDOpAt(nowMS+80, 0xF1)
	opR8AS := makeULIDOpAt(nowMS+85, 0xF2)
	fR6.tokens[instR8A] = "ctr-r8a-1"
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR8AE + ".1", InstanceId: instR8A, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	drainR6(chR6)
	// 模拟 Stop 超时且操作内 post-stop Status 失败，但进入 reportOperation 时容器已 stopped：
	// reportOperation 的 Status+reconcileStopped 须在发送 OperationResult 前将其直接升级为 Ok=true。
	aR6.SetSender(nil)
	fR6.mu.Lock()
	fR6.stopErr = context.DeadlineExceeded
	fR6.onStop = func() {
		fR6.mu.Lock()
		fR6.statusErr = errors.New("transient inspect error during post-stop")
		fR6.mu.Unlock()
	}
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR8AS + ".1", InstanceId: instR8A, GraceSeconds: 5,
		ExpectedRunOpId: opR8AE, RequireDurableStopAck: true, FenceSeq: 11,
	}}})
	aR6.Wait()
	fR6.mu.Lock()
	fR6.stopErr = nil
	fR6.onStop = nil
	fR6.statusErr = nil
	fR6.instances[instR8A] = docker.StateStopped
	fR6.mu.Unlock()
	aR6.SetSender(sink{ch: chR6})
	aR6.reportOperation(ctx, instR8A, &tunnelv1.OperationResult{OperationId: opR8AS + ".1", Ok: false, ErrorCode: "TIMEOUT", Message: "stale"})
	if r := next(t, chR6).GetResult(); r == nil || !r.GetOk() || r.GetOperationId() != opR8AS+".1" {
		t.Fatalf("R8-1a: reportOperation sent stale TIMEOUT instead of promoted Ok=true: %+v", r)
	}
	drainR6(chR6)
	// 再测 Trace B：Status 此时也失败，但 completedStop 已有 Ok=true，reportOperation 仍不得重发过期 TIMEOUT。
	fR6.mu.Lock()
	fR6.statusErr = errors.New("status down")
	fR6.mu.Unlock()
	aR6.reportOperation(ctx, instR8A, &tunnelv1.OperationResult{OperationId: opR8AS + ".1", Ok: false, ErrorCode: "TIMEOUT", Message: "stale"})
	if r := next(t, chR6).GetResult(); r == nil || !r.GetOk() || r.GetOperationId() != opR8AS+".1" {
		t.Fatalf("R8-1b: reportOperation sent stale TIMEOUT despite completedStop Ok=true: %+v", r)
	}
	fR6.mu.Lock()
	fR6.statusErr = nil
	fR6.mu.Unlock()
	drainR6(chR6)

	//   b) R8-2: 首次升级 WAL 为空（LastEnsureOpBase==""）时执行 Stop(expectedRun=op_B) 成功后，
	//      op_B 必须写入 RetiredEnsureOps，拦住迟到的无围栏 N-1 Ensure(op_B.1)。
	instR8B := "ins_r8_retire_n1_run"
	opR8BEB := makeULIDOpAt(nowMS+95, 0xF3)
	opR8BS := makeULIDOpAt(nowMS+90, 0xF4) // 同毫秒或时钟偏差使 B >= S
	fR6.mu.Lock()
	fR6.instances[instR8B] = docker.StateRunning
	fR6.tokens[instR8B] = "ctr-r8b-1"
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR8BS + ".1", InstanceId: instR8B, GraceSeconds: 5,
		ExpectedRunOpId: opR8BEB, RequireDurableStopAck: false, FenceSeq: 10,
	}}})
	aR6.Wait()
	drainR6(chR6)
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR8BEB + ".1", InstanceId: instR8B, TenantId: "tnt_1", Image: "img:1", FenceSeq: 0,
	}}})
	aR6.Wait()
	if r := next(t, chR6).GetResult(); r == nil || r.GetOk() || r.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("R8-2: delayed unfenced N-1 Ensure %s.1 restarted stopped instance: %+v", opR8BEB, r)
	}
	drainR6(chR6)

	// 45) 第九轮 R9-P1 / R9-P2 回归：
	//   a) R9-P1: 隧道连通但 reportOperation 内 Status 瞬态失败时，含糊 PendingStopOpID 错误（TIMEOUT）不得发往控制面毒化 PG，
	//      待恢复后 Reconcile 观察到 stopped 再升级并重放 Ok=true。
	instR9A := "ins_r9_status_err_withhold"
	opR9AE := makeULIDOpAt(nowMS+100, 0xF5)
	opR9AS := makeULIDOpAt(nowMS+105, 0xF6)
	fR6.tokens[instR9A] = "ctr-r9a-1"
	aR6.SetSender(sink{ch: chR6})
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR9AE + ".1", InstanceId: instR9A, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	drainR6(chR6)
	fR6.mu.Lock()
	fR6.stopErr = context.DeadlineExceeded
	fR6.onStop = func() {
		fR6.mu.Lock()
		fR6.statusErr = errors.New("docker daemon temporarily down")
		fR6.mu.Unlock()
	}
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR9AS + ".1", InstanceId: instR9A, GraceSeconds: 5,
		ExpectedRunOpId: opR9AE, RequireDurableStopAck: true, FenceSeq: 11,
	}}})
	aR6.Wait()
	for len(chR6) > 0 {
		if r := (<-chR6).GetResult(); r != nil && r.GetOperationId() == opR9AS+".1" && !r.GetOk() {
			t.Fatalf("R9-P1: reportOperation sent unconfirmed TIMEOUT while Status failed: %+v", r)
		}
	}
	fR6.mu.Lock()
	fR6.stopErr = nil
	fR6.onStop = nil
	fR6.statusErr = nil
	fR6.instances[instR9A] = docker.StateStopped
	fR6.mu.Unlock()
	if rep := aR6.Reconcile(ctx); rep == nil {
		t.Fatal("R9-P1: Reconcile returned nil")
	}
	foundR9Ok := false
	for len(chR6) > 0 {
		if r := (<-chR6).GetResult(); r != nil && r.GetOperationId() == opR9AS+".1" && r.GetOk() {
			foundR9Ok = true
		}
	}
	if !foundR9Ok {
		t.Fatal("R9-P1: Reconcile did not promote and replay Ok=true after daemon recovered")
	}

	//   b) R9-P2: 同操作回滚 Stop(op_X.2, expectedRun=op_X) 完成后清空 LastEnsureOpBase（且不淘汰 op_X），
	//      使后续 N-1 时钟偏差 Ensure(op_Y) + 用户 Stop(op_Z.1, expectedRun=op_Y) 成功停机而非永久 STALE_STOP。
	instR9B := "ins_r9_same_op_rollback"
	opR9BX := makeULIDOpAt(nowMS+120, 0xF7)
	opR9BY := makeULIDOpAt(nowMS+115, 0xF8) // 时钟偏差导致 Y < X
	opR9BZ := makeULIDOpAt(nowMS+125, 0xF9)
	fR6.tokens[instR9B] = "ctr-r9b-1"
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR9BX + ".1", InstanceId: instR9B, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR9BX + ".2", InstanceId: instR9B, GraceSeconds: 5,
		ExpectedRunOpId: opR9BX, RequireDurableStopAck: false, FenceSeq: 11,
	}}})
	aR6.Wait()
	drainR6(chR6)
	// N-1 在时钟偏差下执行 Ensure(op_Y) 启动 ctr-r9b-2
	fR6.mu.Lock()
	fR6.instances[instR9B] = docker.StateRunning
	fR6.tokens[instR9B] = "ctr-r9b-2"
	fR6.mu.Unlock()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR9BZ + ".1", InstanceId: instR9B, GraceSeconds: 5,
		ExpectedRunOpId: opR9BY, RequireDurableStopAck: false, FenceSeq: 12,
	}}})
	aR6.Wait()
	if r := next(t, chR6).GetResult(); r == nil || !r.GetOk() || r.GetOperationId() != opR9BZ+".1" {
		t.Fatalf("R9-P2: user Stop after same-op rollback + N-1 skewed Ensure failed: %+v", r)
	}
	drainR6(chR6)

	// 46) 第十轮 R10-P2-1 / R10-P2-2 回归：
	//   a) R10-P2-1 (Trace B): N-1 复用同容器 ID 执行时钟偏差 Ensure(op_Y) 后，携带严格更高 PG fence_seq 的用户 Stop(op_Z) 须放行停机而非永久 STALE_STOP。
	instR10A := "ins_r10_reuse_cid_skew"
	opR10AX := makeULIDOpAt(nowMS+140, 0xA3)
	opR10AY := makeULIDOpAt(nowMS+130, 0xA4) // 时钟偏差 Y < X
	opR10AZ := makeULIDOpAt(nowMS+145, 0xA5)
	fR6.tokens[instR10A] = "ctr-r10-same"
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR10AX + ".1", InstanceId: instR10A, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	drainR6(chR6)
	// N-1 停机并复用同一容器 ID ctr-r10-same 重建 opR10AY（未写 WAL）；升级后用户对 opR10AY 发起 Stop(fence=13 > 10)。
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR10AZ + ".1", InstanceId: instR10A, GraceSeconds: 5,
		ExpectedRunOpId: opR10AY, RequireDurableStopAck: false, FenceSeq: 13,
	}}})
	aR6.Wait()
	if r := next(t, chR6).GetResult(); r == nil || !r.GetOk() || r.GetOperationId() != opR10AZ+".1" {
		t.Fatalf("R10-P2-1: user Stop with strictly newer fenceSeq after N-1 same-CID skewed Ensure failed: %+v", r)
	}
	drainR6(chR6)

	//   b) R10-P2-2: 首次对未知/升级存活实例记录 STOP_NOT_DISPATCHED 时绝不可标记 Deleted=true，
	//      防止 4096 槽位淘汰无墓碑擦除 CompletedStops[op.1] 与 LastResult。
	instR10B := "ins_r10_stop_not_dispatched_live"
	opR10BS := makeULIDOpAt(nowMS+150, 0xA6) + ".1"
	if err := aR6.ops.recordPreDispatchStopRejection(instR10B, opR10BS, 50, &tunnelv1.OperationResult{
		OperationId: opR10BS, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "status err",
	}); err != nil {
		t.Fatal(err)
	}
	if rec := aR6.ops.instances[instR10B]; rec == nil || rec.Deleted {
		t.Fatalf("R10-P2-2: STOP_NOT_DISPATCHED on upgraded live instance must NOT set Deleted=true, got rec=%+v", rec)
	}

	// 47) 第十一轮 R11-P1 / R11-P2 回归：
	//   a) R11-P1: Stop 完成后 PendingStopOpID 清空并转入 LastStoppedOpID，若容器已从 prov.List() 消失（StateMissing），
	//      后续每轮 Reconcile 仍须通过 confirmedStoppedInstanceIDs 持续补发 [stopped_attempt=<LastStoppedOpID>]。
	instR11A := "ins_r11_missing_reemit"
	opR11AE := makeULIDOpAt(nowMS+160, 0xB7)
	opR11AS := makeULIDOpAt(nowMS+165, 0xB8)
	fR6.tokens[instR11A] = "ctr-r11a-1"
	aR6.SetSender(sink{ch: chR6})
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR11AE + ".1", InstanceId: instR11A, TenantId: "tnt_1", Image: "img:1", FenceSeq: 10,
	}}})
	aR6.Wait()
	aR6.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR11AS + ".1", InstanceId: instR11A, GraceSeconds: 5,
		ExpectedRunOpId: opR11AE, RequireDurableStopAck: true, FenceSeq: 11,
	}}})
	aR6.Wait()
	drainR6(chR6)
	// 模拟容器已从 Docker List 消失（StateMissing），连续两次 Reconcile 均须持续上报 missing + [stopped_attempt=opR11AS.1]。
	fR6.mu.Lock()
	delete(fR6.instances, instR11A)
	fR6.mu.Unlock()
	for round := 1; round <= 2; round++ {
		rep := aR6.Reconcile(ctx)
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
			t.Fatalf("R11-P1 round %d: Reconcile omitted StateMissing [stopped_attempt=%s.1] for confirmed stopped instance", round, opR11AS)
		}
	}

	//   b) R11-P2: 已有 rec.Deleted=true（例如先 Delete 后经 N-1 Rebuild Ensure 重建）收到 STOP_NOT_DISPATCHED 或 Stop 时，
	//      必须清除 Deleted=false，防止 4096 淘汰无墓碑擦除 CompletedStops 与 LastResult。
	instR11B := "ins_r11_preexisting_deleted"
	opR11BD := makeULIDOpAt(nowMS+170, 0xB9) + ".1"
	opR11BS := makeULIDOpAt(nowMS+175, 0xBA) + ".1"
	if err := aR6.ops.record(instR11B, "delete", opR11BD, 10, &tunnelv1.OperationResult{OperationId: opR11BD, Ok: true}); err != nil {
		t.Fatal(err)
	}
	if !aR6.ops.instances[instR11B].Deleted {
		t.Fatal("precondition: expected Deleted=true after Delete")
	}
	if err := aR6.ops.recordPreDispatchStopRejection(instR11B, opR11BS, 12, &tunnelv1.OperationResult{
		OperationId: opR11BS, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "missing container token",
	}); err != nil {
		t.Fatal(err)
	}
	if aR6.ops.instances[instR11B].Deleted {
		t.Fatal("R11-P2: STOP_NOT_DISPATCHED on pre-existing Deleted=true record must clear Deleted=false")
	}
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
	hang := p.hangIDs[id]
	dur := p.hangDur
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

type detailFakeProvider struct {
	*fakeProvider
	detail string
}

func (p *detailFakeProvider) Status(ctx context.Context, id string) (docker.Status, error) {
	st, err := p.fakeProvider.Status(ctx, id)
	if err != nil {
		return st, err
	}
	p.mu.Lock()
	st.Detail = p.detail
	p.mu.Unlock()
	return st, nil
}

func (p *detailFakeProvider) List(ctx context.Context) ([]docker.Status, error) {
	list, err := p.fakeProvider.List(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	d := p.detail
	p.mu.Unlock()
	for i := range list {
		list[i].Detail = d
	}
	return list, nil
}

type budgetObservingProvider struct {
	*fakeProvider
	listDelay       time.Duration
	statusDelay     time.Duration
	statusDeadlines []time.Time
	statusOrder     []string
}

func (p *budgetObservingProvider) List(ctx context.Context) ([]docker.Status, error) {
	p.mu.Lock()
	d := p.listDelay
	p.mu.Unlock()
	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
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
	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return docker.Status{}, ctx.Err()
		}
	}
	return p.fakeProvider.Status(ctx, id)
}

type idAwareFakeProvider struct {
	*faultyStatusStopFakeProvider
	lastStoppedContainerID string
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

func (p *faultyStatusStopFakeProvider) Status(ctx context.Context, id string) (docker.Status, error) {
	p.mu.Lock()
	serr := p.statusErr
	tok := p.tokens[id]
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
	serr := p.stopErr
	hook := p.onStop
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	if serr != nil {
		return serr
	}
	return p.fakeProvider.Stop(ctx, id, grace)
}

type tokenFakeProvider struct {
	*fakeProvider
	tokens map[string]string
}

func (p *tokenFakeProvider) Status(ctx context.Context, id string) (docker.Status, error) {
	st, err := p.fakeProvider.Status(ctx, id)
	if err != nil {
		return st, err
	}
	p.mu.Lock()
	st.RuntimeToken = p.tokens[id]
	p.mu.Unlock()
	return st, nil
}

func (p *tokenFakeProvider) List(ctx context.Context) ([]docker.Status, error) {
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
