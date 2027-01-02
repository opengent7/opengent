package operator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type uidAssigningClient struct {
	client.Client
	mu      sync.Mutex
	nextUID int64
}

var (
	sharedTestSchemeOnce sync.Once
	sharedTestScheme     *runtime.Scheme
	sharedTestSchemeErr  error
)

func newUIDAssigningClient(t *testing.T) *uidAssigningClient {
	t.Helper()
	sharedTestSchemeOnce.Do(func() {
		sharedTestScheme = runtime.NewScheme()
		sharedTestSchemeErr = corev1.AddToScheme(sharedTestScheme)
	})
	if sharedTestSchemeErr != nil {
		t.Fatal(sharedTestSchemeErr)
	}
	return &uidAssigningClient{Client: fake.NewClientBuilder().WithScheme(sharedTestScheme).WithGlobalResourceVersionCounter().Build()}
}

func (c *uidAssigningClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	c.mu.Lock()
	c.nextUID++
	uid := types.UID(fmt.Sprintf("cm-uid-%d", c.nextUID))
	c.mu.Unlock()
	obj.SetUID(uid)
	return c.Client.Create(ctx, obj, opts...)
}

func (c *uidAssigningClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if uid := obj.GetUID(); uid != "" {
		cur := obj.DeepCopyObject().(client.Object)
		if err := c.Get(ctx, client.ObjectKeyFromObject(obj), cur); err == nil && cur.GetUID() != "" && cur.GetUID() != uid {
			return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, obj.GetName(), fmt.Errorf("uid mismatch (%s != %s)", uid, cur.GetUID()))
		}
	}
	return c.Client.Update(ctx, obj, opts...)
}

func readConfigMapPayload(ctx context.Context, c client.Client) (persistedOperatorResults, types.UID, bool, error) {
	cm := &corev1.ConfigMap{}
	err := c.Get(ctx, client.ObjectKey{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap}, cm)
	if apierrors.IsNotFound(err) {
		return persistedOperatorResults{}, "", false, nil
	}
	if err != nil {
		return persistedOperatorResults{}, "", false, err
	}
	p, derr := decodePersistedOperatorResults([]byte(cm.Data[resultStoreDataKey]))
	if derr != nil {
		return persistedOperatorResults{}, "", false, derr
	}
	return p, cm.UID, true, nil
}

func TestOperatorStoreSplitBrainFencingModelCheck(t *testing.T) {
	t.Parallel()

	type opKind int
	const (
		opL1Load opKind = iota
		opL2Load
		opL1Save
		opL2Save
		opDeleteCM
		opCancelL1
		opCount
	)

	const maxDepth = 5
	var (
		tracesExplored      int
		transitionsExecuted int
		fencedRejections    int
		canceledRejections  int
	)

	var dfs func(seq []opKind, cmExists, l1Canceled bool)
	dfs = func(seq []opKind, cmExists, l1Canceled bool) {
		if len(seq) == maxDepth {
			tracesExplored++
			ctx := context.Background()
			k8sCli := newUIDAssigningClient(t)

			l1Ctx, cancelL1 := context.WithCancel(ctx)
			defer cancelL1()
			l2Ctx, cancelL2 := context.WithCancel(ctx)
			defer cancelL2()

			s1 := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(l1Ctx)
			s2 := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(l2Ctx)

			var (
				l1Loaded, l2Loaded bool
				l1Canceled         bool
				l1Epoch, l2Epoch   int64
				l1Fence, l2Fence   string
				l1UID, l2UID       types.UID
				cmExists           bool
				cmEpoch            int64
				cmFence            string
				cmUID              types.UID
				lastWriterTag      string
			)

			for stepIdx, op := range seq {
				transitionsExecuted++
				switch op {
				case opL1Load:
					if l1Canceled {
						continue
					}
					if _, err := s1.Load(l1Ctx); err != nil {
						t.Fatalf("trace %v step %d L1.Load failed: %v", seq, stepIdx, err)
					}
					p, uid, exists, err := readConfigMapPayload(ctx, k8sCli)
					if err != nil || !exists {
						t.Fatalf("trace %v step %d read after L1.Load: exists=%v err=%v", seq, stepIdx, exists, err)
					}
					l1Loaded = true
					l1Epoch, l1Fence, l1UID = p.Epoch, p.FenceID, uid
					cmExists, cmEpoch, cmFence, cmUID = true, p.Epoch, p.FenceID, uid

				case opL2Load:
					if _, err := s2.Load(l2Ctx); err != nil {
						t.Fatalf("trace %v step %d L2.Load failed: %v", seq, stepIdx, err)
					}
					p, uid, exists, err := readConfigMapPayload(ctx, k8sCli)
					if err != nil || !exists {
						t.Fatalf("trace %v step %d read after L2.Load: exists=%v err=%v", seq, stepIdx, exists, err)
					}
					l2Loaded = true
					l2Epoch, l2Fence, l2UID = p.Epoch, p.FenceID, uid
					cmExists, cmEpoch, cmFence, cmUID = true, p.Epoch, p.FenceID, uid

				case opL1Save:
					tag := fmt.Sprintf("L1-step-%d", stepIdx)
					err := s1.Save(ctx, ResultSnapshot{
						Pending: map[string]StoredOperatorResult{
							"ins_fence": {OperationID: tag, Ok: true, Durable: true},
						},
					})
					switch {
					case l1Canceled:
						if !errors.Is(err, context.Canceled) {
							t.Fatalf("trace %v step %d canceled L1.Save = %v, want context.Canceled", seq, stepIdx, err)
						}
						canceledRejections++
					case !l1Loaded:
						if err == nil {
							t.Fatalf("trace %v step %d unloaded L1.Save must fail", seq, stepIdx)
						}
					case !cmExists || l1Epoch != cmEpoch || l1Fence != cmFence || l1UID != cmUID:
						if !errors.Is(err, ErrResultStoreFenced) {
							t.Fatalf("trace %v step %d fenced L1.Save = %v, want ErrResultStoreFenced (L1=%d/%s/%s CM=%v/%d/%s/%s)",
								seq, stepIdx, err, l1Epoch, l1Fence, l1UID, cmExists, cmEpoch, cmFence, cmUID)
						}
						fencedRejections++
					default:
						if err != nil {
							t.Fatalf("trace %v step %d active L1.Save failed unexpectedly: %v", seq, stepIdx, err)
						}
						lastWriterTag = tag
					}

				case opL2Save:
					tag := fmt.Sprintf("L2-step-%d", stepIdx)
					err := s2.Save(ctx, ResultSnapshot{
						Pending: map[string]StoredOperatorResult{
							"ins_fence": {OperationID: tag, Ok: true, Durable: true},
						},
					})
					switch {
					case !l2Loaded:
						if err == nil {
							t.Fatalf("trace %v step %d unloaded L2.Save must fail", seq, stepIdx)
						}
					case !cmExists || l2Epoch != cmEpoch || l2Fence != cmFence || l2UID != cmUID:
						if !errors.Is(err, ErrResultStoreFenced) {
							t.Fatalf("trace %v step %d fenced L2.Save = %v, want ErrResultStoreFenced", seq, stepIdx, err)
						}
						fencedRejections++
					default:
						if err != nil {
							t.Fatalf("trace %v step %d active L2.Save failed unexpectedly: %v", seq, stepIdx, err)
						}
						lastWriterTag = tag
					}

				case opDeleteCM:
					if !cmExists {
						continue
					}
					if err := k8sCli.Delete(ctx, &corev1.ConfigMap{
						ObjectMeta: metav1.ObjectMeta{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap},
					}); err != nil && !apierrors.IsNotFound(err) {
						t.Fatalf("trace %v step %d delete CM failed: %v", seq, stepIdx, err)
					}
					cmExists = false
					cmEpoch = 0
					cmFence = ""
					cmUID = ""
					lastWriterTag = ""

				case opCancelL1:
					if !l1Canceled {
						cancelL1()
						l1Canceled = true
					}
				}

				p, uid, exists, err := readConfigMapPayload(ctx, k8sCli)
				if err != nil {
					t.Fatalf("trace %v step %d read CM: %v", seq, stepIdx, err)
				}
				if exists != cmExists {
					t.Fatalf("trace %v step %d CM existence mismatch: got=%v want=%v (fenced leader recreated CM!)", seq, stepIdx, exists, cmExists)
				}
				if exists {
					if p.Epoch != cmEpoch || p.FenceID != cmFence || uid != cmUID {
						t.Fatalf("trace %v step %d CM fence drift: got=(%d,%s,%s) want=(%d,%s,%s)",
							seq, stepIdx, p.Epoch, p.FenceID, uid, cmEpoch, cmFence, cmUID)
					}
					if lastWriterTag != "" && p.Results["ins_fence"].OperationID != lastWriterTag {
						t.Fatalf("trace %v step %d stale overwrite detected: CM has %q, want %q",
							seq, stepIdx, p.Results["ins_fence"].OperationID, lastWriterTag)
					}
				}
			}
			return
		}

		for op := opKind(0); op < opCount; op++ {
			if len(seq) == 0 && op != opL1Load && op != opL2Load {
				continue
			}
			if op == opL1Load && l1Canceled {
				continue
			}
			if op == opDeleteCM && !cmExists {
				continue
			}
			if op == opCancelL1 && l1Canceled {
				continue
			}
			nextCMExists := cmExists
			nextL1Canceled := l1Canceled
			switch op {
			case opL1Load, opL2Load:
				nextCMExists = true
			case opDeleteCM:
				nextCMExists = false
			case opCancelL1:
				nextL1Canceled = true
			}
			dfs(append(seq, op), nextCMExists, nextL1Canceled)
		}
	}

	dfs(nil, false, false)
	t.Logf("split-brain ConfigMapResultStore model check passed: traces=%d transitions=%d fenced_rejections=%d canceled_rejections=%d",
		tracesExplored, transitionsExecuted, fencedRejections, canceledRejections)
}

func assertAgentStoreInvariants(ctx context.Context, t *testing.T, a *Agent, k8sCli client.Client, capLimit int, contextLabel string) {
	t.Helper()
	a.mu.Lock()
	order := append([]string(nil), a.resultOrder...)
	pendKeys := make([]string, 0, len(a.pendingResults))
	for id := range a.pendingResults {
		pendKeys = append(pendKeys, id)
	}
	lastKeys := make([]string, 0, len(a.lastResults))
	for id := range a.lastResults {
		lastKeys = append(lastKeys, id)
	}
	type memSnap struct {
		pendOp          string
		pendDurable     bool
		pendPersisted   bool
		storeHasPending bool
		lastOp          string
		lastDurable     bool
		lastPersisted   bool
	}
	mem := map[string]memSnap{}
	for _, id := range order {
		var ms memSnap
		if pr := a.pendingResults[id]; pr != nil && pr.res != nil {
			ms.pendOp = pr.res.GetOperationId()
			ms.pendDurable = pr.durableRequired
			ms.pendPersisted = pr.persisted
			ms.storeHasPending = pr.storeHasPending
		}
		if lr := a.lastResults[id]; lr != nil && lr.res != nil {
			ms.lastOp = lr.res.GetOperationId()
			ms.lastDurable = lr.durableRequired
			ms.lastPersisted = lr.persisted
		}
		mem[id] = ms
	}
	a.mu.Unlock()

	if len(order) > capLimit {
		t.Fatalf("%s: resultOrder exceeded cap %d: len=%d order=%v", contextLabel, capLimit, len(order), order)
	}
	seen := make(map[string]struct{}, len(order))
	for _, id := range order {
		if _, dup := seen[id]; dup {
			t.Fatalf("%s: duplicate %q in resultOrder %v", contextLabel, id, order)
		}
		seen[id] = struct{}{}
	}
	for _, id := range pendKeys {
		if _, ok := seen[id]; !ok {
			t.Fatalf("%s: pendingResults[%q] missing from resultOrder %v", contextLabel, id, order)
		}
	}
	for _, id := range lastKeys {
		if _, ok := seen[id]; !ok {
			t.Fatalf("%s: lastResults[%q] missing from resultOrder %v", contextLabel, id, order)
		}
	}

	if k8sCli != nil {
		payload, _, exists, err := readConfigMapPayload(ctx, k8sCli)
		if err != nil {
			t.Fatalf("%s: read ConfigMap: %v", contextLabel, err)
		}
		if exists {
			for id, st := range payload.Results {
				if ms, inMem := mem[id]; inMem && ms.pendOp != "" {
					if !ms.storeHasPending {
						t.Fatalf("%s: storeHasPending coherence violation for %q: in ConfigMap.Pending (%s) but storeHasPending=false",
							contextLabel, id, st.OperationID)
					}
				}
			}
			for id, ms := range mem {
				if ms.pendDurable && ms.pendPersisted {
					st, ok := payload.Results[id]
					if !ok || st.OperationID != ms.pendOp || !st.Durable {
						t.Fatalf("%s: durable persisted Pending[%q]=%s missing from ConfigMap.Pending: %+v",
							contextLabel, id, ms.pendOp, payload.Results)
					}
				}
				if ms.lastDurable && ms.lastPersisted && ms.pendOp == "" {
					st, ok := payload.Last[id]
					if !ok || st.OperationID != ms.lastOp || !st.Durable {
						t.Fatalf("%s: durable persisted Last[%q]=%s missing from ConfigMap.Last: %+v",
							contextLabel, id, ms.lastOp, payload.Last)
					}
				}
			}
		}
	}
}

func TestOperatorAgentBoundedStoreInvariantsModelCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const capLimit = 4
	instUniverse := []string{"ins_0", "ins_1", "ins_2", "ins_3", "ins_4", "ins_5"}

	type actionKind int
	const (
		actNonDurableEnsure actionKind = iota
		actDurableStop
		actDeliver
		actFailover
	)
	type stepAction struct {
		kind actionKind
		inst string
	}

	var (
		statesExplored      int
		transitionsVerified int
		failoversVerified   int
		quotaRejections     int
	)

	type slotClass uint8
	const (
		slotAbsent slotClass = iota
		slotNDPend
		slotNDLast
		slotDPend
		slotDLast
	)

	encodeAbstract := func(a *Agent) string {
		a.mu.Lock()
		defer a.mu.Unlock()
		parts := make([]string, 0, len(a.resultOrder))
		for _, id := range a.resultOrder {
			var cls slotClass
			pr := a.pendingResults[id]
			lr := a.lastResults[id]
			switch {
			case pr != nil && pr.durableRequired:
				cls = slotDPend
			case pr != nil:
				cls = slotNDPend
			case lr != nil && lr.durableRequired:
				cls = slotDLast
			case lr != nil:
				cls = slotNDLast
			default:
				cls = slotAbsent
			}
			parts = append(parts, fmt.Sprintf("%s:%d", id, cls))
		}
		return strings.Join(parts, ",")
	}

	type bfsNode struct {
		path    []stepAction
		present []string
		pending []string
	}

	extractMeta := func(a *Agent) (present, pending []string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		present = make([]string, 0, len(a.resultOrder))
		for _, id := range a.resultOrder {
			present = append(present, id)
			if a.pendingResults[id] != nil {
				pending = append(pending, id)
			}
		}
		return present, pending
	}

	replayPath := func(path []stepAction) (*Agent, *uidAssigningClient, error) {
		k8sCli := newUIDAssigningClient(t)
		cmStore := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		a := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		a.maxTracked = capLimit
		if err := a.SetResultStore(ctx, cmStore); err != nil {
			return nil, nil, err
		}
		fence := uint64(1)
		for stepNum, act := range path {
			fence++
			opID := fmt.Sprintf("%s.%d", ids.New(ids.Operation), stepNum+1)
			switch act.kind {
			case actNonDurableEnsure:
				durableBefore := map[string]string{}
				a.mu.Lock()
				for id, lr := range a.lastResults {
					if lr != nil && lr.durableRequired && lr.res != nil {
						durableBefore[id] = lr.res.GetOperationId()
					}
				}
				for id, pr := range a.pendingResults {
					if pr != nil && pr.durableRequired && pr.res != nil {
						durableBefore[id] = pr.res.GetOperationId()
					}
				}
				a.mu.Unlock()

				res := &tunnelv1.OperationResult{OperationId: opID, Ok: true}
				if _, _, err := a.recordResultForReplayOpts(ctx, act.inst, fence, res, false, false, false, false); err != nil {
					t.Fatalf("path %v step %d non-durable Ensure unexpected err: %v", path, stepNum, err)
				}

				a.mu.Lock()
				for id, wantOp := range durableBefore {
					if id == act.inst {
						continue
					}
					lr := a.lastResults[id]
					pr := a.pendingResults[id]
					stillDurable := (lr != nil && lr.durableRequired && lr.res.GetOperationId() == wantOp) ||
						(pr != nil && pr.durableRequired && pr.res.GetOperationId() == wantOp)
					if !stillDurable {
						a.mu.Unlock()
						t.Fatalf("OP-2 VIOLATION: non-durable Ensure on %q evicted durable Stop (%q=%s)! path=%v",
							act.inst, id, wantOp, path)
					}
				}
				a.mu.Unlock()

			case actDurableStop:
				durablePendBefore := map[string]string{}
				a.mu.Lock()
				for id, pr := range a.pendingResults {
					if pr != nil && pr.durableRequired && pr.res != nil {
						durablePendBefore[id] = pr.res.GetOperationId()
					}
				}
				a.mu.Unlock()

				res := &tunnelv1.OperationResult{OperationId: opID, Ok: true}
				_, _, err := a.recordResultForReplayOpts(ctx, act.inst, fence, res, true, false, false, true)
				if errors.Is(err, ErrResultStoreQuotaExceeded) {
					if len(durablePendBefore) < capLimit {
						t.Fatalf("unexpected ErrResultStoreQuotaExceeded with only %d durable pending (< %d): path=%v",
							len(durablePendBefore), capLimit, path)
					}
					quotaRejections++
				} else if err != nil {
					t.Fatalf("path %v step %d durable Stop unexpected err: %v", path, stepNum, err)
				}

				a.mu.Lock()
				for id, wantOp := range durablePendBefore {
					if id == act.inst {
						continue
					}
					pr := a.pendingResults[id]
					if pr == nil || !pr.durableRequired || pr.res.GetOperationId() != wantOp {
						a.mu.Unlock()
						t.Fatalf("undelivered durable Stop (%q=%s) was evicted by durable Stop on %q! path=%v",
							id, wantOp, act.inst, path)
					}
				}
				a.mu.Unlock()

			case actDeliver:
				a.mu.Lock()
				var toDeliver *tunnelv1.OperationResult
				if pr := a.pendingResults[act.inst]; pr != nil && pr.res != nil {
					toDeliver = cloneOperationResult(pr.res)
				}
				a.mu.Unlock()
				if toDeliver != nil {
					a.markResultDelivered(act.inst, toDeliver)
					p, _, exists, err := readConfigMapPayload(ctx, k8sCli)
					if err != nil {
						t.Fatal(err)
					}
					if exists {
						if st, still := p.Results[act.inst]; still && st.OperationID == toDeliver.GetOperationId() {
							t.Fatalf("storeHasPending coherence failure: delivered %q=%s still in ConfigMap.Pending",
								act.inst, toDeliver.GetOperationId())
						}
					}
				}

			case actFailover:
				wantDurablePend := map[string]string{}
				wantDurableLast := map[string]string{}
				a.mu.Lock()
				for id, pr := range a.pendingResults {
					if pr != nil && pr.durableRequired && pr.persisted && pr.res != nil {
						wantDurablePend[id] = pr.res.GetOperationId()
					}
				}
				for id, lr := range a.lastResults {
					if lr != nil && lr.durableRequired && lr.persisted && lr.res != nil {
						if _, inP := a.pendingResults[id]; !inP {
							wantDurableLast[id] = lr.res.GetOperationId()
						}
					}
				}
				a.mu.Unlock()

				cmStore2 := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
				a2 := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
				a2.maxTracked = capLimit
				if err := a2.SetResultStore(ctx, cmStore2); err != nil {
					t.Fatalf("failover SetResultStore failed: %v", err)
				}
				a = a2
				failoversVerified++
				a.mu.Lock()
				for id, wantOp := range wantDurablePend {
					if pr := a.pendingResults[id]; pr == nil || !pr.durableRequired || pr.res.GetOperationId() != wantOp {
						a.mu.Unlock()
						t.Fatalf("failover lost durable Pending[%q]=%s: got %+v", id, wantOp, pr)
					}
				}
				for id, wantOp := range wantDurableLast {
					if lr := a.lastResults[id]; lr == nil || !lr.durableRequired || lr.res.GetOperationId() != wantOp {
						a.mu.Unlock()
						t.Fatalf("failover lost durable Last[%q]=%s: got %+v", id, wantOp, lr)
					}
				}
				a.mu.Unlock()
			}

			transitionsVerified++
			if stepNum == len(path)-1 {
				assertAgentStoreInvariants(ctx, t, a, k8sCli, capLimit, fmt.Sprintf("path=%v step=%d", path, stepNum))
			}
		}
		return a, k8sCli, nil
	}

	visited := map[string]bool{"": true}
	queue := []bfsNode{{path: nil}}
	const maxBFSStates = 250

	for len(queue) > 0 && len(visited) < maxBFSStates {
		cur := queue[0]
		queue = queue[1:]
		if len(cur.path) >= 7 {
			continue
		}

		present := cur.present
		pending := cur.pending
		presentSet := make(map[string]bool, len(present))
		for _, id := range present {
			presentSet[id] = true
		}

		var nextInst string
		for _, id := range instUniverse {
			if !presentSet[id] {
				nextInst = id
				break
			}
		}

		var candidates []stepAction
		if nextInst != "" {
			candidates = append(candidates,
				stepAction{kind: actNonDurableEnsure, inst: nextInst},
				stepAction{kind: actDurableStop, inst: nextInst},
			)
		}
		if len(pending) > 0 {
			candidates = append(candidates, stepAction{kind: actDeliver, inst: pending[0]})
		}
		if len(present) > 0 {
			candidates = append(candidates,
				stepAction{kind: actNonDurableEnsure, inst: present[0]},
				stepAction{kind: actDurableStop, inst: present[0]},
			)
		}
		if len(cur.path) > 0 && cur.path[len(cur.path)-1].kind != actFailover {
			candidates = append(candidates, stepAction{kind: actFailover})
		}

		for _, act := range candidates {
			nextPath := append(append([]stepAction(nil), cur.path...), act)
			nxtAgent, _, err := replayPath(nextPath)
			if err != nil {
				t.Fatal(err)
			}
			key := encodeAbstract(nxtAgent)
			if !visited[key] {
				visited[key] = true
				statesExplored++
				nxtPresent, nxtPending := extractMeta(nxtAgent)
				queue = append(queue, bfsNode{path: nextPath, present: nxtPresent, pending: nxtPending})
				if len(visited) >= maxBFSStates {
					break
				}
			}
		}
	}

	{
		k8sCli := newUIDAssigningClient(t)
		cmStore := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		a := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		a.maxTracked = capLimit
		if err := a.SetResultStore(ctx, cmStore); err != nil {
			t.Fatal(err)
		}
		durableOps := map[string]string{}
		for i := 0; i < capLimit; i++ {
			id := fmt.Sprintf("ins_dur_%d", i)
			op := ids.New(ids.Operation) + ".1"
			res := &tunnelv1.OperationResult{OperationId: op, Ok: true}
			if _, _, err := a.recordResultForReplayOpts(ctx, id, uint64(i+1), res, true, false, false, true); err != nil {
				t.Fatalf("seed durable stop %s: %v", id, err)
			}
			a.markResultDelivered(id, res)
			durableOps[id] = op
		}
		for i := 0; i < 20; i++ {
			id := fmt.Sprintf("ins_ensure_storm_%02d", i)
			op := ids.New(ids.Operation) + ".1"
			rec, _, err := a.recordResultForReplayOpts(ctx, id, uint64(100+i), &tunnelv1.OperationResult{OperationId: op, Ok: true}, false, false, false, false)
			if err != nil || rec {
				t.Fatalf("non-durable Ensure %s must be dropped when all %d slots are durable: rec=%v err=%v", id, capLimit, rec, err)
			}
			assertAgentStoreInvariants(ctx, t, a, k8sCli, capLimit, fmt.Sprintf("ensure-storm-%d", i))
		}
		a.mu.Lock()
		for id, wantOp := range durableOps {
			if lr := a.lastResults[id]; lr == nil || !lr.durableRequired || lr.res.GetOperationId() != wantOp {
				a.mu.Unlock()
				t.Fatalf("OP-2 counterexample: durable Stop %s=%s evicted by non-durable Ensure storm!", id, wantOp)
			}
		}
		a.mu.Unlock()
	}

	t.Logf("OperatorAgent bounded store verifier passed: cap=%d distinct_states=%d transitions=%d failovers=%d quota_rejections=%d",
		capLimit, statesExplored, transitionsVerified, failoversVerified, quotaRejections)
}

func TestOperatorDurableStopCheckCachedAndReconcileInvariants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		res  *tunnelv1.OperationResult
	}{
		{name: "cached_ok_non_durable", res: &tunnelv1.OperationResult{OperationId: ids.New(ids.Operation) + ".1", Ok: true}},
		{name: "cached_stale_non_durable", res: &tunnelv1.OperationResult{OperationId: ids.New(ids.Operation) + ".1", Ok: false, ErrorCode: provider.CodeStaleStop}},
		{name: "cached_not_dispatched_non_durable", res: &tunnelv1.OperationResult{OperationId: ids.New(ids.Operation) + ".1", Ok: false, ErrorCode: provider.CodeStopNotDispatched}},
	} {
		t.Run("checkCachedStop_"+tc.name, func(t *testing.T) {
			t.Parallel()
			k8sCli := newUIDAssigningClient(t)
			cmStore := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
			a := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err := a.SetResultStore(ctx, cmStore); err != nil {
				t.Fatal(err)
			}
			sender := &failingOnceSender{fail: false}
			a.SetSender(sender)

			instID := "ins_op3a_" + tc.name
			a.mu.Lock()
			a.lastResults[instID] = &trackedOperatorResult{
				res:             cloneOperationResult(tc.res),
				fenceSeq:        10,
				persisted:       false,
				durableRequired: false,
			}
			a.resultOrder = append(a.resultOrder, instID)
			a.mu.Unlock()

			a.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
				OperationId:           tc.res.GetOperationId(),
				InstanceId:            instID,
				ExpectedRunOpId:       ids.New(ids.Operation),
				RequireDurableStopAck: true,
				FenceSeq:              10,
			}}})
			a.Wait()

			payload, _, exists, err := readConfigMapPayload(ctx, k8sCli)
			if err != nil || !exists {
				t.Fatalf("ConfigMap missing after cached protected Stop: exists=%v err=%v", exists, err)
			}
			stored, inLast := payload.Last[instID]
			if !inLast {
				stored, inLast = payload.Results[instID]
			}
			if !inLast || !stored.Durable || stored.OperationID != tc.res.GetOperationId() ||
				stored.Ok != tc.res.GetOk() || stored.ErrorCode != tc.res.GetErrorCode() {
				t.Fatalf("OP-3a: checkCachedStop skipped ConfigMap durability for %s: stored=%+v (found=%v)", tc.name, stored, inLast)
			}

			aFail := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err := aFail.SetResultStore(ctx, &failingResultStore{failErr: errors.New("apiserver 503")}); err != nil {
				t.Fatal(err)
			}
			sFail := &failingOnceSender{fail: false}
			aFail.SetSender(sFail)
			aFail.mu.Lock()
			aFail.lastResults[instID] = &trackedOperatorResult{
				res:             cloneOperationResult(tc.res),
				fenceSeq:        10,
				persisted:       false,
				durableRequired: false,
			}
			aFail.resultOrder = append(aFail.resultOrder, instID)
			aFail.mu.Unlock()

			aFail.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
				OperationId:           tc.res.GetOperationId(),
				InstanceId:            instID,
				ExpectedRunOpId:       ids.New(ids.Operation),
				RequireDurableStopAck: true,
				FenceSeq:              10,
			}}})
			aFail.Wait()

			var got *tunnelv1.OperationResult
			sFail.mu.Lock()
			for _, m := range sFail.sent {
				if r := m.GetResult(); r != nil && r.GetOperationId() == tc.res.GetOperationId() {
					got = r
				}
			}
			sFail.mu.Unlock()
			if got == nil || got.GetOk() || got.GetErrorCode() != "STATE_PERSIST_ERROR" {
				t.Fatalf("OP-3a fail-closed: cached non-durable Stop under store failure emitted %+v, want STATE_PERSIST_ERROR", got)
			}
		})
	}

	{
		k8sCli := newUIDAssigningClient(t)
		cmStore := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		fInst := newFake()
		instID := "ins_op3b_settled_non_deleting"
		opStop := ids.New(ids.Operation) + ".1"
		settledCR := &v1alpha1.AgentInstance{
			Spec:   v1alpha1.AgentInstanceSpec{InstanceID: instID, Running: false, AttemptID: opStop},
			Status: v1alpha1.AgentInstanceStatus{Phase: v1alpha1.PhaseStopped, ObservedAttemptID: opStop},
		}
		fInst.items[instID] = settledCR
		a := New(fInst, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := a.SetResultStore(ctx, cmStore); err != nil {
			t.Fatal(err)
		}
		a.SetSender(&failingOnceSender{fail: true})
		a.mu.Lock()
		ambig := &trackedOperatorResult{
			res:                   &tunnelv1.OperationResult{OperationId: opStop, Ok: false, ErrorCode: "TIMEOUT"},
			fenceSeq:              25,
			ambiguousStopErr:      true,
			requireDurableStopAck: true,
		}
		a.pendingResults[instID] = ambig
		a.lastResults[instID] = ambig
		a.resultOrder = append(a.resultOrder, instID)
		a.mu.Unlock()

		_ = a.Reconcile(ctx)

		payload, _, exists, err := readConfigMapPayload(ctx, k8sCli)
		if err != nil || !exists {
			t.Fatalf("OP-3b: ConfigMap missing after reconcileSettledStops: exists=%v err=%v", exists, err)
		}
		st, ok := payload.Results[instID]
		if !ok || !st.Ok || !st.Durable || st.OperationID != opStop {
			t.Fatalf("OP-3b: reconcileSettledStops skipped ConfigMap persistence on non-deleting settled CR: pending=%+v last=%+v",
				payload.Results, payload.Last)
		}

		fInst.mu.Lock()
		delete(fInst.items, instID)
		fInst.mu.Unlock()
		cmStore2 := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		a2 := New(fInst, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := a2.SetResultStore(ctx, cmStore2); err != nil {
			t.Fatal(err)
		}
		s2 := &failingOnceSender{fail: false}
		a2.SetSender(s2)
		_ = a2.Reconcile(ctx)
		var replayedOk bool
		s2.mu.Lock()
		for _, m := range s2.sent {
			if r := m.GetResult(); r != nil && r.GetOperationId() == opStop && r.GetOk() {
				replayedOk = true
			}
		}
		s2.mu.Unlock()
		if !replayedOk {
			t.Fatal("OP-3b: new leader failed to replay durable promoted Ok=true after CR deletion")
		}

		aFail := New(fInst, func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := aFail.SetResultStore(ctx, &failingResultStore{failErr: errors.New("apiserver 503")}); err != nil {
			t.Fatal(err)
		}
		fInst.mu.Lock()
		fInst.items[instID] = settledCR
		fInst.mu.Unlock()
		aFail.mu.Lock()
		ambig2 := &trackedOperatorResult{
			res:                   &tunnelv1.OperationResult{OperationId: opStop, Ok: false, ErrorCode: "TIMEOUT"},
			fenceSeq:              25,
			ambiguousStopErr:      true,
			requireDurableStopAck: true,
		}
		aFail.pendingResults[instID] = ambig2
		aFail.lastResults[instID] = ambig2
		aFail.resultOrder = append(aFail.resultOrder, instID)
		aFail.mu.Unlock()

		aFail.reconcileSettledStops(ctx, []v1alpha1.AgentInstance{*settledCR})
		aFail.mu.Lock()
		stillAmbig := aFail.pendingResults[instID] != nil && aFail.pendingResults[instID].ambiguousStopErr
		aFail.mu.Unlock()
		if !stillAmbig {
			t.Fatal("OP-3b: reconcileSettledStops promoted durable Stop in memory despite ConfigMap Save failure")
		}
	}
}
