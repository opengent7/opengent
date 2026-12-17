package domain

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

var matrixStates = []InstanceState{
	StatePending, StateProvisioning, StateStarting, StateRunning, StateHibernating, StateHibernated, StateWaking,
	StateRestarting, StateStopping, StateStopped, StateReclaiming, StateArchived, StatePurged, StateFailed,
	StateUnavailable, StateSnapshotting, StateRebuilding, StateDeletePending, StateDeleting,
}

// 列顺序同 matrixStates：Pe Pv St Ru Hg Hd Wk Rs Sp So Rc Ar Pu Fa Un Sn Rb DP De
var expectedMatrix = map[InstanceAction]string{
	ActionStart:       "b  b  b  x  b  x  b  b  b  .  b  x  x  x  x  b  b  x  b",
	ActionStop:        "b  b  b  .  b  .  b  b  b  x  b  x  x  x  x  b  b  x  b",
	ActionHibernate:   "b  b  b  .  b  x  b  b  b  x  b  x  x  x  x  b  b  x  b",
	ActionWake:        "b  b  b  x  b  .  b  b  b  x  b  x  x  x  x  b  b  x  b",
	ActionRestart:     "b  b  b  .  b  x  b  b  b  x  b  x  x  x  x  b  b  x  b",
	ActionUpgrade:     "b  b  b  .  b  .  b  b  b  .  b  x  x  x  x  b  b  x  b",
	ActionKeepAwake:   "b  b  b  .  b  .  b  b  b  x  b  x  x  x  x  b  b  x  b",
	ActionConnect:     "x  x  x  .  x  W  W  x  x  S  x  x  x  x  x  x  x  x  x",
	ActionRetry:       "b  b  b  x  b  x  b  b  b  x  b  x  x  .  x  b  b  x  b",
	ActionSnapshot:    "b  b  b  .  b  .  b  b  b  .  b  x  x  .  x  b  b  x  b",
	ActionRebuild:     "b  b  b  .  b  .  b  b  b  .  b  x  x  .  A  b  b  x  b",
	ActionDelete:      "b  b  b  .  b  .  b  b  b  .  b  .  x  .  A  b  b  x  b",
	ActionForceDelete: "b  b  b  A  b  A  b  b  b  A  b  A  x  A  A  b  b  A  b",
	ActionUndelete:    "b  b  b  x  b  x  b  b  b  x  b  x  x  x  x  b  b  .  b",
	ActionRestore:     "b  b  b  x  b  x  b  b  b  x  b  .  x  x  x  b  b  x  b",
	ActionPin:         ".  .  .  .  .  .  .  .  .  .  .  .  x  .  .  .  .  .  .",
	ActionUnpin:       ".  .  .  .  .  .  .  .  .  .  .  .  x  .  .  .  .  .  .",
	ActionArchive:     "b  b  b  x  b  A  b  b  b  A  b  x  x  x  x  b  b  x  b",
	ActionTransfer:    "b  b  b  x  b  A  b  b  b  A  b  A  x  A  x  b  b  x  b",
}

func TestCheckActionMatrix(t *testing.T) {
	if len(matrixStates) != len(AllInstanceStates) {
		t.Fatalf("matrix must cover all %d states", len(AllInstanceStates))
	}
	for _, a := range AllInstanceActions {
		row, ok := expectedMatrix[a]
		if !ok {
			t.Fatalf("matrix is missing action %s", a)
		}
		cells := strings.Fields(row)
		if len(cells) != len(matrixStates) {
			t.Fatalf("%s: %d cells, want %d", a, len(cells), len(matrixStates))
		}
		for i, s := range matrixStates {
			for _, admin := range []bool{false, true} {
				want := expect(cells[i], admin)
				if got := CheckAction(s, a, admin); !errors.Is(got, want) || (want == nil) != (got == nil) {
					t.Errorf("%s in %s (admin=%v): got %v, want %v", a, s, admin, got, want)
				}
			}
		}
	}
}

func expect(cell string, admin bool) error {
	switch cell {
	case ".":
		return nil
	case "x":
		return ErrInvalidState
	case "b":
		return ErrOperationInProgress
	case "A":
		if admin {
			return nil
		}
		return ErrAdminOnly
	case "W":
		return ErrInstanceWaking
	case "S":
		return ErrInstanceStopped
	}
	panic("unknown cell " + cell)
}

func TestTransitionsFollowTheStateDiagram(t *testing.T) {
	edges := `provisioning>failed stopping>failed hibernating>failed waking>failed restarting>failed
pending>provisioning pending>failed provisioning>starting starting>running starting>failed
running>hibernating hibernating>hibernated hibernated>waking waking>running running>restarting restarting>running
running>stopping stopping>stopped hibernated>stopped stopped>starting hibernated>reclaiming stopped>reclaiming
reclaiming>archived reclaiming>purged reclaiming>hibernated reclaiming>stopped reclaiming>failed archived>provisioning archived>purged failed>pending
running>unavailable hibernated>unavailable stopped>unavailable unavailable>running unavailable>hibernated unavailable>stopped
running>snapshotting hibernated>snapshotting stopped>snapshotting failed>snapshotting
snapshotting>running snapshotting>hibernated snapshotting>stopped snapshotting>failed
running>rebuilding hibernated>rebuilding stopped>rebuilding failed>rebuilding unavailable>rebuilding
rebuilding>starting rebuilding>failed
running>delete_pending hibernated>delete_pending stopped>delete_pending failed>delete_pending unavailable>delete_pending
running>deleting hibernated>deleting stopped>deleting failed>deleting unavailable>deleting
delete_pending>stopped delete_pending>deleting deleting>purged`
	want := map[[2]InstanceState]bool{}
	for _, e := range strings.Fields(edges) {
		from, to, _ := strings.Cut(e, ">")
		want[[2]InstanceState{InstanceState(from), InstanceState(to)}] = true
	}
	for _, from := range AllInstanceStates {
		for _, to := range AllInstanceStates {
			if got := CanTransition(from, to); got != want[[2]InstanceState{from, to}] {
				t.Errorf("CanTransition(%s, %s) = %v", from, to, got)
			}
		}
	}
}

func TestCanTransitionOnCancel(t *testing.T) {
	want := map[[2]InstanceState]bool{
		{StatePending, StateFailed}:      true,
		{StateProvisioning, StateFailed}: true,
		{StateStarting, StateStopped}:    true,
		{StateWaking, StateHibernated}:   true,
		{StateWaking, StateStopped}:      true,
	}
	for _, from := range AllInstanceStates {
		for _, to := range AllInstanceStates {
			if got := CanTransitionOnCancel(from, to); got != want[[2]InstanceState{from, to}] {
				t.Errorf("CanTransitionOnCancel(%s, %s) = %v, want %v", from, to, got, want[[2]InstanceState{from, to}])
			}
		}
	}
}

func TestCanTransitionOnAbort(t *testing.T) {
	want := map[[2]InstanceState]bool{
		{StateHibernating, StateRunning}:  true,
		{StateRestarting, StateRunning}:   true,
		{StateSnapshotting, StateRunning}: true,
	}
	for _, from := range AllInstanceStates {
		for _, to := range AllInstanceStates {
			if got := CanTransitionOnAbort(from, to); got != want[[2]InstanceState{from, to}] {
				t.Errorf("CanTransitionOnAbort(%s, %s) = %v, want %v", from, to, got, want[[2]InstanceState{from, to}])
			}
		}
	}
}

func TestStateCounting(t *testing.T) {
	for _, s := range AllInstanceStates {
		if s.CountsAsRunning() && !s.CountsAsInstance() {
			t.Errorf("%s counts as running but not as an instance", s)
		}
	}
	for _, s := range []InstanceState{StateStopped, StateHibernated, StateFailed, StateDeletePending, StateArchived} {
		if s.CountsAsRunning() {
			t.Errorf("%s must not count as running", s)
		}
	}
	if StatePurged.CountsAsInstance() || StateDeleting.CountsAsInstance() {
		t.Error("purged and deleting instances must not count")
	}
}

func TestValidateInstanceClass(t *testing.T) {
	std := InstanceClass{CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30}
	docker := []string{"docker"}
	cases := []struct {
		name    string
		key     string
		c       InstanceClass
		level   string
		types   []string
		min     string
		wantErr error
	}{
		{"valid", "standard-2c4g", std, "standard", docker, "", nil},
		{"bad key", "Standard", std, "standard", docker, "", ErrInvalidClassKey},
		{"too little cpu", "x", InstanceClass{CPUMillis: 100, MemoryBytes: 4 << 30, DiskBytes: 20 << 30}, "standard", docker, "", ErrInvalidClassResources},
		{"too much memory", "x", InstanceClass{CPUMillis: 2000, MemoryBytes: 1 << 40, DiskBytes: 20 << 30}, "standard", docker, "", ErrInvalidClassResources},
		{"no target types", "x", std, "standard", nil, "", ErrInvalidTargetTypes},
		{"unknown target type", "x", std, "standard", []string{"lambda"}, "", ErrInvalidTargetTypes},
		{"kubernetes allows gvisor", "x", std, "gvisor", []string{"kubernetes"}, "", nil},
		{"gvisor on docker", "x", std, "gvisor", docker, "", nil},
		{"kata on docker", "x", std, "kata", docker, "", ErrSandboxNotSupported},
		{"gvisor on ssh", "x", std, "gvisor", []string{"ssh"}, "", ErrSandboxNotSupported},
		{"below tenant minimum", "x", std, "standard", docker, "gvisor", ErrSandboxBelowMinimum},
	}
	for _, tc := range cases {
		err := ValidateInstanceClass(tc.key, tc.c, tc.level, tc.types, tc.min)
		if (tc.wantErr == nil) != (err == nil) || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.wantErr)
		}
	}
	if StrongerSandbox("standard", "gvisor") != "gvisor" || StrongerSandbox("kata", "gvisor") != "kata" || StrongerSandbox("", "") != "standard" {
		t.Fatal("StrongerSandbox")
	}
}

func TestTargetTypeAllowed(t *testing.T) {
	tests := []struct {
		name    string
		allowed []string
		target  string
		want    bool
	}{
		{name: "allowed", allowed: []string{"docker", "ssh"}, target: "docker", want: true},
		{name: "different type", allowed: []string{"ssh"}, target: "docker"},
		{name: "empty list", target: "docker"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TargetTypeAllowed(tt.allowed, tt.target); got != tt.want {
				t.Fatalf("TargetTypeAllowed(%v, %q) = %v, want %v", tt.allowed, tt.target, got, tt.want)
			}
		})
	}
}

func TestDefaultInstanceClasses(t *testing.T) {
	defaults := 0
	allowed := DefaultAllowedTargetTypes()
	for _, want := range []string{"docker", "kubernetes", "ssh", "sandbox"} {
		if !TargetTypeAllowed(allowed, want) {
			t.Fatalf("DefaultAllowedTargetTypes() = %v, missing %q", allowed, want)
		}
	}
	for _, c := range DefaultInstanceClasses() {
		if err := ValidateInstanceClass(c.Key, c.InstanceClass, "standard", allowed, ""); err != nil {
			t.Errorf("%s: %v", c.Key, err)
		}
		if c.Default {
			defaults++
			if c.Key != DefaultInstanceClass || c.CPUMillis != 2000 || c.MemoryBytes != 4<<30 || c.DiskBytes != 20<<30 {
				t.Errorf("default class: %+v", c)
			}
		}
	}
	if defaults != 1 {
		t.Fatalf("exactly one default class, got %d", defaults)
	}
}

func TestPickNode(t *testing.T) {
	gi := int64(1 << 30)
	nodes := []NodeCandidate{
		{NodeID: "a", Ready: true, CapacityCPU: 4000, CapacityMemory: 8 * gi, AllocatedCPU: 3000, AllocatedMemory: 2 * gi},
		{NodeID: "b", Ready: true, CapacityCPU: 8000, CapacityMemory: 16 * gi, AllocatedMemory: 10 * gi},
		{NodeID: "c", Ready: true, CapacityCPU: 8000, CapacityMemory: 16 * gi, AllocatedMemory: 4 * gi, Cordoned: true},
		{NodeID: "d", Ready: false, CapacityCPU: 8000, CapacityMemory: 32 * gi},
		{NodeID: "e", Ready: true, CapacityCPU: 8000, CapacityMemory: 16 * gi, AllocatedMemory: 9 * gi, SandboxRuntimes: []string{"runc", "runsc"}},
		{NodeID: "f", Ready: true, CapacityCPU: 8000, CapacityMemory: 64 * gi, Draining: true},
	}
	cases := []struct {
		name    string
		cpu     int64
		mem     int64
		runtime string
		want    string
	}{
		{"most free memory wins", 2000, 4 * gi, "", "e"},
		{"cpu excludes a", 2000, 2 * gi, "", "e"},
		{"sandbox runtime required", 1000, 1 * gi, "runsc", "e"},
		{"nothing fits", 2000, 20 * gi, "", ""},
		{"runtime not available", 1000, 1 * gi, "kata-runtime", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PickNode(nodes, tc.cpu, tc.mem, tc.runtime)
			if tc.want == "" {
				if !errors.Is(err, ErrNoCapacity) {
					t.Fatalf("want ErrNoCapacity, got %v %v", got.NodeID, err)
				}
				return
			}
			if err != nil || got.NodeID != tc.want {
				t.Fatalf("got %q %v, want %q", got.NodeID, err, tc.want)
			}
		})
	}
	tie := []NodeCandidate{
		{NodeID: "z", Ready: true, CapacityCPU: 1000, CapacityMemory: gi},
		{NodeID: "y", Ready: true, CapacityCPU: 1000, CapacityMemory: gi},
	}
	if got, _ := PickNode(tie, 100, 100, ""); got.NodeID != "y" {
		t.Fatalf("tie must pick the smaller node id, got %s", got.NodeID)
	}
}

func TestNodeCandidateFitsClusterMembers(t *testing.T) {
	gi := int64(1 << 30)
	cluster := NodeCandidate{
		NodeID: "k", Ready: true, CapacityCPU: 8000, CapacityMemory: 16 * gi, AllocatedCPU: 2000, AllocatedMemory: 4 * gi,
		Members: []Resources{{CPUMillis: 3000, MemoryBytes: 6 * gi}, {CPUMillis: 3000, MemoryBytes: 6 * gi}},
	}
	for _, tc := range []struct {
		name     string
		cpu, mem int64
		want     bool
	}{
		{"fits one member", 3000, 6 * gi, true},
		{"total is enough but no member is", 4000, 8 * gi, false},
		{"member cpu enough, memory not", 1000, 7 * gi, false},
		{"exceeds the cluster total", 7000, 13 * gi, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cluster.Fits(tc.cpu, tc.mem); got != tc.want {
				t.Fatalf("Fits(%d, %d) = %v, want %v", tc.cpu, tc.mem, got, tc.want)
			}
		})
	}
	if _, err := PickNode([]NodeCandidate{cluster}, 4000, 8*gi, ""); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("PickNode must reject a pod that fits no member: %v", err)
	}
	docker := NodeCandidate{NodeID: "d", Ready: true, CapacityCPU: 8000, CapacityMemory: 16 * gi}
	if !docker.Fits(8000, 16*gi) {
		t.Fatal("a node without members is checked by its total only")
	}
}

func TestPickSandboxTarget(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cands []SandboxCandidate
		want  string
		err   error
	}{
		{"none", nil, "", ErrNoCapacity},
		{"unhealthy is skipped", []SandboxCandidate{{TargetID: "a", Healthy: false, MaxConcurrency: 5}}, "", ErrNoCapacity},
		{"full is skipped", []SandboxCandidate{{TargetID: "a", Healthy: true, MaxConcurrency: 2, Running: 2}}, "", ErrNoCapacity},
		{"least loaded ratio", []SandboxCandidate{
			{TargetID: "a", Healthy: true, MaxConcurrency: 10, Running: 5},
			{TargetID: "b", Healthy: true, MaxConcurrency: 4, Running: 1},
		}, "b", nil},
		{"tie by id", []SandboxCandidate{
			{TargetID: "b", Healthy: true, MaxConcurrency: 2, Running: 1},
			{TargetID: "a", Healthy: true, MaxConcurrency: 4, Running: 2},
		}, "a", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PickSandboxTarget(tc.cands, SandboxSpec{})
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("PickSandboxTarget = %q %v, want %q %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestPickSandboxTargetLimits(t *testing.T) {
	const gib = int64(1) << 30
	daytona := SandboxLimits{MaxCPUMillis: 4000, MaxMemoryBytes: 8 * gib, MaxDiskBytes: 10 * gib}
	small := SandboxSpec{CPUMillis: 2000, MemoryBytes: 4 * gib, DiskBytes: 10 * gib}
	bigDisk := SandboxSpec{CPUMillis: 2000, MemoryBytes: 4 * gib, DiskBytes: 20 * gib}
	huge := SandboxSpec{CPUMillis: 8000, MemoryBytes: 16 * gib, DiskBytes: 50 * gib}
	for _, tc := range []struct {
		name     string
		cands    []SandboxCandidate
		spec     SandboxSpec
		want     string
		exceeded map[string][]string
		noCap    bool
	}{
		{"within limits (equal is allowed)", []SandboxCandidate{{TargetID: "d", Healthy: true, MaxConcurrency: 5, Limits: daytona}}, small, "d", nil, false},
		{"zero limits do not filter", []SandboxCandidate{{TargetID: "e", Healthy: true, MaxConcurrency: 5}}, huge, "e", nil, false},
		{
			"over the limit goes to another target even if busier", []SandboxCandidate{
				{TargetID: "d", Healthy: true, MaxConcurrency: 10, Limits: daytona},
				{TargetID: "e", Healthy: true, MaxConcurrency: 2, Running: 1},
			}, bigDisk, "e", nil, false,
		},
		{"disk only", []SandboxCandidate{{TargetID: "d", Healthy: true, MaxConcurrency: 5, Limits: daytona}}, bigDisk, "", map[string][]string{"d": {"disk"}}, true},
		{"all fields", []SandboxCandidate{{TargetID: "d", Healthy: true, MaxConcurrency: 5, Limits: daytona}}, huge, "", map[string][]string{"d": {"cpu", "memory", "disk"}}, true},
		{
			"unhealthy and full targets are plain no capacity", []SandboxCandidate{
				{TargetID: "d", Healthy: false, MaxConcurrency: 5, Limits: daytona},
				{TargetID: "f", Healthy: true, MaxConcurrency: 1, Running: 1, Limits: daytona},
			}, huge, "", nil, true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PickSandboxTarget(tc.cands, tc.spec)
			if got != tc.want {
				t.Fatalf("PickSandboxTarget = %q %v, want %q", got, err, tc.want)
			}
			if tc.noCap != errors.Is(err, ErrNoCapacity) {
				t.Fatalf("ErrNoCapacity = %v, want %v (%v)", !tc.noCap, tc.noCap, err)
			}
			var le *SandboxLimitsError
			if tc.exceeded == nil {
				if errors.As(err, &le) {
					t.Fatalf("unexpected limits error %v", err)
				}
				return
			}
			if !errors.As(err, &le) || !reflect.DeepEqual(le.Exceeded, tc.exceeded) {
				t.Fatalf("limits error = %v, want %v", err, tc.exceeded)
			}
			if !strings.Contains(err.Error(), "resource limits") {
				t.Fatalf("message without a reason: %v", err)
			}
		})
	}
}

func TestPreferredKataHandler(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{[]string{"kata-clh", "kata-qemu"}, "kata-qemu"},
		{[]string{"kata-runtime", "kata-qemu"}, "kata-runtime"},
		{[]string{"kata-qemu-tdx", "kata-fc"}, ""},
		{nil, ""},
	} {
		if got := PreferredKataHandler(tc.in); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.in, got, tc.want)
		}
	}
}
