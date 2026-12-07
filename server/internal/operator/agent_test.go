package operator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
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
	rev     int
	// fail 非空时 Ensure 的结果为 Failed。
	fail string
	// ensureErr 非空时 Ensure 直接返回它（例如写入拉取 Secret 被 RBAC 拒绝）。
	ensureErr error
	// last 是最近一次 Ensure 的期望状态。
	last k8s.EnsureSpec
	// waiting 非空时 Ensure 后实例停在 Pending（消息为 waiting），WaitResult 一直等到 ctx 结束（Pod 等待调度）。
	waiting string
	// stopErr 非空时 Stop 直接返回该错误，模拟撤回写入集群失败。
	stopErr error
	// withdrawHook 非空时接管 WithdrawAttempt，用于模拟写入 *-withdraw 成功但删除 Pod 临时失败等场景。
	withdrawHook func(ctx context.Context, id, expectedAttempt, resourceVersion, withdrawAttempt string) (*v1alpha1.AgentInstance, bool, error)
	// findDirectHook 非空时接管 FindDirect。
	findDirectHook func(ctx context.Context, id string) (*v1alpha1.AgentInstance, error)
	// waitHook 非空时接管 WaitResult，用于模拟进入和离开调度等待。
	waitHook func(ctx context.Context, id, attempt string, progress func(*v1alpha1.AgentInstance)) (k8s.Result, error)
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
	if existing, ok := f.items[s.InstanceID]; ok {
		if k8s.IsSupersededSameOperation(s.AttemptID, existing.Spec.AttemptID) {
			return existing.DeepCopy(), fmt.Errorf("%w: %s superseded by %s", k8s.ErrAttemptSuperseded, s.AttemptID, existing.Spec.AttemptID)
		}
		if s.AttemptID != "" && !existing.Spec.Running && existing.Spec.AttemptID == s.AttemptID+k8s.WithdrawSuffix {
			return existing.DeepCopy(), nil
		}
	}
	f.rev++
	ai := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{ResourceVersion: fmt.Sprintf("%d", f.rev)},
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: s.InstanceID, TenantID: s.TenantID, ProjectID: s.ProjectID, Image: s.Image, Resources: s.Resources,
			Running: true, AttemptID: s.AttemptID,
		},
	}
	ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: s.AttemptID}
	if f.fail != "" {
		ai.Status.Phase, ai.Status.Message = v1alpha1.PhaseFailed, f.fail
	}
	if f.waiting != "" {
		ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhasePending, Message: f.waiting}
	}
	f.items[s.InstanceID] = ai
	return ai.DeepCopy(), nil
}

func (f *fakeInstances) Stop(_ context.Context, id, attempt string, _ time.Duration) (*v1alpha1.AgentInstance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopErr != nil {
		return nil, f.stopErr
	}
	ai, ok := f.items[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", k8s.ErrNotFound, id)
	}
	if k8s.IsSupersededSameOperation(attempt, ai.Spec.AttemptID) {
		return ai.DeepCopy(), fmt.Errorf("%w: %s superseded by %s", k8s.ErrAttemptSuperseded, attempt, ai.Spec.AttemptID)
	}
	f.rev++
	ai.ResourceVersion = fmt.Sprintf("%d", f.rev)
	ai.Spec.Running, ai.Spec.AttemptID = false, attempt
	ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: attempt}
	return ai.DeepCopy(), nil
}

func (f *fakeInstances) WithdrawAttempt(ctx context.Context, id, expectedAttempt, resourceVersion, withdrawAttempt string) (*v1alpha1.AgentInstance, bool, error) {
	f.mu.Lock()
	hook := f.withdrawHook
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, id, expectedAttempt, resourceVersion, withdrawAttempt)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopErr != nil {
		return nil, false, f.stopErr
	}
	ai, ok := f.items[id]
	if !ok {
		return nil, false, fmt.Errorf("%w: %s", k8s.ErrNotFound, id)
	}
	if (!ai.Spec.Running && withdrawAttempt != "" && ai.Spec.AttemptID == withdrawAttempt) || ai.Spec.AttemptID != expectedAttempt {
		return ai.DeepCopy(), false, nil
	}
	f.rev++
	ai.ResourceVersion = fmt.Sprintf("%d", f.rev)
	ai.Spec.Running, ai.Spec.AttemptID = false, withdrawAttempt
	ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: withdrawAttempt}
	return ai.DeepCopy(), true, nil
}

func (f *fakeInstances) Delete(_ context.Context, id, attempt string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ai, ok := f.items[id]; ok && k8s.IsSupersededSameOperation(attempt, ai.Spec.AttemptID) {
		return fmt.Errorf("%w: %s superseded by %s", k8s.ErrAttemptSuperseded, attempt, ai.Spec.AttemptID)
	}
	delete(f.items, id)
	return nil
}

func (f *fakeInstances) WaitResult(ctx context.Context, id, attempt string, progress func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
	f.mu.Lock()
	hook := f.waitHook
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, id, attempt, progress)
	}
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

func (f *fakeInstances) WaitStopped(ctx context.Context, id, attempt string) (k8s.Result, error) {
	f.mu.Lock()
	ai := f.items[id]
	hook := f.waitHook
	f.mu.Unlock()
	if hook == nil && ai == nil {
		return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
	}
	return f.WaitResult(ctx, id, attempt, nil)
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

func (f *fakeInstances) FindDirect(ctx context.Context, id string) (*v1alpha1.AgentInstance, error) {
	f.mu.Lock()
	hook := f.findDirectHook
	f.mu.Unlock()
	if hook != nil {
		return hook(ctx, id)
	}
	return f.Find(ctx, id)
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
	if res.GetOk() || res.GetErrorCode() != provider.CodeUnschedulable {
		t.Fatalf("result %v", res)
	}
	clean, ok := provider.UnschedulableWithdrawn(res.GetErrorCode() + ": " + res.GetMessage())
	if !ok || strings.Contains(clean, provider.DetailUnschedulableWithdrawn) || !strings.Contains(clean, "Insufficient memory") {
		t.Fatalf("UnschedulableWithdrawn(%q) = (%q, %v)", res.GetErrorCode()+": "+res.GetMessage(), clean, ok)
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

func TestUnschedulableWithdrawFailureAndNotFoundHandling(t *testing.T) {
	t.Run("stop error reports UNSCHEDULABLE without withdrawn marker for cross-version safety", func(t *testing.T) {
		f := newFake()
		f.fail = k8s.MessageUnschedulable + strings.Repeat("0/50 nodes are available: Insufficient cpu. ", 20)
		f.stopErr = fmt.Errorf("apiserver unavailable")
		a, r := newAgent(f)
		res, _ := run(t, a, r, ensureMsg("op_1.1"))
		detail := res.GetErrorCode() + ": " + res.GetMessage()
		if res.GetOk() || res.GetErrorCode() != provider.CodeUnschedulable || !strings.Contains(res.GetMessage(), "[withdraw_pending]") {
			t.Fatalf("result %v: failed withdrawal must report UNSCHEDULABLE with [withdraw_pending]", res)
		}
		if _, ok := provider.UnschedulableWithdrawn(detail); ok {
			t.Fatalf("unconfirmed withdrawal must not match UnschedulableWithdrawn: %s", detail)
		}
	})

	t.Run("ErrNotFound during inline withdraw Stop is treated as confirmed withdrawal", func(t *testing.T) {
		f := newFake()
		f.fail = k8s.MessageUnschedulable + "0/2 nodes are available"
		f.stopErr = k8s.ErrNotFound
		a, r := newAgent(f)
		res, _ := run(t, a, r, ensureMsg("op_1.2"))
		detail := res.GetErrorCode() + ": " + res.GetMessage()
		if res.GetOk() || res.GetErrorCode() != provider.CodeUnschedulable {
			t.Fatalf("expected UNSCHEDULABLE (not INSTANCE_NOT_FOUND), got %v", res)
		}
		if _, ok := provider.UnschedulableWithdrawn(detail); !ok {
			t.Fatalf("ErrNotFound on withdraw Stop must report confirmed [withdrawn], got %s", detail)
		}
	})

	t.Run("ErrNotFound during inline withdraw wait is treated as confirmed withdrawal", func(t *testing.T) {
		f := newFake()
		f.waitHook = func(_ context.Context, _ string, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			if strings.HasSuffix(attempt, withdrawSuffix) {
				return k8s.Result{}, k8s.ErrNotFound
			}
			return k8s.Result{Phase: v1alpha1.PhaseFailed, Message: k8s.MessageUnschedulable + "0/2 nodes are available"}, nil
		}
		a, r := newAgent(f)
		res, _ := run(t, a, r, ensureMsg("op_1.3"))
		detail := res.GetErrorCode() + ": " + res.GetMessage()
		if res.GetOk() || res.GetErrorCode() != provider.CodeUnschedulable {
			t.Fatalf("expected UNSCHEDULABLE (not INSTANCE_NOT_FOUND), got %v", res)
		}
		if _, ok := provider.UnschedulableWithdrawn(detail); !ok {
			t.Fatalf("ErrNotFound on withdraw wait must report confirmed [withdrawn], got %s", detail)
		}
	})
}

func TestWaitingEnsureReportsLeavingScheduling(t *testing.T) {
	f := newFake()
	f.waitHook = func(_ context.Context, id, attempt string, progress func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		if progress != nil {
			progress(&v1alpha1.AgentInstance{
				Spec:   v1alpha1.AgentInstanceSpec{InstanceID: id, Running: true, AttemptID: attempt},
				Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhasePending, Message: k8s.MessageWaitingForScheduling + "0/1 nodes are available"},
			})
			progress(&v1alpha1.AgentInstance{
				Spec:   v1alpha1.AgentInstanceSpec{InstanceID: id, Running: true, AttemptID: attempt},
				Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhasePending, Message: "ContainerCreating"},
			})
		}
		f.mu.Lock()
		if ai := f.items[id]; ai != nil {
			ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: attempt}
		}
		f.mu.Unlock()
		return k8s.Result{Phase: v1alpha1.PhaseRunning}, nil
	}
	a, r := newAgent(f)
	a.HandleControl(context.Background(), ensureMsg("op_1.1"))
	a.Wait()
	var details []string
	for _, m := range r.take() {
		if st := m.GetStatus(); st != nil {
			details = append(details, st.GetDetail())
		}
	}
	if len(details) < 3 || !strings.Contains(details[0], provider.DetailWaitingForScheduling) || details[1] != "Pending: ContainerCreating" {
		t.Fatalf("reported status details = %v, want waiting followed by non-waiting Pending update", details)
	}
}

func TestSetScheduleTimeoutExtendsOperationTimeout(t *testing.T) {
	a, _ := newAgent(newFake())
	a.SetScheduleTimeout(20 * time.Minute)
	if a.opTimeout != 25*time.Minute {
		t.Fatalf("opTimeout = %v, want 25m", a.opTimeout)
	}
}

func TestPendingUnschedulableWithdrawalSelfHealsOnHeartbeatAndReconcile(t *testing.T) {
	f := newFake()
	f.fail = k8s.MessageUnschedulable + "0/2 nodes are available: Insufficient cpu."
	f.stopErr = fmt.Errorf("apiserver temporarily unavailable")
	a, r := newAgent(f)

	res, _ := run(t, a, r, ensureMsg("op_r44.1"))
	if res.GetOk() || res.GetErrorCode() != provider.CodeUnschedulable || !strings.Contains(res.GetMessage(), "[withdraw_pending]") {
		t.Fatalf("expected UNSCHEDULABLE with [withdraw_pending], got %v", res)
	}

	// 内联撤回失败期间，对账状态必须携带 [attempt=op_r44.1] 以便新版控制面即使丢失最终回报也能进入持久撤回。
	rep := a.Reconcile(context.Background())
	if len(rep.GetInstances()) != 1 {
		t.Fatalf("reconcile instances = %v", rep.GetInstances())
	}
	gotAttempt, gotWhy, ok := provider.UnschedulableAttemptFailed(rep.GetInstances()[0].GetDetail())
	if !ok || gotAttempt != "op_r44.1" || !strings.Contains(gotWhy, "Insufficient cpu") {
		t.Fatalf("reconcile detail = %q, want attempt=op_r44.1 unschedulable", rep.GetInstances()[0].GetDetail())
	}

	// 即使混部期间旧版控制面已将操作终结而不再下发 Stop，集群 API 恢复后下一次 Heartbeat 也会自愈把 Spec.Running 收敛为 false。
	f.mu.Lock()
	f.stopErr = nil
	f.mu.Unlock()
	hb := a.Heartbeat()
	if hb.GetRunningInstances() != 0 {
		t.Fatalf("running instances after self-heal heartbeat = %d, want 0", hb.GetRunningInstances())
	}
	f.mu.Lock()
	ai := f.items[instID]
	f.mu.Unlock()
	if ai == nil || ai.Spec.Running || ai.Status.Phase != v1alpha1.PhaseStopped {
		t.Fatalf("AgentInstance after self-heal = %+v, want Running=false Phase=Stopped", ai)
	}
}

func TestWithdrawnReconcileDetailStaleSnapshotAndCapacityRecoveryBeforeHeartbeat(t *testing.T) {
	t.Run("reconnect Reconcile after completed withdrawal carries withdrawn_attempt", func(t *testing.T) {
		f := newFake()
		f.fail = k8s.MessageUnschedulable + "0/2 nodes are available"
		a, r := newAgent(f)
		a.SetSender(nil) // 模拟断线丢失最终 OperationResult
		a.HandleControl(context.Background(), ensureMsg("op_lost.1"))
		a.Wait()

		a.SetSender(r)
		rep := a.Reconcile(context.Background())
		if len(rep.GetInstances()) != 1 {
			t.Fatalf("reconcile instances = %v", rep.GetInstances())
		}
		gotAttempt, ok := provider.UnschedulableAttemptWithdrawn(rep.GetInstances()[0].GetDetail())
		if !ok || gotAttempt != "op_lost.1" {
			t.Fatalf("reconcile detail = %q, want Stopped: [withdrawn_attempt=op_lost.1]", rep.GetInstances()[0].GetDetail())
		}
	})

	t.Run("stale Heartbeat list snapshot does not stop a newly succeeded Ensure", func(t *testing.T) {
		f := newFake()
		f.fail = k8s.MessageUnschedulable + "0/2 nodes are available"
		f.stopErr = fmt.Errorf("apiserver unavailable")
		a, r := newAgent(f)
		_, _ = run(t, a, r, ensureMsg("op_old.1"))

		staleList, err := f.List(context.Background())
		if err != nil || len(staleList) != 1 {
			t.Fatalf("stale list = %v, %v", staleList, err)
		}

		// 在旧心跳处理 staleList 之前，新一次启动 op_new.1 已成功运行。
		f.mu.Lock()
		f.fail = ""
		f.stopErr = nil
		f.mu.Unlock()
		resNew, stNew := run(t, a, r, ensureMsg("op_new.1"))
		if !resNew.GetOk() || stNew.GetState() != StateRunning {
			t.Fatalf("new ensure failed: %v %v", resNew, stNew)
		}

		a.sweepPendingWithdrawals(context.Background(), staleList)
		f.mu.Lock()
		cur := f.items[instID]
		f.mu.Unlock()
		if cur == nil || !cur.Spec.Running || cur.Spec.AttemptID != "op_new.1" || cur.Status.Phase != v1alpha1.PhaseRunning {
			t.Fatalf("stale sweep clobbered new ensure: %+v", cur)
		}
	})

	t.Run("pending withdrawal survives capacity recovery before next Heartbeat", func(t *testing.T) {
		f := newFake()
		f.fail = k8s.MessageUnschedulable + "0/2 nodes are available"
		f.stopErr = fmt.Errorf("apiserver unavailable")
		a, r := newAgent(f)
		res, _ := run(t, a, r, ensureMsg("op_r54.1"))
		if res.GetErrorCode() != provider.CodeUnschedulable || !strings.Contains(res.GetMessage(), "[withdraw_pending]") {
			t.Fatalf("unexpected result: %v", res)
		}

		// 模拟旧控制面按 UNSCHEDULABLE 结束操作，且下次心跳前集群扩容使同一尝试的阶段变为 Running。
		f.mu.Lock()
		f.stopErr = nil
		f.items[instID].Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: "op_r54.1"}
		f.mu.Unlock()

		hb := a.Heartbeat()
		if hb.GetRunningInstances() != 0 {
			t.Fatalf("running_instances = %d, want 0", hb.GetRunningInstances())
		}
		f.mu.Lock()
		cur := f.items[instID]
		f.mu.Unlock()
		if cur == nil || cur.Spec.Running || cur.Spec.AttemptID != "op_r54.1-withdraw" {
			t.Fatalf("pending withdrawal did not stop recovered pod: %+v", cur)
		}
	})

	t.Run("Reconcile under reconcileMu write lock does not deadlock with concurrent Stop holding instance lock", func(t *testing.T) {
		f := newFake()
		f.fail = k8s.MessageUnschedulable + "0/2 nodes are available"
		f.stopErr = fmt.Errorf("apiserver unavailable")
		a, r := newAgent(f)
		_, _ = run(t, a, r, ensureMsg("op_r61.1"))

		stopEntered := make(chan struct{})
		f.mu.Lock()
		f.stopErr = nil
		f.waitHook = func(_ context.Context, _ string, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			close(stopEntered)
			return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
		}
		f.mu.Unlock()

		// 模拟 tunnel.Agent 全量对账先持有 reconcileMu 写锁，同时 Stop 已完成集群操作并持实例锁等待 reconcileMu 读锁。
		a.ReconcileGuard().Lock()
		a.HandleControl(context.Background(), &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_stop.1", InstanceId: instID}},
		})
		<-stopEntered
		time.Sleep(20 * time.Millisecond)

		reconcileDone := make(chan *tunnelv1.ReconcileReport, 1)
		go func() {
			rctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			reconcileDone <- a.Reconcile(rctx)
		}()

		select {
		case rep := <-reconcileDone:
			if rep == nil {
				t.Fatal("Reconcile returned nil report")
			}
		case <-time.After(250 * time.Millisecond):
			a.ReconcileGuard().Unlock()
			t.Fatal("Reconcile deadlocked with concurrent Stop holding instance lock")
		}
		a.ReconcileGuard().Unlock()
		a.Wait()
	})

	t.Run("sweeping a stale list from op_old.1 never clears pending withdrawal recorded for op_new.1", func(t *testing.T) {
		f := newFake()
		f.fail = k8s.MessageUnschedulable + "0/2 nodes are available"
		f.stopErr = fmt.Errorf("apiserver unavailable")
		a, r := newAgent(f)
		_, _ = run(t, a, r, ensureMsg("op_old.1"))

		staleList, err := f.List(context.Background())
		if err != nil || len(staleList) != 1 {
			t.Fatalf("stale list = %v, %v", staleList, err)
		}

		// op_new.1 同样触发调度超时且内联撤回失败，记录新的待撤回尝试。
		_, _ = run(t, a, r, ensureMsg("op_new.1"))

		// 处理旧快照时 apiserver 仍失败：不得清除 op_new.1 的待撤回记录。
		a.sweepPendingWithdrawals(context.Background(), staleList)

		// 随后 apiserver 恢复且集群扩容把 op_new.1 标成 Running，下一次心跳仍必须将其撤回停止。
		f.mu.Lock()
		f.stopErr = nil
		f.items[instID].Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: "op_new.1"}
		f.mu.Unlock()

		hb := a.Heartbeat()
		if hb.GetRunningInstances() != 0 {
			t.Fatalf("running_instances = %d, want 0", hb.GetRunningInstances())
		}
		f.mu.Lock()
		cur := f.items[instID]
		f.mu.Unlock()
		if cur == nil || cur.Spec.Running || cur.Spec.AttemptID != "op_new.1-withdraw" {
			t.Fatalf("op_new.1 pending withdrawal lost after stale sweep: %+v", cur)
		}
	})

	t.Run("CR-recovered withdrawal retries after partial *-withdraw patch + pod delete failure and across second restart", func(t *testing.T) {
		for _, restartBetweenHeartbeats := range []bool{false, true} {
			f := newFake()
			f.items[instID] = &v1alpha1.AgentInstance{
				ObjectMeta: metav1.ObjectMeta{ResourceVersion: "1"},
				Spec: v1alpha1.AgentInstanceSpec{
					InstanceID: instID, TenantID: "tnt_01k0000000000000000000000a", ProjectID: "prj_01k0000000000000000000000a",
					Running: true, AttemptID: "op_r72.1",
				},
				Status: v1alpha1.AgentInstanceStatus{
					Phase:             v1alpha1.PhaseFailed,
					ObservedAttemptID: "op_r72.1",
					Message:           k8s.MessageUnschedulable + "0/2 nodes available",
				},
			}
			calls := 0
			podDeleted := false
			f.withdrawHook = func(_ context.Context, id, expectedAttempt, _ /* rv */, withdrawAttempt string) (*v1alpha1.AgentInstance, bool, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				calls++
				ai := f.items[id]
				if calls == 1 {
					// 首次心跳：CR 已成功写出 Running=false, AttemptID=op_r72.1-withdraw，但删除旧 Pod 临时失败。
					ai.ResourceVersion = "2"
					ai.Spec.Running, ai.Spec.AttemptID = false, withdrawAttempt
					return nil, true, fmt.Errorf("transient delete pod failure")
				}
				if expectedAttempt != "op_r72.1" || withdrawAttempt != "op_r72.1-withdraw" {
					return nil, false, fmt.Errorf("unexpected withdraw args (%q, %q)", expectedAttempt, withdrawAttempt)
				}
				podDeleted = true
				ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: withdrawAttempt}
				return ai.DeepCopy(), false, nil
			}

			// 以空 pendingWithdrawals 启动首次恢复。
			a1, _ := newAgent(f)
			_ = a1.Heartbeat()
			if calls != 1 || podDeleted {
				t.Fatalf("after first heartbeat: calls=%d podDeleted=%v, want 1/false", calls, podDeleted)
			}

			targetAgent := a1
			if restartBetweenHeartbeats {
				// 两次心跳之间再次重启 Operator（内存 pendingWithdrawals 再次清空）。
				targetAgent, _ = newAgent(f)
			}
			_ = targetAgent.Heartbeat()
			if calls != 2 || !podDeleted {
				t.Fatalf("restart=%v after second heartbeat: calls=%d podDeleted=%v, want 2/true", restartBetweenHeartbeats, calls, podDeleted)
			}

			// 收敛到 Stopped(ObservedAttemptID=op_r72.1-withdraw) 后不再重复调用 WithdrawAttempt。
			_ = targetAgent.Heartbeat()
			if calls != 2 {
				t.Fatalf("restart=%v after settled third heartbeat: calls=%d, want 2", restartBetweenHeartbeats, calls)
			}
		}
	})

	t.Run("never reports [withdrawn] while CR is still Pending or cache lags, and same-attempt Ensure replay stays stopped", func(t *testing.T) {
		// 路径 1：实时 CR 已是本次 *-withdraw 且仍处于 Pending（WithdrawAttempt 返回 withdrawn=false），等待未完成时必须报 [withdraw_pending]。
		f1 := newFake()
		f1.withdrawHook = func(_ context.Context, id, _ /* expected */, _ /* rv */, withdrawAttempt string) (*v1alpha1.AgentInstance, bool, error) {
			f1.mu.Lock()
			defer f1.mu.Unlock()
			ai := f1.items[id]
			ai.Spec.Running, ai.Spec.AttemptID = false, withdrawAttempt
			ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhasePending, Message: "stopping"}
			return ai.DeepCopy(), false, nil
		}
		f1.waitHook = func(_ context.Context, _ string, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			if strings.HasSuffix(attempt, k8s.WithdrawSuffix) {
				return k8s.Result{}, context.DeadlineExceeded
			}
			return k8s.Result{Phase: v1alpha1.PhaseFailed, Message: k8s.MessageUnschedulable + "0/2 nodes available"}, nil
		}
		a1, r1 := newAgent(f1)
		res1, _ := run(t, a1, r1, ensureMsg("op_r81a.1"))
		if res1.GetOk() || !strings.Contains(res1.GetMessage(), "[withdraw_pending]") || strings.Contains(res1.GetMessage(), provider.DetailUnschedulableWithdrawn) {
			t.Fatalf("path 1 prematurely confirmed withdrawal while Pending: %+v", res1)
		}
		if a1.pendingWithdrawal(instID) != "op_r81a.1" {
			t.Fatalf("pendingWithdrawal = %q, want op_r81a.1", a1.pendingWithdrawal(instID))
		}

		// 路径 2：WaitStopped 超时后即使缓存停在原尝试 op_r81b.1，只要直连读取确认未由新尝试接管且未 Stopped，仍必须保留 [withdraw_pending]。
		f2 := newFake()
		f2.waitHook = func(_ context.Context, _ string, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			if strings.HasSuffix(attempt, k8s.WithdrawSuffix) {
				return k8s.Result{}, context.DeadlineExceeded
			}
			return k8s.Result{Phase: v1alpha1.PhaseFailed, Message: k8s.MessageUnschedulable + "0/2 nodes available"}, nil
		}
		f2.findDirectHook = func(_ context.Context, _ string) (*v1alpha1.AgentInstance, error) {
			return &v1alpha1.AgentInstance{
				Spec:   v1alpha1.AgentInstanceSpec{InstanceID: instID, Running: true, AttemptID: "op_r81b.1"},
				Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhasePending, Message: "stopping"},
			}, nil
		}
		a2, r2 := newAgent(f2)
		res2, _ := run(t, a2, r2, ensureMsg("op_r81b.1"))
		if res2.GetOk() || !strings.Contains(res2.GetMessage(), "[withdraw_pending]") || strings.Contains(res2.GetMessage(), provider.DetailUnschedulableWithdrawn) {
			t.Fatalf("path 2 prematurely confirmed withdrawal on original attempt: %+v", res2)
		}
		if a2.pendingWithdrawal(instID) != "op_r81b.1" {
			t.Fatalf("pendingWithdrawal = %q, want op_r81b.1", a2.pendingWithdrawal(instID))
		}

		// 已成功撤回的 op_r82.1 被重放同一条 Ensure(op_r82.1) 时保持停止并回报 [withdrawn]；随后新编号 op_r82.2 正常启动。
		f3 := newFake()
		f3.fail = k8s.MessageUnschedulable + "0/2 nodes available"
		a3, r3 := newAgent(f3)
		firstRes, _ := run(t, a3, r3, ensureMsg("op_r82.1"))
		if firstRes.GetOk() || !strings.Contains(firstRes.GetMessage(), provider.DetailUnschedulableWithdrawn) {
			t.Fatalf("initial unschedulable withdraw = %+v", firstRes)
		}
		f3.mu.Lock()
		f3.fail = ""
		f3.mu.Unlock()
		replayRes, replaySt := run(t, a3, r3, ensureMsg("op_r82.1"))
		if replayRes.GetOk() || !strings.Contains(replayRes.GetMessage(), provider.DetailUnschedulableWithdrawn) || replaySt.GetState() != StateStopped {
			t.Fatalf("replayed Ensure(op_r82.1) = (%+v, %+v), want withdrawn + stopped", replayRes, replaySt)
		}
		nextRes, nextSt := run(t, a3, r3, ensureMsg("op_r82.2"))
		if !nextRes.GetOk() || nextSt.GetState() != StateRunning {
			t.Fatalf("new attempt Ensure(op_r82.2) = (%+v, %+v), want ok + running", nextRes, nextSt)
		}

		// 更高序号 op_r82.2 正在运行时重放旧的 Ensure(op_r82.1)，必须立即以 ATTEMPT_SUPERSEDED 结束且不覆盖运行中的 op_r82.2。
		staleRes, staleSt := run(t, a3, r3, ensureMsg("op_r82.1"))
		if staleRes.GetOk() || staleRes.GetErrorCode() != "ATTEMPT_SUPERSEDED" || staleSt.GetState() != StateRunning {
			t.Fatalf("stale Ensure(op_r82.1) while op_r82.2 running = (%+v, %+v), want ATTEMPT_SUPERSEDED + running", staleRes, staleSt)
		}

		// 实时 Spec.AttemptID=op.1, Running=false，状态残留 Stopped / ObservedAttemptID=op.1-withdraw 时，
		// 无论 WaitStopped 返回成功还是超时，两条分支都必须保留 [withdraw_pending] 并登记 pendingWithdrawals。
		for _, waitTimesOut := range []bool{false, true} {
			f93 := newFake()
			firstCall := true
			f93.waitHook = func(_ context.Context, _ string, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
				if !strings.HasSuffix(attempt, k8s.WithdrawSuffix) && firstCall {
					firstCall = false
					return k8s.Result{Phase: v1alpha1.PhaseFailed, Message: k8s.MessageUnschedulable + "0/2 nodes available"}, nil
				}
				if waitTimesOut {
					return k8s.Result{}, context.DeadlineExceeded
				}
				return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
			}
			f93.withdrawHook = func(_ context.Context, id, _ /* expected */, _ /* rv */, _ /* withdraw */ string) (*v1alpha1.AgentInstance, bool, error) {
				f93.mu.Lock()
				defer f93.mu.Unlock()
				ai := f93.items[id]
				ai.Spec.Running, ai.Spec.AttemptID = false, "op_r93.1"
				ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: "op_r93.1-withdraw"}
				return ai.DeepCopy(), false, nil
			}
			a93, r93 := newAgent(f93)
			res93, _ := run(t, a93, r93, ensureMsg("op_r93.1"))
			if res93.GetOk() || !strings.Contains(res93.GetMessage(), "[withdraw_pending]") || strings.Contains(res93.GetMessage(), provider.DetailUnschedulableWithdrawn) {
				t.Fatalf("waitTimesOut=%v prematurely confirmed [withdrawn]: %+v", waitTimesOut, res93)
			}
			if a93.pendingWithdrawal(instID) != "op_r93.1" {
				t.Fatalf("waitTimesOut=%v pendingWithdrawal = %q, want op_r93.1", waitTimesOut, a93.pendingWithdrawal(instID))
			}
			// 延伸到后续心跳与对账——只要实时 CR 仍停留在未收敛状态（Running=false, Spec.AttemptID=op_r93.1），
			// Heartbeat() 与 Reconcile() 绝不能清掉 pendingWithdrawal；一旦底层恢复正常收敛为 Stopped/op_r93.1-withdraw，下一轮心跳才清理。
			_ = a93.Heartbeat()
			if a93.pendingWithdrawal(instID) != "op_r93.1" {
				t.Fatalf("waitTimesOut=%v Heartbeat cleared unsettled pendingWithdrawal: got %q, want op_r93.1",
					waitTimesOut, a93.pendingWithdrawal(instID))
			}
			_ = a93.Reconcile(context.Background())
			if a93.pendingWithdrawal(instID) != "op_r93.1" {
				t.Fatalf("waitTimesOut=%v Reconcile cleared unsettled pendingWithdrawal: got %q, want op_r93.1",
					waitTimesOut, a93.pendingWithdrawal(instID))
			}
			f93.mu.Lock()
			f93.withdrawHook = nil
			f93.mu.Unlock()
			_ = a93.Heartbeat()
			if a93.pendingWithdrawal(instID) != "" {
				t.Fatalf("waitTimesOut=%v Heartbeat did not clear pendingWithdrawal after settling Stopped: got %q",
					waitTimesOut, a93.pendingWithdrawal(instID))
			}
		}

		// HandleControl(Stop) 在 informer 缓存未命中但实时 API 中 CR 仍为 Running=true 时绝不能误报 Ok=true。
		f91 := newFake()
		a91, r91 := newAgent(f91)
		a91.opTimeout = 60 * time.Millisecond
		_, _ = run(t, a91, r91, ensureMsg("op_r91.1"))
		// 模拟 Stop 调用遇到异常或等待期间实时 CR 仍为 Running=true（不把缓存空当作成功）：
		f91.mu.Lock()
		f91.waitHook = func(ctx context.Context, _ string, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			<-ctx.Done()
			return k8s.Result{}, ctx.Err()
		}
		f91.mu.Unlock()
		f91.findDirectHook = func(_ context.Context, _ string) (*v1alpha1.AgentInstance, error) {
			return &v1alpha1.AgentInstance{
				Spec:   v1alpha1.AgentInstanceSpec{InstanceID: instID, Running: true, AttemptID: "op_r91.1"},
				Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: "op_r91.1"},
			}, nil
		}
		stopRes, stopSt := run(t, a91, r91, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_stop_r91.1", InstanceId: instID}},
		})
		if stopRes.GetOk() || stopSt.GetState() != StateRunning {
			t.Fatalf("Stop reported success while live CR still Running: (%+v, %+v)", stopRes, stopSt)
		}

		// 结合真实 k8s.Cluster 验证空 informer 缓存下 HandleControl(Stop) 不会把缓存未命中当作成功：
		// 必须直连定位并把实时 CR 改为 Running=false，在调和器尚未写入 Stopped 前超时返回 Ok=false，绝不残留 Running=true + Ok=true。
		sc := runtime.NewScheme()
		if err := clientgoscheme.AddToScheme(sc); err != nil {
			t.Fatal(err)
		}
		if err := v1alpha1.AddToScheme(sc); err != nil {
			t.Fatal(err)
		}
		liveK8s := fake.NewClientBuilder().WithScheme(sc).WithStatusSubresource(&v1alpha1.AgentInstance{}).Build()
		emptyInformer := fake.NewClientBuilder().WithScheme(sc).WithStatusSubresource(&v1alpha1.AgentInstance{}).Build()
		if _, err := k8s.NewCluster(liveK8s).Ensure(context.Background(), k8s.EnsureSpec{
			AttemptID: "op_real_91.1", InstanceID: instID,
			TenantID: "tnt_01k0000000000000000000000a", ProjectID: "prj_01k0000000000000000000000a",
			Image: "img@sha256:00", Resources: v1alpha1.InstanceResources{CPUMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
		}); err != nil {
			t.Fatal(err)
		}
		lagCluster := k8s.NewCluster(&laggingReadClient{Client: liveK8s, reader: emptyInformer}).WithAPIReader(liveK8s)
		realAgent := New(lagCluster, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		realAgent.opTimeout = 60 * time.Millisecond
		realRec := &recorder{}
		realAgent.SetSender(realRec)
		realAgent.HandleControl(context.Background(), &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_real_stop.1", InstanceId: instID}},
		})
		realAgent.Wait()
		for _, m := range realRec.take() {
			if r := m.GetResult(); r != nil && r.GetOk() {
				t.Fatalf("real Cluster Stop with empty cache reported Ok=true before CR settled Stopped: %+v", r)
			}
		}
		liveAfterStop, err := k8s.NewCluster(liveK8s).FindDirect(context.Background(), instID)
		if err != nil {
			t.Fatal(err)
		}
		if liveAfterStop.Spec.Running || liveAfterStop.Spec.AttemptID != "op_real_stop.1" {
			t.Fatalf("live CR after Stop with empty cache = %+v, want Running=false AttemptID=op_real_stop.1", liveAfterStop.Spec)
		}

		// 通过真实 operator.Agent + k8s.Cluster，先创建新一代 op_rebuild.3，再重放旧的 Delete(op_rebuild.2)，
		// 必须回报 Ok=false / ATTEMPT_SUPERSEDED，且直连查询确认新一代 CR 完好无损。
		rebuildK8s := fake.NewClientBuilder().WithScheme(sc).WithStatusSubresource(&v1alpha1.AgentInstance{}).Build()
		rebuildCluster := k8s.NewCluster(rebuildK8s)
		if _, err := rebuildCluster.Ensure(context.Background(), k8s.EnsureSpec{
			AttemptID: "op_rebuild.3", InstanceID: instID,
			TenantID: "tnt_01k0000000000000000000000a", ProjectID: "prj_01k0000000000000000000000a",
			Image: "img@sha256:00", Resources: v1alpha1.InstanceResources{CPUMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
		}); err != nil {
			t.Fatal(err)
		}
		rebuildAgent := New(rebuildCluster, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		rebuildRec := &recorder{}
		rebuildAgent.SetSender(rebuildRec)
		staleDelRes, _ := run(t, rebuildAgent, rebuildRec, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{OperationId: "op_rebuild.2", InstanceId: instID}},
		})
		if staleDelRes.GetOk() || staleDelRes.GetErrorCode() != "ATTEMPT_SUPERSEDED" {
			t.Fatalf("stale Delete(op_rebuild.2) result = %+v, want Ok=false ATTEMPT_SUPERSEDED", staleDelRes)
		}
		survivingCR, err := rebuildCluster.FindDirect(context.Background(), instID)
		if err != nil || survivingCR.Spec.AttemptID != "op_rebuild.3" {
			t.Fatalf("CR after stale Delete(op_rebuild.2) = (%+v, %v), want op_rebuild.3 intact", survivingCR, err)
		}

		// 进行中的 Ensure(op_x.2) 等待期间收到旧序号 Stop(op_x.1) 与 Delete(op_x.1) 时绝不能取消新启动；
		// 而合法的新序号 Stop(op_y.3) 仍能立即抢占等待中的 Ensure(op_y.2)。
		f102 := newFake()
		enteredWait := make(chan struct{})
		releaseEnsure := make(chan struct{})
		f102.waitHook = func(ctx context.Context, _ string, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			if attempt == "op_x.2" {
				close(enteredWait)
				select {
				case <-ctx.Done():
					return k8s.Result{}, ctx.Err()
				case <-releaseEnsure:
					return k8s.Result{Phase: v1alpha1.PhaseRunning}, nil
				}
			}
			return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
		}
		a102, r102 := newAgent(f102)
		a102.HandleControl(context.Background(), ensureMsg("op_x.2"))
		<-enteredWait

		// 投递旧序号 Stop(op_x.1) 与旧序号 Delete(op_x.1)：都不能抢占取消 op_x.2。
		a102.HandleControl(context.Background(), &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_x.1", InstanceId: instID}},
		})
		a102.HandleControl(context.Background(), &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{OperationId: "op_x.1", InstanceId: instID}},
		})
		time.Sleep(25 * time.Millisecond)
		close(releaseEnsure)
		a102.Wait()

		resultsByOp := map[string]*tunnelv1.OperationResult{}
		var staleCodes []string
		r102.mu.Lock()
		for _, m := range r102.msgs {
			if res := m.GetResult(); res != nil {
				if res.GetOperationId() == "op_x.2" {
					resultsByOp["op_x.2"] = res
				} else if res.GetOperationId() == "op_x.1" {
					staleCodes = append(staleCodes, res.GetErrorCode())
				}
			}
		}
		r102.mu.Unlock()
		if got := resultsByOp["op_x.2"]; got == nil || !got.GetOk() {
			t.Fatalf("Ensure(op_x.2) should succeed unaffected by stale Stop/Delete(op_x.1), got %+v", got)
		}
		if len(staleCodes) != 2 || staleCodes[0] != "ATTEMPT_SUPERSEDED" || staleCodes[1] != "ATTEMPT_SUPERSEDED" {
			t.Fatalf("stale Stop/Delete(op_x.1) error codes = %v, want [ATTEMPT_SUPERSEDED ATTEMPT_SUPERSEDED]", staleCodes)
		}
		if live102, err := f102.FindDirect(context.Background(), instID); err != nil || !live102.Spec.Running || live102.Spec.AttemptID != "op_x.2" {
			t.Fatalf("live CR after stale Stop/Delete = (%+v, %v), want Running=true op_x.2", live102, err)
		}

		// 验证合法的新序号 Stop(op_y.3) 仍能立即抢占等待调度的 Ensure(op_y.2)。
		fPreempt := newFake()
		enteredY := make(chan struct{})
		fPreempt.waitHook = func(ctx context.Context, _ string, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			if attempt == "op_y.2" {
				close(enteredY)
				<-ctx.Done()
				return k8s.Result{}, ctx.Err()
			}
			return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
		}
		aPreempt, rPreempt := newAgent(fPreempt)
		aPreempt.opTimeout = 10 * time.Second
		aPreempt.HandleControl(context.Background(), ensureMsg("op_y.2"))
		<-enteredY
		startPreempt := time.Now()
		aPreempt.HandleControl(context.Background(), &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{OperationId: "op_y.3", InstanceId: instID}},
		})
		aPreempt.Wait()
		if elapsed := time.Since(startPreempt); elapsed > 2*time.Second {
			t.Fatalf("newer Stop(op_y.3) did not preempt Ensure(op_y.2) promptly: took %s", elapsed)
		}
		var stopY3 *tunnelv1.OperationResult
		rPreempt.mu.Lock()
		for _, m := range rPreempt.msgs {
			if res := m.GetResult(); res != nil && res.GetOperationId() == "op_y.3" {
				stopY3 = res
			}
		}
		rPreempt.mu.Unlock()
		if stopY3 == nil || !stopY3.GetOk() {
			t.Fatalf("newer Stop(op_y.3) result = %+v, want Ok=true", stopY3)
		}
	})
}

type laggingReadClient struct {
	client.Client
	reader client.Reader
}

func (c *laggingReadClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return c.reader.Get(ctx, key, obj, opts...)
}

func (c *laggingReadClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return c.reader.List(ctx, list, opts...)
}

// TestOperatorReconcileTagsConfirmedStopAttempt 覆盖 v30 P1-5：
// 当 CR 已持久确认 Spec.Running=false、Status.Phase=Stopped 且 Spec.AttemptID == Status.ObservedAttemptID 时，
// Reconcile 必须在 detail 中写入 [stopped_attempt=<op>.<n>] 标签，确保丢回执重连后控制面能安全收敛。
func TestOperatorReconcileTagsConfirmedStopAttempt(t *testing.T) {
	f := newFake()
	f.mu.Lock()
	f.items["ins_k8s_stopped"] = &v1alpha1.AgentInstance{
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: "ins_k8s_stopped",
			Running:    false,
			AttemptID:  "op_k8s_1.1",
		},
		Status: v1alpha1.AgentInstanceStatus{
			Phase:             v1alpha1.PhaseStopped,
			ObservedAttemptID: "op_k8s_1.1",
		},
	}
	f.items["ins_k8s_unconfirmed"] = &v1alpha1.AgentInstance{
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: "ins_k8s_unconfirmed",
			Running:    false,
			AttemptID:  "op_k8s_2.2",
		},
		Status: v1alpha1.AgentInstanceStatus{
			Phase:             v1alpha1.PhaseStopped,
			ObservedAttemptID: "op_k8s_2.1",
		},
	}
	f.mu.Unlock()

	a, _ := newAgent(f)
	rep := a.Reconcile(context.Background())
	if rep == nil || len(rep.GetInstances()) != 2 {
		t.Fatalf("Reconcile = %+v, want 2 instances", rep)
	}
	byID := map[string]*tunnelv1.InstanceStatus{}
	for _, st := range rep.GetInstances() {
		byID[st.GetInstanceId()] = st
	}
	gotConfirmed := byID["ins_k8s_stopped"]
	attemptID, ok := provider.StopAttemptConfirmed(gotConfirmed.GetDetail())
	if gotConfirmed.GetState() != StateStopped || !ok || attemptID != "op_k8s_1.1" {
		t.Fatalf("confirmed stopped CR = %+v, want [stopped_attempt=op_k8s_1.1]", gotConfirmed)
	}
	gotUnconfirmed := byID["ins_k8s_unconfirmed"]
	if _, ok := provider.StopAttemptConfirmed(gotUnconfirmed.GetDetail()); ok {
		t.Fatalf("mismatched ObservedAttemptID must NOT emit stopped_attempt tag: %+v", gotUnconfirmed)
	}

	// v31 P1-6: 升级后的 Operator 必须在 NodeInfo 中声明 DurableStopAck=true。
	if !a.NodeInfo().GetDurableStopAck() {
		t.Fatal("upgraded operator NodeInfo must advertise DurableStopAck=true")
	}

	// 携带 ExpectedRunOpId 且 FindDirect 遇到临时 API 错误时，必须 fail-closed 返回 STOP_NOT_DISPATCHED 且不调用 Stop。
	fErr := newFake()
	fErr.findDirectHook = func(context.Context, string) (*v1alpha1.AgentInstance, error) {
		return nil, errors.New("apiserver temporarily unavailable")
	}
	aErr, rErr := newAgent(fErr)
	aErr.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId: "op_fd_err.1", InstanceId: "ins_fd_err", ExpectedRunOpId: "op_prev_ensure",
		}},
	})
	aErr.Wait()
	if len(rErr.msgs) < 1 || rErr.msgs[0].GetResult() == nil {
		t.Fatalf("expected OperationResult message, got %+v", rErr.msgs)
	}
	resErr := rErr.msgs[0].GetResult()
	if resErr.GetOk() || resErr.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("Stop when FindDirect fails with ExpectedRunOpId = %+v, want %s", resErr, provider.CodeStopNotDispatched)
	}
}

type conflictAdvancingClient struct {
	client.Client
	backing    client.Client
	patchCalls atomic.Int32
	newGenOp   string
}

func (c *conflictAdvancingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	call := c.patchCalls.Add(1)
	if call == 1 {
		if ai, ok := obj.(*v1alpha1.AgentInstance); ok {
			// 在第一次 Patch 真正提交前推进后端 CR 到新一代运行（模拟并发 Ensure 已抢先更新 ResourceVersion），返回真实 409 Conflict。
			var cur v1alpha1.AgentInstance
			if err := c.backing.Get(ctx, client.ObjectKeyFromObject(ai), &cur); err != nil {
				return err
			}
			base := cur.DeepCopy()
			cur.Spec.Running = true
			cur.Spec.AttemptID = c.newGenOp
			if err := c.backing.Patch(ctx, &cur, client.MergeFrom(base)); err != nil {
				return err
			}
			return apierrors.NewConflict(schema.GroupResource{Group: "opengent.io", Resource: "agentinstances"}, ai.Name, errors.New("object has been modified"))
		}
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

// TestOperatorStopOptimisticLockConflictRechecksExpectedRunOpID 覆盖 v34 P1-2（以及 P1-3 防御）：
//  1. 真实 operator.Agent + 真实 k8s.Cluster + 内存 K8s client：第一次 Patch 遇到 409 冲突期间 CR 推进到新一代 op_new.1，
//     重试循环重新读取 CR 时必须再次校验 expectedRunOpID，立刻返回 STALE_STOP，绝不发起第二次 Patch 停掉新一代 CR；
//  2. 受保护的 Stop（RequireDurableStopAck=true）缺失 expected_run_op_id 时，Operator 在触碰集群前 fail-closed 返回 STOP_NOT_DISPATCHED。
func TestOperatorStopOptimisticLockConflictRechecksExpectedRunOpID(t *testing.T) {
	sch := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(sch); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(sch); err != nil {
		t.Fatal(err)
	}
	const ns = "default"
	const targetInst = "ins_k8s_conflict_fence"
	// 使用按时间严格递增的真实生产格式 ULID（v35 P1-3）：409 冲突重读到新一代运行 CR 时，
	// 必须优先校验 expectedRunOpID 并明确返回 STALE_STOP（而非被 ULID 先后拦截成 ATTEMPT_SUPERSEDED）。
	opOldGen := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opStaleStop := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opNewGen := ids.New(ids.Operation)
	initial := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name:      targetInst,
			Namespace: ns,
			Labels:    map[string]string{k8s.LabelInstance: targetInst},
		},
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: targetInst,
			Running:    true,
			AttemptID:  opOldGen + ".1",
		},
		Status: v1alpha1.AgentInstanceStatus{
			Phase:             v1alpha1.PhaseRunning,
			ObservedAttemptID: opOldGen + ".1",
		},
	}
	backing := fake.NewClientBuilder().WithScheme(sch).WithStatusSubresource(initial).WithObjects(initial).Build()
	wrapped := &conflictAdvancingClient{
		Client:   backing,
		backing:  backing,
		newGenOp: opNewGen + ".1",
	}
	cluster := k8s.NewCluster(wrapped).WithAPIReader(backing)
	a := New(cluster, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{DurableStopAck: true} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := &recorder{}
	a.SetSender(r)

	// 1) 第一次 Patch 冲突且 CR 已推进到 opNewGen.1（真实生产 ULID）：必须返回 STALE_STOP，仅 1 次冲突 Patch，新代次仍 Running=true。
	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId:           opStaleStop + ".1",
			InstanceId:            targetInst,
			GraceSeconds:          5,
			ExpectedRunOpId:       opOldGen,
			RequireDurableStopAck: true,
			FenceSeq:              2,
		}},
	})
	a.Wait()
	msgs := r.take()
	if len(msgs) < 1 || msgs[0].GetResult() == nil {
		t.Fatalf("expected OperationResult message, got %+v", msgs)
	}
	res := msgs[0].GetResult()
	if res.GetOk() || res.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("Stop after conflict + generation advance (real ULIDs) = %+v, want %s", res, provider.CodeStaleStop)
	}
	if gotPatches := wrapped.patchCalls.Load(); gotPatches != 1 {
		t.Fatalf("patch_calls = %d, want 1 (must NOT issue second patch after conflict revealed newer generation)", gotPatches)
	}
	var live v1alpha1.AgentInstance
	if err := backing.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: targetInst}, &live); err != nil {
		t.Fatalf("get live CR: %v", err)
	}
	if !live.Spec.Running || live.Spec.AttemptID != opNewGen+".1" {
		t.Fatalf("newer generation CR was mutated by stale Stop: running=%v attempt=%q want %q", live.Spec.Running, live.Spec.AttemptID, opNewGen+".1")
	}

	// 2) RequireDurableStopAck=true 但 ExpectedRunOpId 为空：fail-closed 返回 STOP_NOT_DISPATCHED 且 0 次新 Patch。
	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId:           ids.New(ids.Operation) + ".1",
			InstanceId:            targetInst,
			GraceSeconds:          5,
			ExpectedRunOpId:       "",
			RequireDurableStopAck: true,
		}},
	})
	a.Wait()
	msgs2 := r.take()
	if len(msgs2) < 1 || msgs2[0].GetResult() == nil {
		t.Fatalf("expected OperationResult for empty expected_run_op_id, got %+v", msgs2)
	}
	if r2 := msgs2[0].GetResult(); r2.GetOk() || r2.GetErrorCode() != provider.CodeStopNotDispatched {
		t.Fatalf("protected Stop without expected_run_op_id = %+v, want %s", r2, provider.CodeStopNotDispatched)
	}
	if gotPatches := wrapped.patchCalls.Load(); gotPatches != 1 {
		t.Fatalf("protected Stop without expected_run_op_id must NOT patch CR, patch_calls=%d", gotPatches)
	}
}

type patchObservingStopClient struct {
	client.Client
	patchCalls atomic.Int32
}

func (c *patchObservingStopClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	c.patchCalls.Add(1)
	if err := c.Client.Patch(ctx, obj, patch, opts...); err != nil {
		return err
	}
	// 模拟集群控制器把 Spec.Running=false 立即调和为 PhaseStopped（ObservedAttemptID 匹配）。
	if ai, ok := obj.(*v1alpha1.AgentInstance); ok && !ai.Spec.Running {
		var cur v1alpha1.AgentInstance
		if err := c.Get(ctx, client.ObjectKeyFromObject(ai), &cur); err == nil {
			base := cur.DeepCopy()
			cur.Status.Phase = v1alpha1.PhaseStopped
			cur.Status.ObservedAttemptID = cur.Spec.AttemptID
			_ = c.Status().Patch(ctx, &cur, client.MergeFrom(base))
		}
	}
	return nil
}

// TestOperatorStopUsesFenceSeqUnderClockSkew 覆盖 v35 P2-5：
//  1. 期望运行 ID 与实时 CR 完全匹配且携带更高数据库 fence_seq=12，即使签发 Stop 的控制面副本时钟早 1ms，
//     无论 CR 已有 AnnotationFenceSeq="11" 还是升级前存量无注解 CR，均必须放行 Patch 并写入新序号；
//  2. 携带更旧 fence_seq=10 < 11 的过期命令（即使其 ULID 时间戳更晚），必须在 Patch 前被拒收，0 次 Patch。
func TestOperatorStopUsesFenceSeqUnderClockSkew(t *testing.T) {
	sch := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(sch); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(sch); err != nil {
		t.Fatal(err)
	}
	makeOpAt := func(ms uint64, fill byte) string {
		var u ulid.ULID
		_ = u.SetTime(ms)
		for i := 6; i < len(u); i++ {
			u[i] = fill
		}
		return "op_" + strings.ToLower(u.String())
	}
	nowMS := uint64(time.Now().UTC().UnixMilli())
	opEnsure := makeOpAt(nowMS, 0x22)
	opStopSkewed := makeOpAt(nowMS-1, 0x11) // 签发副本时钟早 1ms
	opStopFuture := makeOpAt(nowMS+5, 0x33) // 时钟更晚但 fence_seq 更小

	for _, tc := range []struct {
		name           string
		initialAnn     map[string]string
		instName       string
		stopOp         string
		stopSeq        uint64
		wantOK         bool
		wantErrCode    string
		wantPatchCalls int32
		wantRunning    bool
	}{
		{
			name:           "fenced_cr_clock_skew_accepted",
			initialAnn:     map[string]string{k8s.AnnotationFenceSeq: k8s.FormatFenceSeqAnnotation(11, opEnsure+".1")},
			instName:       "ins_k8s_skew_fenced",
			stopOp:         opStopSkewed + ".1",
			stopSeq:        12,
			wantOK:         true,
			wantPatchCalls: 1,
			wantRunning:    false,
		},
		{
			name:           "legacy_cr_no_annotation_clock_skew_accepted",
			initialAnn:     nil,
			instName:       "ins_k8s_skew_legacy",
			stopOp:         opStopSkewed + ".1",
			stopSeq:        12,
			wantOK:         true,
			wantPatchCalls: 1,
			wantRunning:    false,
		},
		{
			name:           "older_fence_seq_rejected_despite_newer_clock",
			initialAnn:     map[string]string{k8s.AnnotationFenceSeq: k8s.FormatFenceSeqAnnotation(11, opEnsure+".1")},
			instName:       "ins_k8s_stale_seq",
			stopOp:         opStopFuture + ".1",
			stopSeq:        10,
			wantOK:         false,
			wantErrCode:    provider.CodeStaleStop,
			wantPatchCalls: 0,
			wantRunning:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const ns = "default"
			initial := &v1alpha1.AgentInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:        tc.instName,
					Namespace:   ns,
					Labels:      map[string]string{k8s.LabelInstance: tc.instName},
					Annotations: tc.initialAnn,
				},
				Spec: v1alpha1.AgentInstanceSpec{
					InstanceID: tc.instName,
					Running:    true,
					AttemptID:  opEnsure + ".1",
				},
				Status: v1alpha1.AgentInstanceStatus{
					Phase:             v1alpha1.PhaseRunning,
					ObservedAttemptID: opEnsure + ".1",
				},
			}
			backing := fake.NewClientBuilder().WithScheme(sch).WithStatusSubresource(initial).WithObjects(initial).Build()
			obs := &patchObservingStopClient{Client: backing}
			cluster := k8s.NewCluster(obs).WithAPIReader(backing)
			a := New(cluster, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{DurableStopAck: true} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
			r := &recorder{}
			a.SetSender(r)

			a.HandleControl(context.Background(), &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
					OperationId:           tc.stopOp,
					InstanceId:            tc.instName,
					GraceSeconds:          5,
					ExpectedRunOpId:       opEnsure,
					RequireDurableStopAck: true,
					FenceSeq:              tc.stopSeq,
				}},
			})
			a.Wait()
			msgs := r.take()
			if len(msgs) < 1 || msgs[0].GetResult() == nil {
				t.Fatalf("expected OperationResult, got %+v", msgs)
			}
			res := msgs[0].GetResult()
			if res.GetOk() != tc.wantOK || (!tc.wantOK && res.GetErrorCode() != tc.wantErrCode) {
				t.Fatalf("result = %+v, want ok=%v code=%q", res, tc.wantOK, tc.wantErrCode)
			}
			if got := obs.patchCalls.Load(); got != tc.wantPatchCalls {
				t.Fatalf("patch_calls = %d, want %d", got, tc.wantPatchCalls)
			}
			var live v1alpha1.AgentInstance
			if err := backing.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: tc.instName}, &live); err != nil {
				t.Fatal(err)
			}
			if live.Spec.Running != tc.wantRunning {
				t.Fatalf("live.Spec.Running = %v, want %v", live.Spec.Running, tc.wantRunning)
			}
			if tc.wantOK && live.Annotations[k8s.AnnotationFenceSeq] != k8s.FormatFenceSeqAnnotation(12, tc.stopOp) {
				t.Fatalf("AnnotationFenceSeq = %q, want %q", live.Annotations[k8s.AnnotationFenceSeq], k8s.FormatFenceSeqAnnotation(12, tc.stopOp))
			}
		})
	}
}

// TestOperatorMixedVersionStaleFenceSeqAndPreemption 覆盖 v36 P1-1 与 P2-4：
//  1. P1-1: CR 先写入 op.1（带 AnnotationFenceSeq="10@op.1"），随后混部旧控制面把 CR 推进到 op.3（未刷新注解），
//     迟到的 Delete(op.2, fenceSeq=11) 以及跨操作迟到 Delete(opMid.1, fenceSeq=11 针对 N-1 写入的 opNew.1)
//     都必须因绑定校验与同操作序号守卫返回 ATTEMPT_SUPERSEDED，绝不删除新一代 CR；
//  2. P2-4: 当 op.3@33 正在等待启动时，匹配同一运行操作的旧 Stop(op.2@32) 绝不可在核验 CR 前抢占取消 op.3 的 context。
func TestOperatorMixedVersionStaleFenceSeqAndPreemption(t *testing.T) {
	sch := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(sch); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(sch); err != nil {
		t.Fatal(err)
	}
	const ns = "default"

	// 1a) 同操作混合版本：Ensure op.1@10 -> N-1 Ensure op.3（遗留旧注解 "10@op.1"）-> 迟到 Delete op.2@11 必须被拒。
	opSame := ids.New(ids.Operation)
	instSame := "ins_k8s_mixed_same_op"
	crSame := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name:        instSame,
			Namespace:   ns,
			Labels:      map[string]string{k8s.LabelInstance: instSame},
			Annotations: map[string]string{k8s.AnnotationFenceSeq: k8s.FormatFenceSeqAnnotation(10, opSame+".1")},
		},
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: instSame,
			Running:    true,
			AttemptID:  opSame + ".3", // 旧控制面写入 .3，注解仍停留在 10@op.1
		},
	}
	backingSame := fake.NewClientBuilder().WithScheme(sch).WithStatusSubresource(crSame).WithObjects(crSame).Build()
	clusterSame := k8s.NewCluster(backingSame).WithAPIReader(backingSame)
	aSame := New(clusterSame, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{DurableStopAck: true} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rSame := &recorder{}
	aSame.SetSender(rSame)
	aSame.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{
			OperationId: opSame + ".2", InstanceId: instSame, FenceSeq: 11,
		}},
	})
	aSame.Wait()
	msgsSame := rSame.take()
	if len(msgsSame) < 1 || msgsSame[0].GetResult() == nil || msgsSame[0].GetResult().GetOk() || msgsSame[0].GetResult().GetErrorCode() != "ATTEMPT_SUPERSEDED" {
		t.Fatalf("late Delete(.2@11) after N-1 Ensure(.3 with stale 10@.1) = %+v, want ATTEMPT_SUPERSEDED", msgsSame)
	}
	var liveSame v1alpha1.AgentInstance
	if err := backingSame.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: instSame}, &liveSame); err != nil {
		t.Fatalf("replacement CR .3 was deleted by stale .2@11: %v", err)
	}

	// 1b) 跨操作混合版本：CR 原为 opOld.1@10，N-1 推进到 opNew.1（遗留 10@opOld.1），迟到 Delete(opMid.1@11) 必须被拒。
	opOld := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opMid := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opNew := ids.New(ids.Operation)
	instCross := "ins_k8s_mixed_cross_op"
	crCross := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name:        instCross,
			Namespace:   ns,
			Labels:      map[string]string{k8s.LabelInstance: instCross},
			Annotations: map[string]string{k8s.AnnotationFenceSeq: k8s.FormatFenceSeqAnnotation(10, opOld+".1")},
		},
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: instCross,
			Running:    true,
			AttemptID:  opNew + ".1",
		},
	}
	backingCross := fake.NewClientBuilder().WithScheme(sch).WithStatusSubresource(crCross).WithObjects(crCross).Build()
	clusterCross := k8s.NewCluster(backingCross).WithAPIReader(backingCross)
	if err := clusterCross.DeleteWithFence(context.Background(), instCross, opMid+".1", 11); !errors.Is(err, k8s.ErrAttemptSuperseded) {
		t.Fatalf("cross-op late Delete(opMid@11) against N-1 opNew (stale 10@opOld) = %v, want ErrAttemptSuperseded", err)
	}

	// 2) P2-4: Ensure op.3@33 进行中时，收到同运行操作的旧 Stop(op.2@32) 绝不可取消 Ensure 的 context！
	fPre := newFake()
	opPre := ids.New(ids.Operation)
	started3 := make(chan struct{})
	release3 := make(chan struct{})
	var ensure3CtxErr error
	fPre.waitHook = func(ctx context.Context, _ string, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		if attempt == opPre+".3" {
			close(started3)
			select {
			case <-ctx.Done():
				ensure3CtxErr = ctx.Err()
				return k8s.Result{}, ctx.Err()
			case <-release3:
				return k8s.Result{Phase: v1alpha1.PhaseRunning}, nil
			}
		}
		return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
	}
	aPre, rPre := newAgent(fPre)
	aPre.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
			OperationId: opPre + ".3", InstanceId: instID, TenantId: "tnt_1", ProjectId: "prj_1",
			Image: "img:1", Limits: &tunnelv1.Resources{CpuMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30},
			FenceSeq: 33,
		}},
	})
	<-started3
	aPre.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId: opPre + ".2", InstanceId: instID, ExpectedRunOpId: opPre, FenceSeq: 32,
		}},
	})
	// 短暂等待确认 stale Stop(.2@32) 未取消 Ensure(.3@33) 的 context，再放行 Ensure(.3@33)。
	time.Sleep(50 * time.Millisecond)
	close(release3)
	aPre.Wait()
	if ensure3CtxErr != nil {
		t.Fatalf("stale Stop(.2@32) prematurely canceled newer in-flight Ensure(.3@33): ctx err=%v", ensure3CtxErr)
	}
	var got3, got2 *tunnelv1.OperationResult
	for _, m := range rPre.take() {
		if res := m.GetResult(); res != nil {
			if res.GetOperationId() == opPre+".3" {
				got3 = res
			} else if res.GetOperationId() == opPre+".2" {
				got2 = res
			}
		}
	}
	if got3 == nil || !got3.GetOk() {
		t.Fatalf("newer Ensure(.3@33) result = %+v, want Ok=true", got3)
	}
	if got2 == nil || got2.GetOk() {
		t.Fatalf("stale Stop(.2@32) result = %+v, want Ok=false", got2)
	}
}

type failingOnceSender struct {
	mu   sync.Mutex
	fail bool
	sent []*tunnelv1.AgentMessage
}

func (s *failingOnceSender) Send(_ context.Context, msg *tunnelv1.AgentMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("tunnel disconnected")
	}
	s.sent = append(s.sent, msg)
	return nil
}

// TestOperatorReplaysDroppedOperationResultOnReconnectAndReconcile 覆盖线程 2 B1：
// Operator 宣称 DurableStopAck=true；若 Stop 遇到 k8s.ErrNotFound（Ok=true）或 STALE_STOP 时隧道恰好断开丢失回执，
// 后续重连 Reconcile / ReplayResults 必须可靠重放丢失的 OperationResult，避免控制面永久卡在 await_stop。
func TestOperatorReplaysDroppedOperationResultOnReconnectAndReconcile(t *testing.T) {
	f := newFake()
	a := New(f, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s := &failingOnceSender{fail: true}
	a.SetSender(s)

	// 1) CR 不存在（k8s.ErrNotFound -> Ok=true）且隧道断开，初始 OperationResult 丢失。
	opMiss := ids.New(ids.Operation) + ".1"
	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId: opMiss, InstanceId: "ins_op_missing", ExpectedRunOpId: ids.New(ids.Operation), RequireDurableStopAck: true,
		}},
	})
	// 2) CR 已在更新运行代次 op_new（返回 STALE_STOP）且隧道断开，初始 OperationResult 丢失。
	opNew := ids.New(ids.Operation)
	f.mu.Lock()
	f.items["ins_op_stale"] = &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "ins_op_stale"},
		Spec:       v1alpha1.AgentInstanceSpec{InstanceID: "ins_op_stale", Running: true, AttemptID: opNew + ".1"},
		Status:     v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opNew + ".1"},
	}
	f.mu.Unlock()
	opStale := ids.New(ids.Operation) + ".1"
	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
			OperationId: opStale, InstanceId: "ins_op_stale", ExpectedRunOpId: ids.New(ids.Operation), RequireDurableStopAck: true,
		}},
	})
	a.Wait()
	s.mu.Lock()
	if len(s.sent) != 0 {
		s.mu.Unlock()
		t.Fatalf("expected 0 delivered messages while disconnected, got %d", len(s.sent))
	}
	s.fail = false
	s.mu.Unlock()

	// 隧道恢复后 Reconcile 必须重放两条丢失的 OperationResult（Ok=true 与 STALE_STOP）。
	_ = a.Reconcile(context.Background())
	s.mu.Lock()
	got := append([]*tunnelv1.AgentMessage(nil), s.sent...)
	s.mu.Unlock()
	var gotMiss, gotStale *tunnelv1.OperationResult
	for _, m := range got {
		res := m.GetResult()
		if res == nil {
			continue
		}
		if res.GetOperationId() == opMiss {
			gotMiss = res
		} else if res.GetOperationId() == opStale {
			gotStale = res
		}
	}
	if gotMiss == nil || !gotMiss.GetOk() {
		t.Fatalf("replayed missing-CR Stop result = %+v, want Ok=true %s", gotMiss, opMiss)
	}
	if gotStale == nil || gotStale.GetOk() || gotStale.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("replayed STALE_STOP result = %+v, want %s for %s", gotStale, provider.CodeStaleStop, opStale)
	}
}

// TestOperatorWithdrawalTakeoverUsesFenceSeqUnderClockSkew 覆盖线程 2 B4：
// pendingWithdrawals 记录 op1.1@fenceSeq=12（ULID T）；随后合法新 Ensure op2.1@fenceSeq=13（签发副本时钟早 1ms）
// 接管 CR 后，clearPendingWithdrawalIfNot 与 tryWithdrawInstance 均必须按绑定 fence_seq 识别接管并清除旧撤回记录。
func TestOperatorWithdrawalTakeoverUsesFenceSeqUnderClockSkew(t *testing.T) {
	makeOpAt := func(ms uint64, fill byte) string {
		var u ulid.ULID
		_ = u.SetTime(ms)
		for i := 6; i < len(u); i++ {
			u[i] = fill
		}
		return "op_" + strings.ToLower(u.String())
	}
	nowMS := uint64(time.Now().UTC().UnixMilli()) //nolint:gosec // 当前时间戳必为正数
	op1 := makeOpAt(nowMS, 0x22)
	op2Skewed := makeOpAt(nowMS-1, 0x11)

	f := newFake()
	a, _ := newAgent(f)
	const instID = "ins_withdraw_skew"

	// 1) clearPendingWithdrawalIfNot 按 fence_seq 识别 op2Skewed.1@13 接管 op1.1@12。
	a.rememberPendingWithdrawal(instID, op1+".1", 12)
	a.clearPendingWithdrawalIfNot(instID, op2Skewed+".1", 13)
	if rem := a.pendingWithdrawal(instID); rem != "" {
		t.Fatalf("clearPendingWithdrawalIfNot failed to clear older fenceSeq=12 under -1ms clock skew: remaining=%q", rem)
	}

	// 2) tryWithdrawInstance 同样按实时 CR 绑定注解 13@op2Skewed.1 识别接管并清除 pendingWithdrawals[instID]。
	f.items[instID] = &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name:        instID,
			Annotations: map[string]string{k8s.AnnotationFenceSeq: k8s.FormatFenceSeqAnnotation(13, op2Skewed+".1")},
		},
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: instID, Running: true, AttemptID: op2Skewed + ".1"},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: op2Skewed + ".1"},
	}
	a.rememberPendingWithdrawal(instID, op1+".1", 12)
	a.tryWithdrawInstance(context.Background(), instID, f.items[instID], nil)
	if rem := a.pendingWithdrawal(instID); rem != "" {
		t.Fatalf("tryWithdrawInstance failed to clear older fenceSeq=12 after newer CR 13@%s.1 took over: remaining=%q", op2Skewed, rem)
	}
}

type failingResultStore struct {
	mu      sync.Mutex
	failErr error
	inner   ResultStore
}

func (s *failingResultStore) Load(ctx context.Context) (ResultSnapshot, error) {
	if s.inner == nil {
		return ResultSnapshot{}, nil
	}
	return s.inner.Load(ctx)
}

func (s *failingResultStore) Save(ctx context.Context, snap ResultSnapshot) error {
	s.mu.Lock()
	err := s.failErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if s.inner == nil {
		return nil
	}
	return s.inner.Save(ctx, snap)
}

// TestOperatorReplayEvictionOrderingAndDurableConfigMapStore 覆盖第二/三轮线程 2 的全部 Operator 发现：
//  1. T2-P1-1：达到 4096 槽位上限时按 MRU 循环淘汰全部超额已送达条目，绝不淘汰未送达的 pendingResults；
//  2. T2-P1-2 & R3-1：被抢占的旧 Ensure 绝不覆盖更新的 Stop 回执；而严格更新（更高 fenceSeq）的 STALE_STOP 必须能替换过旧的未送达 pendingResults；
//  3. T2-P1-3 & R3-2/3/4：ConfigMapResultStore 在发送前持久化非 CR 支撑的 ErrNotFound / STALE_STOP 回执（含已送达后的 durable Last 防半开连接丢包），
//     单调 epoch 围栏阻断失主旧 Leader 覆写新 Leader 数据，512 KiB 字节预算优先保障 durable Stop 不被非 durable 错误风暴挤垮，写入失败时降级 STATE_PERSIST_ERROR。
func TestOperatorReplayEvictionOrderingAndDurableConfigMapStore(t *testing.T) {
	ctx := context.Background()

	// 1) T2-P1-1 & R3-4: 填满 4096 个已送达实例，标记 ins_0000 为未送达，再写入新实例不淘汰 ins_0000；
	//    同时验证当 pendingResults 短暂超额（>4096）并在送达后插入新实例时，resultOrder 经循环淘汰回落至上限以内。
	fEv := newFake()
	aEv := New(fEv, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	opInit := ids.New(ids.Operation)
	for i := 0; i < maxTrackedOperatorResults; i++ {
		id := fmt.Sprintf("ins_%04d", i)
		okRes := &tunnelv1.OperationResult{OperationId: opInit + ".1", Ok: true}
		_, _, _ = aEv.recordResultForReplay(ctx, id, 1, okRes, false, false)
		aEv.markResultDelivered(id, okRes)
	}
	opPend := ids.New(ids.Operation)
	okPendRes := &tunnelv1.OperationResult{OperationId: opPend + ".1", Ok: true}
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_0000", 2, okPendRes, false, false)
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_4096", 3, okPendRes, false, false)
	replays := aEv.snapshotReplay(false)
	found0 := false
	for _, it := range replays {
		if it.instanceID == "ins_0000" && it.res.GetOperationId() == opPend+".1" {
			found0 = true
		}
	}
	if !found0 {
		t.Fatalf("eviction dropped undelivered pendingResults for ins_0000; replays=%d", len(replays))
	}
	// 制造超额（4100 个活跃 pending）后全部送达，再插入 1 个新实例，resultOrder 必须缩回 <= 4096。
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("ins_over_%d", i)
		aEv.mu.Lock()
		aEv.resultOrder = append(aEv.resultOrder, id)
		aEv.lastResults[id] = &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: opInit + ".1", Ok: true}, fenceSeq: 1}
		aEv.mu.Unlock()
	}
	aEv.markResultDelivered("ins_0000", okPendRes)
	aEv.markResultDelivered("ins_4096", okPendRes)
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_shrink_trigger", 4, &tunnelv1.OperationResult{OperationId: opPend + ".1", Ok: true}, false, false)
	aEv.mu.Lock()
	orderLen := len(aEv.resultOrder)
	aEv.mu.Unlock()
	if orderLen > maxTrackedOperatorResults {
		t.Fatalf("resultOrder did not shrink back after overshoot: len=%d > %d", orderLen, maxTrackedOperatorResults)
	}

	// 2) T2-P1-2 & R3-1: 被抢占的旧 Ensure 绝不覆写 Stop；而严格更新（fenceSeq=11 > 10）的 STALE_STOP 必须替换过旧的未送达 pendingResults。
	op1 := ids.New(ids.Operation) + ".1"
	op2 := ids.New(ids.Operation) + ".1"
	op3 := ids.New(ids.Operation) + ".1"
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_preempt_order", 10, &tunnelv1.OperationResult{OperationId: op2, Ok: true}, false, false)
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_preempt_order", 9, &tunnelv1.OperationResult{OperationId: op1, Ok: false, ErrorCode: "PROVIDER_ERROR"}, false, true)
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_preempt_order", 0, &tunnelv1.OperationResult{OperationId: op1, Ok: false, ErrorCode: "PROVIDER_ERROR"}, false, true)
	aEv.mu.Lock()
	gotPend := aEv.pendingResults["ins_preempt_order"]
	gotLast := aEv.lastResults["ins_preempt_order"]
	aEv.mu.Unlock()
	if gotPend == nil || gotPend.res.GetOperationId() != op2 || gotLast == nil || gotLast.res.GetOperationId() != op2 {
		t.Fatalf("preempted Ensure overwrote Stop result: pending=%+v last=%+v, want %s", gotPend, gotLast, op2)
	}
	// R3-1: 严格更新的 STALE_STOP (fenceSeq=11 > 10) 必须替换掉已过时的未送达 op2 (fenceSeq=10)。
	recStale, _, err := aEv.recordResultForReplay(ctx, "ins_preempt_order", 11, &tunnelv1.OperationResult{
		OperationId: op3, Ok: false, ErrorCode: provider.CodeStaleStop, Message: "moved to newer run",
	}, false, false)
	if err != nil || !recStale {
		t.Fatalf("strictly newer STALE_STOP (fence=11 > 10) must replace obsolete pendingResults: recorded=%v err=%v", recStale, err)
	}
	aEv.mu.Lock()
	gotPend3 := aEv.pendingResults["ins_preempt_order"]
	aEv.mu.Unlock()
	if gotPend3 == nil || gotPend3.res.GetOperationId() != op3 || gotPend3.res.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("pendingResults after strictly newer STALE_STOP = %+v, want %s STALE_STOP", gotPend3, op3)
	}

	// 3) T2-P1-3 & R3-2/3/4: ConfigMapResultStore 跨 Operator 重启持久化 Pending + Last、单调 epoch 防旧 Leader 覆写、512 KiB 预算裁剪与失败降级。
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	pod1Ctx, cancelPod1 := context.WithCancel(ctx)
	defer cancelPod1()
	cmStore1 := NewConfigMapResultStore(k8sClient, k8sClient, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(pod1Ctx)

	fPod1 := newFake()
	aPod1 := New(fPod1, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aPod1.SetResultStore(pod1Ctx, cmStore1); err != nil {
		t.Fatal(err)
	}
	// 注入大量非 durable 待送达长消息（超过 1 MiB 原始文本），验证字节预算裁剪后仍可成功持久化受保护 Stop（R3-4）。
	bigMsg := strings.Repeat("k8s-unschedulable-event-", 80)
	for i := 0; i < 400; i++ {
		id := fmt.Sprintf("ins_noise_%04d", i)
		_, _, _ = aPod1.recordResultForReplay(pod1Ctx, id, 1, &tunnelv1.OperationResult{
			OperationId: opInit + ".1", Ok: false, ErrorCode: "UNSCHEDULABLE", Message: bigMsg,
		}, false, false)
	}
	// 模拟隧道断开时执行受保护 Stop（CR 不存在 -> Ok=true）与受保护 Stop（CR 在更新运行代次 -> STALE_STOP）。
	sDown := &failingOnceSender{fail: true}
	aPod1.SetSender(sDown)
	opNewRun := ids.New(ids.Operation)
	fPod1.mu.Lock()
	fPod1.items["ins_cm_stale"] = &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "ins_cm_stale"},
		Spec:       v1alpha1.AgentInstanceSpec{InstanceID: "ins_cm_stale", Running: true, AttemptID: opNewRun + ".1"},
		Status:     v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opNewRun + ".1"},
	}
	fPod1.mu.Unlock()
	opCMMiss := ids.New(ids.Operation) + ".1"
	opCMStale := ids.New(ids.Operation) + ".1"
	aPod1.HandleControl(pod1Ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opCMMiss, InstanceId: "ins_cm_missing", ExpectedRunOpId: ids.New(ids.Operation), RequireDurableStopAck: true, FenceSeq: 11,
	}}})
	aPod1.HandleControl(pod1Ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opCMStale, InstanceId: "ins_cm_stale", ExpectedRunOpId: ids.New(ids.Operation), RequireDurableStopAck: true, FenceSeq: 12,
	}}})
	aPod1.Wait()

	// 模拟选主切换到新 Leader Pod2（独立 ConfigMapResultStore 实例，Load 原子递增 epoch=2）。
	cmStore2 := NewConfigMapResultStore(k8sClient, k8sClient, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	aPod2 := New(fPod1, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aPod2.SetResultStore(ctx, cmStore2); err != nil {
		t.Fatal(err)
	}
	// R3-2: 旧 Leader Pod1 即使 leaderCtx 尚未取消，其陈旧 epoch=1 写入必须被 ErrResultStoreFenced 立即拦截！
	if ferr := cmStore1.Save(ctx, ResultSnapshot{Pending: map[string]StoredOperatorResult{}}); !errors.Is(ferr, ErrResultStoreFenced) {
		t.Fatalf("deposed leader Save with stale epoch = %v, want ErrResultStoreFenced", ferr)
	}
	cancelPod1()
	if cerr := cmStore1.Save(ctx, ResultSnapshot{}); !errors.Is(cerr, context.Canceled) {
		t.Fatalf("canceled leader Save = %v, want context.Canceled", cerr)
	}

	sUp := &failingOnceSender{fail: false}
	aPod2.SetSender(sUp)
	_ = aPod2.Reconcile(ctx)
	var gotCMMiss, gotCMStale *tunnelv1.OperationResult
	sUp.mu.Lock()
	for _, m := range sUp.sent {
		if r := m.GetResult(); r != nil {
			if r.GetOperationId() == opCMMiss {
				gotCMMiss = r
			} else if r.GetOperationId() == opCMStale {
				gotCMStale = r
			}
		}
	}
	sUp.mu.Unlock()
	if gotCMMiss == nil || !gotCMMiss.GetOk() {
		t.Fatalf("new leader Operator failed to replay persisted ErrNotFound Stop from ConfigMap: %+v", gotCMMiss)
	}
	if gotCMStale == nil || gotCMStale.GetOk() || gotCMStale.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("new leader Operator failed to replay persisted STALE_STOP from ConfigMap: %+v", gotCMStale)
	}

	// R3-3: 送达后 Pending 清空但 durable Last 保留在 ConfigMap 中；若先前发送落入半开 TCP 连接且 Pod2 紧接着重启为 Pod3，
	// Pod3 加载 ConfigMap 后 OnConnected() 仍必须通过 Last 幂等重放这两条 durable Stop 回执！
	cmStore3 := NewConfigMapResultStore(k8sClient, k8sClient, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	aPod3 := New(fPod1, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aPod3.SetResultStore(ctx, cmStore3); err != nil {
		t.Fatal(err)
	}
	if len(aPod3.snapshotReplay(false)) != 0 {
		t.Fatalf("delivered entries should be cleared from Pending on Pod3, got %+v", aPod3.snapshotReplay(false))
	}
	sPod3 := &failingOnceSender{fail: false}
	aPod3.SetSender(sPod3)
	aPod3.OnConnected()
	aPod3.Wait()
	var gotLastMiss, gotLastStale *tunnelv1.OperationResult
	sPod3.mu.Lock()
	for _, m := range sPod3.sent {
		if r := m.GetResult(); r != nil {
			if r.GetOperationId() == opCMMiss {
				gotLastMiss = r
			} else if r.GetOperationId() == opCMStale {
				gotLastStale = r
			}
		}
	}
	sPod3.mu.Unlock()
	if gotLastMiss == nil || !gotLastMiss.GetOk() || gotLastStale == nil || gotLastStale.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("Pod3 OnConnected failed to replay durable Last results after half-open TCP failover: miss=%+v stale=%+v", gotLastMiss, gotLastStale)
	}

	// ConfigMap Save 失败时，受保护的非 CR 支撑 Stop 必须 fail-closed 降级回报 STATE_PERSIST_ERROR。
	aFailStore := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aFailStore.SetResultStore(ctx, &failingResultStore{failErr: errors.New("apiserver unavailable")}); err != nil {
		t.Fatal(err)
	}
	sRec := &failingOnceSender{fail: false}
	aFailStore.SetSender(sRec)
	opFail := ids.New(ids.Operation) + ".1"
	aFailStore.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opFail, InstanceId: "ins_cm_save_fail", ExpectedRunOpId: ids.New(ids.Operation), RequireDurableStopAck: true, FenceSeq: 15,
	}}})
	aFailStore.Wait()
	sRec.mu.Lock()
	var gotFail *tunnelv1.OperationResult
	for _, m := range sRec.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opFail {
			gotFail = r
		}
	}
	sRec.mu.Unlock()
	if gotFail == nil || gotFail.GetOk() || gotFail.GetErrorCode() != "STATE_PERSIST_ERROR" {
		t.Fatalf("protected non-CR Stop with ResultStore.Save failure = %+v, want STATE_PERSIST_ERROR", gotFail)
	}

	// 4) 第四轮 O1/O2/O3/O4 回归：
	//   a) O1: 多阶段单操作 opA.1(Ok=true) -> opA.2(Ok=false) 必须记录重放，而同编号重复 opA.1(Ok=false) 绝不覆盖 opA.1(Ok=true)；
	//   b) O2: ConfigMap 被删除后 Save 必须返回 ErrResultStoreFenced 绝不重建；即使被删除后新 Leader 以 Epoch=1 重建，旧 Leader 仍因 fence_id 失配被拦截；
	//   c) O3: snapshotReplay(true) 严格按 durable Pending -> durable Last -> 普通 Pending -> 普通 Last 排序，durable 条目排在首位不被非 durable 噪音饿死；
	//   d) O4: HandleControl 绑定 leaderCtx，失主取消立即中止阻塞的 waitStarted 而不卡死 agent.Wait() 也不发出伪 PROVIDER_ERROR。
	opMultiBase := ids.New(ids.Operation)
	resM1 := &tunnelv1.OperationResult{OperationId: opMultiBase + ".1", Ok: true}
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_o1_multi", 50, resM1, false, false)
	// 同编号重复失败绝不覆盖 Ok=true。
	recDup, _, _ := aEv.recordResultForReplay(ctx, "ins_o1_multi", 50, &tunnelv1.OperationResult{
		OperationId: opMultiBase + ".1", Ok: false, ErrorCode: "PROVIDER_ERROR",
	}, false, false)
	if recDup {
		t.Fatal("O1: duplicate exact-same-attempt failure must NOT overwrite Ok=true")
	}
	aEv.markResultDelivered("ins_o1_multi", resM1)
	// 多阶段更高尝试 opA.2 失败必须写入 pendingResults 与 lastResults。
	recM2, _, _ := aEv.recordResultForReplay(ctx, "ins_o1_multi", 51, &tunnelv1.OperationResult{
		OperationId: opMultiBase + ".2", Ok: false, ErrorCode: "UNSCHEDULABLE",
	}, false, false)
	if !recM2 {
		t.Fatal("O1: multi-phase same-op failure opA.2 after delivered opA.1(Ok=true) must be recorded for replay")
	}

	// O2: 删除 ConfigMap 后，旧 Leader Save 必须 fail-closed 返回 ErrResultStoreFenced（绝不重建）；
	//     即使新 Leader 在删除后创建出 Epoch=1 的全新 ConfigMap，旧 Leader（曾为 Epoch=1）仍因 fence_id 失配被围栏拦下。
	k8sDel := fake.NewClientBuilder().WithScheme(scheme).Build()
	storeOld := NewConfigMapResultStore(k8sDel, k8sDel, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	if _, err := storeOld.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := k8sDel.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap}}); err != nil {
		t.Fatal(err)
	}
	if err := storeOld.Save(ctx, ResultSnapshot{}); !errors.Is(err, ErrResultStoreFenced) {
		t.Fatalf("O2: Save after ConfigMap deletion = %v, want ErrResultStoreFenced (must not recreate)", err)
	}
	storeNew := NewConfigMapResultStore(k8sDel, k8sDel, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	if _, err := storeNew.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := storeOld.Save(ctx, ResultSnapshot{}); !errors.Is(err, ErrResultStoreFenced) {
		t.Fatalf("O2: deposed epoch-1 leader Save after recreate = %v, want ErrResultStoreFenced via fence_id", err)
	}

	// O3: snapshotReplay(true) 将 durable Last（ins_zzzz）排在大量字母序靠前的非 durable（ins_0000..）之前。
	aPrio := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	aPrio.mu.Lock()
	aPrio.lastResults["ins_0000_noise"] = &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: opInit + ".1", Ok: true}, durableRequired: false}
	aPrio.pendingResults["ins_0001_noise_pend"] = &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: opInit + ".1", Ok: true}, durableRequired: false}
	aPrio.lastResults["ins_zzzz_durable_last"] = &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: opCMMiss, Ok: true}, durableRequired: true}
	aPrio.pendingResults["ins_zzzz_durable_pend"] = &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: opCMStale, Ok: false, ErrorCode: provider.CodeStaleStop}, durableRequired: true}
	aPrio.mu.Unlock()
	prioList := aPrio.snapshotReplay(true)
	if len(prioList) != 4 || prioList[0].instanceID != "ins_zzzz_durable_pend" || prioList[1].instanceID != "ins_zzzz_durable_last" {
		t.Fatalf("O3: durable entries must precede non-durable entries in snapshotReplay: got order=%v",
			[]string{prioList[0].instanceID, prioList[1].instanceID, prioList[2].instanceID, prioList[3].instanceID})
	}

	// O4: leaderCtx 取消后，阻塞在 waitStarted 的 HandleControl 立即退出，agent.Wait() 迅速返回且不发送伪 PROVIDER_ERROR。
	leaderCtx, cancelLeader := context.WithCancel(ctx)
	fHang := newFake()
	fHang.waiting = "waiting for scheduling"
	aHang := New(fHang, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aHang.SetResultStore(leaderCtx, nil); err != nil {
		t.Fatal(err)
	}
	sHang := &failingOnceSender{fail: false}
	aHang.SetSender(sHang)
	aHang.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: ids.New(ids.Operation) + ".1", InstanceId: "ins_o4_hang", TenantId: "tnt_1", ProjectId: "prj_1", Image: "img:1",
	}}})
	time.Sleep(25 * time.Millisecond)
	cancelLeader()
	waitDone := make(chan struct{})
	go func() {
		aHang.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("O4: agent.Wait() hung after leaderCtx cancellation")
	}
	sHang.mu.Lock()
	for _, m := range sHang.sent {
		if r := m.GetResult(); r != nil {
			t.Fatalf("O4: leaderCtx cancellation emitted spurious OperationResult: %+v", r)
		}
	}
	sHang.mu.Unlock()

	// 5) 第五轮 R5-1 / R5-2 / R5-4 回归：
	//   a) R5-1: ResultStore 返回 ErrResultStoreFenced 时，reportOperation 必须静默中止，绝不降级发送 STATE_PERSIST_ERROR；
	//   b) R5-2: sendReliable 在 leaderCtx 取消时立即退出，不阻塞 27s 重试睡眠；
	//   c) R5-4: 无围栏 N-1 (fence=0) 结果不得覆写带围栏的未送达 durable Stop，而同毫秒带围栏 STALE_STOP 可替换已送达的 N-1 结果。
	aFenced := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aFenced.SetResultStore(ctx, &failingResultStore{failErr: ErrResultStoreFenced}); err != nil {
		t.Fatal(err)
	}
	sFenced := &failingOnceSender{fail: false}
	aFenced.SetSender(sFenced)
	opFenced := ids.New(ids.Operation) + ".1"
	aFenced.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opFenced, InstanceId: "ins_r5_fenced", ExpectedRunOpId: ids.New(ids.Operation), RequireDurableStopAck: true, FenceSeq: 20,
	}}})
	aFenced.Wait()
	sFenced.mu.Lock()
	if len(sFenced.sent) != 0 {
		sFenced.mu.Unlock()
		t.Fatalf("R5-1: fenced leader must NOT emit STATE_PERSIST_ERROR or status, got %d messages", len(sFenced.sent))
	}
	sFenced.mu.Unlock()

	// R5-2: sendReliable 随 leaderCtx 取消立即返回（绝不睡满 retryDelay）。
	bCtx, bCancel := context.WithCancel(ctx)
	aRel := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	aRel.buildRetryDelay = 5 * time.Second
	if err := aRel.SetResultStore(bCtx, nil); err != nil {
		t.Fatal(err)
	}
	aRel.SetSender(&failingOnceSender{fail: true})
	relDone := make(chan struct{})
	go func() {
		aRel.sendReliable(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_ImageBuildStatus{ImageBuildStatus: &tunnelv1.ImageBuildStatus{BuildId: "bld_1"}}})
		close(relDone)
	}()
	time.Sleep(20 * time.Millisecond)
	bCancel()
	select {
	case <-relDone:
	case <-time.After(1 * time.Second):
		t.Fatal("R5-2: sendReliable hung after leaderCtx cancellation instead of aborting promptly")
	}

	// R5-4: 无围栏 N-1 不得覆写带围栏的未送达 durable Stop；同毫秒带围栏 STALE_STOP 可替换已送达的 N-1 结果。
	nowMS := uint64(time.Now().UTC().UnixMilli()) //nolint:gosec // 正数毫秒时间戳
	makeOp := func(ms uint64, b byte) string {
		var u ulid.ULID
		_ = u.SetTime(ms)
		for i := 6; i < len(u); i++ {
			u[i] = b
		}
		return "op_" + strings.ToLower(u.String()) + ".1"
	}
	opSameA := makeOp(nowMS, 0x31)
	opSameB := makeOp(nowMS, 0x32)
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_r5_n1_guard", 20, &tunnelv1.OperationResult{OperationId: opSameB, Ok: true}, false, false)
	recN1, _, _ := aEv.recordResultForReplay(ctx, "ins_r5_n1_guard", 0, &tunnelv1.OperationResult{OperationId: opSameA, Ok: false, ErrorCode: "PROVIDER_ERROR"}, false, false)
	if recN1 {
		t.Fatal("R5-4: unfenced N-1 result must NOT overwrite undelivered fenced pendingResults")
	}
	resN1Deliv := &tunnelv1.OperationResult{OperationId: opSameA, Ok: true}
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_r5_same_ms_stale", 0, resN1Deliv, false, false)
	aEv.markResultDelivered("ins_r5_same_ms_stale", resN1Deliv)
	recFencedStale, _, _ := aEv.recordResultForReplay(ctx, "ins_r5_same_ms_stale", 20, &tunnelv1.OperationResult{
		OperationId: opSameB, Ok: false, ErrorCode: provider.CodeStaleStop,
	}, false, false)
	if !recFencedStale {
		t.Fatal("R5-4: same-ms fenced STALE_STOP must replace delivered unfenced N-1 LastResult")
	}

	// 6) 第六轮 R6-1 / R6-2 / R6-3 回归：
	//   a) R6-2: leaderCtx 取消后 NodeInfo() 立即返回 nil，不阻塞 20s 等待 info(ctx)。
	infoCtx, infoCancel := context.WithCancel(ctx)
	infoCalled := make(chan struct{}, 1)
	aInfo := New(newFake(), func(c context.Context) *tunnelv1.NodeInfo {
		select {
		case infoCalled <- struct{}{}:
		default:
		}
		<-c.Done()
		return nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aInfo.SetResultStore(infoCtx, nil); err != nil {
		t.Fatal(err)
	}
	infoCancel()
	if got := aInfo.NodeInfo(); got != nil {
		t.Fatalf("R6-2: canceled leader NodeInfo() = %+v, want nil", got)
	}
	select {
	case <-infoCalled:
		t.Fatal("R6-2: NodeInfo() invoked info callback after leaderCtx cancellation")
	default:
	}

	//   b) R6-1: 并发 HandleControl / OnConnected 与 Wait() 在 leaderCtx 取消时经 wgMu 串行化，-race 下零竞态零 panic。
	wgCtx, wgCancel := context.WithCancel(ctx)
	aWG := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aWG.SetResultStore(wgCtx, nil); err != nil {
		t.Fatal(err)
	}
	aWG.SetSender(&failingOnceSender{fail: false})
	var callers sync.WaitGroup
	for i := 0; i < 4; i++ {
		callers.Add(1)
		go func(idx int) {
			defer callers.Done()
			for j := 0; j < 20; j++ {
				aWG.OnConnected()
				aWG.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
					OperationId: fmt.Sprintf("%s.%d", ids.New(ids.Operation), j+1),
					InstanceId:  fmt.Sprintf("ins_wg_%d_%d", idx, j),
				}}})
			}
		}(i)
	}
	time.Sleep(10 * time.Millisecond)
	wgCancel()
	aWG.Wait()
	callers.Wait()
	aWG.Wait()

	// 7) 第七轮 R7-2 回归：受保护 Stop 缺失 expected_run_op_id 须在派发前拒收 STOP_NOT_DISPATCHED 且绝不抢占/取消进行中的 Ensure。
	fNoPreempt := newFake()
	npEntered := make(chan struct{})
	npRelease := make(chan struct{})
	var npOnce sync.Once
	fNoPreempt.waitHook = func(wctx context.Context, _, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		npOnce.Do(func() { close(npEntered) })
		select {
		case <-npRelease:
			return k8s.Result{Phase: v1alpha1.PhaseRunning}, nil
		case <-wctx.Done():
			return k8s.Result{}, wctx.Err()
		}
	}
	aNoPreempt := New(fNoPreempt, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aNoPreempt.SetResultStore(ctx, nil); err != nil {
		t.Fatal(err)
	}
	sNoPreempt := &failingOnceSender{fail: false}
	aNoPreempt.SetSender(sNoPreempt)
	opNP := ids.New(ids.Operation) + ".1"
	aNoPreempt.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opNP, InstanceId: "ins_r7_no_preempt", TenantId: "tnt_1", ProjectId: "prj_1", Image: "img:1", FenceSeq: 5,
	}}})
	<-npEntered
	opBadStop := ids.New(ids.Operation) + ".1"
	aNoPreempt.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opBadStop, InstanceId: "ins_r7_no_preempt", ExpectedRunOpId: "", RequireDurableStopAck: true, FenceSeq: 6,
	}}})
	// 验证进行中的 Ensure 未被标记 preempted，随后放行 Ensure 完成。
	time.Sleep(30 * time.Millisecond)
	aNoPreempt.mu.Lock()
	for _, entry := range aNoPreempt.ensuring["ins_r7_no_preempt"] {
		if entry.preempted {
			aNoPreempt.mu.Unlock()
			t.Fatal("R7-2: protected Stop with empty expected_run_op_id preempted live Ensure!")
		}
	}
	aNoPreempt.mu.Unlock()
	close(npRelease)
	aNoPreempt.Wait()
	var gotEnsureOk, gotBadStopRejected bool
	sNoPreempt.mu.Lock()
	for _, m := range sNoPreempt.sent {
		if r := m.GetResult(); r != nil {
			if r.GetOperationId() == opNP && r.GetOk() {
				gotEnsureOk = true
			}
			if r.GetOperationId() == opBadStop && !r.GetOk() && r.GetErrorCode() == provider.CodeStopNotDispatched {
				gotBadStopRejected = true
			}
		}
	}
	sNoPreempt.mu.Unlock()
	if !gotEnsureOk || !gotBadStopRejected {
		t.Fatalf("R7-2: gotEnsureOk=%v gotBadStopRejected=%v, want both true", gotEnsureOk, gotBadStopRejected)
	}

	// 8) 第八轮 R8-1 回归：含糊的停机后错误（TIMEOUT/PROVIDER_ERROR）既不得写为 durableRequired 占 ConfigMap 预算，
	//    也不得在 OnConnected / List 失败的 Reconcile 中抢先重放毒化 PG；待 CR 收敛至 PhaseStopped 后须由 Reconcile 升级并重放 Ok=true。
	fR8 := newFake()
	opR8Ens := ids.New(ids.Operation) + ".1"
	opR8Stop := ids.New(ids.Operation) + ".1"
	fR8.items["ins_r8_ambig"] = &v1alpha1.AgentInstance{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "ins_r8_ambig", Running: true, AttemptID: opR8Ens},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opR8Ens},
	}
	// Stop 成功 patch CR 后，waitStopped 模拟超时返回 TIMEOUT，且此时 FindDirect 仍观察到 CR 尚未收敛（PhaseRunning）。
	fR8.waitHook = func(_ context.Context, _, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		return k8s.Result{}, context.DeadlineExceeded
	}
	fR8.findDirectHook = func(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
		return &v1alpha1.AgentInstance{
			Spec:   v1alpha1.AgentInstanceSpec{InstanceID: id, Running: false, AttemptID: opR8Stop},
			Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opR8Ens},
		}, nil
	}
	cmR8 := &recordingResultStore{}
	aR8 := New(fR8, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aR8.SetResultStore(ctx, cmR8); err != nil {
		t.Fatal(err)
	}
	aR8.SetSender(&failingOnceSender{fail: true})
	aR8.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR8Stop, InstanceId: "ins_r8_ambig", ExpectedRunOpId: opBaseFromAttempt(opR8Ens),
		RequireDurableStopAck: true, FenceSeq: 20,
	}}})
	aR8.Wait()
	// 1) 不得作为 durableRequired 落盘到 ConfigMap，也不得经 snapshotReplay(true) 提前重放 TIMEOUT。
	if len(cmR8.lastSaved.Pending) != 0 {
		t.Fatalf("R8-1: ambiguous Stop TIMEOUT must NOT be persisted to ConfigMap Pending: %+v", cmR8.lastSaved.Pending)
	}
	if items := aR8.snapshotReplay(true); len(items) != 0 {
		t.Fatalf("R8-1: snapshotReplay(true) leaked unconfirmed Stop TIMEOUT before CR settled: %+v", items)
	}
	// 2) CR 收敛为 PhaseStopped + ObservedAttemptID == opR8Stop 后，Reconcile 须升级并重放 Ok=true。
	sR8 := &failingOnceSender{fail: false}
	aR8.SetSender(sR8)
	fR8.mu.Lock()
	fR8.findDirectHook = nil
	fR8.items["ins_r8_ambig"].Spec.Running = false
	fR8.items["ins_r8_ambig"].Spec.AttemptID = opR8Stop
	fR8.items["ins_r8_ambig"].Status.Phase = v1alpha1.PhaseStopped
	fR8.items["ins_r8_ambig"].Status.ObservedAttemptID = opR8Stop
	fR8.mu.Unlock()
	if rep := aR8.Reconcile(ctx); rep == nil {
		t.Fatal("R8-1: Reconcile returned nil")
	}
	var gotPromotedOk bool
	sR8.mu.Lock()
	for _, m := range sR8.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opR8Stop {
			if !r.GetOk() {
				sR8.mu.Unlock()
				t.Fatalf("R8-1: Reconcile replayed stale error instead of promoted Ok=true: %+v", r)
			}
			gotPromotedOk = true
		}
	}
	sR8.mu.Unlock()
	if !gotPromotedOk {
		t.Fatal("R8-1: Reconcile did not promote and replay Ok=true for settled stopped CR")
	}

	// 9) 第九轮 R9-1 / R9-2 / R9-3 回归：
	//   a) R9-1: 含糊停机错误遇 CR 已删除（k8s.ErrNotFound）时，reportOperation 与 Reconcile 均须升级为 Ok=true 并先落盘 ConfigMap。
	fR9 := newFake()
	opR9E1 := ids.New(ids.Operation) + ".1"
	opR9S1 := ids.New(ids.Operation) + ".1"
	fR9.items["ins_r9_gone"] = &v1alpha1.AgentInstance{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "ins_r9_gone", Running: true, AttemptID: opR9E1},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opR9E1},
	}
	fR9.waitHook = func(_ context.Context, _, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		return k8s.Result{}, context.DeadlineExceeded
	}
	fR9.findDirectHook = func(_ context.Context, _ string) (*v1alpha1.AgentInstance, error) {
		return nil, k8s.ErrNotFound
	}
	cmR9 := &recordingResultStore{}
	aR9 := New(fR9, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aR9.SetResultStore(ctx, cmR9); err != nil {
		t.Fatal(err)
	}
	sR9 := &failingOnceSender{fail: false}
	aR9.SetSender(sR9)
	aR9.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR9S1, InstanceId: "ins_r9_gone", ExpectedRunOpId: opBaseFromAttempt(opR9E1),
		RequireDurableStopAck: true, FenceSeq: 30,
	}}})
	aR9.Wait()
	if st, ok := cmR9.lastSaved.Last["ins_r9_gone"]; !ok || !st.Ok || !st.Durable {
		t.Fatalf("R9-1: ErrNotFound promotion must persist durable Ok=true to ConfigMap, got pending=%+v last=%+v", cmR9.lastSaved.Pending, cmR9.lastSaved.Last)
	}
	//   b) R9-2: DeletionTimestamp 非零的已停 CR 不得视作 crBackedStopped=true，受保护 Stop 仍须经 ConfigMap 持久化。
	nowMeta := metav1.Now()
	opR9E2 := ids.New(ids.Operation) + ".1"
	opR9S2 := ids.New(ids.Operation) + ".1"
	fR9.mu.Lock()
	fR9.items["ins_r9_deleting"] = &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &nowMeta},
		Spec:       v1alpha1.AgentInstanceSpec{InstanceID: "ins_r9_deleting", Running: true, AttemptID: opR9E2},
		Status:     v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opR9E2},
	}
	fR9.waitHook = func(_ context.Context, _, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
	}
	fR9.findDirectHook = func(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
		return &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &nowMeta},
			Spec:       v1alpha1.AgentInstanceSpec{InstanceID: id, Running: false, AttemptID: opR9S2},
			Status:     v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: opR9S2},
		}, nil
	}
	fR9.mu.Unlock()
	aR9.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR9S2, InstanceId: "ins_r9_deleting", ExpectedRunOpId: opBaseFromAttempt(opR9E2),
		RequireDurableStopAck: true, FenceSeq: 31,
	}}})
	aR9.Wait()
	if st, ok := cmR9.lastSaved.Last["ins_r9_deleting"]; !ok || !st.Ok || !st.Durable {
		t.Fatalf("R9-2: deleting CR Stop must NOT set crBackedStopped=true and must persist durable Ok=true, got last=%+v", cmR9.lastSaved.Last)
	}
	//   c) R9-3: 非 durable 断线风暴不得通过 promoteResultOrderLocked 挤掉已送达的 durableRequired lastResults。
	aR9Ev := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	aR9Ev.mu.Lock()
	aR9Ev.lastResults["ins_durable_keep"] = &trackedOperatorResult{
		res: &tunnelv1.OperationResult{OperationId: opR9S1, Ok: true}, fenceSeq: 1, durableRequired: true,
	}
	aR9Ev.resultOrder = append(aR9Ev.resultOrder, "ins_durable_keep")
	for i := 1; i <= maxTrackedOperatorResults; i++ {
		id := fmt.Sprintf("ins_storm_%04d", i)
		entry := &trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: opR9E1, Ok: false, ErrorCode: "PROVIDER_ERROR"}}
		aR9Ev.promoteResultOrderLocked(id)
		aR9Ev.pendingResults[id] = entry
		aR9Ev.lastResults[id] = entry
	}
	_, stillKept := aR9Ev.lastResults["ins_durable_keep"]
	aR9Ev.mu.Unlock()
	if !stillKept {
		t.Fatal("R9-3: non-durable pending storm evicted delivered durableRequired lastResults entry")
	}

	// 10) 第十轮 R10-1 / R10-2 / R10-3 回归：
	//   a) R10-1: 隧道连通时受保护 Stop 遇含糊错误且 FindDirect 观察到 CR 正在停机收敛（!Running && AttemptID==op），
	//      reportOperation 须暂扣含糊错误不毒化 PG 一次性 node_result，待 CR 消失后由 Reconcile 升级并持久化 Ok=true。
	fR10 := newFake()
	opR10E := ids.New(ids.Operation) + ".1"
	opR10S := ids.New(ids.Operation) + ".1"
	fR10.items["ins_r10_withhold"] = &v1alpha1.AgentInstance{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "ins_r10_withhold", Running: true, AttemptID: opR10E},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opR10E},
	}
	fR10.waitHook = func(_ context.Context, _, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		return k8s.Result{}, context.DeadlineExceeded
	}
	fR10.findDirectHook = func(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
		return &v1alpha1.AgentInstance{
			Spec:   v1alpha1.AgentInstanceSpec{InstanceID: id, Running: false, AttemptID: opR10S},
			Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opR10E},
		}, nil
	}
	cmR10 := &recordingResultStore{}
	aR10 := New(fR10, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aR10.SetResultStore(ctx, cmR10); err != nil {
		t.Fatal(err)
	}
	sR10 := &failingOnceSender{fail: false}
	aR10.SetSender(sR10)
	aR10.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR10S, InstanceId: "ins_r10_withhold", ExpectedRunOpId: opBaseFromAttempt(opR10E),
		RequireDurableStopAck: true, FenceSeq: 40,
	}}})
	aR10.Wait()
	sR10.mu.Lock()
	for _, m := range sR10.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opR10S {
			sR10.mu.Unlock()
			t.Fatalf("R10-1: reportOperation sent premature error over live tunnel while CR was stopping: %+v", r)
		}
	}
	sR10.mu.Unlock()

	//   b) R10-3: informer 缓存落后（List 返回 DeletionTimestamp==nil），直连 FindDirect 返回 ErrNotFound 时，
	//      reconcileSettledStops 必须走 FindDirect 核实并持久化 durable Ok=true 到 ConfigMap。
	fR10.mu.Lock()
	fR10.items["ins_r10_withhold"].Spec.Running = false
	fR10.items["ins_r10_withhold"].Spec.AttemptID = opR10S
	fR10.items["ins_r10_withhold"].Status.Phase = v1alpha1.PhaseStopped
	fR10.items["ins_r10_withhold"].Status.ObservedAttemptID = opR10S
	fR10.findDirectHook = func(_ context.Context, _ string) (*v1alpha1.AgentInstance, error) {
		return nil, k8s.ErrNotFound
	}
	fR10.mu.Unlock()
	if rep := aR10.Reconcile(ctx); rep == nil {
		t.Fatal("R10-3: Reconcile returned nil")
	}
	if st, ok := cmR10.lastSaved.Last["ins_r10_withhold"]; !ok || !st.Ok || !st.Durable {
		t.Fatalf("R10-3: stale informer cache skipped durable ConfigMap persistence: last=%+v pending=%+v", cmR10.lastSaved.Last, cmR10.lastSaved.Pending)
	}

	//   c) R10-2: 已落盘 durableRequired=true 的 Ok=true 重复交付遇瞬态错误升级后，不得降级抹除 durableRequired 标志。
	aR10.reportOperation(ctx, "ins_r10_withhold", 40, &tunnelv1.OperationResult{
		OperationId: opR10S, Ok: false, ErrorCode: "TIMEOUT",
	}, true, false, false, true)
	aR10.mu.Lock()
	lr10 := aR10.lastResults["ins_r10_withhold"]
	aR10.mu.Unlock()
	if lr10 == nil || !lr10.durableRequired || !lr10.res.GetOk() {
		t.Fatalf("R10-2: duplicate Stop downgraded durableRequired on persisted Ok=true entry: %+v", lr10)
	}

	// 11) 第十一轮 R11-P2-1 / R11-P2-2 / R11-P2-3 回归：
	//   a) R11-P2-2: 同尝试编号的含糊 TIMEOUT 不得覆盖已确认的 STOP_NOT_DISPATCHED 或继承 durableRequired=true 写入 ConfigMap。
	opR11SND := ids.New(ids.Operation) + ".1"
	_, _, _ = aR10.recordResultForReplayOpts(ctx, "ins_r11_snd", 50, &tunnelv1.OperationResult{
		OperationId: opR11SND, Ok: false, ErrorCode: provider.CodeStopNotDispatched,
	}, true, false, false, true)
	_, _, _ = aR10.recordResultForReplayOpts(ctx, "ins_r11_snd", 50, &tunnelv1.OperationResult{
		OperationId: opR11SND, Ok: false, ErrorCode: "TIMEOUT",
	}, false, false, true, true)
	aR10.mu.Lock()
	sndLast := aR10.lastResults["ins_r11_snd"]
	aR10.mu.Unlock()
	if sndLast == nil || sndLast.res.GetErrorCode() != provider.CodeStopNotDispatched || sndLast.ambiguousStopErr {
		t.Fatalf("R11-P2-2: ambiguous TIMEOUT clobbered durable STOP_NOT_DISPATCHED: %+v", sndLast)
	}

	//   b) R11-P2-3: 从已持久化的 durableRequired=true Ok=true 升级的重复 Stop 遇 ConfigMap 写盘失败时，
	//      绝不得降级回报 STATE_PERSIST_ERROR 毒化 PG 一次性 node_result。
	aR11FailCM := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aR11FailCM.SetResultStore(ctx, &failingResultStore{failErr: errors.New("transient apiserver 503")}); err != nil {
		t.Fatal(err)
	}
	sR11 := &failingOnceSender{fail: false}
	aR11FailCM.SetSender(sR11)
	opR11Dup := ids.New(ids.Operation) + ".1"
	aR11FailCM.mu.Lock()
	aR11FailCM.lastResults["ins_r11_dup_ok"] = &trackedOperatorResult{
		res: &tunnelv1.OperationResult{OperationId: opR11Dup, Ok: true}, fenceSeq: 60, persisted: true, durableRequired: true,
	}
	aR11FailCM.resultOrder = append(aR11FailCM.resultOrder, "ins_r11_dup_ok")
	aR11FailCM.mu.Unlock()
	aR11FailCM.reportOperation(ctx, "ins_r11_dup_ok", 60, &tunnelv1.OperationResult{
		OperationId: opR11Dup, Ok: false, ErrorCode: "TIMEOUT",
	}, true, false, false, true)
	var gotDupOk bool
	sR11.mu.Lock()
	for _, m := range sR11.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opR11Dup {
			if !r.GetOk() {
				sR11.mu.Unlock()
				t.Fatalf("R11-P2-3: upgraded persisted durable Ok=true downgraded to %+v on transient ConfigMap Save error", r)
			}
			gotDupOk = true
		}
	}
	sR11.mu.Unlock()
	if !gotDupOk {
		t.Fatal("R11-P2-3: expected Ok=true emitted for upgraded persisted durable Stop")
	}

	// 12) 第十二轮 R12-1 / R12-2 / R12-3 回归：
	//   a) R12-1: pendingResults/lastResults 已有 Ok=true 时，reportOperation 收到同 opID 的 STOP_NOT_DISPATCHED 绝不得外发 STOP_NOT_DISPATCHED；
	//      已有 STOP_NOT_DISPATCHED 时，HandleControl 重复 Stop 必须直接短路回报 STOP_NOT_DISPATCHED 且绝不再次停机。
	sR11.mu.Lock()
	sR11.sent = nil
	sR11.mu.Unlock()
	aR11FailCM.reportOperation(ctx, "ins_r11_dup_ok", 60, &tunnelv1.OperationResult{
		OperationId: opR11Dup, Ok: false, ErrorCode: provider.CodeStopNotDispatched,
	}, true, false, false, false)
	//   b) R12-2: 非含糊重复 Ok=true（ambiguousStopErr=false）遇 ConfigMap 503 时亦须识别已落盘，绝不降级 STATE_PERSIST_ERROR。
	aR11FailCM.reportOperation(ctx, "ins_r11_dup_ok", 60, &tunnelv1.OperationResult{
		OperationId: opR11Dup, Ok: true,
	}, true, false, false, false)
	okCountR12 := 0
	sR11.mu.Lock()
	for _, m := range sR11.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opR11Dup {
			if !r.GetOk() {
				sR11.mu.Unlock()
				t.Fatalf("R12-1/R12-2: emitted non-Ok %+v instead of cached persisted Ok=true", r)
			}
			okCountR12++
		}
	}
	sR11.mu.Unlock()
	if okCountR12 != 2 {
		t.Fatalf("R12-1/R12-2: expected 2 Ok=true results, got %d", okCountR12)
	}

	//   c) R12-3: 已记录 STOP_NOT_DISPATCHED 的 opID 重复收到 HandleControl Stop 时直接短路回报 STOP_NOT_DISPATCHED，绝不再次调用 Stop 停机。
	fR12 := newFake()
	opR12E := ids.New(ids.Operation) + ".1"
	opR12S := ids.New(ids.Operation) + ".1"
	fR12.items["ins_r12_snd_shortcircuit"] = &v1alpha1.AgentInstance{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "ins_r12_snd_shortcircuit", Running: true, AttemptID: opR12E},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opR12E},
	}
	aR12 := New(fR12, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aR12.SetResultStore(ctx, &recordingResultStore{}); err != nil {
		t.Fatal(err)
	}
	sR12 := &failingOnceSender{fail: false}
	aR12.SetSender(sR12)
	aR12.mu.Lock()
	aR12.lastResults["ins_r12_snd_shortcircuit"] = &trackedOperatorResult{
		res:             &tunnelv1.OperationResult{OperationId: opR12S, Ok: false, ErrorCode: provider.CodeStopNotDispatched},
		fenceSeq:        70,
		persisted:       true,
		durableRequired: true,
	}
	aR12.resultOrder = append(aR12.resultOrder, "ins_r12_snd_shortcircuit")
	aR12.mu.Unlock()
	aR12.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR12S, InstanceId: "ins_r12_snd_shortcircuit", ExpectedRunOpId: opBaseFromAttempt(opR12E),
		RequireDurableStopAck: true, FenceSeq: 70,
	}}})
	aR12.Wait()
	if !fR12.items["ins_r12_snd_shortcircuit"].Spec.Running {
		t.Fatal("R12-3: duplicate Stop after cached STOP_NOT_DISPATCHED mutated live running CR!")
	}
	var gotCachedSND bool
	sR12.mu.Lock()
	for _, m := range sR12.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opR12S && !r.GetOk() && r.GetErrorCode() == provider.CodeStopNotDispatched {
			gotCachedSND = true
		}
	}
	sR12.mu.Unlock()
	if !gotCachedSND {
		t.Fatal("R12-3: duplicate Stop did not replay cached STOP_NOT_DISPATCHED")
	}

	// 13) 第十三轮 R13-P1-1 / R13-P1-2 / R13-P2-1 / R13-P2-2 回归：
	//   a) R13-P1-1: pendingResults[id].persisted=false 而 lastResults[id] 为同 (opID,Ok,Code) 且 persisted=true 时，
	//      ConfigMap 503 期间再次收到重复 Stop 不得降级为 STATE_PERSIST_ERROR。
	aR11FailCM.mu.Lock()
	aR11FailCM.pendingResults["ins_r11_dup_ok"] = &trackedOperatorResult{
		res: &tunnelv1.OperationResult{OperationId: opR11Dup, Ok: true}, fenceSeq: 60, persisted: false, durableRequired: true,
	}
	aR11FailCM.mu.Unlock()
	sR11.mu.Lock()
	sR11.sent = nil
	sR11.mu.Unlock()
	aR11FailCM.reportOperation(ctx, "ins_r11_dup_ok", 60, &tunnelv1.OperationResult{
		OperationId: opR11Dup, Ok: true,
	}, true, false, false, false)
	var gotR13Ok bool
	sR11.mu.Lock()
	for _, m := range sR11.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opR11Dup {
			if !r.GetOk() {
				sR11.mu.Unlock()
				t.Fatalf("R13-P1-1: split pending(persisted=false)/last(persisted=true) downgraded to %+v", r)
			}
			gotR13Ok = true
		}
	}
	sR11.mu.Unlock()
	if !gotR13Ok {
		t.Fatal("R13-P1-1: expected Ok=true emitted when lastResults is durably persisted")
	}

	//   b) R13-P1-2: reconcileSavedSnapshotLocked 必须清除已被 512 KiB 预算省略的 lastResults[id].persisted，
	//      使后续重复 Stop 不会误判 alreadyPersistedDurable=true 而跳过 ConfigMap 落盘。
	aR11FailCM.mu.Lock()
	aR11FailCM.reconcileSavedSnapshotLocked(ResultSnapshot{}, "")
	evictedLast := aR11FailCM.lastResults["ins_r11_dup_ok"]
	aR11FailCM.mu.Unlock()
	if evictedLast == nil || evictedLast.persisted {
		t.Fatalf("R13-P1-2: reconcileSavedSnapshotLocked failed to clear persisted on evicted Last entry: %+v", evictedLast)
	}

	//   c) R13-P2-1: 已缓存 Ok=true 的重复 Stop 绝不得抢占/取消更新的进行中 Ensure。
	fR13P := newFake()
	r13Entered := make(chan struct{})
	r13Release := make(chan struct{})
	var r13Once sync.Once
	fR13P.waitHook = func(wctx context.Context, _, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		r13Once.Do(func() { close(r13Entered) })
		select {
		case <-r13Release:
			return k8s.Result{Phase: v1alpha1.PhaseRunning}, nil
		case <-wctx.Done():
			return k8s.Result{}, wctx.Err()
		}
	}
	aR13P := New(fR13P, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aR13P.SetResultStore(ctx, nil); err != nil {
		t.Fatal(err)
	}
	aR13P.SetSender(&failingOnceSender{fail: false})
	opR13OldStop := makeOp(nowMS+5, 0x71)
	opR13NewEns := makeOp(nowMS+5, 0x72) // 同毫秒无围栏 N-1 Ensure
	aR13P.mu.Lock()
	aR13P.lastResults["ins_r13_no_preempt_ok"] = &trackedOperatorResult{
		res: &tunnelv1.OperationResult{OperationId: opR13OldStop, Ok: true}, fenceSeq: 10,
	}
	aR13P.resultOrder = append(aR13P.resultOrder, "ins_r13_no_preempt_ok")
	aR13P.mu.Unlock()
	aR13P.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: opR13NewEns, InstanceId: "ins_r13_no_preempt_ok", TenantId: "tnt_1", ProjectId: "prj_1", Image: "img:1", FenceSeq: 0,
	}}})
	<-r13Entered
	aR13P.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR13OldStop, InstanceId: "ins_r13_no_preempt_ok", ExpectedRunOpId: "", FenceSeq: 10,
	}}})
	time.Sleep(20 * time.Millisecond)
	aR13P.mu.Lock()
	for _, entry := range aR13P.ensuring["ins_r13_no_preempt_ok"] {
		if entry.preempted {
			aR13P.mu.Unlock()
			t.Fatal("R13-P2-1: duplicate cached Ok=true Stop preempted newer in-flight Ensure!")
		}
	}
	aR13P.mu.Unlock()
	close(r13Release)
	aR13P.Wait()

	//   d) R13-P2-2: 迟到同毫秒 STOP_NOT_DISPATCHED 不得覆盖未送达的 N-1 pendingResults。
	if canReplaceOperatorResult(
		&trackedOperatorResult{res: &tunnelv1.OperationResult{OperationId: opSameB, Ok: true}, fenceSeq: 0},
		opSameA, 10,
		&tunnelv1.OperationResult{OperationId: opSameA, Ok: false, ErrorCode: provider.CodeStopNotDispatched},
		false, true,
	) {
		t.Fatal("R13-P2-2: delayed same-ms STOP_NOT_DISPATCHED overwrote undelivered pendingResults")
	}

	// 14) 第十四轮 R14-P1-1 / R14-P1-2 / R14-P2-1 回归：
	//   a) R14-P1-1: op_R.2 STOP_NOT_DISPATCHED(fence=21) 覆盖单槽 lastResults 后，迟到的 op_R.1(fence=20)
	//      必须被 checkCachedStop 拦下回报 STALE_STOP，绝不再次调用 StopWithFence 杀掉存活实例。
	fR14 := newFake()
	opR14E := ids.New(ids.Operation) + ".1"
	opR14Base := ids.New(ids.Operation)
	fR14.items["ins_r14_superseded"] = &v1alpha1.AgentInstance{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "ins_r14_superseded", Running: true, AttemptID: opR14E},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: opR14E},
	}
	cmR14 := &recordingResultStore{}
	aR14 := New(fR14, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aR14.SetResultStore(ctx, cmR14); err != nil {
		t.Fatal(err)
	}
	sR14 := &failingOnceSender{fail: false}
	aR14.SetSender(sR14)
	aR14.mu.Lock()
	aR14.lastResults["ins_r14_superseded"] = &trackedOperatorResult{
		res:             &tunnelv1.OperationResult{OperationId: opR14Base + ".2", Ok: false, ErrorCode: provider.CodeStopNotDispatched},
		fenceSeq:        21,
		persisted:       true,
		durableRequired: true,
	}
	aR14.resultOrder = append(aR14.resultOrder, "ins_r14_superseded")
	aR14.mu.Unlock()
	aR14.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR14Base + ".1", InstanceId: "ins_r14_superseded", ExpectedRunOpId: opBaseFromAttempt(opR14E),
		RequireDurableStopAck: true, FenceSeq: 20,
	}}})
	aR14.Wait()
	if !fR14.items["ins_r14_superseded"].Spec.Running {
		t.Fatal("R14-P1-1: delayed op_R.1 bypassed single-slot cache and stopped live running CR!")
	}
	var gotR14Stale bool
	sR14.mu.Lock()
	for _, m := range sR14.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opR14Base+".1" && !r.GetOk() && r.GetErrorCode() == "ATTEMPT_SUPERSEDED" {
			gotR14Stale = true
		}
	}
	sR14.mu.Unlock()
	if !gotR14Stale {
		t.Fatal("R14-P1-1: expected ATTEMPT_SUPERSEDED for delayed op_R.1 covered by persisted op_R.2")
	}

	//   b) R14-P1-2: needPreSendPersist=true 且 !canPend 返回 (false,false,nil) 时（无持久覆盖），
	//      必须 fail-closed 降级为 STATE_PERSIST_ERROR，绝不对外泄漏未落盘未缓存的 STOP_NOT_DISPATCHED。
	aR14.mu.Lock()
	aR14.pendingResults["ins_r14_failclosed"] = &trackedOperatorResult{
		res: &tunnelv1.OperationResult{OperationId: opSameB, Ok: true}, fenceSeq: 0,
	}
	aR14.resultOrder = append(aR14.resultOrder, "ins_r14_failclosed")
	aR14.mu.Unlock()
	sR14.mu.Lock()
	sR14.sent = nil
	sR14.mu.Unlock()
	aR14.reportOperation(ctx, "ins_r14_failclosed", 10, &tunnelv1.OperationResult{
		OperationId: opSameA, Ok: false, ErrorCode: provider.CodeStopNotDispatched,
	}, true, false, false, false)
	var gotFailClosed bool
	sR14.mu.Lock()
	for _, m := range sR14.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opSameA {
			if r.GetErrorCode() != "STATE_PERSIST_ERROR" {
				sR14.mu.Unlock()
				t.Fatalf("R14-P1-2: unpersisted !canPend durable STOP_NOT_DISPATCHED leaked %+v instead of STATE_PERSIST_ERROR", r)
			}
			gotFailClosed = true
		}
	}
	sR14.mu.Unlock()
	if !gotFailClosed {
		t.Fatal("R14-P1-2: expected STATE_PERSIST_ERROR on !canPend durable Stop")
	}

	//   c) R14-P2-1: 已有入盘 Pending(TIMEOUT) 被同 opID Ok=true 替换后，storeHasPending 仍保留，
	//      送达清除时 markResultDeliveredInMemory 返回 true 触发刷新 ConfigMap，且 reconcileSavedSnapshotLocked 能检测到结果变化漂移。
	opR14Up := ids.New(ids.Operation) + ".1"
	aR14.mu.Lock()
	aR14.pendingResults["ins_r14_upgrade"] = &trackedOperatorResult{
		res: &tunnelv1.OperationResult{OperationId: opR14Up, Ok: false, ErrorCode: "TIMEOUT"}, persisted: true, storeHasPending: true,
	}
	aR14.resultOrder = append(aR14.resultOrder, "ins_r14_upgrade")
	aR14.mu.Unlock()
	_, _, _ = aR14.recordResultForReplayOpts(ctx, "ins_r14_upgrade", 1, &tunnelv1.OperationResult{OperationId: opR14Up, Ok: true}, false, false, false, false)
	aR14.mu.Lock()
	drifted := aR14.reconcileSavedSnapshotLocked(ResultSnapshot{
		Pending: map[string]StoredOperatorResult{
			"ins_r14_upgrade": {OperationID: opR14Up, Ok: false, ErrorCode: "TIMEOUT"},
		},
	}, "")
	aR14.mu.Unlock()
	if !drifted {
		t.Fatal("R14-P2-1: reconcileSavedSnapshotLocked failed to detect same-opID TIMEOUT->Ok=true drift")
	}
	if !aR14.markResultDeliveredInMemory("ins_r14_upgrade", &tunnelv1.OperationResult{OperationId: opR14Up, Ok: true}) {
		t.Fatal("R14-P2-1: markResultDeliveredInMemory must return true when replacing a previously persisted Pending entry")
	}

	// 15) 第十五轮 R15-P1 / R15-P2 回归：
	//   a) R15-P1: N-1 Ensure(opE.1, fence=0, T+5ms) 已记录在 lastResults 中时，跨副本时钟偏差 5ms 的合法 Stop(opS.1, expectedRun=opE, T, fence=10)
	//      必须放行（不被 checkCachedStop 误拒 ATTEMPT_SUPERSEDED），且当 CR 缺失/返回 STOP_NOT_DISPATCHED 时可正常落盘 ConfigMap。
	fR15 := newFake()
	opR15E := makeOp(nowMS+20, 0x81)
	opR15S := makeOp(nowMS+15, 0x82) // 时钟落后 5ms
	cmR15 := &recordingResultStore{}
	aR15 := New(fR15, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := aR15.SetResultStore(ctx, cmR15); err != nil {
		t.Fatal(err)
	}
	sR15 := &failingOnceSender{fail: false}
	aR15.SetSender(sR15)
	aR15.mu.Lock()
	aR15.lastResults["ins_r15_skew_n1"] = &trackedOperatorResult{
		res: &tunnelv1.OperationResult{OperationId: opR15E, Ok: true}, fenceSeq: 0,
	}
	aR15.resultOrder = append(aR15.resultOrder, "ins_r15_skew_n1")
	aR15.mu.Unlock()
	// CR 已缺失（ErrNotFound -> Ok=true 需落盘 ConfigMap）：合法 Stop 须放行并落盘 Ok=true。
	aR15.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: opR15S, InstanceId: "ins_r15_skew_n1", ExpectedRunOpId: opBaseFromAttempt(opR15E),
		RequireDurableStopAck: true, FenceSeq: 10,
	}}})
	aR15.Wait()
	if st, ok := cmR15.lastSaved.Last["ins_r15_skew_n1"]; !ok || !st.Ok || st.OperationID != opR15S || !st.Durable {
		t.Fatalf("R15-P1: legitimate skewed Stop targeting N-1 Ensure was not persisted as Ok=true: last=%+v", cmR15.lastSaved.Last)
	}

	//   b) R15-P2: reconcileSettledStops 非 durable 升级必须保留原有 pendingResults[id].storeHasPending=true，
	//      避免送达清除后遗留陈旧 ConfigMap Pending 条目。
	opR15P2 := ids.New(ids.Operation) + ".1"
	aR15.mu.Lock()
	aR15.pendingResults["ins_r15_promo_flush"] = &trackedOperatorResult{
		res:              &tunnelv1.OperationResult{OperationId: opR15P2, Ok: false, ErrorCode: "TIMEOUT"},
		fenceSeq:         5,
		storeHasPending:  true,
		ambiguousStopErr: true,
	}
	aR15.resultOrder = append(aR15.resultOrder, "ins_r15_promo_flush")
	aR15.mu.Unlock()
	aR15.reconcileSettledStops(ctx, []v1alpha1.AgentInstance{{
		Spec:   v1alpha1.AgentInstanceSpec{InstanceID: "ins_r15_promo_flush", Running: false, AttemptID: opR15P2},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: opR15P2},
	}})
	if !aR15.markResultDeliveredInMemory("ins_r15_promo_flush", &tunnelv1.OperationResult{OperationId: opR15P2, Ok: true}) {
		t.Fatal("R15-P2: reconcileSettledStops dropped storeHasPending=true on non-durable promotion")
	}

	// 16) 第十六轮 R16-P2 回归：目标 Ensure(opE.1, fence=0) 尚在 pendingResults 未送达时，
	//     明确瞄准 expectedRunOpID=opE 的受保护 STOP_NOT_DISPATCHED（含时钟偏差）必须允许替换并落盘，绝不误降级为 STATE_PERSIST_ERROR。
	aR15.mu.Lock()
	aR15.pendingResults["ins_r16_undeliv_target"] = &trackedOperatorResult{
		res: &tunnelv1.OperationResult{OperationId: opR15E, Ok: true}, fenceSeq: 0,
	}
	aR15.resultOrder = append(aR15.resultOrder, "ins_r16_undeliv_target")
	aR15.mu.Unlock()
	sR15.mu.Lock()
	sR15.sent = nil
	sR15.mu.Unlock()
	aR15.reportOperationWithRun(ctx, "ins_r16_undeliv_target", opBaseFromAttempt(opR15E), 10, &tunnelv1.OperationResult{
		OperationId: opR15S, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "transient 503",
	}, true, false, false, false)
	var gotR16SND bool
	sR15.mu.Lock()
	for _, m := range sR15.sent {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opR15S {
			if r.GetErrorCode() != provider.CodeStopNotDispatched {
				sR15.mu.Unlock()
				t.Fatalf("R16-P2: targeted STOP_NOT_DISPATCHED against undelivered Ensure downgraded to %+v", r)
			}
			gotR16SND = true
		}
	}
	sR15.mu.Unlock()
	if !gotR16SND {
		t.Fatal("R16-P2: expected STOP_NOT_DISPATCHED emitted and persisted for targeted Stop")
	}
}

type recordingResultStore struct {
	mu        sync.Mutex
	lastSaved ResultSnapshot
}

func (s *recordingResultStore) Load(_ context.Context) (ResultSnapshot, error) {
	return ResultSnapshot{}, nil
}

func (s *recordingResultStore) Save(_ context.Context, snap ResultSnapshot) error {
	s.mu.Lock()
	s.lastSaved = snap
	s.mu.Unlock()
	return nil
}
