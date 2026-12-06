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

	// 4) P2-3: 4096 实例满载时第 4097 个实例 WAL 持久化失败必须恢复被淘汰的第 0 号实例记录
	tr := newOpTracker()
	for i := range maxTrackedInstances {
		id := fmt.Sprintf("ins_cap_%04d", i)
		if err := tr.begin(id, "ensure", "op_boot.1"); err != nil {
			t.Fatalf("seed instance %d: %v", i, err)
		}
	}
	blocker := filepath.Join(t.TempDir(), "file-not-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr.statePath = filepath.Join(blocker, opStateFileName)
	if err := tr.begin("ins_cap_4096", "stop", "op_overflow.1"); err == nil {
		t.Fatal("expected persist failure on 4097th instance")
	}
	if len(tr.instances) != maxTrackedInstances || len(tr.order) != maxTrackedInstances {
		t.Fatalf("tracker sizes after failed eviction rollback = (%d, %d), want (%d, %d)",
			len(tr.instances), len(tr.order), maxTrackedInstances, maxTrackedInstances)
	}
	if tr.instances["ins_cap_0000"] == nil || tr.instances["ins_cap_0000"].LastEnsureOpBase != "op_boot" {
		t.Fatalf("evicted instance ins_cap_0000 was not restored on WAL failure: %+v", tr.instances["ins_cap_0000"])
	}
	if _, exists := tr.instances["ins_cap_4096"]; exists {
		t.Fatal("failed 4097th instance must not remain in tracker map")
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
	if err := aRec1.ops.begin(instRec, "stop", "op_seq.4"); err != nil {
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
}
