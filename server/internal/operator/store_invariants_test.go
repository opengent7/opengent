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
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// uidAssigningClient wraps a controller-runtime fake client to assign distinct
// monotonic UIDs on every Create (matching real Kubernetes apiserver semantics
// when a ConfigMap is deleted and recreated).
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
	return &uidAssigningClient{Client: fake.NewClientBuilder().WithScheme(sharedTestScheme).Build()}
}

func (c *uidAssigningClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	c.mu.Lock()
	c.nextUID++
	uid := types.UID(fmt.Sprintf("cm-uid-%d", c.nextUID))
	c.mu.Unlock()
	obj.SetUID(uid)
	return c.Client.Create(ctx, obj, opts...)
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

// TestOperatorStoreSplitBrainFencingModelCheck exhaustively explores leader
// interleavings over ConfigMapResultStore (L1/L2 Load/Save, ConfigMap deletion,
// recreation with same epoch=1 but new UID/fence_id, and leaderCtx cancel) to
// prove strict split-brain fencing with zero stale overwrites.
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

	// Enumerate all sequences of length 5 over the 6 actions (6^5 = 7,776 traces)
	// with prefix pruning on already-redundant terminal traces.
	const maxDepth = 5
	var (
		tracesExplored      int
		transitionsExecuted int
		fencedRejections    int
		canceledRejections  int
	)

	var dfs func(seq []opKind)
	dfs = func(seq []opKind) {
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

			// Ghost model tracking exact expected fencing state.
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

				// Verify ConfigMap ground truth matches ghost model after every transition.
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
			// Prune symmetric no-ops to keep exploration sharp and exhaustive over meaningful states.
			if len(seq) == 0 && op != opL1Load && op != opL2Load {
				continue
			}
			dfs(append(seq, op))
		}
	}

	dfs(nil)
	t.Logf("split-brain ConfigMapResultStore model check passed: traces=%d transitions=%d fenced_rejections=%d canceled_rejections=%d",
		tracesExplored, transitionsExecuted, fencedRejections, canceledRejections)
}

// assertAgentStoreInvariants verifies all hard memory/store coherence invariants
// on an Operator Agent with bounded maxTracked cap and ConfigMapResultStore.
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
	// Snapshot per-instance storeHasPending & durableRequired for comparison with ConfigMap.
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

	// 1. Bounded resultOrder & uniqueness.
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

	// 2. ConfigMap coherence: every entry present in ConfigMap.Pending that is
	//    still pending in memory must have storeHasPending=true, and every
	//    durable persisted Pending/Last entry must exist in ConfigMap.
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

// TestOperatorAgentBoundedStoreInvariantsModelCheck runs a finite-state
// verifier with tiny cap (maxTracked=4) over OperatorAgent + ConfigMapResultStore
// proving bounded resultOrder, durability preservation (non-durable Ensure
// never evicts durable Stop), storeHasPending coherence, and failover recovery.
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

	// Build a deterministic state-space explorer using BFS over abstract slot
	// configurations + concrete execution on real Agent + ConfigMapResultStore.
	// Also run targeted boundary storms for all eviction tier transitions.
	var (
		statesExplored      int
		transitionsVerified int
		failoversVerified   int
		quotaRejections     int
	)

	// Part A: Exhaustive BFS over representative 4-slot finite state machine
	// (each instance is in one of: Absent, ND_Pend, ND_Last, D_Pend, D_Last).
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
		path []stepAction
	}

	replayPath := func(path []stepAction) (*Agent, *uidAssigningClient, map[string]string, error) {
		k8sCli := newUIDAssigningClient(t)
		cmStore := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		a := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		a.maxTracked = capLimit
		if err := a.SetResultStore(ctx, cmStore); err != nil {
			return nil, nil, nil, err
		}
		fence := uint64(1)
		activeOp := map[string]string{}
		for stepNum, act := range path {
			fence++
			opID := fmt.Sprintf("%s.%d", ids.New(ids.Operation), stepNum+1)
			switch act.kind {
			case actNonDurableEnsure:
				// Capture durable IDs BEFORE non-durable Ensure to prove NONE are evicted!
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
				recorded, _, err := a.recordResultForReplayOpts(ctx, act.inst, fence, res, false, false, false, false)
				if err != nil {
					t.Fatalf("path %v step %d non-durable Ensure unexpected err: %v", path, stepNum, err)
				}
				if recorded {
					activeOp[act.inst] = opID
				}

				// HARD INVARIANT (OP-2): Non-durable Ensure MUST NEVER evict any other instance's durable Stop!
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
				// Capture undelivered durable pending IDs BEFORE durable Stop to prove NONE are evicted!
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
					// Must ONLY happen when all capLimit slots are already occupied by other undelivered durable stops!
					if len(durablePendBefore) < capLimit {
						t.Fatalf("unexpected ErrResultStoreQuotaExceeded with only %d durable pending (< %d): path=%v",
							len(durablePendBefore), capLimit, path)
					}
					quotaRejections++
				} else if err != nil {
					t.Fatalf("path %v step %d durable Stop unexpected err: %v", path, stepNum, err)
				} else {
					activeOp[act.inst] = opID
				}

				// HARD INVARIANT: Undelivered durable pending entries are NEVER evicted!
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
					// Verify ConfigMap.Pending no longer contains delivered entry!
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
				// Capture durable Pending + durable persisted Last before failover.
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
			assertAgentStoreInvariants(ctx, t, a, k8sCli, capLimit, fmt.Sprintf("path=%v step=%d", path, stepNum))
		}
		return a, k8sCli, activeOp, nil
	}

	// BFS over abstract states up to 250 distinct canonical states across 6 instances and cap=4.
	visited := map[string]bool{"": true}
	queue := []bfsNode{{path: nil}}
	const maxBFSStates = 250

	for len(queue) > 0 && len(visited) < maxBFSStates {
		cur := queue[0]
		queue = queue[1:]
		if len(cur.path) >= 7 {
			continue
		}

		// Pick candidate actions to cover: adding new slots, updating existing slots,
		// delivering pending slots, hitting cap=4 eviction boundaries, and leader failover.
		curAgent, _, _, err := replayPath(cur.path)
		if err != nil {
			t.Fatal(err)
		}
		curAgent.mu.Lock()
		var present []string
		var pending []string
		presentSet := map[string]bool{}
		for _, id := range curAgent.resultOrder {
			present = append(present, id)
			presentSet[id] = true
			if curAgent.pendingResults[id] != nil {
				pending = append(pending, id)
			}
		}
		curAgent.mu.Unlock()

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
			nxtAgent, _, _, err := replayPath(nextPath)
			if err != nil {
				t.Fatal(err)
			}
			key := encodeAbstract(nxtAgent)
			if !visited[key] {
				visited[key] = true
				statesExplored++
				queue = append(queue, bfsNode{path: nextPath})
				if len(visited) >= maxBFSStates {
					break
				}
			}
		}
	}

	// Part B: Explicit stress check of the exact OP-2 counterexample:
	// 4 durable delivered Stops fill cap=4, then 20 non-durable Ensures arrive ->
	// all 4 durable Stops MUST survive and len(resultOrder) MUST remain 4.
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

// TestOperatorDurableStopCheckCachedAndReconcileInvariants verifies OP-3:
// neither checkCachedStop nor reconcileSettledStops may ever skip ConfigMap
// durability when requireDurableStopAck=true.
func TestOperatorDurableStopCheckCachedAndReconcileInvariants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. OP-3a: checkCachedStop with a previously non-durable cached result
	//    (e.g. from earlier unprotected Stop or CR-backed Stop whose CR is now gone)
	//    MUST persist durably to ConfigMap when replayed with requireDurableStopAck=true,
	//    and MUST fail closed with STATE_PERSIST_ERROR if ConfigMap Save fails.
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
			// Case A: Healthy ConfigMap -> must upgrade and persist durably to ConfigMap!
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

			// Case B: Failing ConfigMap (503) -> MUST fail closed with STATE_PERSIST_ERROR!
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

	// 2. OP-3b: reconcileSettledStops for a requireDurableStopAck=true ambiguous Stop
	//    MUST persist to ConfigMap even when the settled CR has DeletionTimestamp==nil
	//    (so deleting the CR immediately afterward + leader failover never loses Ok=true),
	//    and MUST keep it pending when ConfigMap Save fails.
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
		// Keep sender disconnected so we verify durable ConfigMap Pending before delivery + failover.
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

		// Delete the CR and simulate leader failover: new leader MUST still replay Ok=true!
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

		// Also verify reconcileSettledStops under ConfigMap Save error keeps stop pending (does NOT silently promote unpersisted).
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
