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
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const propOperatorCap = 4

type propReplaySender struct {
	mu        sync.Mutex
	failAfter int // < 0 means never fail
	sent      []*tunnelv1.OperationResult
}

func (s *propReplaySender) Send(_ context.Context, msg *tunnelv1.AgentMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failAfter >= 0 && len(s.sent) >= s.failAfter {
		return errors.New("simulated tunnel disconnect")
	}
	if r := msg.GetResult(); r != nil {
		s.sent = append(s.sent, cloneOperationResult(r))
	}
	return nil
}

type propLeader struct {
	id       int
	ctx      context.Context
	cancel   context.CancelFunc
	canceled bool
	loaded   bool
	store    *ConfigMapResultStore
	agent    *Agent
	epoch    int64
	fenceID  string
	cmUID    types.UID
}

type operatorResultStoreMachine struct {
	t         *testing.T
	k8sCli    *uidAssigningClient
	leaders   []*propLeader
	activeIdx int // -1 when no leader holds current ConfigMap fence
	cmExists  bool
	cmEpoch   int64
	cmFenceID string
	cmUID     types.UID

	instances   []string
	baseClockMS int64
	clockSkewMS int64
	nextSeq     uint64
	nextFence   uint64
	evictSeq    int
	activeRunOp map[string]string // instanceID -> active Ensure opBase on active leader
}

func newOperatorResultStoreMachine(t *testing.T, g *proptest.Gen) *operatorResultStoreMachine {
	numLeaders := g.Int(2, 3)
	m := &operatorResultStoreMachine{
		t:           t,
		k8sCli:      newUIDAssigningClient(t),
		leaders:     make([]*propLeader, numLeaders),
		activeIdx:   -1,
		instances:   []string{"ins_0", "ins_1", "ins_2", "ins_3", "ins_4", "ins_5"},
		baseClockMS: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).UnixMilli(),
		nextFence:   10,
		activeRunOp: map[string]string{},
	}
	for i := range numLeaders {
		lctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		st := NewConfigMapResultStore(m.k8sCli, m.k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(lctx)
		ag := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ag.maxTracked = propOperatorCap
		ag.leaderCtx = lctx
		m.leaders[i] = &propLeader{
			id:     i,
			ctx:    lctx,
			cancel: cancel,
			store:  st,
			agent:  ag,
		}
	}
	return m
}

func (m *operatorResultStoreMachine) makeSkewedOpBase(g *proptest.Gen, overrideSkewMS *int64) string {
	m.nextSeq++
	skew := m.clockSkewMS
	if overrideSkewMS != nil {
		skew = *overrideSkewMS
	}
	tsMS := m.baseClockMS + skew + int64(m.nextSeq) //nolint:gosec // small monotonic test counter
	if tsMS < 1000 {
		tsMS = 1000
	}
	var u ulid.ULID
	_ = u.SetTime(uint64(tsMS)) //nolint:gosec // tsMS >= 1000
	for i := 6; i < len(u); i++ {
		u[i] = g.Byte()
	}
	return "op_" + strings.ToLower(u.String())
}

func (m *operatorResultStoreMachine) isFenced(l *propLeader) bool {
	if !l.loaded || !m.cmExists {
		return true
	}
	return l.epoch != m.cmEpoch || l.fenceID != m.cmFenceID || l.cmUID != m.cmUID
}

func (m *operatorResultStoreMachine) leaderLoad(t *testing.T, idx int) {
	t.Helper()
	l := m.leaders[idx]
	// Re-elect leader with a fresh leader context & fresh Agent instance.
	if l.cancel != nil {
		l.cancel()
	}
	lctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st := NewConfigMapResultStore(m.k8sCli, m.k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(lctx)
	ag := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ag.maxTracked = propOperatorCap
	ag.leaderCtx = lctx

	if err := ag.SetResultStore(lctx, st); err != nil {
		t.Fatalf("leader %d SetResultStore failed: %v", idx, err)
	}
	p, uid, exists, err := readConfigMapPayload(context.Background(), m.k8sCli)
	if err != nil || !exists {
		t.Fatalf("read ConfigMap after leader %d load: exists=%v err=%v", idx, exists, err)
	}
	if m.cmExists && uid == m.cmUID && p.Epoch <= m.cmEpoch {
		t.Fatalf("leader %d load did not advance epoch: old=%d new=%d", idx, m.cmEpoch, p.Epoch)
	}
	l.ctx = lctx
	l.cancel = cancel
	l.canceled = false
	l.loaded = true
	l.store = st
	l.agent = ag
	l.epoch = p.Epoch
	l.fenceID = p.FenceID
	l.cmUID = uid

	m.activeIdx = idx
	m.cmExists = true
	m.cmEpoch = p.Epoch
	m.cmFenceID = p.FenceID
	m.cmUID = uid
	m.activeRunOp = map[string]string{}
}

func (m *operatorResultStoreMachine) Step(g *proptest.Gen) proptest.Action {
	// Ensure at least one leader loads first so state space is rich.
	if m.activeIdx < 0 && g.Int(0, 3) != 0 {
		idx := g.Int(0, len(m.leaders)-1)
		return proptest.Action{
			Name: fmt.Sprintf("LeaderLoad(L%d)", idx),
			Run:  func(t *testing.T) { m.leaderLoad(t, idx) },
		}
	}

	switch g.Int(0, 8) {
	case 0:
		idx := g.Int(0, len(m.leaders)-1)
		return proptest.Action{
			Name: fmt.Sprintf("LeaderLoad(L%d)", idx),
			Run:  func(t *testing.T) { m.leaderLoad(t, idx) },
		}

	case 1:
		// ReportEnsure on active (or random loaded) leader.
		idx := m.activeIdx
		if idx < 0 {
			idx = g.Int(0, len(m.leaders)-1)
		}
		inst := proptest.OneOf(g, m.instances...)
		ok := g.Bool()
		useFence := g.Bool()
		var fence uint64
		if useFence {
			m.nextFence++
			fence = m.nextFence
		}
		opBase := m.makeSkewedOpBase(g, nil)
		opID := opBase + ".1"
		return proptest.Action{
			Name: fmt.Sprintf("ReportEnsure(L%d,%s,fence=%d,ok=%v)", idx, inst, fence, ok),
			Run: func(t *testing.T) {
				l := m.leaders[idx]
				res := &tunnelv1.OperationResult{OperationId: opID, Ok: ok}
				if !ok {
					res.ErrorCode = "PROVIDER_ERROR"
					res.Message = "ensure err " + g.UTF8(0, 20)
				}
				rec, _, err := l.agent.recordResultForReplayWithRun(l.ctx, inst, "", fence, res, false, false, false, false)
				if err != nil {
					t.Fatalf("non-durable ReportEnsure unexpected err: %v", err)
				}
				if idx == m.activeIdx && rec {
					m.activeRunOp[inst] = opBase
				}
			},
		}

	case 2:
		// ReportStop (targeted or untargeted, durable or non-durable, on active OR fenced leader!).
		idx := g.Int(0, len(m.leaders)-1)
		if m.activeIdx >= 0 && g.Bool() {
			idx = m.activeIdx
		}
		inst := proptest.OneOf(g, m.instances...)
		ok := g.Bool()
		durable := g.Bool()
		expectedRun := ""
		if idx == m.activeIdx && m.activeRunOp[inst] != "" && g.Bool() {
			expectedRun = m.activeRunOp[inst]
		}
		var fence uint64
		if g.Bool() {
			m.nextFence++
			fence = m.nextFence
		}
		// Deliberately test negative clock skew (-1h) when targeting an active Ensure!
		var overrideSkew *int64
		if expectedRun != "" && g.Bool() {
			neg := -int64(time.Hour / time.Millisecond)
			overrideSkew = &neg
		}
		opBase := m.makeSkewedOpBase(g, overrideSkew)
		opID := opBase + ".1"
		return proptest.Action{
			Name: fmt.Sprintf("ReportStop(L%d,%s,run=%v,fence=%d,ok=%v,dur=%v)", idx, inst, expectedRun != "", fence, ok, durable),
			Run: func(t *testing.T) {
				l := m.leaders[idx]
				res := &tunnelv1.OperationResult{OperationId: opID, Ok: ok}
				if !ok {
					res.ErrorCode = "STOP_FAILED"
					res.Message = g.UTF8(0, 40)
				}

				// Snapshot ConfigMap before call to prove fenced leader never overwrites.
				beforePayload, beforeUID, beforeExists, err := readConfigMapPayload(context.Background(), m.k8sCli)
				if err != nil {
					t.Fatalf("read CM before ReportStop: %v", err)
				}

				// Check if active leader has an undelivered Ensure matching expectedRun before call.
				var hadMatchingUndeliveredEnsure bool
				var ensureFence uint64
				if idx == m.activeIdx && expectedRun != "" {
					l.agent.mu.Lock()
					if pr := l.agent.pendingResults[inst]; pr != nil && pr.res != nil &&
						opBaseFromAttempt(pr.res.GetOperationId()) == expectedRun {
						hadMatchingUndeliveredEnsure = true
						ensureFence = pr.fenceSeq
					}
					l.agent.mu.Unlock()
				}

				rec, _, rerr := l.agent.recordResultForReplayWithRun(l.ctx, inst, expectedRun, fence, res, durable, false, false, durable)

				if durable && l.loaded {
					switch {
					case l.canceled:
						if !errors.Is(rerr, context.Canceled) && rerr != nil {
							// Can return nil if !canPend before Save, otherwise context.Canceled.
							t.Fatalf("canceled leader durable Stop err=%v, want context.Canceled", rerr)
						}
					case m.isFenced(l):
						// Fenced leader must NEVER succeed in persisting!
						if rerr != nil && !errors.Is(rerr, ErrResultStoreFenced) && !errors.Is(rerr, ErrResultStoreQuotaExceeded) {
							t.Fatalf("fenced leader %d durable Stop err=%v, want ErrResultStoreFenced", idx, rerr)
						}
						if rec {
							t.Fatalf("fenced leader %d durable Stop must not record as persisted", idx)
						}
						afterPayload, afterUID, afterExists, rerr2 := readConfigMapPayload(context.Background(), m.k8sCli)
						if rerr2 != nil {
							t.Fatal(rerr2)
						}
						if afterExists != beforeExists || afterUID != beforeUID ||
							afterPayload.Epoch != beforePayload.Epoch || afterPayload.FenceID != beforePayload.FenceID {
							t.Fatalf("fenced leader %d mutated ConfigMap!", idx)
						}
					default:
						if errors.Is(rerr, ErrResultStoreQuotaExceeded) {
							// Allowed only when capLimit slots are full of other undelivered durable pending entries.
							l.agent.mu.Lock()
							durPend := 0
							for id, pr := range l.agent.pendingResults {
								if id != inst && pr != nil && pr.durableRequired && !pr.ambiguousStopErr {
									durPend++
								}
							}
							l.agent.mu.Unlock()
							if durPend < propOperatorCap {
								t.Fatalf("unexpected QuotaExceeded with durPend=%d < %d", durPend, propOperatorCap)
							}
						} else if rerr != nil {
							t.Fatalf("active leader %d durable Stop unexpected err: %v", idx, rerr)
						}
					}
				} else if rerr != nil {
					t.Fatalf("non-durable ReportStop unexpected err: %v", rerr)
				}

				// Clock-skew independence invariant: targeted Stop for active expectedRunOpID
				// MUST replace undelivered Ensure regardless of ULID timestamp ordering
				// (unless blocked by strictly higher fenceSeq or durable cap quota).
				if idx == m.activeIdx && hadMatchingUndeliveredEnsure && !errors.Is(rerr, ErrResultStoreQuotaExceeded) &&
					(fence == 0 || ensureFence == 0 || fence >= ensureFence) && !m.isFenced(l) {
					if !rec {
						t.Fatalf("targeted Stop %s (fence=%d, expectedRun=%s) failed to replace undelivered Ensure (fence=%d) under clock skew!",
							opID, fence, expectedRun, ensureFence)
					}
					l.agent.mu.Lock()
					gotPend := l.agent.pendingResults[inst]
					l.agent.mu.Unlock()
					if gotPend == nil || gotPend.res.GetOperationId() != opID {
						t.Fatalf("targeted Stop %s did not become pendingResults[%s]: got %+v", opID, inst, gotPend)
					}
				}
				if idx == m.activeIdx && rec {
					delete(m.activeRunOp, inst)
				}
			},
		}

	case 3:
		// Explicit Save attempt from either a fenced leader or the active leader.
		idx := g.Int(0, len(m.leaders)-1)
		return proptest.Action{
			Name: fmt.Sprintf("Save(L%d)", idx),
			Run: func(t *testing.T) {
				l := m.leaders[idx]
				beforePayload, beforeUID, beforeExists, err := readConfigMapPayload(context.Background(), m.k8sCli)
				if err != nil {
					t.Fatal(err)
				}
				if m.isFenced(l) {
					fencedSnap := ResultSnapshot{
						Pending: map[string]StoredOperatorResult{
							"ins_fenced": {OperationID: fmt.Sprintf("op_fenced_L%d", idx), Ok: true, Durable: true},
						},
					}
					serr := l.store.Save(context.Background(), fencedSnap)
					switch {
					case l.canceled:
						if !errors.Is(serr, context.Canceled) {
							t.Fatalf("canceled leader %d Save = %v, want context.Canceled", idx, serr)
						}
					case !l.loaded:
						if serr == nil {
							t.Fatalf("unloaded leader %d Save succeeded unexpectedly", idx)
						}
					default:
						if !errors.Is(serr, ErrResultStoreFenced) {
							t.Fatalf("fenced leader %d Save = %v, want ErrResultStoreFenced", idx, serr)
						}
					}
					afterPayload, afterUID, afterExists, rerr := readConfigMapPayload(context.Background(), m.k8sCli)
					if rerr != nil {
						t.Fatal(rerr)
					}
					if afterExists != beforeExists || afterUID != beforeUID ||
						afterPayload.Epoch != beforePayload.Epoch || afterPayload.FenceID != beforePayload.FenceID ||
						len(afterPayload.Results) != len(beforePayload.Results) {
						t.Fatalf("fenced leader %d Save overwrote ConfigMap!", idx)
					}
					if _, leaked := afterPayload.Results["ins_fenced"]; leaked {
						t.Fatalf("fenced leader %d leaked ins_fenced into ConfigMap", idx)
					}
					return
				}
				// Active leader: best-effort persist of current bounded snapshot.
				l.agent.persistPendingBestEffort(l.ctx)
			},
		}

	case 4:
		// Delete ConfigMap (and optionally recreate via another leader's Load).
		recreate := g.Bool()
		nextLeader := g.Int(0, len(m.leaders)-1)
		return proptest.Action{
			Name: fmt.Sprintf("DeleteAndRecreateConfigMap(recreate=%v,L%d)", recreate, nextLeader),
			Run: func(t *testing.T) {
				if err := m.k8sCli.Delete(context.Background(), &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Namespace: "opengent-system", Name: DefaultResultStoreConfigMap},
				}); err != nil && !apierrors.IsNotFound(err) {
					t.Fatalf("delete ConfigMap: %v", err)
				}
				m.cmExists = false
				m.cmEpoch = 0
				m.cmFenceID = ""
				m.cmUID = ""
				m.activeIdx = -1
				m.activeRunOp = map[string]string{}
				if recreate {
					m.leaderLoad(t, nextLeader)
				}
			},
		}

	case 5:
		// SimulateClockSkew within ±1h.
		deltaMS := g.Int64(-int64(time.Hour/time.Millisecond), int64(time.Hour/time.Millisecond))
		return proptest.Action{
			Name: fmt.Sprintf("SimulateClockSkew(%dms)", deltaMS),
			Run: func(*testing.T) {
				m.clockSkewMS = deltaMS
			},
		}

	case 6:
		// EvictLastResults: burst non-durable Ensures to exercise cap eviction tiers.
		burst := g.Int(propOperatorCap, propOperatorCap+4)
		return proptest.Action{
			Name: fmt.Sprintf("EvictLastResults(burst=%d)", burst),
			Run: func(t *testing.T) {
				if m.activeIdx < 0 {
					return
				}
				l := m.leaders[m.activeIdx]
				// Capture all durable entries before burst: non-durable Ensures must NEVER evict them!
				durableBefore := map[string]string{}
				l.agent.mu.Lock()
				for id, pr := range l.agent.pendingResults {
					if pr != nil && pr.durableRequired && pr.res != nil {
						durableBefore[id] = pr.res.GetOperationId()
					}
				}
				for id, lr := range l.agent.lastResults {
					if lr != nil && lr.durableRequired && lr.res != nil {
						if _, ok := durableBefore[id]; !ok {
							durableBefore[id] = lr.res.GetOperationId()
						}
					}
				}
				l.agent.mu.Unlock()

				for range burst {
					m.evictSeq++
					m.nextFence++
					instID := fmt.Sprintf("ins_ev_%d", m.evictSeq)
					opID := m.makeSkewedOpBase(g, nil) + ".1"
					if _, _, err := l.agent.recordResultForReplayWithRun(
						l.ctx, instID, "", m.nextFence,
						&tunnelv1.OperationResult{OperationId: opID, Ok: true},
						false, false, false, false,
					); err != nil {
						t.Fatalf("eviction burst Ensure %s err: %v", instID, err)
					}
				}

				l.agent.mu.Lock()
				for id, wantOp := range durableBefore {
					pr := l.agent.pendingResults[id]
					lr := l.agent.lastResults[id]
					still := (pr != nil && pr.durableRequired && pr.res.GetOperationId() == wantOp) ||
						(lr != nil && lr.durableRequired && lr.res.GetOperationId() == wantOp)
					if !still {
						l.agent.mu.Unlock()
						t.Fatalf("EvictLastResults non-durable burst evicted durable entry %s=%s!", id, wantOp)
					}
				}
				l.agent.mu.Unlock()
			},
		}

	case 7:
		// ReconnectReplay on active leader (either full success or partial disconnect).
		includeLast := g.Bool()
		failAfter := -1
		if g.Int(0, 3) == 0 {
			failAfter = g.Int(0, 2)
		}
		return proptest.Action{
			Name: fmt.Sprintf("ReconnectReplay(includeLast=%v,failAfter=%d)", includeLast, failAfter),
			Run: func(t *testing.T) {
				if m.activeIdx < 0 {
					return
				}
				l := m.leaders[m.activeIdx]
				snd := &propReplaySender{failAfter: failAfter}
				l.agent.SetSender(snd)
				l.agent.ReplayResults(l.ctx, includeLast)

				if failAfter < 0 {
					// Full replay succeeded: pendingResults must be empty (for non-ambiguous items)
					// and ConfigMap.Pending must be empty!
					l.agent.mu.Lock()
					remPending := 0
					anyStoreHasPending := false
					for _, pr := range l.agent.pendingResults {
						if pr != nil && !pr.ambiguousStopErr {
							remPending++
						}
						if pr != nil && pr.storeHasPending {
							anyStoreHasPending = true
						}
					}
					l.agent.mu.Unlock()
					if remPending != 0 {
						t.Fatalf("after successful ReconnectReplay, %d non-ambiguous pending entries remain", remPending)
					}
					if anyStoreHasPending {
						t.Fatal("after successful ReconnectReplay, storeHasPending is still true")
					}
					p, _, exists, err := readConfigMapPayload(context.Background(), m.k8sCli)
					if err != nil {
						t.Fatal(err)
					}
					if exists && len(p.Results) != 0 {
						t.Fatalf("storeHasPending==false after full ReplayResults, yet ConfigMap.Pending=%+v is non-empty", p.Results)
					}
				}
			},
		}

	default:
		// Cancel a non-active (or random) leader's context to test lease loss handling.
		idx := g.Int(0, len(m.leaders)-1)
		return proptest.Action{
			Name: fmt.Sprintf("CancelLeaderCtx(L%d)", idx),
			Run: func(*testing.T) {
				l := m.leaders[idx]
				if !l.canceled {
					l.cancel()
					l.canceled = true
					if idx == m.activeIdx {
						m.activeIdx = -1
					}
				}
			},
		}
	}
}

func (m *operatorResultStoreMachine) Check(t *testing.T) {
	t.Helper()
	ctx := context.Background()

	// 1. ConfigMap fencing ground truth.
	payload, uid, exists, err := readConfigMapPayload(ctx, m.k8sCli)
	if err != nil {
		t.Fatalf("readConfigMapPayload: %v", err)
	}
	if exists != m.cmExists {
		t.Fatalf("ConfigMap existence drift: got=%v want=%v", exists, m.cmExists)
	}
	if exists {
		if payload.Epoch != m.cmEpoch || payload.FenceID != m.cmFenceID || uid != m.cmUID {
			t.Fatalf("ConfigMap fence drift: got=(%d,%s,%s) want=(%d,%s,%s)",
				payload.Epoch, payload.FenceID, uid, m.cmEpoch, m.cmFenceID, m.cmUID)
		}
		if _, leaked := payload.Results["ins_fenced"]; leaked {
			t.Fatal("fenced leader write leaked into ConfigMap.Results")
		}
	}

	// 2. Active leader store/memory coherence invariants.
	if m.activeIdx >= 0 {
		l := m.leaders[m.activeIdx]
		assertAgentStoreInvariants(ctx, t, l.agent, m.k8sCli, propOperatorCap, fmt.Sprintf("L%d", l.id))

		// Explicit storeHasPending == false => persisted Pending is empty check.
		l.agent.mu.Lock()
		anyStorePendingFlag := len(l.agent.storePendingIDs) > 0
		for _, pr := range l.agent.pendingResults {
			if pr != nil && pr.storeHasPending {
				anyStorePendingFlag = true
				break
			}
		}
		l.agent.mu.Unlock()
		if !anyStorePendingFlag && exists && len(payload.Results) > 0 {
			t.Fatalf("storeHasPending==false on active leader L%d, yet persisted ConfigMap.Pending is non-empty: %+v",
				l.id, payload.Results)
		}
	}
}

func TestOperatorResultStoreStateMachineProp(t *testing.T) {
	t.Parallel()

	proptest.RunStateMachine(t, 60, 30, func(g *proptest.Gen) proptest.Machine {
		return newOperatorResultStoreMachine(t, g)
	})
}

func TestOperatorClockSkewTargetedStopProp(t *testing.T) {
	t.Parallel()

	proptest.Check(t, 120, func(t *testing.T, g *proptest.Gen) {
		ctx := context.Background()
		k8sCli := newUIDAssigningClient(t)
		cmStore := NewConfigMapResultStore(k8sCli, k8sCli, "opengent-system", DefaultResultStoreConfigMap).WithLeaderContext(ctx)
		a := New(newFake(), func(context.Context) *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{} }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		a.maxTracked = 8
		if err := a.SetResultStore(ctx, cmStore); err != nil {
			t.Fatal(err)
		}

		// Generate Ensure with arbitrary timestamp T_ensure and Stop with timestamp
		// skewed up to ±2 hours (specifically often much OLDER than Ensure!).
		baseMS := uint64(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).UnixMilli())
		skewMS := g.Int64(-int64(2*time.Hour/time.Millisecond), int64(2*time.Hour/time.Millisecond))
		makeULID := func(ms uint64) string {
			var u ulid.ULID
			_ = u.SetTime(ms)
			for i := 6; i < len(u); i++ {
				u[i] = g.Byte()
			}
			return "op_" + strings.ToLower(u.String())
		}
		ensureBase := makeULID(baseMS)
		stopBase := makeULID(uint64(int64(baseMS) + skewMS)) //nolint:gosec // baseMS >> 2h

		var ensureFence, stopFence uint64
		switch g.Int(0, 2) {
		case 0:
			// N-1 compatibility mode: both without fenceSeq.
			ensureFence, stopFence = 0, 0
		case 1:
			// Equal or higher fenceSeq.
			ensureFence = uint64(g.Int(1, 100))           //nolint:gosec // positive
			stopFence = ensureFence + uint64(g.Int(0, 5)) //nolint:gosec // non-negative
		default:
			// Mixed: Ensure had fence, Stop is N-1 without fence (or vice versa).
			if g.Bool() {
				ensureFence, stopFence = uint64(g.Int(1, 50)), 0 //nolint:gosec // positive
			} else {
				ensureFence, stopFence = 0, uint64(g.Int(1, 50)) //nolint:gosec // positive
			}
		}

		ensureRes := &tunnelv1.OperationResult{OperationId: ensureBase + ".1", Ok: true}
		recE, _, err := a.recordResultForReplayWithRun(ctx, "ins_skew", "", ensureFence, ensureRes, false, false, false, false)
		if err != nil || !recE {
			t.Fatalf("seed Ensure failed: rec=%v err=%v", recE, err)
		}

		durable := g.Bool()
		stopRes := &tunnelv1.OperationResult{OperationId: stopBase + ".1", Ok: true}
		recS, _, err := a.recordResultForReplayWithRun(ctx, "ins_skew", ensureBase, stopFence, stopRes, durable, false, false, durable)
		if err != nil || !recS {
			t.Fatalf("targeted Stop (skew=%dms, ensureFence=%d, stopFence=%d, durable=%v) failed to replace undelivered Ensure: rec=%v err=%v",
				skewMS, ensureFence, stopFence, durable, recS, err)
		}

		a.mu.Lock()
		got := a.pendingResults["ins_skew"]
		a.mu.Unlock()
		if got == nil || got.res.GetOperationId() != stopBase+".1" {
			t.Fatalf("pendingResults[ins_skew] = %+v, want %s.1", got, stopBase)
		}
	})
}

func TestTruncateUTF8Prop(t *testing.T) {
	t.Parallel()

	proptest.Check(t, 500, func(t *testing.T, g *proptest.Gen) {
		s := g.UTF8(0, 120)
		// Mix 1/2/3/4-byte runes intentionally around truncation boundaries.
		if g.Bool() {
			s += "aé中🚀🔒境" + g.UTF8(0, 40)
		}
		n := g.Int(-4, len(s)+12)
		got := truncateUTF8(s, n)

		if !utf8.ValidString(got) {
			t.Fatalf("truncateUTF8(%q, %d) produced invalid UTF-8: %q", s, n, got)
		}
		if n <= 0 {
			if got != s {
				t.Fatalf("truncateUTF8(%q, %d) = %q, want original string when maxBytes <= 0", s, n, got)
			}
		} else {
			if len(got) > n {
				t.Fatalf("truncateUTF8(%q, %d) len=%d > %d", s, n, len(got), n)
			}
			if !strings.HasPrefix(s, got) {
				t.Fatalf("truncateUTF8(%q, %d) = %q is not a prefix of input", s, n, got)
			}
			if len(got) < len(s) {
				// Maximality: adding the very next rune from s must exceed n bytes.
				_, nextRuneLen := utf8.DecodeRuneInString(s[len(got):])
				if len(got)+nextRuneLen <= n {
					t.Fatalf("truncateUTF8(%q, %d) = %q (len=%d) stopped early; next rune is %d bytes",
						s, n, got, len(got), nextRuneLen)
				}
			}
		}

		// Also verify toStoredOperatorResult always caps Message cleanly at maxStoredMessageBytes.
		longMsg := strings.Repeat(s+"🚀中", 10)
		stored := toStoredOperatorResult(&tunnelv1.OperationResult{
			OperationId: "op_msg.1",
			Ok:          false,
			ErrorCode:   "ERR",
			Message:     longMsg,
		}, 1, true)
		if !utf8.ValidString(stored.Message) || len(stored.Message) > maxStoredMessageBytes {
			t.Fatalf("toStoredOperatorResult produced invalid/oversized message: valid=%v len=%d",
				utf8.ValidString(stored.Message), len(stored.Message))
		}
	})
}
