package systemd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func TestParseUnitStatesBoundaryMatrix(t *testing.T) {
	t.Parallel()
	longDesc := strings.Repeat("x", 128<<10)
	tests := []struct {
		name string
		in   string
		want map[string]unitState
	}{
		{
			name: "empty",
			in:   "",
			want: map[string]unitState{},
		},
		{
			name: "blank_lines_only",
			in:   "\n  \n\r\n\t\n",
			want: map[string]unitState{},
		},
		{
			name: "standard_multi_unit",
			in: "Id=u1.service\nActiveState=active\nMainPID=1234\nInvocationID=inv1\n\n" +
				"Id=u2.service\nActiveState=inactive\nMainPID=0\nInvocationID=\n",
			want: map[string]unitState{
				"u1.service": {activeState: "active", mainPID: "1234", invocationID: "inv1"},
				"u2.service": {activeState: "inactive", mainPID: "0", invocationID: ""},
			},
		},
		{
			name: "reordered_properties_id_last",
			in: "MainPID=42\nInvocationID=inv-a\nActiveState=active\nId=u1.service\n\n" +
				"InvocationID=inv-b\nActiveState=reloading\nMainPID=99\nId=u2.service\n",
			want: map[string]unitState{
				"u1.service": {activeState: "active", mainPID: "42", invocationID: "inv-a"},
				"u2.service": {activeState: "reloading", mainPID: "99", invocationID: "inv-b"},
			},
		},
		{
			name: "concatenated_without_blank_lines_id_first",
			in: "Id=u1.service\nActiveState=active\nMainPID=10\nInvocationID=i1\n" +
				"Id=u2.service\nActiveState=failed\nMainPID=0\nInvocationID=\n",
			want: map[string]unitState{
				"u1.service": {activeState: "active", mainPID: "10", invocationID: "i1"},
				"u2.service": {activeState: "failed", mainPID: "0", invocationID: ""},
			},
		},
		{
			name: "crlf_trailing_spaces_unknown_props_and_equals_in_value",
			in: "\r\ngarbage line without separator\r\n" +
				"Id=u1.service  \r\n" +
				"SubState=running\r\n" +
				"Description=a=b=c\r\n" +
				"ActiveState=activating \r\n" +
				"MainPID=555 \r\n" +
				"InvocationID=inv=with=equals  \r\n\r\n",
			want: map[string]unitState{
				"u1.service": {activeState: "activating", mainPID: "555", invocationID: "inv=with=equals"},
			},
		},
		{
			name: "unnamed_block_does_not_bleed_into_next_unit",
			in: "ActiveState=active\nMainPID=9999\nInvocationID=orphan\n\n" +
				"Id=u2.service\nActiveState=active\n",
			want: map[string]unitState{
				"u2.service": {activeState: "active", mainPID: "", invocationID: ""},
			},
		},
		{
			name: "empty_id_flushes_previous_without_inserting_empty_key",
			in: "Id=u1.service\nActiveState=active\nMainPID=11\nInvocationID=i1\n" +
				"Id=\nActiveState=inactive\nMainPID=0\n",
			want: map[string]unitState{
				"u1.service": {activeState: "active", mainPID: "11", invocationID: "i1"},
			},
		},
		{
			name: "duplicate_key_last_wins",
			in:   "Id=u1.service\nActiveState=active\nActiveState=deactivating\nMainPID=1\nMainPID=2\nInvocationID=old\nInvocationID=new\n",
			want: map[string]unitState{
				"u1.service": {activeState: "deactivating", mainPID: "2", invocationID: "new"},
			},
		},
		{
			name: "long_line_over_64k_does_not_truncate",
			in: "Id=u1.service\nDescription=" + longDesc + "\nActiveState=active\nMainPID=77\nInvocationID=i77\n\n" +
				"Id=u2.service\nActiveState=dead\nMainPID=0\nInvocationID=\n",
			want: map[string]unitState{
				"u1.service": {activeState: "active", mainPID: "77", invocationID: "i77"},
				"u2.service": {activeState: "dead", mainPID: "0", invocationID: ""},
			},
		},
		{
			name: "whitespace_around_equals_and_custom_state",
			in: "Id=u1.service\nActiveState=custom-state\nMainPID = 123\nInvocationID=   \n\n" +
				"Id=u2.service\nActiveState= active\nMainPID= 123\nInvocationID=inv2\n",
			want: map[string]unitState{
				"u1.service": {activeState: "custom-state", mainPID: "", invocationID: ""},
				"u2.service": {activeState: " active", mainPID: " 123", invocationID: "inv2"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseUnitStates([]byte(tc.in))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseUnitStates() =\n%#v\nwant:\n%#v", got, tc.want)
			}
		})
	}
}

func TestParseInvocationBoundaryMatrixAndRunningInvocationParity(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		activeState  string
		mainPID      string
		invocationID string
		want         invocation
		wantOK       bool
	}{
		{name: "valid", activeState: "active", mainPID: "1234", invocationID: "inv-1", want: invocation{pid: "1234", id: "inv-1"}, wantOK: true},
		{name: "leading_zeros_normalized", activeState: "active", mainPID: "00042", invocationID: "inv-1", want: invocation{pid: "42", id: "inv-1"}, wantOK: true},
		{name: "min_pid_1", activeState: "active", mainPID: "1", invocationID: "inv-1", want: invocation{pid: "1", id: "inv-1"}, wantOK: true},
		{name: "max_int32_pid", activeState: "active", mainPID: "2147483647", invocationID: "inv-1", want: invocation{pid: "2147483647", id: "inv-1"}, wantOK: true},
		{name: "overflow_31bit_pid", activeState: "active", mainPID: "2147483648", invocationID: "inv-1", wantOK: false},
		{name: "huge_pid", activeState: "active", mainPID: "99999999999999999999", invocationID: "inv-1", wantOK: false},
		{name: "zero_pid", activeState: "active", mainPID: "0", invocationID: "inv-1", wantOK: false},
		{name: "negative_pid", activeState: "active", mainPID: "-1", invocationID: "inv-1", wantOK: false},
		{name: "plus_pid", activeState: "active", mainPID: "+123", invocationID: "inv-1", wantOK: false},
		{name: "non_numeric_pid", activeState: "active", mainPID: "123abc", invocationID: "inv-1", wantOK: false},
		{name: "leading_space_pid", activeState: "active", mainPID: " 123", invocationID: "inv-1", wantOK: false},
		{name: "empty_pid", activeState: "active", mainPID: "", invocationID: "inv-1", wantOK: false},
		{name: "empty_invocation_id", activeState: "active", mainPID: "1234", invocationID: "", wantOK: false},
		{name: "inactive_state", activeState: "inactive", mainPID: "1234", invocationID: "inv-1", wantOK: false},
		{name: "activating_state", activeState: "activating", mainPID: "1234", invocationID: "inv-1", wantOK: false},
		{name: "reloading_state", activeState: "reloading", mainPID: "1234", invocationID: "inv-1", wantOK: false},
		{name: "failed_state", activeState: "failed", mainPID: "1234", invocationID: "inv-1", wantOK: false},
		{name: "empty_state", activeState: "", mainPID: "1234", invocationID: "inv-1", wantOK: false},
		{name: "uppercase_active", activeState: "ACTIVE", mainPID: "1234", invocationID: "inv-1", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseInvocation(tc.activeState, tc.mainPID, tc.invocationID)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("parseInvocation(%q,%q,%q) = (%+v, %v), want (%+v, %v)", tc.activeState, tc.mainPID, tc.invocationID, got, ok, tc.want, tc.wantOK)
			}

			raw := fmt.Sprintf("ActiveState=%s\nMainPID=%s\nInvocationID=%s\n", tc.activeState, tc.mainPID, tc.invocationID)
			p := &Provider{
				o: Options{
					Run: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
						return []byte(raw), nil
					},
				},
			}
			gotSingle, err := p.runningInvocation(t.Context(), "ins_test")
			if (err == nil) != tc.wantOK || (err == nil && gotSingle != tc.want) {
				t.Fatalf("runningInvocation parity mismatch: (%+v, %v), want (%+v, ok=%v)", gotSingle, err, tc.want, tc.wantOK)
			}
		})
	}
}

type listTestFixture struct {
	provider  *Provider
	identDirs map[string]string
}

func newListTestFixture(t *testing.T) *listTestFixture {
	t.Helper()
	base := t.TempDir()
	dataDir := filepath.Join(base, "data")
	if err := os.MkdirAll(filepath.Join(dataDir, "instances"), 0o700); err != nil {
		t.Fatal(err)
	}
	identBase := filepath.Join(base, "identity")
	if err := os.MkdirAll(identBase, 0o700); err != nil {
		t.Fatal(err)
	}
	p, err := New(Options{DataDir: dataDir, UnitDir: filepath.Join(base, "units")})
	if err != nil {
		t.Fatal(err)
	}
	f := &listTestFixture{
		provider:  p,
		identDirs: map[string]string{},
	}
	p.openIdentity = func(_ string, dir string, _ record, _ int) (*os.Root, error) {
		identDir, ok := f.identDirs[dir]
		if !ok {
			return nil, os.ErrNotExist
		}
		return os.OpenRoot(identDir)
	}
	return f
}

func (f *listTestFixture) addInstance(t *testing.T, id string, slot int, dataProtected bool) (instDir string, identDir string) {
	t.Helper()
	instDir = f.provider.instanceDir(id)
	for _, sub := range []string{instDir, filepath.Join(instDir, "home"), filepath.Join(instDir, "workspace")} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rec := record{Slot: slot, TenantID: "tnt_test", CPUMillis: 1000, MemoryBytes: 1 << 30}
	if dataProtected {
		owner, err := inspectData(instDir, dataOwnership{
			Instance:   id,
			Tenant:     "tnt_test",
			Slot:       slot,
			Generation: 0,
			Owner:      "op_test",
		})
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(owner)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(instDir, dataOwnerFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		rec.Data = &owner
	}
	f.provider.recs[id] = rec

	identDir = filepath.Join(filepath.Dir(f.provider.o.DataDir), "identity", id)
	if err := os.Mkdir(identDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.identDirs[instDir] = identDir
	return instDir, identDir
}

func TestListBatchedMixedFleetAndExactSpawnCounts(t *testing.T) {
	t.Parallel()
	f := newListTestFixture(t)
	p := f.provider

	type spec struct {
		id         string
		protected  bool
		meta       *benchUnitMeta
		setup      func(t *testing.T, instDir, identDir string)
		wantState  string
		wantDetail string
		wantInB2   bool
		wantOpened bool
		wantPID    string
	}

	writeNeeds := func(t *testing.T, identDir string, content []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(identDir, runtimeagent.NeedsTokenFile), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cases := []spec{
		{
			id: "ins_01_healthy", protected: true,
			meta:      &benchUnitMeta{state: "active", pid: "1001", inv: "inv-01"},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "1001",
		},
		{
			id: "ins_02_needs_token", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "001002", inv: "inv-02"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
			},
			wantState: docker.StateRunning, wantDetail: docker.DetailIdentityMissing, wantInB2: true, wantOpened: true, wantPID: "1002",
		},
		{
			id: "ins_03_needs_token_empty_file", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1003", inv: "inv-03"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, nil)
			},
			wantState: docker.StateRunning, wantDetail: docker.DetailIdentityMissing, wantInB2: true, wantOpened: true, wantPID: "1003",
		},
		{
			id: "ins_04_reserved_token", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1004", inv: "inv-04"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
				if err := os.WriteFile(filepath.Join(identDir, runtimeagent.BootstrapTokenFile), []byte("tok"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "1004",
		},
		{
			id: "ins_05_reserved_claimed", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1005", inv: "inv-05"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
				if err := os.WriteFile(filepath.Join(identDir, runtimeagent.BootstrapTokenFile+".claimed"), []byte("tok"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "1005",
		},
		{
			id: "ins_06_reserved_pending", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1006", inv: "inv-06"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
				if err := os.WriteFile(filepath.Join(identDir, runtimeagent.BootstrapTokenFile+".pending"), []byte("tok"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "1006",
		},
		{
			id: "ins_07_needs_symlink_rejected", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1007", inv: "inv-07"},
			setup: func(t *testing.T, _, identDir string) {
				target := filepath.Join(identDir, "real-needs")
				if err := os.WriteFile(target, []byte("1"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("real-needs", filepath.Join(identDir, runtimeagent.NeedsTokenFile)); err != nil {
					t.Fatal(err)
				}
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "1007",
		},
		{
			id: "ins_08_needs_bad_mode_rejected", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1008", inv: "inv-08"},
			setup: func(t *testing.T, _, identDir string) {
				if err := os.WriteFile(filepath.Join(identDir, runtimeagent.NeedsTokenFile), []byte("1"), 0o644); err != nil { //nolint:gosec // intentionally unsafe permissions for rejection test
					t.Fatal(err)
				}
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "1008",
		},
		{
			id: "ins_09_needs_hardlink_rejected", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1009", inv: "inv-09"},
			setup: func(t *testing.T, _, identDir string) {
				needsPath := filepath.Join(identDir, runtimeagent.NeedsTokenFile)
				if err := os.WriteFile(needsPath, []byte("1"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(needsPath, filepath.Join(identDir, "extra-link")); err != nil {
					t.Fatal(err)
				}
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "1009",
		},
		{
			id: "ins_09b_needs_oversized_rejected", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "10090", inv: "inv-09b"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, make([]byte, (64<<10)+1))
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "10090",
		},
		{
			id: "ins_10_verify_data_tampered", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1010", inv: "inv-10"},
			setup: func(t *testing.T, instDir, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
				if err := os.WriteFile(filepath.Join(instDir, dataOwnerFile), []byte(`{"tampered":true}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "1010",
		},
		{
			id: "ins_11_open_identity_error", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1011", inv: "inv-11"},
			setup: func(t *testing.T, instDir, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
				delete(f.identDirs, instDir)
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: true, wantPID: "1011",
		},
		{
			id: "ins_12_legacy_unprotected", protected: false,
			meta: &benchUnitMeta{state: "active", pid: "1012", inv: "inv-12"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: false,
		},
		{
			id: "ins_13_pid_zero", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "0", inv: "inv-13"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: false,
		},
		{
			id: "ins_14_missing_invocation_id", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "1014", inv: ""},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: false,
		},
		{
			id: "ins_15_malformed_pid", protected: true,
			meta: &benchUnitMeta{state: "active", pid: "not-a-pid", inv: "inv-15"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
			},
			wantState: docker.StateRunning, wantDetail: "active", wantOpened: false,
		},
		{
			id: "ins_16_activating", protected: true,
			meta: &benchUnitMeta{state: "activating", pid: "1016", inv: "inv-16"},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
			},
			wantState: docker.StateRunning, wantDetail: "activating", wantOpened: false,
		},
		{
			id: "ins_17_inactive", protected: true,
			meta: &benchUnitMeta{state: "inactive", pid: "0", inv: ""},
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
			},
			wantState: docker.StateStopped, wantDetail: "inactive", wantOpened: false,
		},
		{
			id: "ins_18_omitted_from_systemctl", protected: true,
			meta: nil,
			setup: func(t *testing.T, _, identDir string) {
				writeNeeds(t, identDir, []byte("1"))
			},
			wantState: docker.StateStopped, wantDetail: "unknown", wantOpened: false,
		},
	}

	metaMap := map[string]benchUnitMeta{}
	wantByID := map[string]spec{}
	var wantB2Units []string
	for i, tc := range cases {
		instDir, identDir := f.addInstance(t, tc.id, i, tc.protected)
		if tc.setup != nil {
			tc.setup(t, instDir, identDir)
		}
		if tc.meta != nil {
			metaMap[UnitName(tc.id)] = *tc.meta
		}
		wantByID[tc.id] = tc
		if tc.wantInB2 {
			wantB2Units = append(wantB2Units, UnitName(tc.id))
		}
	}

	openedPIDs := map[string]string{}
	baseOpen := p.openIdentity
	p.openIdentity = func(pid, dir string, r record, uid int) (*os.Root, error) {
		openedPIDs[filepath.Base(dir)] = pid
		return baseOpen(pid, dir, r, uid)
	}

	var batchCalls [][]string
	p.o.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "systemctl" || len(args) < 2 || args[0] != "show" {
			return nil, fmt.Errorf("unexpected cmd: %s %v", name, args)
		}
		if args[1] == "--property=ActiveState" && len(args) == 4 && args[2] == "--value" {
			if m, ok := metaMap[args[3]]; ok {
				return []byte(m.state + "\n"), nil
			}
			return []byte("\n"), nil
		}
		if args[1] == "--property=ActiveState,MainPID,InvocationID" && len(args) == 3 {
			if _, ok := metaMap[args[2]]; !ok {
				return nil, nil
			}
			return formatSystemctlShowProps([]string{args[2]}, []string{"ActiveState", "MainPID", "InvocationID"}, metaMap), nil
		}
		if args[1] != systemctlShowUnitProps {
			return nil, fmt.Errorf("unexpected properties: %v", args)
		}
		units := append([]string(nil), args[2:]...)
		batchCalls = append(batchCalls, units)
		var present []string
		for _, u := range units {
			if _, ok := metaMap[u]; ok {
				present = append(present, u)
			}
		}
		return formatSystemctlShowProps(present, []string{"Id", "ActiveState", "MainPID", "InvocationID"}, metaMap), nil
	}

	got, err := p.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != len(cases) {
		t.Fatalf("len(List) = %d, want %d", len(got), len(cases))
	}
	if len(batchCalls) != 2 {
		t.Fatalf("batch calls = %d (%v), want 2", len(batchCalls), batchCalls)
	}
	if len(batchCalls[0]) != len(cases) {
		t.Fatalf("batch 1 queried %d units, want %d", len(batchCalls[0]), len(cases))
	}
	if !reflect.DeepEqual(batchCalls[1], wantB2Units) {
		t.Fatalf("batch 2 queried %v, want only candidates %v", batchCalls[1], wantB2Units)
	}

	for _, st := range got {
		tc := wantByID[st.InstanceID]
		if st.State != tc.wantState || st.Detail != tc.wantDetail {
			t.Errorf("%s: List got (%s/%s), want (%s/%s)", st.InstanceID, st.State, st.Detail, tc.wantState, tc.wantDetail)
		}
		gotPID, opened := openedPIDs[st.InstanceID]
		if opened != tc.wantOpened {
			t.Errorf("%s: openIdentity called=%v, want %v", st.InstanceID, opened, tc.wantOpened)
		}
		if tc.wantOpened && gotPID != tc.wantPID {
			t.Errorf("%s: openIdentity received pid=%q, want %q", st.InstanceID, gotPID, tc.wantPID)
		}

		single, err := p.Status(t.Context(), st.InstanceID)
		if err != nil {
			t.Fatalf("Status(%s): %v", st.InstanceID, err)
		}
		if single != st {
			t.Errorf("%s: Status=%+v != List=%+v", st.InstanceID, single, st)
		}
	}
}

func TestListBatchedZeroNeedsTokenSkipsSecondBatch(t *testing.T) {
	t.Parallel()
	p, spawns := benchDataProtectedProvider(t, 300, false, false, 0)
	spawns.Store(0)
	list, err := p.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 300 {
		t.Fatalf("len(list) = %d, want 300", len(list))
	}
	if spawns.Load() != 2 {
		t.Fatalf("spawns = %d, want 2 (ceil(300/256) with 0 second-batch spawns)", spawns.Load())
	}
	for _, st := range list {
		if st.State != docker.StateRunning || st.Detail != "active" {
			t.Fatalf("unexpected status %+v", st)
		}
	}
}

func TestListBatchedTOCTOURestartRaceMatrix(t *testing.T) {
	t.Parallel()
	f := newListTestFixture(t)
	p := f.provider

	type raceCase struct {
		id         string
		batch1     benchUnitMeta
		batch2     *benchUnitMeta
		wantDetail string
	}

	cases := []raceCase{
		{
			id:         "ins_01_stable",
			batch1:     benchUnitMeta{state: "active", pid: "2001", inv: "inv-01"},
			batch2:     &benchUnitMeta{state: "active", pid: "2001", inv: "inv-01"},
			wantDetail: docker.DetailIdentityMissing,
		},
		{
			id:         "ins_02_stable_normalized_pid",
			batch1:     benchUnitMeta{state: "active", pid: "002002", inv: "inv-02"},
			batch2:     &benchUnitMeta{state: "active", pid: "2002", inv: "inv-02"},
			wantDetail: docker.DetailIdentityMissing,
		},
		{
			id:         "ins_03_restarted_pid_and_inv",
			batch1:     benchUnitMeta{state: "active", pid: "2003", inv: "inv-03-old"},
			batch2:     &benchUnitMeta{state: "active", pid: "9003", inv: "inv-03-new"},
			wantDetail: "active",
		},
		{
			id:         "ins_04_restarted_recycled_pid_new_inv",
			batch1:     benchUnitMeta{state: "active", pid: "2004", inv: "inv-04-old"},
			batch2:     &benchUnitMeta{state: "active", pid: "2004", inv: "inv-04-new"},
			wantDetail: "active",
		},
		{
			id:         "ins_05_restarted_new_pid_same_inv",
			batch1:     benchUnitMeta{state: "active", pid: "2005", inv: "inv-05"},
			batch2:     &benchUnitMeta{state: "active", pid: "9005", inv: "inv-05"},
			wantDetail: "active",
		},
		{
			id:         "ins_06_stopped_inactive",
			batch1:     benchUnitMeta{state: "active", pid: "2006", inv: "inv-06"},
			batch2:     &benchUnitMeta{state: "inactive", pid: "0", inv: ""},
			wantDetail: "active",
		},
		{
			id:         "ins_07_restarting_activating",
			batch1:     benchUnitMeta{state: "active", pid: "2007", inv: "inv-07"},
			batch2:     &benchUnitMeta{state: "activating", pid: "2007", inv: "inv-07"},
			wantDetail: "active",
		},
		{
			id:         "ins_08_crashed_failed",
			batch1:     benchUnitMeta{state: "active", pid: "2008", inv: "inv-08"},
			batch2:     &benchUnitMeta{state: "failed", pid: "0", inv: ""},
			wantDetail: "active",
		},
		{
			id:         "ins_09_omitted_in_batch2",
			batch1:     benchUnitMeta{state: "active", pid: "2009", inv: "inv-09"},
			batch2:     nil,
			wantDetail: "active",
		},
		{
			id:         "ins_10_batch2_pid_zero",
			batch1:     benchUnitMeta{state: "active", pid: "2010", inv: "inv-10"},
			batch2:     &benchUnitMeta{state: "active", pid: "0", inv: "inv-10"},
			wantDetail: "active",
		},
		{
			id:         "ins_11_batch2_pid_malformed",
			batch1:     benchUnitMeta{state: "active", pid: "2011", inv: "inv-11"},
			batch2:     &benchUnitMeta{state: "active", pid: "bad", inv: "inv-11"},
			wantDetail: "active",
		},
		{
			id:         "ins_12_batch2_pid_overflow",
			batch1:     benchUnitMeta{state: "active", pid: "2012", inv: "inv-12"},
			batch2:     &benchUnitMeta{state: "active", pid: "2147483648", inv: "inv-12"},
			wantDetail: "active",
		},
		{
			id:         "ins_13_batch2_empty_inv",
			batch1:     benchUnitMeta{state: "active", pid: "2013", inv: "inv-13"},
			batch2:     &benchUnitMeta{state: "active", pid: "2013", inv: ""},
			wantDetail: "active",
		},
		{
			id:         "ins_14_stable_peer_after_races",
			batch1:     benchUnitMeta{state: "active", pid: "2014", inv: "inv-14"},
			batch2:     &benchUnitMeta{state: "active", pid: "2014", inv: "inv-14"},
			wantDetail: docker.DetailIdentityMissing,
		},
	}

	b1Meta := map[string]benchUnitMeta{}
	b2Meta := map[string]benchUnitMeta{}
	wantByID := map[string]string{}
	for i, tc := range cases {
		_, identDir := f.addInstance(t, tc.id, i, true)
		if err := os.WriteFile(filepath.Join(identDir, runtimeagent.NeedsTokenFile), []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		u := UnitName(tc.id)
		b1Meta[u] = tc.batch1
		if tc.batch2 != nil {
			b2Meta[u] = *tc.batch2
		}
		wantByID[tc.id] = tc.wantDetail
	}

	var callNum atomic.Int32
	p.o.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "systemctl" || len(args) < 2 || args[0] != "show" || args[1] != systemctlShowUnitProps {
			return nil, fmt.Errorf("unexpected cmd: %s %v", name, args)
		}
		n := callNum.Add(1)
		units := args[2:]
		if n == 1 {
			return formatSystemctlShowProps(units, []string{"Id", "ActiveState", "MainPID", "InvocationID"}, b1Meta), nil
		}
		var present []string
		for _, u := range units {
			if _, ok := b2Meta[u]; ok {
				present = append(present, u)
			}
		}
		return formatSystemctlShowProps(present, []string{"MainPID", "InvocationID", "ActiveState", "Id"}, b2Meta), nil
	}

	list, err := p.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if callNum.Load() != 2 {
		t.Fatalf("systemctl calls = %d, want 2", callNum.Load())
	}
	for _, st := range list {
		want := wantByID[st.InstanceID]
		if st.State != docker.StateRunning || st.Detail != want {
			t.Errorf("%s: got (%s/%s), want (running/%s)", st.InstanceID, st.State, st.Detail, want)
		}
	}
}

func TestListBatchedCandidateChunkingOver256(t *testing.T) {
	t.Parallel()
	p, spawns := benchDataProtectedProvider(t, 600, true, false, 0)
	restartedUnit := UnitName("ins_0300")
	baseRun := p.o.Run
	var chunkSizes []int
	var mu sync.Mutex

	p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, err := baseRun(ctx, name, args...)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		callIdx := len(chunkSizes)
		chunkSizes = append(chunkSizes, len(args)-2)
		mu.Unlock()
		if callIdx >= 3 {
			out = []byte(strings.ReplaceAll(string(out), "Id="+restartedUnit+"\nActiveState=active\nMainPID=10300\nInvocationID=inv-0300",
				"Id="+restartedUnit+"\nActiveState=active\nMainPID=20300\nInvocationID=inv-0300-restarted"))
		}
		return out, nil
	}

	spawns.Store(0)
	list, err := p.List(t.Context())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if spawns.Load() != 6 {
		t.Fatalf("spawns = %d, want 6 (3 Batch 1 + 3 Batch 2)", spawns.Load())
	}
	wantSizes := []int{256, 256, 88, 256, 256, 88}
	if !reflect.DeepEqual(chunkSizes, wantSizes) {
		t.Fatalf("chunk sizes = %v, want %v", chunkSizes, wantSizes)
	}
	missingCount, activeCount := 0, 0
	for _, st := range list {
		switch st.Detail {
		case docker.DetailIdentityMissing:
			missingCount++
			if st.InstanceID == "ins_0300" {
				t.Fatal("restarted instance ins_0300 was falsely marked identity_missing")
			}
		case "active":
			activeCount++
			if st.InstanceID != "ins_0300" {
				t.Fatalf("unexpected active instance %s", st.InstanceID)
			}
		default:
			t.Fatalf("unexpected status %+v", st)
		}
	}
	if missingCount != 599 || activeCount != 1 {
		t.Fatalf("counts = (missing=%d, active=%d), want (599, 1)", missingCount, activeCount)
	}
}

func TestListBatchedErrorAndTimeoutHandling(t *testing.T) {
	t.Parallel()
	t.Run("batch1_error", func(t *testing.T) {
		t.Parallel()
		p, _ := benchDataProtectedProvider(t, 10, true, false, 0)
		wantErr := errors.New("systemd bus failed")
		p.o.Run = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return nil, wantErr
		}
		if _, err := p.List(t.Context()); !errors.Is(err, wantErr) {
			t.Fatalf("List err = %v, want %v", err, wantErr)
		}
	})

	t.Run("batch2_error_fails_closed", func(t *testing.T) {
		t.Parallel()
		p, _ := benchDataProtectedProvider(t, 10, true, false, 0)
		baseRun := p.o.Run
		var calls atomic.Int32
		p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if calls.Add(1) == 2 {
				return nil, errors.New("transient dbus error")
			}
			return baseRun(ctx, name, args...)
		}
		list, err := p.List(t.Context())
		if err != nil {
			t.Fatalf("List err = %v, want nil (fail closed)", err)
		}
		if len(list) != 10 {
			t.Fatalf("len(list) = %d, want 10", len(list))
		}
		for _, st := range list {
			if st.State != docker.StateRunning || st.Detail != "active" {
				t.Fatalf("expected fail-closed active detail, got %+v", st)
			}
		}
	})

	t.Run("batch2_chunk2_error_preserves_chunk1_and_stops", func(t *testing.T) {
		t.Parallel()
		p, _ := benchDataProtectedProvider(t, 600, true, false, 0)
		baseRun := p.o.Run
		var calls atomic.Int32
		p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			n := calls.Add(1)
			if n == 5 {
				return nil, errors.New("dbus stalled on chunk 2")
			}
			return baseRun(ctx, name, args...)
		}
		list, err := p.List(t.Context())
		if err != nil {
			t.Fatalf("List err = %v, want nil (fail closed)", err)
		}
		if calls.Load() != 5 {
			t.Fatalf("calls = %d, want 5 (stop Batch 2 after chunk 2 error)", calls.Load())
		}
		for i, st := range list {
			want := "active"
			if i < systemctlShowBatchSize {
				want = docker.DetailIdentityMissing
			}
			if st.Detail != want {
				t.Fatalf("list[%d] (%s) detail = %q, want %q", i, st.InstanceID, st.Detail, want)
			}
		}
	})

	t.Run("batch2_internal_timeout_fails_closed", func(t *testing.T) {
		t.Parallel()
		p, _ := benchDataProtectedProvider(t, 5, true, false, 0)
		p.identityVerifyTimeout = 25 * time.Millisecond
		baseRun := p.o.Run
		var calls atomic.Int32
		p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if calls.Add(1) == 2 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return baseRun(ctx, name, args...)
		}
		start := time.Now()
		list, err := p.List(t.Context())
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("List err = %v, want nil (fail closed on internal verify timeout)", err)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("List took %v, expected ~25ms verify timeout", elapsed)
		}
		for _, st := range list {
			if st.Detail != "active" {
				t.Fatalf("expected active detail on Batch 2 timeout, got %+v", st)
			}
		}
	})

	t.Run("parent_ctx_deadline_during_batch2_returns_error", func(t *testing.T) {
		t.Parallel()
		p, _ := benchDataProtectedProvider(t, 5, true, false, 0)
		p.identityVerifyTimeout = 2 * time.Second
		baseRun := p.o.Run
		parentCtx := newControlledDeadlineContext(t.Context(), time.Now().Add(5*time.Second))
		var calls atomic.Int32
		p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if calls.Add(1) == 2 {
				parentCtx.expire()
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return baseRun(ctx, name, args...)
		}
		if _, err := p.List(parentCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("List err = %v, want context.DeadlineExceeded", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("calls = %d, want 2 (must reach batch 2)", calls.Load())
		}
	})
}

type controlledDeadlineContext struct {
	context.Context
	done     chan struct{}
	once     sync.Once
	deadline time.Time
}

func newControlledDeadlineContext(parent context.Context, deadline time.Time) *controlledDeadlineContext {
	return &controlledDeadlineContext{
		Context:  parent,
		done:     make(chan struct{}),
		deadline: deadline,
	}
}

func (c *controlledDeadlineContext) Done() <-chan struct{} { return c.done }

func (c *controlledDeadlineContext) Deadline() (time.Time, bool) { return c.deadline, true }

func (c *controlledDeadlineContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return c.Context.Err()
	}
}

func (c *controlledDeadlineContext) expire() {
	c.once.Do(func() { close(c.done) })
}

func TestListBatchedContextCancellation(t *testing.T) {
	t.Parallel()
	t.Run("already_canceled_empty_provider", func(t *testing.T) {
		t.Parallel()
		var spawns atomic.Int32
		p, err := New(Options{
			DataDir: t.TempDir(),
			UnitDir: t.TempDir(),
			Run: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				spawns.Add(1)
				return nil, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := p.List(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("List err = %v, want context.Canceled", err)
		}
		if spawns.Load() != 0 {
			t.Fatalf("spawns = %d, want 0", spawns.Load())
		}
	})

	t.Run("canceled_mid_batch1", func(t *testing.T) {
		t.Parallel()
		p, spawns := benchDataProtectedProvider(t, 600, true, false, 0)
		ctx, cancel := context.WithCancel(t.Context())
		baseRun := p.o.Run
		p.o.Run = func(rctx context.Context, name string, args ...string) ([]byte, error) {
			out, err := baseRun(rctx, name, args...)
			cancel()
			return out, err
		}
		spawns.Store(0)
		if _, err := p.List(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("List err = %v, want context.Canceled", err)
		}
		if spawns.Load() != 1 {
			t.Fatalf("spawns = %d, want 1", spawns.Load())
		}
	})

	t.Run("canceled_mid_local_identity_scan", func(t *testing.T) {
		t.Parallel()
		p, spawns := benchDataProtectedProvider(t, 300, true, false, 0)
		ctx, cancel := context.WithCancel(t.Context())
		baseOpen := p.openIdentity
		var openCalls atomic.Int32
		p.openIdentity = func(pid, dir string, r record, uid int) (*os.Root, error) {
			if openCalls.Add(1) == 5 {
				cancel()
			}
			return baseOpen(pid, dir, r, uid)
		}
		spawns.Store(0)
		if _, err := p.List(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("List err = %v, want context.Canceled", err)
		}
		if openCalls.Load() != 5 {
			t.Fatalf("openIdentity calls = %d, want 5 (prompt exit on cancel)", openCalls.Load())
		}
		if spawns.Load() != 2 {
			t.Fatalf("spawns = %d, want 2 (Batch 1 only, 0 Batch 2 spawns)", spawns.Load())
		}
	})

	t.Run("canceled_final_non_candidate_local_scan", func(t *testing.T) {
		t.Parallel()
		p, spawns := benchDataProtectedProvider(t, 3, false, false, 0)
		ctx, cancel := context.WithCancel(t.Context())
		baseOpen := p.openIdentity
		var openCalls atomic.Int32
		p.openIdentity = func(pid, dir string, r record, uid int) (*os.Root, error) {
			if openCalls.Add(1) == 3 {
				cancel()
			}
			return baseOpen(pid, dir, r, uid)
		}
		spawns.Store(0)
		list, err := p.List(ctx)
		if !errors.Is(err, context.Canceled) || list != nil {
			t.Fatalf("List = (%v, %v), want (nil, context.Canceled)", list, err)
		}
		if openCalls.Load() != 3 {
			t.Fatalf("openIdentity calls = %d, want 3", openCalls.Load())
		}
		if spawns.Load() != 1 {
			t.Fatalf("spawns = %d, want 1", spawns.Load())
		}
	})

	t.Run("canceled_final_candidate_local_scan", func(t *testing.T) {
		t.Parallel()
		p, spawns := benchDataProtectedProvider(t, 3, true, false, 0)
		ctx, cancel := context.WithCancel(t.Context())
		baseOpen := p.openIdentity
		var openCalls atomic.Int32
		p.openIdentity = func(pid, dir string, r record, uid int) (*os.Root, error) {
			if openCalls.Add(1) == 3 {
				cancel()
			}
			return baseOpen(pid, dir, r, uid)
		}
		spawns.Store(0)
		list, err := p.List(ctx)
		if !errors.Is(err, context.Canceled) || list != nil {
			t.Fatalf("List = (%v, %v), want (nil, context.Canceled)", list, err)
		}
		if openCalls.Load() != 3 {
			t.Fatalf("openIdentity calls = %d, want 3", openCalls.Load())
		}
		if spawns.Load() != 1 {
			t.Fatalf("spawns = %d, want 1 (0 Batch 2 spawns)", spawns.Load())
		}
	})

	t.Run("canceled_mid_batch2", func(t *testing.T) {
		t.Parallel()
		p, spawns := benchDataProtectedProvider(t, 600, true, false, 0)
		ctx, cancel := context.WithCancel(t.Context())
		baseRun := p.o.Run
		var calls atomic.Int32
		p.o.Run = func(rctx context.Context, name string, args ...string) ([]byte, error) {
			out, err := baseRun(rctx, name, args...)
			if calls.Add(1) == 4 {
				cancel()
			}
			return out, err
		}
		spawns.Store(0)
		if _, err := p.List(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("List err = %v, want context.Canceled", err)
		}
		if spawns.Load() != 4 {
			t.Fatalf("spawns = %d, want 4 (3 Batch 1 + 1 Batch 2 chunk)", spawns.Load())
		}
	})

	t.Run("canceled_final_chunk_batch2", func(t *testing.T) {
		t.Parallel()
		p, spawns := benchDataProtectedProvider(t, 3, true, false, 0)
		ctx, cancel := context.WithCancel(t.Context())
		baseRun := p.o.Run
		var calls atomic.Int32
		p.o.Run = func(rctx context.Context, name string, args ...string) ([]byte, error) {
			out, err := baseRun(rctx, name, args...)
			if calls.Add(1) == 2 {
				cancel()
			}
			return out, err
		}
		spawns.Store(0)
		list, err := p.List(ctx)
		if !errors.Is(err, context.Canceled) || list != nil {
			t.Fatalf("List = (%v, %v), want (nil, context.Canceled)", list, err)
		}
		if spawns.Load() != 2 {
			t.Fatalf("spawns = %d, want 2", spawns.Load())
		}
	})
}

func TestListBatchedConcurrentCallsRaceFree(t *testing.T) {
	t.Parallel()
	f := newListTestFixture(t)
	p := f.provider
	meta := map[string]benchUnitMeta{}
	for i := range 50 {
		id := fmt.Sprintf("ins_%03d", i)
		_, identDir := f.addInstance(t, id, i, i%3 != 0)
		if i%2 == 0 {
			if err := os.WriteFile(filepath.Join(identDir, runtimeagent.NeedsTokenFile), []byte("1"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		state := "active"
		if i%7 == 0 {
			state = "inactive"
		}
		meta[UnitName(id)] = benchUnitMeta{
			state: state,
			pid:   strconv.Itoa(3000 + i),
			inv:   fmt.Sprintf("inv-%03d", i),
		}
	}
	p.o.Run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		return formatSystemctlShowProps(args[2:], []string{"Id", "ActiveState", "MainPID", "InvocationID"}, meta), nil
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			list, err := p.List(t.Context())
			if err != nil {
				errs <- err
				return
			}
			if len(list) != 50 {
				errs <- fmt.Errorf("len(list) = %d, want 50", len(list))
				return
			}
			for i, st := range list {
				wantState := docker.StateRunning
				wantDetail := "active"
				if i%7 == 0 {
					wantState = docker.StateStopped
					wantDetail = "inactive"
				} else if i%3 != 0 && i%2 == 0 {
					wantDetail = docker.DetailIdentityMissing
				}
				if st.State != wantState || st.Detail != wantDetail {
					errs <- fmt.Errorf("idx %d (%s): got %s/%s, want %s/%s", i, st.InstanceID, st.State, st.Detail, wantState, wantDetail)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
