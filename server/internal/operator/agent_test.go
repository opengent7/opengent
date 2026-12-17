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

var quietOpLog = slog.New(slog.NewTextHandler(io.Discard, nil))

const (
	instID     = "ins_01k0000000000000000000000a"
	unschedMsg = k8s.MessageUnschedulable + "0/2 nodes are available"
)

type fakeInstances struct {
	mu             sync.Mutex
	items          map[string]*v1alpha1.AgentInstance
	ensures        int
	rev            int
	fail           string
	ensureErr      error
	last           k8s.EnsureSpec
	waiting        string
	stopErr        error
	waitGoneErr    error
	residualIDs    []string
	residualErr    error
	hasResources   map[string]bool
	withdrawHook   func(ctx context.Context, id, expectedAttempt, resourceVersion, withdrawAttempt string) (*v1alpha1.AgentInstance, bool, error)
	findDirectHook func(ctx context.Context, id string) (*v1alpha1.AgentInstance, error)
	waitHook       func(ctx context.Context, id, attempt string, progress func(*v1alpha1.AgentInstance)) (k8s.Result, error)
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
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: s.AttemptID},
	}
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
	ai, hook := f.items[id], f.waitHook
	f.mu.Unlock()
	if hook == nil && ai == nil {
		return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
	}
	return f.WaitResult(ctx, id, attempt, nil)
}

func (f *fakeInstances) WaitGone(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waitGoneErr
}

func (f *fakeInstances) ListResidualInstanceIDs(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.residualErr != nil {
		return nil, f.residualErr
	}
	return append([]string(nil), f.residualIDs...), nil
}

func (f *fakeInstances) HasInstanceResources(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hasResources[id], nil
}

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

func (f *fakeInstances) get(id string) *v1alpha1.AgentInstance {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.items[id]
}

func (f *fakeInstances) put(id string, ai *v1alpha1.AgentInstance) {
	f.mu.Lock()
	f.items[id] = ai
	f.mu.Unlock()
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
	return newAgentFor(f, false)
}

func newAgentFor(prov Instances, durableStopAck bool) (*Agent, *recorder) {
	a := New(prov, func(context.Context) *tunnelv1.NodeInfo {
		return &tunnelv1.NodeInfo{DurableStopAck: durableStopAck}
	}, quietOpLog)
	r := &recorder{}
	a.SetSender(r)
	return a, r
}

func newStoreAgent(ctx context.Context, t *testing.T, prov Instances, store ResultStore, sender Sender) *Agent {
	t.Helper()
	a := New(prov, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, quietOpLog)
	if err := a.SetResultStore(ctx, store); err != nil {
		t.Fatal(err)
	}
	if sender != nil {
		a.SetSender(sender)
	}
	return a
}

func newFakeK8s(sch *runtime.Scheme, objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(sch).WithStatusSubresource(&v1alpha1.AgentInstance{}).WithObjects(objs...).Build()
}

func okRes(op string) *tunnelv1.OperationResult {
	return &tunnelv1.OperationResult{OperationId: op, Ok: true}
}

func errRes(op, code string) *tunnelv1.OperationResult {
	return &tunnelv1.OperationResult{OperationId: op, Ok: false, ErrorCode: code}
}

func timeoutWaitHook(context.Context, string, string, func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
	return k8s.Result{}, context.DeadlineExceeded
}

func notFoundDirectHook(context.Context, string) (*v1alpha1.AgentInstance, error) {
	return nil, k8s.ErrNotFound
}

func getTracked(a *Agent, inst string) (pending, last *trackedOperatorResult) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pendingResults[inst], a.lastResults[inst]
}

func assertNoPreempted(t *testing.T, a *Agent, inst, desc string) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, entry := range a.ensuring[inst] {
		if entry.preempted {
			t.Fatalf("%s: preempted live Ensure!", desc)
		}
	}
}

func assertSavedLastDurableOK(t *testing.T, cm *recordingResultStore, inst, wantOp, desc string) {
	t.Helper()
	st, ok := cm.lastSaved.Last[inst]
	if !ok || !st.Ok || !st.Durable || (wantOp != "" && st.OperationID != wantOp) {
		t.Fatalf("%s: did not persist durable Ok=true: pending=%+v last=%+v", desc, cm.lastSaved.Pending, cm.lastSaved.Last)
	}
}

func newK8sScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	sc := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(sc); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(sc); err != nil {
		t.Fatal(err)
	}
	return sc
}

func ensureMsg(op string) *tunnelv1.ControlMessage {
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op, InstanceId: instID, TenantId: "tnt_01k0000000000000000000000a", ProjectId: "prj_01k0000000000000000000000a",
		Image: "img@sha256:00", Limits: &tunnelv1.Resources{CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
	}}}
}

func ensureCtrl(op, id string, seq uint64) *tunnelv1.ControlMessage {
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: op, InstanceId: id, TenantId: "tnt_1", ProjectId: "prj_1", Image: "img:1",
		Limits: &tunnelv1.Resources{CpuMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 1 << 30}, FenceSeq: seq,
	}}}
}

func stopCtrl(op, id, expectedRun string, durable bool, seq uint64) *tunnelv1.ControlMessage {
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
		OperationId: op, InstanceId: id, GraceSeconds: 5,
		ExpectedRunOpId: expectedRun, RequireDurableStopAck: durable, FenceSeq: seq,
	}}}
}

func deleteCtrl(op, id string, seq uint64) *tunnelv1.ControlMessage {
	return &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{Delete: &tunnelv1.DeleteInstance{
		OperationId: op, InstanceId: id, FenceSeq: seq,
	}}}
}

func makeCR(id, attempt string, running bool, phase, observed string) *v1alpha1.AgentInstance {
	return &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{Name: id},
		Spec:       v1alpha1.AgentInstanceSpec{InstanceID: id, Running: running, AttemptID: attempt},
		Status:     v1alpha1.AgentInstanceStatus{Phase: phase, ObservedAttemptID: observed},
	}
}

func makeK8sCR(ns, id, attempt string, ann map[string]string) *v1alpha1.AgentInstance {
	ai := makeCR(id, attempt, true, v1alpha1.PhaseRunning, attempt)
	ai.Namespace = ns
	ai.Labels = map[string]string{k8s.LabelInstance: id}
	ai.Annotations = ann
	return ai
}

func makeOpAt(ms uint64, fill byte) string {
	var u ulid.ULID
	_ = u.SetTime(ms)
	for i := 6; i < len(u); i++ {
		u[i] = fill
	}
	return "op_" + strings.ToLower(u.String())
}

func blockingWaitHook(entered, release chan struct{}, matchAttempt string) func(context.Context, string, string, func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
	var once sync.Once
	return func(ctx context.Context, _, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		if matchAttempt != "" && attempt != matchAttempt {
			return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
		}
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return k8s.Result{Phase: v1alpha1.PhaseRunning}, nil
		case <-ctx.Done():
			return k8s.Result{}, ctx.Err()
		}
	}
}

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

func runFirstResult(t *testing.T, a *Agent, r *recorder, msg *tunnelv1.ControlMessage) *tunnelv1.OperationResult {
	t.Helper()
	a.HandleControl(context.Background(), msg)
	a.Wait()
	msgs := r.take()
	if len(msgs) < 1 || msgs[0].GetResult() == nil {
		t.Fatalf("expected OperationResult message, got %+v", msgs)
	}
	return msgs[0].GetResult()
}

func execCtrl(ctx context.Context, a *Agent, msg *tunnelv1.ControlMessage) {
	a.HandleControl(ctx, msg)
	a.Wait()
}

func findOpResult(msgs []*tunnelv1.AgentMessage, opID string) *tunnelv1.OperationResult {
	var found *tunnelv1.OperationResult
	for _, m := range msgs {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opID {
			found = r
		}
	}
	return found
}

func seedOpResult(a *Agent, inst string, inPending, inLast bool, entry *trackedOperatorResult) {
	a.mu.Lock()
	if inPending {
		a.pendingResults[inst] = entry
	}
	if inLast {
		a.lastResults[inst] = entry
	}
	a.resultOrder = append(a.resultOrder, inst)
	a.mu.Unlock()
}

func assertOpOK(t *testing.T, res *tunnelv1.OperationResult, wantOpID, desc string) {
	t.Helper()
	if res == nil || !res.GetOk() || (wantOpID != "" && res.GetOperationId() != wantOpID) {
		t.Fatalf("%s = %+v, want Ok=true op=%q", desc, res, wantOpID)
	}
}

func assertOpErr(t *testing.T, res *tunnelv1.OperationResult, wantCode, desc string) {
	t.Helper()
	if res == nil || res.GetOk() || res.GetErrorCode() != wantCode {
		t.Fatalf("%s = %+v, want Ok=false code=%s", desc, res, wantCode)
	}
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

	res, st = run(t, a, r, stopCtrl("op_2.1", instID, "", false, 0))
	if !res.GetOk() || st.GetState() != StateStopped {
		t.Fatalf("stop: result %v status %v", res, st)
	}

	res, st = run(t, a, r, deleteCtrl("op_3.1", instID, 0))
	if !res.GetOk() || st.GetState() != StateMissing {
		t.Fatalf("delete: result %v status %v", res, st)
	}
}

func TestRepeatedEnsureAfterReconnectKeepsOneInstance(t *testing.T) {
	f := newFake()
	a, r := newAgent(f)
	run(t, a, r, ensureMsg("op_1.1"))
	res, _ := run(t, a, r, ensureMsg("op_1.2"))
	assertOpOK(t, res, "op_1.2", "second attempt")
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

func TestUnschedulableEnsureIsWithdrawn(t *testing.T) {
	f := newFake()
	f.fail = k8s.MessageUnschedulable + "0/3 nodes are available: 3 Insufficient memory"
	a, r := newAgent(f)
	res, st := run(t, a, r, ensureMsg("op_1.1"))
	assertOpErr(t, res, provider.CodeUnschedulable, "unschedulable ensure")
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
		execCtrl(context.Background(), a, stopCtrl("op_1.2", instID, "", false, 0))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stop waited behind the pending ensure")
	}
	msgs := r.take()
	if res := findOpResult(msgs, "op_1.1"); res == nil || res.GetOk() {
		t.Fatalf("ensure result %v: the preempted ensure must fail", res)
	}
	assertOpOK(t, findOpResult(msgs, "op_1.2"), "op_1.2", "stop result")
	if f.items[instID].Spec.Running {
		t.Fatal("instance still running after stop")
	}
}

func TestEnsurePassesArchAndRegistry(t *testing.T) {
	f := newFake()
	a, r := newAgent(f)
	msg := ensureMsg("op_1.1")
	msg.GetEnsure().Arch = "arm64"
	msg.GetEnsure().RegistryAuth = &tunnelv1.RegistryAuth{Server: "registry.example.com", Username: "robot", Password: "pw"}
	res, _ := run(t, a, r, msg)
	assertOpOK(t, res, "", "ensure")
	if f.last.Arch != "arm64" || f.last.Registry == nil || f.last.Registry.Username != "robot" {
		t.Fatalf("spec = %+v", f.last)
	}

	f.ensureErr = fmt.Errorf("%w (namespace og-x): secrets \"og-registry\" is forbidden", k8s.ErrRegistrySecretForbidden)
	res, _ = run(t, a, r, ensureMsg("op_2.1"))
	if res.GetOk() || res.GetErrorCode() != provider.CodeRegistrySecretForbidden || !strings.Contains(res.GetMessage(), "re-apply the RBAC manifest") {
		t.Fatalf("result %v", res)
	}
}

func TestStopOfMissingInstanceSucceeds(t *testing.T) {
	a, r := newAgent(newFake())
	res, st := run(t, a, r, stopCtrl("op_1.1", instID, "", false, 0))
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
	if hb := a.Heartbeat(); hb.GetRunningInstances() != 1 || hb.GetUsed().GetCpuMillis() != 1000 || !hb.GetHostFirewall().GetHealthy() {
		t.Fatalf("heartbeat: %v", hb)
	}
	states := map[string]string{}
	for _, s := range a.Reconcile(context.Background()).GetInstances() {
		states[s.GetInstanceId()] = s.GetState()
	}
	if len(states) != 3 || states["a"] != StateRunning || states["b"] != StateStopped || states["c"] != StateDeleting {
		t.Fatalf("reconcile: %v (instances being deleted must report StateDeleting to prevent premature D-144 purged)", states)
	}
}

func TestDeleteFailureWithMissingCRReportsDeletingInsteadOfMissing(t *testing.T) {
	f := newFake()
	f.waitGoneErr = context.DeadlineExceeded
	a, r := newAgent(f)
	res, st := run(t, a, r, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Delete{
		Delete: &tunnelv1.DeleteInstance{OperationId: "op_del_fail.1", InstanceId: instID},
	}})
	if res.GetOk() {
		t.Fatalf("expected failed delete result when WaitGone times out, got %+v", res)
	}
	if st == nil || st.GetState() != StateDeleting {
		t.Fatalf("failed delete with missing CR must report StateDeleting (not StateMissing), got %+v", st)
	}
}

func TestReconcileReportsResidualPodsAndEphemeralAttemptGeneration(t *testing.T) {
	f := newFake()
	a, r := newAgent(f)
	// Ephemeral CR with new AttemptID whose Status still reflects previous attempt must NOT be reported Running.
	f.items["eph"] = &v1alpha1.AgentInstance{
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: "eph", Running: true, Ephemeral: true, AttemptID: "op_2.1",
			Resources: v1alpha1.InstanceResources{CPUMillis: 1000, MemoryBytes: 1 << 30},
		},
		Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: "op_1.1"},
	}
	// Orphan Pod whose CR already vanished must still be reported StateDeleting by Reconcile.
	f.residualIDs = []string{"orphan_pod_inst"}
	if hb := a.Heartbeat(); hb.GetRunningInstances() != 0 || hb.GetUsed().GetCpuMillis() != 0 {
		t.Fatalf("unsettled ephemeral new attempt must not count as running in Heartbeat: %+v", hb)
	}
	states := map[string]string{}
	for _, s := range a.Reconcile(context.Background()).GetInstances() {
		states[s.GetInstanceId()] = s.GetState()
	}
	if states["eph"] == StateRunning {
		t.Fatalf("unsettled ephemeral new attempt must not report StateRunning: %v", states)
	}
	if states["orphan_pod_inst"] != StateDeleting {
		t.Fatalf("residual pod after CR vanished must report StateDeleting, got %v", states)
	}

	// Once ephemeral status catches up to AttemptID, Heartbeat and Reconcile both report Running.
	f.items["eph"].Status.ObservedAttemptID = "op_2.1"
	if hb := a.Heartbeat(); hb.GetRunningInstances() != 1 || hb.GetUsed().GetCpuMillis() != 1000 {
		t.Fatalf("settled ephemeral attempt should count in Heartbeat: %+v", hb)
	}
	for _, s := range a.Reconcile(context.Background()).GetInstances() {
		states[s.GetInstanceId()] = s.GetState()
	}
	if states["eph"] != StateRunning {
		t.Fatalf("settled ephemeral attempt must report StateRunning, got %v", states)
	}

	// Residual resource check error aborts ReconcileReport instead of sending partial report.
	f.residualErr = errors.New("cache error")
	if rep := a.Reconcile(context.Background()); rep != nil {
		t.Fatalf("Reconcile must return nil on residual resource list error, got %+v", rep)
	}

	// Non-delete operation seeing CR 404 while residual Pod still exists must emit StateDeleting, not StateMissing.
	f.residualErr = nil
	f.hasResources = map[string]bool{instID: true}
	res, st := run(t, a, r, stopCtrl("op_stop_orphan.1", instID, "", false, 0))
	if !res.GetOk() {
		t.Fatalf("stop of missing CR result = %+v", res)
	}
	if st == nil || st.GetState() != StateDeleting {
		t.Fatalf("post-stop status with residual pod must be StateDeleting (not StateMissing), got %+v", st)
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
		f.fail, f.stopErr = unschedMsg, k8s.ErrNotFound
		a, r := newAgent(f)
		res, _ := run(t, a, r, ensureMsg("op_1.2"))
		assertOpErr(t, res, provider.CodeUnschedulable, "ErrNotFound on withdraw Stop")
		if _, ok := provider.UnschedulableWithdrawn(res.GetErrorCode() + ": " + res.GetMessage()); !ok {
			t.Fatalf("ErrNotFound on withdraw Stop must report confirmed [withdrawn], got %s", res.GetMessage())
		}
	})

	t.Run("ErrNotFound during inline withdraw wait is treated as confirmed withdrawal", func(t *testing.T) {
		f := newFake()
		f.waitHook = func(_ context.Context, _, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			if strings.HasSuffix(attempt, withdrawSuffix) {
				return k8s.Result{}, k8s.ErrNotFound
			}
			return k8s.Result{Phase: v1alpha1.PhaseFailed, Message: unschedMsg}, nil
		}
		a, r := newAgent(f)
		res, _ := run(t, a, r, ensureMsg("op_1.3"))
		assertOpErr(t, res, provider.CodeUnschedulable, "ErrNotFound on withdraw wait")
		if _, ok := provider.UnschedulableWithdrawn(res.GetErrorCode() + ": " + res.GetMessage()); !ok {
			t.Fatalf("ErrNotFound on withdraw wait must report confirmed [withdrawn], got %s", res.GetMessage())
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
	execCtrl(context.Background(), a, ensureMsg("op_1.1"))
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
	rep := a.Reconcile(context.Background())
	if len(rep.GetInstances()) != 1 {
		t.Fatalf("reconcile instances = %v", rep.GetInstances())
	}
	if gotAttempt, gotWhy, ok := provider.UnschedulableAttemptFailed(rep.GetInstances()[0].GetDetail()); !ok || gotAttempt != "op_r44.1" || !strings.Contains(gotWhy, "Insufficient cpu") {
		t.Fatalf("reconcile detail = %q, want attempt=op_r44.1 unschedulable", rep.GetInstances()[0].GetDetail())
	}
	f.mu.Lock()
	f.stopErr = nil
	f.mu.Unlock()
	if hb := a.Heartbeat(); hb.GetRunningInstances() != 0 {
		t.Fatalf("running instances after self-heal heartbeat = %d, want 0", hb.GetRunningInstances())
	}
	if ai := f.get(instID); ai == nil || ai.Spec.Running || ai.Status.Phase != v1alpha1.PhaseStopped {
		t.Fatalf("AgentInstance after self-heal = %+v, want Running=false Phase=Stopped", ai)
	}
}

func TestWithdrawnReconcileDetailStaleSnapshotAndCapacityRecoveryBeforeHeartbeat(t *testing.T) {
	ctx := context.Background()

	t.Run("reconnect Reconcile after completed withdrawal carries withdrawn_attempt", func(t *testing.T) {
		f := newFake()
		f.fail = unschedMsg
		a, r := newAgent(f)
		a.SetSender(nil)
		execCtrl(ctx, a, ensureMsg("op_lost.1"))
		a.SetSender(r)
		rep := a.Reconcile(ctx)
		if len(rep.GetInstances()) != 1 {
			t.Fatalf("reconcile instances = %v", rep.GetInstances())
		}
		if gotAttempt, ok := provider.UnschedulableAttemptWithdrawn(rep.GetInstances()[0].GetDetail()); !ok || gotAttempt != "op_lost.1" {
			t.Fatalf("reconcile detail = %q, want Stopped: [withdrawn_attempt=op_lost.1]", rep.GetInstances()[0].GetDetail())
		}
	})

	t.Run("stale Heartbeat list snapshot does not stop a newly succeeded Ensure", func(t *testing.T) {
		f := newFake()
		f.fail, f.stopErr = unschedMsg, fmt.Errorf("apiserver unavailable")
		a, r := newAgent(f)
		_, _ = run(t, a, r, ensureMsg("op_old.1"))
		staleList, err := f.List(ctx)
		if err != nil || len(staleList) != 1 {
			t.Fatalf("stale list = %v, %v", staleList, err)
		}
		f.mu.Lock()
		f.fail, f.stopErr = "", nil
		f.mu.Unlock()
		resNew, stNew := run(t, a, r, ensureMsg("op_new.1"))
		if !resNew.GetOk() || stNew.GetState() != StateRunning {
			t.Fatalf("new ensure failed: %v %v", resNew, stNew)
		}
		a.sweepPendingWithdrawals(ctx, staleList)
		if cur := f.get(instID); cur == nil || !cur.Spec.Running || cur.Spec.AttemptID != "op_new.1" || cur.Status.Phase != v1alpha1.PhaseRunning {
			t.Fatalf("stale sweep clobbered new ensure: %+v", cur)
		}
	})

	t.Run("pending withdrawal survives capacity recovery before next Heartbeat", func(t *testing.T) {
		f := newFake()
		f.fail, f.stopErr = unschedMsg, fmt.Errorf("apiserver unavailable")
		a, r := newAgent(f)
		if res, _ := run(t, a, r, ensureMsg("op_r54.1")); res.GetErrorCode() != provider.CodeUnschedulable || !strings.Contains(res.GetMessage(), "[withdraw_pending]") {
			t.Fatalf("unexpected result: %v", res)
		}
		f.mu.Lock()
		f.stopErr = nil
		f.items[instID].Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: "op_r54.1"}
		f.mu.Unlock()
		if hb := a.Heartbeat(); hb.GetRunningInstances() != 0 {
			t.Fatalf("running_instances = %d, want 0", hb.GetRunningInstances())
		}
		if cur := f.get(instID); cur == nil || cur.Spec.Running || cur.Spec.AttemptID != "op_r54.1-withdraw" {
			t.Fatalf("pending withdrawal did not stop recovered pod: %+v", cur)
		}
	})

	t.Run("Reconcile under reconcileMu write lock does not deadlock with concurrent Stop holding instance lock", func(t *testing.T) {
		f := newFake()
		f.fail, f.stopErr = unschedMsg, fmt.Errorf("apiserver unavailable")
		a, r := newAgent(f)
		_, _ = run(t, a, r, ensureMsg("op_r61.1"))

		stopEntered := make(chan struct{})
		f.mu.Lock()
		f.stopErr = nil
		f.waitHook = func(_ context.Context, _, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			close(stopEntered)
			return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
		}
		f.mu.Unlock()

		a.ReconcileGuard().Lock()
		a.HandleControl(ctx, stopCtrl("op_stop.1", instID, "", false, 0))
		<-stopEntered
		time.Sleep(20 * time.Millisecond)

		reconcileDone := make(chan *tunnelv1.ReconcileReport, 1)
		go func() {
			rctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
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
		f.fail, f.stopErr = unschedMsg, fmt.Errorf("apiserver unavailable")
		a, r := newAgent(f)
		_, _ = run(t, a, r, ensureMsg("op_old.1"))
		staleList, err := f.List(ctx)
		if err != nil || len(staleList) != 1 {
			t.Fatalf("stale list = %v, %v", staleList, err)
		}
		_, _ = run(t, a, r, ensureMsg("op_new.1"))
		a.sweepPendingWithdrawals(ctx, staleList)
		f.mu.Lock()
		f.stopErr = nil
		f.items[instID].Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseRunning, ObservedAttemptID: "op_new.1"}
		f.mu.Unlock()
		if hb := a.Heartbeat(); hb.GetRunningInstances() != 0 {
			t.Fatalf("running_instances = %d, want 0", hb.GetRunningInstances())
		}
		if cur := f.get(instID); cur == nil || cur.Spec.Running || cur.Spec.AttemptID != "op_new.1-withdraw" {
			t.Fatalf("op_new.1 pending withdrawal lost after stale sweep: %+v", cur)
		}
	})

	t.Run("CR-recovered withdrawal retries after partial *-withdraw patch + pod delete failure and across second restart", func(t *testing.T) {
		for _, restartBetweenHeartbeats := range []bool{false, true} {
			f := newFake()
			ai := makeCR(instID, "op_r72.1", true, v1alpha1.PhaseFailed, "op_r72.1")
			ai.ResourceVersion = "1"
			ai.Spec.TenantID, ai.Spec.ProjectID = "tnt_01k0000000000000000000000a", "prj_01k0000000000000000000000a"
			ai.Status.Message = unschedMsg
			f.items[instID] = ai
			calls, podDeleted := 0, false
			f.withdrawHook = func(_ context.Context, id, expectedAttempt, _, withdrawAttempt string) (*v1alpha1.AgentInstance, bool, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				calls++
				cur := f.items[id]
				if calls == 1 {
					cur.ResourceVersion, cur.Spec.Running, cur.Spec.AttemptID = "2", false, withdrawAttempt
					return nil, true, fmt.Errorf("transient delete pod failure")
				}
				if expectedAttempt != "op_r72.1" || withdrawAttempt != "op_r72.1-withdraw" {
					return nil, false, fmt.Errorf("unexpected withdraw args (%q, %q)", expectedAttempt, withdrawAttempt)
				}
				podDeleted = true
				cur.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: withdrawAttempt}
				return cur.DeepCopy(), false, nil
			}
			a1, _ := newAgent(f)
			_ = a1.Heartbeat()
			if calls != 1 || podDeleted {
				t.Fatalf("after first heartbeat: calls=%d podDeleted=%v, want 1/false", calls, podDeleted)
			}
			target := a1
			if restartBetweenHeartbeats {
				target, _ = newAgent(f)
			}
			_ = target.Heartbeat()
			if calls != 2 || !podDeleted {
				t.Fatalf("restart=%v after second heartbeat: calls=%d podDeleted=%v, want 2/true", restartBetweenHeartbeats, calls, podDeleted)
			}
			_ = target.Heartbeat()
			if calls != 2 {
				t.Fatalf("restart=%v after settled third heartbeat: calls=%d, want 2", restartBetweenHeartbeats, calls)
			}
		}
	})

	t.Run("never reports [withdrawn] while CR is still Pending or cache lags, and same-attempt Ensure replay stays stopped", func(t *testing.T) {
		assertWithdrawPending := func(res *tunnelv1.OperationResult, a *Agent, wantOp, desc string) {
			t.Helper()
			if res.GetOk() || !strings.Contains(res.GetMessage(), "[withdraw_pending]") || strings.Contains(res.GetMessage(), provider.DetailUnschedulableWithdrawn) {
				t.Fatalf("%s prematurely confirmed withdrawal: %+v", desc, res)
			}
			if got := a.pendingWithdrawal(instID); got != wantOp {
				t.Fatalf("%s pendingWithdrawal = %q, want %q", desc, got, wantOp)
			}
		}
		timeoutWithdrawWait := func(_ context.Context, _, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			if strings.HasSuffix(attempt, k8s.WithdrawSuffix) {
				return k8s.Result{}, context.DeadlineExceeded
			}
			return k8s.Result{Phase: v1alpha1.PhaseFailed, Message: unschedMsg}, nil
		}

		// Path 1: Pending after withdrawHook.
		f1 := newFake()
		f1.withdrawHook = func(_ context.Context, id, _, _, withdrawAttempt string) (*v1alpha1.AgentInstance, bool, error) {
			f1.mu.Lock()
			defer f1.mu.Unlock()
			ai := f1.items[id]
			ai.Spec.Running, ai.Spec.AttemptID = false, withdrawAttempt
			ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhasePending, Message: "stopping"}
			return ai.DeepCopy(), false, nil
		}
		f1.waitHook = timeoutWithdrawWait
		a1, r1 := newAgent(f1)
		res1, _ := run(t, a1, r1, ensureMsg("op_r81a.1"))
		assertWithdrawPending(res1, a1, "op_r81a.1", "path 1")

		// Path 2: FindDirect still shows original attempt Pending.
		f2 := newFake()
		f2.waitHook = timeoutWithdrawWait
		f2.findDirectHook = func(context.Context, string) (*v1alpha1.AgentInstance, error) {
			ai := makeCR(instID, "op_r81b.1", true, v1alpha1.PhasePending, "")
			ai.Status.Message = "stopping"
			return ai, nil
		}
		a2, r2 := newAgent(f2)
		res2, _ := run(t, a2, r2, ensureMsg("op_r81b.1"))
		assertWithdrawPending(res2, a2, "op_r81b.1", "path 2")

		// Path 3: replayed Ensure stays stopped; newer attempt succeeds; stale attempt gets ATTEMPT_SUPERSEDED.
		f3 := newFake()
		f3.fail = unschedMsg
		a3, r3 := newAgent(f3)
		if firstRes, _ := run(t, a3, r3, ensureMsg("op_r82.1")); firstRes.GetOk() || !strings.Contains(firstRes.GetMessage(), provider.DetailUnschedulableWithdrawn) {
			t.Fatalf("initial unschedulable withdraw = %+v", firstRes)
		}
		f3.mu.Lock()
		f3.fail = ""
		f3.mu.Unlock()
		if repRes, repSt := run(t, a3, r3, ensureMsg("op_r82.1")); repRes.GetOk() || !strings.Contains(repRes.GetMessage(), provider.DetailUnschedulableWithdrawn) || repSt.GetState() != StateStopped {
			t.Fatalf("replayed Ensure(op_r82.1) = (%+v, %+v), want withdrawn + stopped", repRes, repSt)
		}
		if nextRes, nextSt := run(t, a3, r3, ensureMsg("op_r82.2")); !nextRes.GetOk() || nextSt.GetState() != StateRunning {
			t.Fatalf("new attempt Ensure(op_r82.2) = (%+v, %+v), want ok + running", nextRes, nextSt)
		}
		if staleRes, staleSt := run(t, a3, r3, ensureMsg("op_r82.1")); staleRes.GetOk() || staleRes.GetErrorCode() != "ATTEMPT_SUPERSEDED" || staleSt.GetState() != StateRunning {
			t.Fatalf("stale Ensure(op_r82.1) = (%+v, %+v), want ATTEMPT_SUPERSEDED + running", staleRes, staleSt)
		}

		// Path 4: unsettled withdrawal persists across Heartbeat/Reconcile and clears once settled.
		for _, waitTimesOut := range []bool{false, true} {
			f93 := newFake()
			firstCall := true
			f93.waitHook = func(_ context.Context, _, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
				if !strings.HasSuffix(attempt, k8s.WithdrawSuffix) && firstCall {
					firstCall = false
					return k8s.Result{Phase: v1alpha1.PhaseFailed, Message: unschedMsg}, nil
				}
				if waitTimesOut {
					return k8s.Result{}, context.DeadlineExceeded
				}
				return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
			}
			f93.withdrawHook = func(_ context.Context, id, _, _, _ string) (*v1alpha1.AgentInstance, bool, error) {
				f93.mu.Lock()
				defer f93.mu.Unlock()
				ai := f93.items[id]
				ai.Spec.Running, ai.Spec.AttemptID = false, "op_r93.1"
				ai.Status = v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: "op_r93.1-withdraw"}
				return ai.DeepCopy(), false, nil
			}
			a93, r93 := newAgent(f93)
			res93, _ := run(t, a93, r93, ensureMsg("op_r93.1"))
			assertWithdrawPending(res93, a93, "op_r93.1", fmt.Sprintf("waitTimesOut=%v", waitTimesOut))
			_ = a93.Heartbeat()
			if a93.pendingWithdrawal(instID) != "op_r93.1" {
				t.Fatalf("waitTimesOut=%v Heartbeat cleared unsettled pendingWithdrawal: %q", waitTimesOut, a93.pendingWithdrawal(instID))
			}
			_ = a93.Reconcile(ctx)
			if a93.pendingWithdrawal(instID) != "op_r93.1" {
				t.Fatalf("waitTimesOut=%v Reconcile cleared unsettled pendingWithdrawal: %q", waitTimesOut, a93.pendingWithdrawal(instID))
			}
			f93.mu.Lock()
			f93.withdrawHook = nil
			f93.mu.Unlock()
			_ = a93.Heartbeat()
			if a93.pendingWithdrawal(instID) != "" {
				t.Fatalf("waitTimesOut=%v Heartbeat did not clear pendingWithdrawal after settling: %q", waitTimesOut, a93.pendingWithdrawal(instID))
			}
		}

		// Path 5: Stop must not report success while live CR still Running.
		f91 := newFake()
		a91, r91 := newAgent(f91)
		a91.opTimeout = 60 * time.Millisecond
		_, _ = run(t, a91, r91, ensureMsg("op_r91.1"))
		f91.mu.Lock()
		f91.waitHook = func(wctx context.Context, _, _ string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
			<-wctx.Done()
			return k8s.Result{}, wctx.Err()
		}
		f91.findDirectHook = func(context.Context, string) (*v1alpha1.AgentInstance, error) {
			return makeCR(instID, "op_r91.1", true, v1alpha1.PhaseRunning, "op_r91.1"), nil
		}
		f91.mu.Unlock()
		if stopRes, stopSt := run(t, a91, r91, stopCtrl("op_stop_r91.1", instID, "", false, 0)); stopRes.GetOk() || stopSt.GetState() != StateRunning {
			t.Fatalf("Stop reported success while live CR still Running: (%+v, %+v)", stopRes, stopSt)
		}

		// Path 6: Real k8s.Cluster Stop with empty informer cache waits & patches live CR.
		sc := newK8sScheme(t)
		ensureSpec := func(attempt string) k8s.EnsureSpec {
			return k8s.EnsureSpec{
				AttemptID: attempt, InstanceID: instID,
				TenantID: "tnt_01k0000000000000000000000a", ProjectID: "prj_01k0000000000000000000000a",
				Image: "img@sha256:00", Resources: v1alpha1.InstanceResources{CPUMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
			}
		}
		liveK8s := newFakeK8s(sc)
		emptyInformer := newFakeK8s(sc)
		if _, err := k8s.NewCluster(liveK8s).Ensure(ctx, ensureSpec("op_real_91.1")); err != nil {
			t.Fatal(err)
		}
		realAgent, realRec := newAgentFor(k8s.NewCluster(&laggingReadClient{Client: liveK8s, reader: emptyInformer}).WithAPIReader(liveK8s), false)
		realAgent.opTimeout = 60 * time.Millisecond
		execCtrl(ctx, realAgent, stopCtrl("op_real_stop.1", instID, "", false, 0))
		for _, m := range realRec.take() {
			if r := m.GetResult(); r != nil && r.GetOk() {
				t.Fatalf("real Cluster Stop with empty cache reported Ok=true before CR settled Stopped: %+v", r)
			}
		}
		liveAfterStop, err := k8s.NewCluster(liveK8s).FindDirect(ctx, instID)
		if err != nil {
			t.Fatal(err)
		}
		if liveAfterStop.Spec.Running || liveAfterStop.Spec.AttemptID != "op_real_stop.1" {
			t.Fatalf("live CR after Stop with empty cache = %+v, want Running=false AttemptID=op_real_stop.1", liveAfterStop.Spec)
		}

		// Path 7: Real k8s.Cluster rejects stale Delete .2 while .3 is live.
		rebuildCluster := k8s.NewCluster(newFakeK8s(sc))
		if _, err := rebuildCluster.Ensure(ctx, ensureSpec("op_rebuild.3")); err != nil {
			t.Fatal(err)
		}
		rebuildAgent, rebuildRec := newAgentFor(rebuildCluster, false)
		staleDelRes, _ := run(t, rebuildAgent, rebuildRec, deleteCtrl("op_rebuild.2", instID, 0))
		assertOpErr(t, staleDelRes, "ATTEMPT_SUPERSEDED", "stale Delete(op_rebuild.2)")
		if survivingCR, err := rebuildCluster.FindDirect(ctx, instID); err != nil || survivingCR.Spec.AttemptID != "op_rebuild.3" {
			t.Fatalf("CR after stale Delete(op_rebuild.2) = (%+v, %v), want op_rebuild.3 intact", survivingCR, err)
		}

		// Path 8: Stale Stop/Delete(op_x.1) do not affect in-flight Ensure(op_x.2).
		f102 := newFake()
		enteredWait, releaseEnsure := make(chan struct{}), make(chan struct{})
		f102.waitHook = blockingWaitHook(enteredWait, releaseEnsure, "op_x.2")
		a102, r102 := newAgent(f102)
		a102.HandleControl(ctx, ensureMsg("op_x.2"))
		<-enteredWait
		a102.HandleControl(ctx, stopCtrl("op_x.1", instID, "", false, 0))
		a102.HandleControl(ctx, deleteCtrl("op_x.1", instID, 0))
		time.Sleep(25 * time.Millisecond)
		close(releaseEnsure)
		a102.Wait()
		msgs102 := r102.take()
		assertOpOK(t, findOpResult(msgs102, "op_x.2"), "op_x.2", "Ensure(op_x.2)")
		var staleCodes []string
		for _, m := range msgs102 {
			if res := m.GetResult(); res != nil && res.GetOperationId() == "op_x.1" {
				staleCodes = append(staleCodes, res.GetErrorCode())
			}
		}
		if len(staleCodes) != 2 || staleCodes[0] != "ATTEMPT_SUPERSEDED" || staleCodes[1] != "ATTEMPT_SUPERSEDED" {
			t.Fatalf("stale Stop/Delete(op_x.1) error codes = %v, want [ATTEMPT_SUPERSEDED ATTEMPT_SUPERSEDED]", staleCodes)
		}
		if live102, err := f102.FindDirect(ctx, instID); err != nil || !live102.Spec.Running || live102.Spec.AttemptID != "op_x.2" {
			t.Fatalf("live CR after stale Stop/Delete = (%+v, %v), want Running=true op_x.2", live102, err)
		}

		// Path 9: Newer Stop(op_y.3) promptly preempts Ensure(op_y.2).
		fPreempt := newFake()
		enteredY := make(chan struct{})
		fPreempt.waitHook = blockingWaitHook(enteredY, make(chan struct{}), "op_y.2")
		aPreempt, rPreempt := newAgent(fPreempt)
		aPreempt.opTimeout = 10 * time.Second
		aPreempt.HandleControl(ctx, ensureMsg("op_y.2"))
		<-enteredY
		startPreempt := time.Now()
		execCtrl(ctx, aPreempt, stopCtrl("op_y.3", instID, "", false, 0))
		if elapsed := time.Since(startPreempt); elapsed > 2*time.Second {
			t.Fatalf("newer Stop(op_y.3) did not preempt Ensure(op_y.2) promptly: took %s", elapsed)
		}
		assertOpOK(t, findOpResult(rPreempt.take(), "op_y.3"), "op_y.3", "newer Stop(op_y.3)")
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

func TestOperatorReconcileTagsConfirmedStopAttempt(t *testing.T) {
	f := newFake()
	f.put("ins_k8s_stopped", makeCR("ins_k8s_stopped", "op_k8s_1.1", false, v1alpha1.PhaseStopped, "op_k8s_1.1"))
	f.put("ins_k8s_unconfirmed", makeCR("ins_k8s_unconfirmed", "op_k8s_2.2", false, v1alpha1.PhaseStopped, "op_k8s_2.1"))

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
	if attemptID, ok := provider.StopAttemptConfirmed(gotConfirmed.GetDetail()); gotConfirmed.GetState() != StateStopped || !ok || attemptID != "op_k8s_1.1" {
		t.Fatalf("confirmed stopped CR = %+v, want [stopped_attempt=op_k8s_1.1]", gotConfirmed)
	}
	if _, ok := provider.StopAttemptConfirmed(byID["ins_k8s_unconfirmed"].GetDetail()); ok {
		t.Fatalf("mismatched ObservedAttemptID must NOT emit stopped_attempt tag: %+v", byID["ins_k8s_unconfirmed"])
	}
	if !a.NodeInfo().GetDurableStopAck() {
		t.Fatal("upgraded operator NodeInfo must advertise DurableStopAck=true")
	}

	fErr := newFake()
	fErr.findDirectHook = func(context.Context, string) (*v1alpha1.AgentInstance, error) {
		return nil, errors.New("apiserver temporarily unavailable")
	}
	aErr, rErr := newAgent(fErr)
	resErr := runFirstResult(t, aErr, rErr, stopCtrl("op_fd_err.1", "ins_fd_err", "op_prev_ensure", false, 0))
	assertOpErr(t, resErr, provider.CodeStopNotDispatched, "Stop when FindDirect fails with ExpectedRunOpId")
}

type conflictAdvancingClient struct {
	client.Client
	backing    client.Client
	patchCalls atomic.Int32
	newGenOp   string
}

func (c *conflictAdvancingClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if c.patchCalls.Add(1) == 1 {
		if ai, ok := obj.(*v1alpha1.AgentInstance); ok {
			var cur v1alpha1.AgentInstance
			if err := c.backing.Get(ctx, client.ObjectKeyFromObject(ai), &cur); err != nil {
				return err
			}
			base := cur.DeepCopy()
			cur.Spec.Running, cur.Spec.AttemptID = true, c.newGenOp
			if err := c.backing.Patch(ctx, &cur, client.MergeFrom(base)); err != nil {
				return err
			}
			return apierrors.NewConflict(schema.GroupResource{Group: "opengent.io", Resource: "agentinstances"}, ai.Name, errors.New("object has been modified"))
		}
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func TestOperatorStopOptimisticLockConflictRechecksExpectedRunOpID(t *testing.T) {
	sch := newK8sScheme(t)
	const ns, targetInst = "default", "ins_k8s_conflict_fence"
	opOldGen := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opStaleStop := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opNewGen := ids.New(ids.Operation)
	initial := makeK8sCR(ns, targetInst, opOldGen+".1", nil)
	backing := newFakeK8s(sch, initial)
	wrapped := &conflictAdvancingClient{Client: backing, backing: backing, newGenOp: opNewGen + ".1"}
	a, r := newAgentFor(k8s.NewCluster(wrapped).WithAPIReader(backing), true)

	assertOpErr(t, runFirstResult(t, a, r, stopCtrl(opStaleStop+".1", targetInst, opOldGen, true, 2)), provider.CodeStaleStop, "Stop after conflict + generation advance")
	if gotPatches := wrapped.patchCalls.Load(); gotPatches != 1 {
		t.Fatalf("patch_calls = %d, want 1", gotPatches)
	}
	var live v1alpha1.AgentInstance
	if err := backing.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: targetInst}, &live); err != nil {
		t.Fatalf("get live CR: %v", err)
	}
	if !live.Spec.Running || live.Spec.AttemptID != opNewGen+".1" {
		t.Fatalf("newer generation CR mutated by stale Stop: running=%v attempt=%q want %q", live.Spec.Running, live.Spec.AttemptID, opNewGen+".1")
	}

	assertOpErr(t, runFirstResult(t, a, r, stopCtrl(ids.New(ids.Operation)+".1", targetInst, "", true, 0)), provider.CodeStopNotDispatched, "protected Stop without expected_run_op_id")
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
	if ai, ok := obj.(*v1alpha1.AgentInstance); ok && !ai.Spec.Running {
		var cur v1alpha1.AgentInstance
		if err := c.Get(ctx, client.ObjectKeyFromObject(ai), &cur); err == nil {
			base := cur.DeepCopy()
			cur.Status.Phase, cur.Status.ObservedAttemptID = v1alpha1.PhaseStopped, cur.Spec.AttemptID
			_ = c.Status().Patch(ctx, &cur, client.MergeFrom(base))
		}
	}
	return nil
}

func TestOperatorStopUsesFenceSeqUnderClockSkew(t *testing.T) {
	sch := newK8sScheme(t)
	nowMS := uint64(time.Now().UTC().UnixMilli()) //nolint:gosec // 当前时间戳必为正数
	opEnsure, opStopSkewed, opStopFuture := makeOpAt(nowMS, 0x22), makeOpAt(nowMS-1, 0x11), makeOpAt(nowMS+5, 0x33)
	fencedAnn := map[string]string{k8s.AnnotationFenceSeq: k8s.FormatFenceSeqAnnotation(11, opEnsure+".1")}

	for _, tc := range []struct {
		name, instName, stopOp, wantErrCode string
		initialAnn                          map[string]string
		stopSeq                             uint64
		wantOK, wantRunning                 bool
		wantPatchCalls                      int32
	}{
		{"fenced_cr_clock_skew_accepted", "ins_k8s_skew_fenced", opStopSkewed + ".1", "", fencedAnn, 12, true, false, 1},
		{"legacy_cr_no_annotation_clock_skew_accepted", "ins_k8s_skew_legacy", opStopSkewed + ".1", "", nil, 12, true, false, 1},
		{"older_fence_seq_rejected_despite_newer_clock", "ins_k8s_stale_seq", opStopFuture + ".1", provider.CodeStaleStop, fencedAnn, 10, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const ns = "default"
			initial := makeK8sCR(ns, tc.instName, opEnsure+".1", tc.initialAnn)
			backing := newFakeK8s(sch, initial)
			obs := &patchObservingStopClient{Client: backing}
			a, r := newAgentFor(k8s.NewCluster(obs).WithAPIReader(backing), true)

			res := runFirstResult(t, a, r, stopCtrl(tc.stopOp, tc.instName, opEnsure, true, tc.stopSeq))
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

func TestOperatorMixedVersionStaleFenceSeqAndPreemption(t *testing.T) {
	sch := newK8sScheme(t)
	ctx := context.Background()
	const ns = "default"

	opSame := ids.New(ids.Operation)
	const instSame = "ins_k8s_mixed_same_op"
	crSame := makeK8sCR(ns, instSame, opSame+".3", map[string]string{k8s.AnnotationFenceSeq: k8s.FormatFenceSeqAnnotation(10, opSame+".1")})
	backingSame := newFakeK8s(sch, crSame)
	aSame, rSame := newAgentFor(k8s.NewCluster(backingSame).WithAPIReader(backingSame), true)
	assertOpErr(t, runFirstResult(t, aSame, rSame, deleteCtrl(opSame+".2", instSame, 11)), "ATTEMPT_SUPERSEDED", "late Delete(.2@11) after N-1 Ensure(.3)")
	var liveSame v1alpha1.AgentInstance
	if err := backingSame.Get(ctx, client.ObjectKey{Namespace: ns, Name: instSame}, &liveSame); err != nil {
		t.Fatalf("replacement CR .3 was deleted by stale .2@11: %v", err)
	}

	opOld := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opMid := ids.New(ids.Operation)
	time.Sleep(2 * time.Millisecond)
	opNew := ids.New(ids.Operation)
	const instCross = "ins_k8s_mixed_cross_op"
	crCross := makeK8sCR(ns, instCross, opNew+".1", map[string]string{k8s.AnnotationFenceSeq: k8s.FormatFenceSeqAnnotation(10, opOld+".1")})
	backingCross := newFakeK8s(sch, crCross)
	if err := k8s.NewCluster(backingCross).WithAPIReader(backingCross).DeleteWithFence(ctx, instCross, opMid+".1", 11); !errors.Is(err, k8s.ErrAttemptSuperseded) {
		t.Fatalf("cross-op late Delete(opMid@11) against N-1 opNew = %v, want ErrAttemptSuperseded", err)
	}

	fPre := newFake()
	opPre := ids.New(ids.Operation)
	started3, release3 := make(chan struct{}), make(chan struct{})
	var ensure3CtxErr error
	fPre.waitHook = func(wctx context.Context, _, attempt string, _ func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		if attempt == opPre+".3" {
			close(started3)
			select {
			case <-wctx.Done():
				ensure3CtxErr = wctx.Err()
				return k8s.Result{}, wctx.Err()
			case <-release3:
				return k8s.Result{Phase: v1alpha1.PhaseRunning}, nil
			}
		}
		return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
	}
	aPre, rPre := newAgent(fPre)
	aPre.HandleControl(ctx, ensureCtrl(opPre+".3", instID, 33))
	<-started3
	aPre.HandleControl(ctx, stopCtrl(opPre+".2", instID, opPre, false, 32))
	time.Sleep(50 * time.Millisecond)
	close(release3)
	aPre.Wait()
	if ensure3CtxErr != nil {
		t.Fatalf("stale Stop(.2@32) prematurely canceled newer in-flight Ensure(.3@33): ctx err=%v", ensure3CtxErr)
	}
	msgsPre := rPre.take()
	assertOpOK(t, findOpResult(msgsPre, opPre+".3"), opPre+".3", "newer Ensure(.3@33)")
	if got2 := findOpResult(msgsPre, opPre+".2"); got2 == nil || got2.GetOk() {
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

func (s *failingOnceSender) take() []*tunnelv1.AgentMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.sent
	s.sent = nil
	return out
}

func (s *failingOnceSender) setFail(fail bool) {
	s.mu.Lock()
	s.fail = fail
	s.mu.Unlock()
}

func TestOperatorReplaysDroppedOperationResultOnReconnectAndReconcile(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	a := New(f, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, quietOpLog)
	s := &failingOnceSender{fail: true}
	a.SetSender(s)

	opMiss, opStale := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
	a.HandleControl(ctx, stopCtrl(opMiss, "ins_op_missing", ids.New(ids.Operation), true, 0))
	f.put("ins_op_stale", makeCR("ins_op_stale", ids.New(ids.Operation)+".1", true, v1alpha1.PhaseRunning, ids.New(ids.Operation)+".1"))
	execCtrl(ctx, a, stopCtrl(opStale, "ins_op_stale", ids.New(ids.Operation), true, 0))
	if got := s.take(); len(got) != 0 {
		t.Fatalf("expected 0 delivered messages while disconnected, got %d", len(got))
	}
	s.setFail(false)
	_ = a.Reconcile(ctx)
	replayed := s.take()
	assertOpOK(t, findOpResult(replayed, opMiss), opMiss, "replayed missing-CR Stop")
	assertOpErr(t, findOpResult(replayed, opStale), provider.CodeStaleStop, "replayed STALE_STOP")
}

func TestOperatorWithdrawalTakeoverUsesFenceSeqUnderClockSkew(t *testing.T) {
	nowMS := uint64(time.Now().UTC().UnixMilli()) //nolint:gosec // 当前时间戳必为正数
	op1, op2Skewed := makeOpAt(nowMS, 0x22), makeOpAt(nowMS-1, 0x11)

	f := newFake()
	a, _ := newAgent(f)
	const id = "ins_withdraw_skew"

	a.rememberPendingWithdrawal(id, op1+".1", 12)
	a.clearPendingWithdrawalIfNot(id, op2Skewed+".1", 13)
	if rem := a.pendingWithdrawal(id); rem != "" {
		t.Fatalf("clearPendingWithdrawalIfNot failed under -1ms skew: remaining=%q", rem)
	}

	cr := makeCR(id, op2Skewed+".1", true, v1alpha1.PhaseRunning, op2Skewed+".1")
	cr.Annotations = map[string]string{k8s.AnnotationFenceSeq: k8s.FormatFenceSeqAnnotation(13, op2Skewed+".1")}
	f.items[id] = cr
	a.rememberPendingWithdrawal(id, op1+".1", 12)
	a.tryWithdrawInstance(context.Background(), id, cr, nil)
	if rem := a.pendingWithdrawal(id); rem != "" {
		t.Fatalf("tryWithdrawInstance failed to clear older fenceSeq=12 after newer CR took over: remaining=%q", rem)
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

func TestOperatorReplayEvictionOrderingAndDurableConfigMapStore(t *testing.T) {
	ctx := context.Background()

	// 1. Eviction preserves undelivered pendingResults and shrinks overshoot back to cap.
	aEv, _ := newAgent(newFake())
	opInit := ids.New(ids.Operation)
	for i := range maxTrackedOperatorResults {
		id := fmt.Sprintf("ins_%04d", i)
		r := okRes(opInit + ".1")
		_, _, _ = aEv.recordResultForReplay(ctx, id, 1, r, false, false)
		aEv.markResultDelivered(id, r)
	}
	opPend := ids.New(ids.Operation)
	okPendRes := okRes(opPend + ".1")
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
	for i := range 4 {
		seedOpResult(aEv, fmt.Sprintf("ins_over_%d", i), false, true, &trackedOperatorResult{res: okRes(opInit + ".1"), fenceSeq: 1})
	}
	aEv.markResultDelivered("ins_0000", okPendRes)
	aEv.markResultDelivered("ins_4096", okPendRes)
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_shrink_trigger", 4, okRes(opPend+".1"), false, false)
	aEv.mu.Lock()
	orderLen := len(aEv.resultOrder)
	aEv.mu.Unlock()
	if orderLen > maxTrackedOperatorResults {
		t.Fatalf("resultOrder did not shrink back after overshoot: len=%d > %d", orderLen, maxTrackedOperatorResults)
	}

	// 2. Preempted Ensure never overwrites Stop; strictly newer STALE_STOP replaces obsolete pending.
	op1, op2, op3 := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_preempt_order", 10, okRes(op2), false, false)
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_preempt_order", 9, errRes(op1, "PROVIDER_ERROR"), false, true)
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_preempt_order", 0, errRes(op1, "PROVIDER_ERROR"), false, true)
	if gotPend, gotLast := getTracked(aEv, "ins_preempt_order"); gotPend == nil || gotPend.res.GetOperationId() != op2 || gotLast == nil || gotLast.res.GetOperationId() != op2 {
		t.Fatalf("preempted Ensure overwrote Stop result: pending=%+v last=%+v, want %s", gotPend, gotLast, op2)
	}
	recStale, _, err := aEv.recordResultForReplay(ctx, "ins_preempt_order", 11, &tunnelv1.OperationResult{
		OperationId: op3, Ok: false, ErrorCode: provider.CodeStaleStop, Message: "moved to newer run",
	}, false, false)
	if err != nil || !recStale {
		t.Fatalf("strictly newer STALE_STOP (fence=11 > 10) must replace pendingResults: recorded=%v err=%v", recStale, err)
	}
	if gotPend3, _ := getTracked(aEv, "ins_preempt_order"); gotPend3 == nil || gotPend3.res.GetOperationId() != op3 || gotPend3.res.GetErrorCode() != provider.CodeStaleStop {
		t.Fatalf("pendingResults after strictly newer STALE_STOP = %+v, want %s STALE_STOP", gotPend3, op3)
	}

	// 3. Durable ConfigMap result store across leader failover (Pod1 -> Pod2 -> Pod3) + fencing.
	scheme := newK8sScheme(t)
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	pod1Ctx, cancelPod1 := context.WithCancel(ctx)
	defer cancelPod1()
	newCMStore := func(lctx context.Context) *ConfigMapResultStore {
		return NewConfigMapResultStore(k8sClient, k8sClient, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(lctx)
	}

	cmStore1 := newCMStore(pod1Ctx)
	fPod1 := newFake()
	aPod1 := newStoreAgent(pod1Ctx, t, fPod1, cmStore1, &failingOnceSender{fail: true})
	bigMsg := strings.Repeat("k8s-unschedulable-event-", 80)
	for i := range 400 {
		_, _, _ = aPod1.recordResultForReplay(pod1Ctx, fmt.Sprintf("ins_noise_%04d", i), 1, &tunnelv1.OperationResult{
			OperationId: opInit + ".1", Ok: false, ErrorCode: "UNSCHEDULABLE", Message: bigMsg,
		}, false, false)
	}
	opNewRun := ids.New(ids.Operation)
	fPod1.put("ins_cm_stale", makeCR("ins_cm_stale", opNewRun+".1", true, v1alpha1.PhaseRunning, opNewRun+".1"))
	opCMMiss, opCMStale := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
	aPod1.HandleControl(pod1Ctx, stopCtrl(opCMMiss, "ins_cm_missing", ids.New(ids.Operation), true, 11))
	execCtrl(pod1Ctx, aPod1, stopCtrl(opCMStale, "ins_cm_stale", ids.New(ids.Operation), true, 12))

	sUp := &failingOnceSender{}
	aPod2 := newStoreAgent(ctx, t, fPod1, newCMStore(ctx), sUp)
	if ferr := cmStore1.Save(ctx, ResultSnapshot{Pending: map[string]StoredOperatorResult{}}); !errors.Is(ferr, ErrResultStoreFenced) {
		t.Fatalf("deposed leader Save with stale epoch = %v, want ErrResultStoreFenced", ferr)
	}
	cancelPod1()
	if cerr := cmStore1.Save(ctx, ResultSnapshot{}); !errors.Is(cerr, context.Canceled) {
		t.Fatalf("canceled leader Save = %v, want context.Canceled", cerr)
	}
	_ = aPod2.Reconcile(ctx)
	pod2Msgs := sUp.take()
	assertOpOK(t, findOpResult(pod2Msgs, opCMMiss), opCMMiss, "Pod2 replayed missing Stop")
	assertOpErr(t, findOpResult(pod2Msgs, opCMStale), provider.CodeStaleStop, "Pod2 replayed STALE_STOP")

	sPod3 := &failingOnceSender{}
	aPod3 := newStoreAgent(ctx, t, fPod1, newCMStore(ctx), sPod3)
	if len(aPod3.snapshotReplay(false)) != 0 {
		t.Fatalf("delivered entries should be cleared from Pending on Pod3: %+v", aPod3.snapshotReplay(false))
	}
	aPod3.OnConnected()
	aPod3.Wait()
	pod3Msgs := sPod3.take()
	assertOpOK(t, findOpResult(pod3Msgs, opCMMiss), opCMMiss, "Pod3 OnConnected Last missing Stop")
	assertOpErr(t, findOpResult(pod3Msgs, opCMStale), provider.CodeStaleStop, "Pod3 OnConnected Last STALE_STOP")

	// 4. Protected non-CR Stop fails closed with STATE_PERSIST_ERROR when ResultStore.Save fails.
	sRec := &failingOnceSender{}
	aFailStore := newStoreAgent(ctx, t, newFake(), &failingResultStore{failErr: errors.New("apiserver unavailable")}, sRec)
	opFail := ids.New(ids.Operation) + ".1"
	execCtrl(ctx, aFailStore, stopCtrl(opFail, "ins_cm_save_fail", ids.New(ids.Operation), true, 15))
	assertOpErr(t, findOpResult(sRec.take(), opFail), "STATE_PERSIST_ERROR", "protected Stop ResultStore.Save fail")

	// 5. O1: duplicate exact-same-attempt failure rejected; multi-phase .2 failure recorded.
	opMultiBase := ids.New(ids.Operation)
	resM1 := okRes(opMultiBase + ".1")
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_o1_multi", 50, resM1, false, false)
	if recDup, _, _ := aEv.recordResultForReplay(ctx, "ins_o1_multi", 50, errRes(opMultiBase+".1", "PROVIDER_ERROR"), false, false); recDup {
		t.Fatal("O1: duplicate exact-same-attempt failure must NOT overwrite Ok=true")
	}
	aEv.markResultDelivered("ins_o1_multi", resM1)
	if recM2, _, _ := aEv.recordResultForReplay(ctx, "ins_o1_multi", 51, errRes(opMultiBase+".2", "UNSCHEDULABLE"), false, false); !recM2 {
		t.Fatal("O1: multi-phase same-op failure opA.2 after delivered opA.1(Ok=true) must be recorded")
	}

	// 6. O2: ConfigMap deletion & recreation fences old leader via fence_id.
	k8sDel := fake.NewClientBuilder().WithScheme(scheme).Build()
	storeOld := NewConfigMapResultStore(k8sDel, k8sDel, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	if _, err := storeOld.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := k8sDel.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap}}); err != nil {
		t.Fatal(err)
	}
	if err := storeOld.Save(ctx, ResultSnapshot{}); !errors.Is(err, ErrResultStoreFenced) {
		t.Fatalf("O2: Save after ConfigMap deletion = %v, want ErrResultStoreFenced", err)
	}
	storeNew := NewConfigMapResultStore(k8sDel, k8sDel, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
	if _, err := storeNew.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := storeOld.Save(ctx, ResultSnapshot{}); !errors.Is(err, ErrResultStoreFenced) {
		t.Fatalf("O2: deposed epoch-1 leader Save after recreate = %v, want ErrResultStoreFenced", err)
	}

	// 7. O3: snapshotReplay(true) prioritizes durable entries ahead of non-durable entries.
	aPrio, _ := newAgent(newFake())
	seedOpResult(aPrio, "ins_0000_noise", false, true, &trackedOperatorResult{res: okRes(opInit + ".1")})
	seedOpResult(aPrio, "ins_0001_noise_pend", true, false, &trackedOperatorResult{res: okRes(opInit + ".1")})
	seedOpResult(aPrio, "ins_zzzz_durable_last", false, true, &trackedOperatorResult{res: okRes(opCMMiss), durableRequired: true})
	seedOpResult(aPrio, "ins_zzzz_durable_pend", true, false, &trackedOperatorResult{res: errRes(opCMStale, provider.CodeStaleStop), durableRequired: true})
	if prioList := aPrio.snapshotReplay(true); len(prioList) != 4 || prioList[0].instanceID != "ins_zzzz_durable_pend" || prioList[1].instanceID != "ins_zzzz_durable_last" {
		t.Fatalf("O3: durable entries must precede non-durable entries: %+v", prioList)
	}

	// 8. O4: leaderCtx cancellation unblocks Wait() promptly with 0 spurious OperationResult.
	leaderCtx, cancelLeader := context.WithCancel(ctx)
	fHang := newFake()
	fHang.waiting = "waiting for scheduling"
	sHang := &failingOnceSender{}
	aHang := newStoreAgent(leaderCtx, t, fHang, nil, sHang)
	aHang.HandleControl(ctx, ensureCtrl(ids.New(ids.Operation)+".1", "ins_o4_hang", 0))
	time.Sleep(25 * time.Millisecond)
	cancelLeader()
	waitDone := make(chan struct{})
	go func() { aHang.Wait(); close(waitDone) }()
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("O4: agent.Wait() hung after leaderCtx cancellation")
	}
	for _, m := range sHang.take() {
		if r := m.GetResult(); r != nil {
			t.Fatalf("O4: leaderCtx cancellation emitted spurious OperationResult: %+v", r)
		}
	}

	// 9. R5-1 & R5-2: fenced leader emits 0 messages; sendReliable aborts on leaderCtx cancel.
	sFenced := &failingOnceSender{}
	aFenced := newStoreAgent(ctx, t, newFake(), &failingResultStore{failErr: ErrResultStoreFenced}, sFenced)
	execCtrl(ctx, aFenced, stopCtrl(ids.New(ids.Operation)+".1", "ins_r5_fenced", ids.New(ids.Operation), true, 20))
	if got := sFenced.take(); len(got) != 0 {
		t.Fatalf("R5-1: fenced leader emitted %d messages, want 0", len(got))
	}

	bCtx, bCancel := context.WithCancel(ctx)
	aRel := newStoreAgent(bCtx, t, newFake(), nil, &failingOnceSender{fail: true})
	aRel.buildRetryDelay = 5 * time.Second
	relDone := make(chan struct{})
	go func() {
		aRel.sendReliable(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_ImageBuildStatus{ImageBuildStatus: &tunnelv1.ImageBuildStatus{BuildId: "bld_1"}}})
		close(relDone)
	}()
	time.Sleep(20 * time.Millisecond)
	bCancel()
	select {
	case <-relDone:
	case <-time.After(time.Second):
		t.Fatal("R5-2: sendReliable hung after leaderCtx cancellation")
	}

	// 10. R5-4: unfenced N-1 guard & same-ms fenced STALE_STOP replacing delivered N-1 LastResult.
	nowMS := uint64(time.Now().UTC().UnixMilli()) //nolint:gosec // 正数毫秒时间戳
	opSameA, opSameB := makeOpAt(nowMS, 0x31)+".1", makeOpAt(nowMS, 0x32)+".1"
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_r5_n1_guard", 20, okRes(opSameB), false, false)
	if recN1, _, _ := aEv.recordResultForReplay(ctx, "ins_r5_n1_guard", 0, errRes(opSameA, "PROVIDER_ERROR"), false, false); recN1 {
		t.Fatal("R5-4: unfenced N-1 result must NOT overwrite undelivered fenced pendingResults")
	}
	resN1Deliv := okRes(opSameA)
	_, _, _ = aEv.recordResultForReplay(ctx, "ins_r5_same_ms_stale", 0, resN1Deliv, false, false)
	aEv.markResultDelivered("ins_r5_same_ms_stale", resN1Deliv)
	if recFencedStale, _, _ := aEv.recordResultForReplay(ctx, "ins_r5_same_ms_stale", 20, errRes(opSameB, provider.CodeStaleStop), false, false); !recFencedStale {
		t.Fatal("R5-4: same-ms fenced STALE_STOP must replace delivered unfenced N-1 LastResult")
	}

	// 11. R6-2 & R6-3: canceled leader NodeInfo() returns nil; concurrent OnConnected/HandleControl/Wait race safety.
	infoCtx, infoCancel := context.WithCancel(ctx)
	infoCalled := make(chan struct{}, 1)
	aInfo := New(newFake(), func(c context.Context) *tunnelv1.NodeInfo {
		select {
		case infoCalled <- struct{}{}:
		default:
		}
		<-c.Done()
		return nil
	}, quietOpLog)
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

	wgCtx, wgCancel := context.WithCancel(ctx)
	aWG := newStoreAgent(wgCtx, t, newFake(), nil, &failingOnceSender{})
	var callers sync.WaitGroup
	for idx := range 4 {
		callers.Add(1)
		go func(i int) {
			defer callers.Done()
			for j := range 20 {
				aWG.OnConnected()
				aWG.HandleControl(ctx, stopCtrl(fmt.Sprintf("%s.%d", ids.New(ids.Operation), j+1), fmt.Sprintf("ins_wg_%d_%d", i, j), "", false, 0))
			}
		}(idx)
	}
	time.Sleep(10 * time.Millisecond)
	wgCancel()
	aWG.Wait()
	callers.Wait()
	aWG.Wait()

	// 12. R7-2: protected Stop with empty expected_run_op_id does not preempt live Ensure.
	fNP := newFake()
	npEntered, npRelease := make(chan struct{}), make(chan struct{})
	fNP.waitHook = blockingWaitHook(npEntered, npRelease, "")
	sNP := &failingOnceSender{}
	aNP := newStoreAgent(ctx, t, fNP, nil, sNP)
	opNP, opBadStop := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
	aNP.HandleControl(ctx, ensureCtrl(opNP, "ins_r7_no_preempt", 5))
	<-npEntered
	aNP.HandleControl(ctx, stopCtrl(opBadStop, "ins_r7_no_preempt", "", true, 6))
	time.Sleep(30 * time.Millisecond)
	assertNoPreempted(t, aNP, "ins_r7_no_preempt", "R7-2 protected Stop empty expected_run_op_id")
	close(npRelease)
	aNP.Wait()
	msgsNP := sNP.take()
	assertOpOK(t, findOpResult(msgsNP, opNP), opNP, "R7-2 live Ensure")
	assertOpErr(t, findOpResult(msgsNP, opBadStop), provider.CodeStopNotDispatched, "R7-2 bad Stop")

	// 13. R8-1: ambiguous Stop TIMEOUT not persisted or leaked; Reconcile promotes Ok=true when settled.
	fR8 := newFake()
	opR8Ens, opR8Stop := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
	fR8.items["ins_r8_ambig"] = makeCR("ins_r8_ambig", opR8Ens, true, v1alpha1.PhaseRunning, opR8Ens)
	fR8.waitHook = timeoutWaitHook
	fR8.findDirectHook = func(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
		return makeCR(id, opR8Stop, false, v1alpha1.PhaseRunning, opR8Ens), nil
	}
	cmR8 := &recordingResultStore{}
	aR8 := newStoreAgent(ctx, t, fR8, cmR8, &failingOnceSender{fail: true})
	execCtrl(ctx, aR8, stopCtrl(opR8Stop, "ins_r8_ambig", opBaseFromAttempt(opR8Ens), true, 20))
	if len(cmR8.lastSaved.Pending) != 0 {
		t.Fatalf("R8-1: ambiguous Stop TIMEOUT persisted to Pending: %+v", cmR8.lastSaved.Pending)
	}
	if items := aR8.snapshotReplay(true); len(items) != 0 {
		t.Fatalf("R8-1: snapshotReplay(true) leaked unconfirmed Stop TIMEOUT: %+v", items)
	}
	sR8 := &failingOnceSender{}
	aR8.SetSender(sR8)
	fR8.mu.Lock()
	fR8.findDirectHook = nil
	fR8.items["ins_r8_ambig"] = makeCR("ins_r8_ambig", opR8Stop, false, v1alpha1.PhaseStopped, opR8Stop)
	fR8.mu.Unlock()
	if rep := aR8.Reconcile(ctx); rep == nil {
		t.Fatal("R8-1: Reconcile returned nil")
	}
	assertOpOK(t, findOpResult(sR8.take(), opR8Stop), opR8Stop, "R8-1 Reconcile promoted Stop")

	// 14. R9-1, R9-2, R9-3: ErrNotFound & deleting CR Stops persist durable Ok=true; storm keeps durable lastResults.
	fR9 := newFake()
	opR9E1, opR9S1 := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
	fR9.items["ins_r9_gone"] = makeCR("ins_r9_gone", opR9E1, true, v1alpha1.PhaseRunning, opR9E1)
	fR9.waitHook = timeoutWaitHook
	fR9.findDirectHook = notFoundDirectHook
	cmR9 := &recordingResultStore{}
	aR9 := newStoreAgent(ctx, t, fR9, cmR9, &failingOnceSender{})
	execCtrl(ctx, aR9, stopCtrl(opR9S1, "ins_r9_gone", opBaseFromAttempt(opR9E1), true, 30))
	assertSavedLastDurableOK(t, cmR9, "ins_r9_gone", "", "R9-1 ErrNotFound promotion")

	nowMeta := metav1.Now()
	opR9E2, opR9S2 := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
	delCR := makeCR("ins_r9_deleting", opR9E2, true, v1alpha1.PhaseRunning, opR9E2)
	delCR.DeletionTimestamp = &nowMeta
	fR9.mu.Lock()
	fR9.items["ins_r9_deleting"] = delCR
	fR9.waitHook = func(context.Context, string, string, func(*v1alpha1.AgentInstance)) (k8s.Result, error) {
		return k8s.Result{Phase: v1alpha1.PhaseStopped}, nil
	}
	fR9.findDirectHook = func(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
		ai := makeCR(id, opR9S2, false, v1alpha1.PhaseStopped, opR9S2)
		ai.DeletionTimestamp = &nowMeta
		return ai, nil
	}
	fR9.mu.Unlock()
	execCtrl(ctx, aR9, stopCtrl(opR9S2, "ins_r9_deleting", opBaseFromAttempt(opR9E2), true, 31))
	assertSavedLastDurableOK(t, cmR9, "ins_r9_deleting", "", "R9-2 deleting CR Stop")

	aR9Ev, _ := newAgent(newFake())
	seedOpResult(aR9Ev, "ins_durable_keep", false, true, &trackedOperatorResult{res: okRes(opR9S1), fenceSeq: 1, durableRequired: true})
	aR9Ev.mu.Lock()
	for i := 1; i <= maxTrackedOperatorResults; i++ {
		id := fmt.Sprintf("ins_storm_%04d", i)
		entry := &trackedOperatorResult{res: errRes(opR9E1, "PROVIDER_ERROR")}
		aR9Ev.promoteResultOrderLocked(id)
		aR9Ev.pendingResults[id], aR9Ev.lastResults[id] = entry, entry
	}
	_, stillKept := aR9Ev.lastResults["ins_durable_keep"]
	aR9Ev.mu.Unlock()
	if !stillKept {
		t.Fatal("R9-3: non-durable pending storm evicted delivered durableRequired lastResults entry")
	}

	// 15. R10-1, R10-3, R10-2, R11-P2-2: withhold error while stopping; stale cache durable persist; no downgrade/clobber.
	fR10 := newFake()
	opR10E, opR10S := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
	fR10.items["ins_r10_withhold"] = makeCR("ins_r10_withhold", opR10E, true, v1alpha1.PhaseRunning, opR10E)
	fR10.waitHook = timeoutWaitHook
	fR10.findDirectHook = func(_ context.Context, id string) (*v1alpha1.AgentInstance, error) {
		return makeCR(id, opR10S, false, v1alpha1.PhaseRunning, opR10E), nil
	}
	cmR10, sR10 := &recordingResultStore{}, &failingOnceSender{}
	aR10 := newStoreAgent(ctx, t, fR10, cmR10, sR10)
	execCtrl(ctx, aR10, stopCtrl(opR10S, "ins_r10_withhold", opBaseFromAttempt(opR10E), true, 40))
	if r := findOpResult(sR10.take(), opR10S); r != nil {
		t.Fatalf("R10-1: reportOperation sent premature error while CR stopping: %+v", r)
	}
	fR10.mu.Lock()
	fR10.items["ins_r10_withhold"] = makeCR("ins_r10_withhold", opR10S, false, v1alpha1.PhaseStopped, opR10S)
	fR10.findDirectHook = notFoundDirectHook
	fR10.mu.Unlock()
	if rep := aR10.Reconcile(ctx); rep == nil {
		t.Fatal("R10-3: Reconcile returned nil")
	}
	assertSavedLastDurableOK(t, cmR10, "ins_r10_withhold", "", "R10-3 stale informer cache")
	aR10.reportOperation(ctx, "ins_r10_withhold", 40, errRes(opR10S, "TIMEOUT"), true, false, false, true)
	if _, lr10 := getTracked(aR10, "ins_r10_withhold"); lr10 == nil || !lr10.durableRequired || !lr10.res.GetOk() {
		t.Fatalf("R10-2: duplicate Stop downgraded durableRequired on persisted Ok=true: %+v", lr10)
	}

	opR11SND := ids.New(ids.Operation) + ".1"
	_, _, _ = aR10.recordResultForReplayOpts(ctx, "ins_r11_snd", 50, errRes(opR11SND, provider.CodeStopNotDispatched), true, false, false, true)
	_, _, _ = aR10.recordResultForReplayOpts(ctx, "ins_r11_snd", 50, errRes(opR11SND, "TIMEOUT"), false, false, true, true)
	if _, sndLast := getTracked(aR10, "ins_r11_snd"); sndLast == nil || sndLast.res.GetErrorCode() != provider.CodeStopNotDispatched || sndLast.ambiguousStopErr {
		t.Fatalf("R11-P2-2: ambiguous TIMEOUT clobbered durable STOP_NOT_DISPATCHED: %+v", sndLast)
	}

	// 16. R11-P2-3, R12-1/R12-2, R12-3, R13-P1-1, R13-P1-2: cached persisted Ok=true immunity & eviction drift.
	sR11 := &failingOnceSender{}
	aR11FailCM := newStoreAgent(ctx, t, newFake(), &failingResultStore{failErr: errors.New("transient apiserver 503")}, sR11)
	opR11Dup := ids.New(ids.Operation) + ".1"
	seedOpResult(aR11FailCM, "ins_r11_dup_ok", false, true, &trackedOperatorResult{
		res: okRes(opR11Dup), fenceSeq: 60, persisted: true, durableRequired: true,
	})
	aR11FailCM.reportOperation(ctx, "ins_r11_dup_ok", 60, errRes(opR11Dup, "TIMEOUT"), true, false, false, true)
	assertOpOK(t, findOpResult(sR11.take(), opR11Dup), opR11Dup, "R11-P2-3 persisted durable Ok=true on Save err")

	aR11FailCM.reportOperation(ctx, "ins_r11_dup_ok", 60, errRes(opR11Dup, provider.CodeStopNotDispatched), true, false, false, false)
	aR11FailCM.reportOperation(ctx, "ins_r11_dup_ok", 60, okRes(opR11Dup), true, false, false, false)
	okCountR12 := 0
	for _, m := range sR11.take() {
		if r := m.GetResult(); r != nil && r.GetOperationId() == opR11Dup {
			assertOpOK(t, r, opR11Dup, "R12-1/R12-2 cached persisted Ok=true")
			okCountR12++
		}
	}
	if okCountR12 != 2 {
		t.Fatalf("R12-1/R12-2: expected 2 Ok=true results, got %d", okCountR12)
	}

	fR12 := newFake()
	opR12E, opR12S := ids.New(ids.Operation)+".1", ids.New(ids.Operation)+".1"
	fR12.items["ins_r12_snd_shortcircuit"] = makeCR("ins_r12_snd_shortcircuit", opR12E, true, v1alpha1.PhaseRunning, opR12E)
	sR12 := &failingOnceSender{}
	aR12 := newStoreAgent(ctx, t, fR12, &recordingResultStore{}, sR12)
	seedOpResult(aR12, "ins_r12_snd_shortcircuit", false, true, &trackedOperatorResult{
		res: errRes(opR12S, provider.CodeStopNotDispatched), fenceSeq: 70, persisted: true, durableRequired: true,
	})
	execCtrl(ctx, aR12, stopCtrl(opR12S, "ins_r12_snd_shortcircuit", opBaseFromAttempt(opR12E), true, 70))
	if !fR12.items["ins_r12_snd_shortcircuit"].Spec.Running {
		t.Fatal("R12-3: duplicate Stop after cached STOP_NOT_DISPATCHED mutated live running CR!")
	}
	assertOpErr(t, findOpResult(sR12.take(), opR12S), provider.CodeStopNotDispatched, "R12-3 cached STOP_NOT_DISPATCHED")

	aR11FailCM.mu.Lock()
	aR11FailCM.pendingResults["ins_r11_dup_ok"] = &trackedOperatorResult{
		res: okRes(opR11Dup), fenceSeq: 60, persisted: false, durableRequired: true,
	}
	aR11FailCM.mu.Unlock()
	aR11FailCM.reportOperation(ctx, "ins_r11_dup_ok", 60, okRes(opR11Dup), true, false, false, false)
	assertOpOK(t, findOpResult(sR11.take(), opR11Dup), opR11Dup, "R13-P1-1 split pending/last")

	aR11FailCM.mu.Lock()
	aR11FailCM.reconcileSavedSnapshotLocked(ResultSnapshot{}, "")
	evictedLast := aR11FailCM.lastResults["ins_r11_dup_ok"]
	aR11FailCM.mu.Unlock()
	if evictedLast == nil || evictedLast.persisted {
		t.Fatalf("R13-P1-2: reconcileSavedSnapshotLocked failed to clear persisted: %+v", evictedLast)
	}

	// 17. R13-P2-1 & R13-P2-2: cached Ok=true Stop does not preempt newer Ensure; canReplaceOperatorResult guard.
	fR13P := newFake()
	r13Entered, r13Release := make(chan struct{}), make(chan struct{})
	fR13P.waitHook = blockingWaitHook(r13Entered, r13Release, "")
	aR13P := newStoreAgent(ctx, t, fR13P, nil, &failingOnceSender{})
	opR13OldStop, opR13NewEns := makeOpAt(nowMS+5, 0x71)+".1", makeOpAt(nowMS+5, 0x72)+".1"
	seedOpResult(aR13P, "ins_r13_no_preempt_ok", false, true, &trackedOperatorResult{res: okRes(opR13OldStop), fenceSeq: 10})
	aR13P.HandleControl(ctx, ensureCtrl(opR13NewEns, "ins_r13_no_preempt_ok", 0))
	<-r13Entered
	aR13P.HandleControl(ctx, stopCtrl(opR13OldStop, "ins_r13_no_preempt_ok", "", false, 10))
	time.Sleep(20 * time.Millisecond)
	assertNoPreempted(t, aR13P, "ins_r13_no_preempt_ok", "R13-P2-1 duplicate cached Ok=true Stop")
	close(r13Release)
	aR13P.Wait()

	if canReplaceOperatorResult(
		&trackedOperatorResult{res: okRes(opSameB), fenceSeq: 0},
		opSameA, 10, errRes(opSameA, provider.CodeStopNotDispatched), false, true,
	) {
		t.Fatal("R13-P2-2: delayed same-ms STOP_NOT_DISPATCHED overwrote undelivered pendingResults")
	}

	// 18. R14-P1-1, R14-P1-2, R14-P2-1: superseded attempt cache, !canPend fail-closed, drift detection.
	fR14 := newFake()
	opR14E, opR14Base := ids.New(ids.Operation)+".1", ids.New(ids.Operation)
	fR14.items["ins_r14_superseded"] = makeCR("ins_r14_superseded", opR14E, true, v1alpha1.PhaseRunning, opR14E)
	sR14 := &failingOnceSender{}
	aR14 := newStoreAgent(ctx, t, fR14, &recordingResultStore{}, sR14)
	seedOpResult(aR14, "ins_r14_superseded", false, true, &trackedOperatorResult{
		res: errRes(opR14Base+".2", provider.CodeStopNotDispatched), fenceSeq: 21, persisted: true, durableRequired: true,
	})
	execCtrl(ctx, aR14, stopCtrl(opR14Base+".1", "ins_r14_superseded", opBaseFromAttempt(opR14E), true, 20))
	if !fR14.items["ins_r14_superseded"].Spec.Running {
		t.Fatal("R14-P1-1: delayed op_R.1 bypassed single-slot cache and stopped live CR!")
	}
	assertOpErr(t, findOpResult(sR14.take(), opR14Base+".1"), "ATTEMPT_SUPERSEDED", "R14-P1-1 delayed op_R.1")

	seedOpResult(aR14, "ins_r14_failclosed", true, false, &trackedOperatorResult{res: okRes(opSameB), fenceSeq: 0})
	aR14.reportOperation(ctx, "ins_r14_failclosed", 10, errRes(opSameA, provider.CodeStopNotDispatched), true, false, false, false)
	assertOpErr(t, findOpResult(sR14.take(), opSameA), "STATE_PERSIST_ERROR", "R14-P1-2 !canPend durable Stop")

	opR14Up := ids.New(ids.Operation) + ".1"
	seedOpResult(aR14, "ins_r14_upgrade", true, false, &trackedOperatorResult{
		res: errRes(opR14Up, "TIMEOUT"), persisted: true, storeHasPending: true,
	})
	_, _, _ = aR14.recordResultForReplayOpts(ctx, "ins_r14_upgrade", 1, okRes(opR14Up), false, false, false, false)
	aR14.mu.Lock()
	drifted := aR14.reconcileSavedSnapshotLocked(ResultSnapshot{
		Pending: map[string]StoredOperatorResult{"ins_r14_upgrade": {OperationID: opR14Up, Ok: false, ErrorCode: "TIMEOUT"}},
	}, "")
	aR14.mu.Unlock()
	if !drifted {
		t.Fatal("R14-P2-1: reconcileSavedSnapshotLocked failed to detect same-opID TIMEOUT->Ok=true drift")
	}
	if !aR14.markResultDeliveredInMemory("ins_r14_upgrade", okRes(opR14Up)) {
		t.Fatal("R14-P2-1: markResultDeliveredInMemory must return true when replacing persisted Pending entry")
	}

	// 19. R15-P1, R15-P2, R16-P2: skewed Stop targeting N-1 Ensure, storeHasPending preservation, targeted STOP_NOT_DISPATCHED.
	opR15E, opR15S := makeOpAt(nowMS+20, 0x81)+".1", makeOpAt(nowMS+15, 0x82)+".1"
	cmR15, sR15 := &recordingResultStore{}, &failingOnceSender{}
	aR15 := newStoreAgent(ctx, t, newFake(), cmR15, sR15)
	seedOpResult(aR15, "ins_r15_skew_n1", false, true, &trackedOperatorResult{res: okRes(opR15E)})
	execCtrl(ctx, aR15, stopCtrl(opR15S, "ins_r15_skew_n1", opBaseFromAttempt(opR15E), true, 10))
	assertSavedLastDurableOK(t, cmR15, "ins_r15_skew_n1", opR15S, "R15-P1 skewed Stop targeting N-1 Ensure")

	opR15P2 := ids.New(ids.Operation) + ".1"
	seedOpResult(aR15, "ins_r15_promo_flush", true, false, &trackedOperatorResult{
		res: errRes(opR15P2, "TIMEOUT"), fenceSeq: 5, storeHasPending: true, ambiguousStopErr: true,
	})
	aR15.reconcileSettledStops(ctx, []v1alpha1.AgentInstance{*makeCR("ins_r15_promo_flush", opR15P2, false, v1alpha1.PhaseStopped, opR15P2)})
	if !aR15.markResultDeliveredInMemory("ins_r15_promo_flush", okRes(opR15P2)) {
		t.Fatal("R15-P2: reconcileSettledStops dropped storeHasPending=true on non-durable promotion")
	}

	seedOpResult(aR15, "ins_r16_undeliv_target", true, false, &trackedOperatorResult{res: okRes(opR15E)})
	_ = sR15.take()
	aR15.reportOperationWithRun(ctx, "ins_r16_undeliv_target", opBaseFromAttempt(opR15E), 10, &tunnelv1.OperationResult{
		OperationId: opR15S, Ok: false, ErrorCode: provider.CodeStopNotDispatched, Message: "transient 503",
	}, true, false, false, false)
	assertOpErr(t, findOpResult(sR15.take(), opR15S), provider.CodeStopNotDispatched, "R16-P2 targeted STOP_NOT_DISPATCHED")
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

func TestOperatorAgentPassesEphemeralAndL1UserNamespaces(t *testing.T) {
	ctx := context.Background()
	insts := newFake()
	a := New(insts, nil, quietOpLog)
	a.SetL1UserNamespaces(true)
	a.SetSender(&recorder{})

	a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{
		OperationId: "op_eph_userns.1",
		InstanceId:  instID,
		TenantId:    "tnt_01k0000000000000000000000a",
		ProjectId:   "prj_01k0000000000000000000000a",
		Image:       "registry.example/runtime@sha256:" + strings.Repeat("a", 64),
		Limits:      &tunnelv1.Resources{CpuMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 5 << 30},
		Ephemeral:   true,
	}}})
	a.Wait()

	insts.mu.Lock()
	got := insts.last
	insts.mu.Unlock()
	if !got.Ephemeral {
		t.Fatal("expected EnsureSpec.Ephemeral=true")
	}
	if got.HostUsers == nil || *got.HostUsers {
		t.Fatalf("expected EnsureSpec.HostUsers=false when L1UserNamespaces is enabled, got %v", got.HostUsers)
	}
}
