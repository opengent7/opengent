package operator

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// fakeInstances 模拟集群：Ensure / Stop 立即把实例调和为 result 指定的阶段。
type fakeInstances struct {
	mu      sync.Mutex
	items   map[string]*v1alpha1.AgentInstance
	ensures int
	// fail 非空时 Ensure 的结果为 Failed。
	fail string
	// ensureErr 非空时 Ensure 直接返回它（例如写入拉取 Secret 被 RBAC 拒绝）。
	ensureErr error
	// last 是最近一次 Ensure 的期望状态。
	last k8s.EnsureSpec
	// waiting 非空时 Ensure 后实例停在 Pending（消息为 waiting），WaitResult 一直等到 ctx 结束（Pod 等待调度）。
	waiting string
}

func newFake() *fakeInstances { return &fakeInstances{items: map[string]*v1alpha1.AgentInstance{}} }

func (f *fakeInstances) Ensure(_ context.Context, s k8s.EnsureSpec) (*v1alpha1.AgentInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensures++
	f.last = s
	if f.ensureErr != nil {
		return nil, f.ensureErr
	}
	ai := &v1alpha1.AgentInstance{Spec: v1alpha1.AgentInstanceSpec{
		InstanceID: s.InstanceID, TenantID: s.TenantID, ProjectID: s.ProjectID, Image: s.Image, Resources: s.Resources,
		Running: true, AttemptID: s.AttemptID,
	}}
	ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: s.AttemptID}
	if f.fail != "" {
		ai.Status.Phase, ai.Status.Message = v1alpha1.PhaseFailed, f.fail
	}
	if f.waiting != "" {
		ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhasePending, Message: f.waiting}
	}
	f.items[s.InstanceID] = ai
	return ai, nil
}

func (f *fakeInstances) Stop(_ context.Context, id, attempt string, _ time.Duration) (*v1alpha1.AgentInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ai, ok := f.items[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", k8s.ErrNotFound, id)
	}
	ai.Spec.Running, ai.Spec.AttemptID = false, attempt
	ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: attempt}
	return ai, nil
}

func (f *fakeInstances) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.items, id)
	return nil
}

func (f *fakeInstances) WaitResult(ctx context.Context, id, attempt string, progress func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ai := f.items[id]
	if ai != nil && ai.Spec.AttemptID == attempt && ai.Status.Phase == v1alpha1.PhasePending {
		cur := ai.DeepCopy()
		f.mu.Unlock()
		if progress != nil {
			progress(cur)
		}
		<-ctx.Done()
		f.mu.Lock()
		return k8s.Result{}, ctx.Err()
	}
	if ai == nil || ai.Status.ObservedAttemptID != attempt {
		return k8s.Result{}, context.DeadlineExceeded
	}
	return k8s.Result{Phase: ai.Status.Phase, Message: ai.Status.Message}, nil
}

func (f *fakeInstances) WaitGone(context.Context, string) error { return nil }

func (f *fakeInstances) Find(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ai, ok := f.items[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", k8s.ErrNotFound, id)
	}
	return ai.DeepCopy(), nil
}

func (f *fakeInstances) List(context.Context) ([]v1alpha1.AgentInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]v1alpha1.AgentInstance, 0, len(f.items))
	for _, ai := range f.items {
		out = append(out, *ai.DeepCopy())
	}
	return out, nil
}

func (f *fakeInstances) Dial(context.Context, string, uint32) (net.Conn, error) {
	return nil, fmt.Errorf("not supported")
}

type recorder struct {
	mu   sync.Mutex
	msgs []*tunnelv1.AgentMessage
}

func (r *recorder) Send(_ context.Context, m *tunnelv1.AgentMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
	return nil
}

func (r *recorder) take() []*tunnelv1.AgentMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.msgs
	r.msgs = nil
	return out
}

func newAgent(f *fakeInstances) (*Agent, *recorder) {
	a := New(f, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := &recorder{}
	a.SetSender(r)
	return a, r
}

const instID = "ins_01k0000000000000000000000a"

func ensureMsg(op string) *tunnelv1.ControlMessage {
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op, InstanceId: instID, TenantId: "tnt_01k0000000000000000000000a", ProjectId: "prj_01k0000000000000000000000a",
		Image: "img@sha256:00", Limits: &tunnelv1.Resources{CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
	}}}
}

// run 处理一条控制消息并返回回报的结果与状态。
func run(t *testing.T, a *Agent, r *recorder, msg *tunnelv1.ControlMessage) (*tunnelv1.OperationResult, *tunnelv1.InstanceStatus) {
	t.Helper()
	a.HandleControl(context.Background(), msg)
	a.Wait()
	msgs := r.take()
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want result + status", len(msgs))
	}
	return msgs[0].GetResult(), msgs[1].GetStatus()
}

func TestEnsureStopDelete(t *testing.T) {
	f := newFake()
	a, r := newAgent(f)

	res, st := run(t, a, r, ensureMsg("op_1.1"))
	if !res.GetOk() || res.GetOperationId() != "op_1.1" || st.GetState() != StateRunning {
		t.Fatalf("ensure: result %v status %v", res, st)
	}
	if got := f.items[instID].Spec.ProjectID; got != "prj_01k0000000000000000000000a" {
		t.Fatalf("project not passed to the cluster: %q", got)
	}

	res, st = run(t, a, r, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_2.1", InstanceId: instID}}})
	if !res.GetOk() || st.GetState() != StateStopped {
		t.Fatalf("stop: result %v status %v", res, st)
	}

	res, st = run(t, a, r, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{OperationId: "op_3.1", InstanceId: instID}}})
	if !res.GetOk() || st.GetState() != StateMissing {
		t.Fatalf("delete: result %v status %v", res, st)
	}
}

// 隧道断开重连后控制面重发同一尝试：期望状态按名称应用，集群中只有一个实例。
func TestRepeatedEnsureAfterReconnectKeepsOneInstance(t *testing.T) {
	f := newFake()
	a, r := newAgent(f)
	run(t, a, r, ensureMsg("op_1.1"))
	res, _ := run(t, a, r, ensureMsg("op_1.2"))
	if !res.GetOk() || res.GetOperationId() != "op_1.2" {
		t.Fatalf("second attempt: %v", res)
	}
	if len(f.items) != 1 {
		t.Fatalf("got %d instances, want 1", len(f.items))
	}
	if rep := a.Reconcile(context.Background()); len(rep.GetInstances()) != 1 || rep.GetInstances()[0].GetState() != StateRunning {
		t.Fatalf("reconcile: %v", rep)
	}
}

func TestEnsureFailureIsReported(t *testing.T) {
	f := newFake()
	f.fail = "ImagePullBackOff: not found"
	a, r := newAgent(f)
	res, st := run(t, a, r, ensureMsg("op_1.1"))
	if res.GetOk() || res.GetErrorCode() != "PROVIDER_ERROR" || st.GetState() != StateStopped {
		t.Fatalf("result %v status %v", res, st)
	}
}

// TestUnschedulableEnsureIsWithdrawn：Pod 等待调度超时后以 UNSCHEDULABLE 回报（控制面不再重试），并撤回这次启动，
// 集群之后有了容量也不会自行启动实例。
func TestUnschedulableEnsureIsWithdrawn(t *testing.T) {
	f := newFake()
	f.fail = k8s.MessageUnschedulable + "0/3 nodes are available: 3 Insufficient memory"
	a, r := newAgent(f)
	res, st := run(t, a, r, ensureMsg("op_1.1"))
	if res.GetOk() || res.GetErrorCode() != provider.CodeUnschedulable || !strings.Contains(res.GetMessage(), "Insufficient memory") {
		t.Fatalf("result %v", res)
	}
	ai, err := f.Find(context.Background(), instID)
	if err != nil {
		t.Fatal(err)
	}
	if ai.Spec.Running || ai.Spec.AttemptID != "op_1.1"+withdrawSuffix || st.GetState() != StateStopped {
		t.Fatalf("spec %+v status %v: the start must be withdrawn", ai.Spec, st)
	}
}

// TestStopPreemptsWaitingEnsure：Pod 等待调度期间回报一次等待状态；同一实例的停止（取消启动，D-115）不排在等待后面，
// 而是结束等待并立即执行，被结束的启动以失败回报。
func TestStopPreemptsWaitingEnsure(t *testing.T) {
	f := newFake()
	f.waiting = k8s.MessageWaitingForScheduling + "0/3 nodes are available: 3 Insufficient memory"
	a, r := newAgent(f)
	a.HandleControl(context.Background(), ensureMsg("op_1.1"))
	deadline := time.Now().Add(5 * time.Second)
	var waiting *tunnelv1.InstanceStatus
	for waiting == nil && time.Now().Before(deadline) {
		for _, m := range r.take() {
			if st := m.GetStatus(); st != nil && strings.Contains(st.GetDetail(), provider.DetailWaitingForScheduling) {
				waiting = st
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if waiting == nil {
		t.Fatal("no waiting status was reported")
	}
	done := make(chan struct{})
	go func() {
		a.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_1.2", InstanceId: instID}}})
		a.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stop waited behind the pending ensure")
	}
	results := map[string]*tunnelv1.OperationResult{}
	for _, m := range r.take() {
		if res := m.GetResult(); res != nil {
			results[res.GetOperationId()] = res
		}
	}
	if res := results["op_1.1"]; res == nil || res.GetOk() {
		t.Fatalf("ensure result %v: the preempted ensure must fail", res)
	}
	if res := results["op_1.2"]; res == nil || !res.GetOk() {
		t.Fatalf("stop result %v", res)
	}
	if f.items[instID].Spec.Running {
		t.Fatal("instance still running after stop")
	}
}

// TestEnsurePassesArchAndRegistry：自定义镜像的架构与拉取凭据传给集群（Pod 的 kubernetes.io/arch 选择器与 og-registry
// Secret 由 k8s.Cluster 写入）；集群内组件不能写入拉取 Secret 时以可判定的错误码回报，控制面据此直接失败而不重试。
func TestEnsurePassesArchAndRegistry(t *testing.T) {
	f := newFake()
	a, r := newAgent(f)
	msg := ensureMsg("op_1.1")
	msg.GetEnsure().Arch = "arm64"
	msg.GetEnsure().RegistryAuth = &tunnelv1.RegistryAuth{Server: "registry.example.com", Username: "robot", Password: "pw"}
	if res, _ := run(t, a, r, msg); !res.GetOk() {
		t.Fatalf("ensure: %v", res)
	}
	if f.last.Arch != "arm64" || f.last.Registry == nil || f.last.Registry.Username != "robot" {
		t.Fatalf("spec = %+v", f.last)
	}

	f.ensureErr = fmt.Errorf("%w (namespace og-x): secrets \"og-registry\" is forbidden", k8s.ErrRegistrySecretForbidden)
	res, _ := run(t, a, r, ensureMsg("op_2.1"))
	if res.GetOk() || res.GetErrorCode() != provider.CodeRegistrySecretForbidden || !strings.Contains(res.GetMessage(), "re-apply the RBAC manifest") {
		t.Fatalf("result %v", res)
	}
}

func TestStopOfMissingInstanceSucceeds(t *testing.T) {
	a, r := newAgent(newFake())
	res, st := run(t, a, r, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_1.1", InstanceId: instID}}})
	if !res.GetOk() || st.GetState() != StateMissing {
		t.Fatalf("result %v status %v", res, st)
	}
}

func TestHeartbeatAndReconcile(t *testing.T) {
	f := newFake()
	a, _ := newAgent(f)
	f.items["a"] = &v1alpha1.AgentInstance{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "a", Running: true, Resources: v1alpha1.InstanceResources{CPUMillis: 1000, MemoryBytes: 1 << 30}},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning},
	}
	f.items["b"] = &v1alpha1.AgentInstance{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "b", Running: false, Resources: v1alpha1.InstanceResources{CPUMillis: 2000, MemoryBytes: 2 << 30}},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped},
	}
	now := metav1.Now()
	f.items["c"] = &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &now},
		Spec:       v1alpha1.AgentInstanceSpec{InstanceID: "c", Running: true},
		Status:     v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning},
	}
	hb := a.Heartbeat()
	if hb.GetRunningInstances() != 1 || hb.GetUsed().GetCpuMillis() != 1000 || !hb.GetHostFirewall().GetHealthy() {
		t.Fatalf("heartbeat: %v", hb)
	}
	rep := a.Reconcile(context.Background())
	states := map[string]string{}
	for _, s := range rep.GetInstances() {
		states[s.GetInstanceId()] = s.GetState()
	}
	if len(states) != 2 || states["a"] != StateRunning || states["b"] != StateStopped {
		t.Fatalf("reconcile: %v (instances being deleted must be left out)", states)
	}
}
