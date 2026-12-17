package domain

import (
	"errors"
	"slices"
	"testing"
)

// TestLifecycleStateGraphInvariants performs an exhaustive graph verification
// (forward BFS, reverse BFS, absorbing-state uniqueness, transitional exit
// liveness, and full CheckAction/CanTransition/CountsAsRunning consistency)
// over all 19 InstanceState values.
func TestLifecycleStateGraphInvariants(t *testing.T) {
	t.Parallel()

	const expectedStateCount = 19
	if len(AllInstanceStates) != expectedStateCount {
		t.Fatalf("AllInstanceStates count = %d, want %d (update formal invariants if states changed)", len(AllInstanceStates), expectedStateCount)
	}

	stateSet := make(map[InstanceState]struct{}, len(AllInstanceStates))
	for _, s := range AllInstanceStates {
		if _, dup := stateSet[s]; dup {
			t.Fatalf("duplicate state %q in AllInstanceStates", s)
		}
		stateSet[s] = struct{}{}
	}

	// Build adjacency and reverse-adjacency lists directly from CanTransition.
	adj := make(map[InstanceState][]InstanceState, len(AllInstanceStates))
	rev := make(map[InstanceState][]InstanceState, len(AllInstanceStates))
	totalEdges := 0
	for _, from := range AllInstanceStates {
		if CanTransition(from, from) {
			t.Fatalf("self-loop forbidden in CanTransition(%s, %s)", from, from)
		}
		for _, to := range AllInstanceStates {
			if CanTransition(from, to) {
				adj[from] = append(adj[from], to)
				rev[to] = append(rev[to], from)
				totalEdges++
			}
		}
	}

	// Ensure internal transition table contains no unlisted states.
	for from, targets := range instanceTransitions {
		if _, ok := stateSet[from]; !ok {
			t.Fatalf("instanceTransitions contains unlisted source state %q", from)
		}
		for _, to := range targets {
			if _, ok := stateSet[to]; !ok {
				t.Fatalf("instanceTransitions[%q] contains unlisted target state %q", from, to)
			}
		}
	}

	// Invariant 1: Every one of the 19 states is reachable from StatePending (forward BFS).
	fwdDist := bfsDistances(StatePending, adj)
	for _, s := range AllInstanceStates {
		if _, ok := fwdDist[s]; !ok {
			t.Fatalf("state %q is NOT reachable from %q via CanTransition", s, StatePending)
		}
	}

	// Invariant 2: Every non-terminal state can reach StatePurged (reverse BFS — zero non-terminal traps/deadlocks).
	revDist := bfsDistances(StatePurged, rev)
	for _, s := range AllInstanceStates {
		if _, ok := revDist[s]; !ok {
			t.Fatalf("state %q CANNOT reach terminal state %q via CanTransition", s, StatePurged)
		}
	}

	// Invariant 3: StatePurged is the unique absorbing state (out-degree 0, every action rejected).
	for _, s := range AllInstanceStates {
		outDeg := len(adj[s])
		if s == StatePurged {
			if outDeg != 0 {
				t.Fatalf("absorbing state %q has out-degree %d (%v), want 0", s, outDeg, adj[s])
			}
			for _, to := range AllInstanceStates {
				if CanTransitionOnCancel(StatePurged, to) {
					t.Fatalf("absorbing state %q must not have cancel transition to %q", StatePurged, to)
				}
			}
		} else if outDeg == 0 {
			t.Fatalf("non-terminal state %q has out-degree 0 (unexpected absorbing trap)", s)
		}
	}
	for _, action := range AllInstanceActions {
		for _, admin := range []bool{false, true} {
			err := CheckAction(StatePurged, action, admin)
			if !errors.Is(err, ErrInvalidState) {
				t.Fatalf("CheckAction(StatePurged, %q, admin=%v) = %v, want ErrInvalidState", action, admin, err)
			}
		}
	}

	// Invariant 4: Every transitional state can exit to a non-transitional state (no transitional-only trap).
	for _, s := range AllInstanceStates {
		if !s.IsTransitional() {
			continue
		}
		if !canReachNonTransitional(s, adj) {
			t.Fatalf("transitional state %q has no path to any non-transitional state", s)
		}
	}

	// Invariant 5: Exhaustive CanTransition / CanTransitionOnCancel / CheckAction / CountsAsRunning consistency.
	expectedActionTargets := map[InstanceAction]func(InstanceState) []InstanceState{
		ActionStart:     func(InstanceState) []InstanceState { return []InstanceState{StateStarting} },
		ActionHibernate: func(InstanceState) []InstanceState { return []InstanceState{StateHibernating} },
		ActionWake:      func(InstanceState) []InstanceState { return []InstanceState{StateWaking} },
		ActionRestart:   func(InstanceState) []InstanceState { return []InstanceState{StateRestarting} },
		ActionRetry:     func(InstanceState) []InstanceState { return []InstanceState{StatePending} },
		ActionSnapshot:  func(InstanceState) []InstanceState { return []InstanceState{StateSnapshotting} },
		ActionRebuild:   func(InstanceState) []InstanceState { return []InstanceState{StateRebuilding} },
		ActionUndelete:  func(InstanceState) []InstanceState { return []InstanceState{StateStopped} },
		ActionRestore:   func(InstanceState) []InstanceState { return []InstanceState{StateProvisioning} },
		ActionArchive:   func(InstanceState) []InstanceState { return []InstanceState{StateReclaiming} },
		ActionStop: func(from InstanceState) []InstanceState {
			if from == StateHibernated {
				return []InstanceState{StateStopped}
			}
			return []InstanceState{StateStopping}
		},
		ActionDelete: func(from InstanceState) []InstanceState {
			if from == StateArchived {
				return []InstanceState{StatePurged}
			}
			return []InstanceState{StateDeletePending, StateDeleting}
		},
		ActionForceDelete: func(from InstanceState) []InstanceState {
			if from == StateArchived {
				return []InstanceState{StatePurged}
			}
			return []InstanceState{StateDeleting}
		},
	}

	checkedActionTuples := 0
	for _, s := range AllInstanceStates {
		// Counting invariants.
		if s.CountsAsRunning() && !s.CountsAsInstance() {
			t.Fatalf("state %q has CountsAsRunning=true but CountsAsInstance=false", s)
		}
		if (s == StatePurged || s == StateDeleting || s == StateArchived) && (s.CountsAsRunning() || s.CountsAsInstance()) {
			t.Fatalf("state %q must not count as running or instance", s)
		}

		for _, action := range AllInstanceActions {
			memberErr := CheckAction(s, action, false)
			adminErr := CheckAction(s, action, true)
			checkedActionTuples += 2

			// Privilege monotonicity: if a member is allowed, an admin must also be allowed.
			if memberErr == nil && adminErr != nil {
				t.Fatalf("privilege inversion on (%s, %s): member=nil, admin=%v", s, action, adminErr)
			}

			// Transitional states reject all non-pin/non-connect actions with ErrOperationInProgress.
			if s.IsTransitional() && action != ActionPin && action != ActionUnpin && action != ActionConnect {
				if !errors.Is(memberErr, ErrOperationInProgress) || !errors.Is(adminErr, ErrOperationInProgress) {
					t.Fatalf("transitional state %q action %q: member=%v admin=%v, want ErrOperationInProgress", s, action, memberErr, adminErr)
				}
			}

			// Connect semantics align with running/waking/stopped states.
			if action == ActionConnect {
				switch s {
				case StateRunning:
					if memberErr != nil || !s.CountsAsRunning() {
						t.Fatalf("ActionConnect on %q must succeed and count as running: err=%v", s, memberErr)
					}
				case StateHibernated, StateWaking:
					if !errors.Is(memberErr, ErrInstanceWaking) {
						t.Fatalf("ActionConnect on %q = %v, want ErrInstanceWaking", s, memberErr)
					}
				case StateStopped:
					if !errors.Is(memberErr, ErrInstanceStopped) {
						t.Fatalf("ActionConnect on %q = %v, want ErrInstanceStopped", s, memberErr)
					}
				default:
					if !errors.Is(memberErr, ErrInvalidState) {
						t.Fatalf("ActionConnect on %q = %v, want ErrInvalidState", s, memberErr)
					}
				}
			}

			// Transfer is strictly forbidden while counting as running (protects live sessions).
			if action == ActionTransfer && s.CountsAsRunning() && (memberErr == nil || adminErr == nil) {
				t.Fatalf("ActionTransfer must be rejected on running-counted state %q", s)
			}

			// Every permitted state-changing action must correspond to valid CanTransition edge(s).
			if targetFn, ok := expectedActionTargets[action]; ok && (memberErr == nil || adminErr == nil) {
				for _, target := range targetFn(s) {
					if !CanTransition(s, target) {
						t.Fatalf("CheckAction(%q, %q) allowed, but CanTransition(%q, %q) is false", s, action, s, target)
					}
				}
			}
		}
	}

	// Cancel transition invariants: every CanTransitionOnCancel edge exits a transitional state
	// to a stable, non-running, non-purged state.
	cancelEdges := 0
	for _, from := range AllInstanceStates {
		for _, to := range AllInstanceStates {
			if !CanTransitionOnCancel(from, to) {
				continue
			}
			cancelEdges++
			if !from.IsTransitional() {
				t.Fatalf("CanTransitionOnCancel(%q, %q) originates from non-transitional state", from, to)
			}
			if to.IsTransitional() || to.CountsAsRunning() || to == StatePurged {
				t.Fatalf("CanTransitionOnCancel(%q, %q) lands in invalid target state", from, to)
			}
		}
	}

	// Abort transition invariants: every CanTransitionOnAbort edge exits a transitional state
	// reachable from running back to running, and never opens a path out of StatePurged.
	for _, from := range AllInstanceStates {
		for _, to := range AllInstanceStates {
			if !CanTransitionOnAbort(from, to) {
				continue
			}
			if !from.IsTransitional() || !CanTransition(StateRunning, from) {
				t.Fatalf("CanTransitionOnAbort(%q, %q) originates from invalid state", from, to)
			}
			if to != StateRunning {
				t.Fatalf("CanTransitionOnAbort(%q, %q) must return to running", from, to)
			}
		}
	}

	// Verify RunningStates() and CountedStates() match predicate evaluations over AllInstanceStates.
	runningSet := RunningStates()
	countedSet := CountedStates()
	for _, s := range AllInstanceStates {
		if slices.Contains(runningSet, string(s)) != s.CountsAsRunning() {
			t.Fatalf("RunningStates() mismatch for %q", s)
		}
		if slices.Contains(countedSet, string(s)) != s.CountsAsInstance() {
			t.Fatalf("CountedStates() mismatch for %q", s)
		}
	}

	t.Logf("verified lifecycle state machine: states=%d forward_reachable=%d reverse_reachable_to_purged=%d transition_edges=%d cancel_edges=%d action_role_tuples=%d",
		len(AllInstanceStates), len(fwdDist), len(revDist), totalEdges, cancelEdges, checkedActionTuples)
}

func bfsDistances(start InstanceState, graph map[InstanceState][]InstanceState) map[InstanceState]int {
	dist := map[InstanceState]int{start: 0}
	queue := []InstanceState{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range graph[cur] {
			if _, seen := dist[nxt]; !seen {
				dist[nxt] = dist[cur] + 1
				queue = append(queue, nxt)
			}
		}
	}
	return dist
}

func canReachNonTransitional(start InstanceState, graph map[InstanceState][]InstanceState) bool {
	seen := map[InstanceState]bool{start: true}
	queue := []InstanceState{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range graph[cur] {
			if !nxt.IsTransitional() {
				return true
			}
			if !seen[nxt] {
				seen[nxt] = true
				queue = append(queue, nxt)
			}
		}
	}
	return false
}
