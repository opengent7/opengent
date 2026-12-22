package oginit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestProcAcquireQuiescentColdStart32CaseMatrix(t *testing.T) {
	for mask := range 32 {
		running := mask&1 != 0
		loopActive := mask&2 != 0
		hasStopCh := mask&4 != 0
		hasRes := mask&8 != 0
		hasWriters := mask&16 != 0
		wantOK := mask == 0

		t.Run(
			strings.Join([]string{
				"run=" + boolBit(running),
				"loop=" + boolBit(loopActive),
				"stop=" + boolBit(hasStopCh),
				"res=" + boolBit(hasRes),
				"wr=" + boolBit(hasWriters),
			}, "_"),
			func(t *testing.T) {
				p := NewProc("t3", io.Discard, quiet)
				p.mu.Lock()
				p.running = running
				p.loopActive = loopActive
				if hasStopCh {
					p.stopCh = make(chan struct{})
				}
				if hasRes {
					p.res = &coldStartReservation{id: "csr_existing", canceled: make(chan struct{})}
				}
				if hasWriters {
					p.unreservedWriters = 1
				}
				p.mu.Unlock()

				id, ok := p.AcquireQuiescentColdStart(time.Minute)
				require.Equal(t, wantOK, ok)
				if wantOK {
					require.True(t, strings.HasPrefix(id, "csr_"))
					require.True(t, p.ReleaseColdStart(id))
				} else {
					require.Empty(t, id)
				}
			},
		)
	}
}

func TestProcQuiescentStoppedBootID16CaseMatrix(t *testing.T) {
	for mask := range 16 {
		running := mask&1 != 0
		loopActive := mask&2 != 0
		hasStopCh := mask&4 != 0
		hasCmd := mask&8 != 0
		wantOK := mask == 0

		t.Run(
			strings.Join([]string{
				"run=" + boolBit(running),
				"loop=" + boolBit(loopActive),
				"stop=" + boolBit(hasStopCh),
				"cmd=" + boolBit(hasCmd),
			}, "_"),
			func(t *testing.T) {
				p := NewProc("t3", io.Discard, quiet)
				p.mu.Lock()
				p.currentBootID = 7
				p.running = running
				p.loopActive = loopActive
				if hasStopCh {
					p.stopCh = make(chan struct{})
				}
				if hasCmd {
					p.cmd = exec.Command("/bin/true")
				}
				p.mu.Unlock()

				bootID, ok := p.QuiescentStoppedBootID()
				require.Equal(t, wantOK, ok)
				if wantOK {
					require.Equal(t, int64(7), bootID)
				} else {
					require.Zero(t, bootID)
				}
			},
		)
	}
}

func boolBit(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func TestProcColdStartReleaseBoundaryMatrix(t *testing.T) {
	t.Run("inFlight==0 clears p.res immediately and rejects wrong id", func(t *testing.T) {
		p := NewProc("t3", io.Discard, quiet)
		id, ok := p.AcquireQuiescentColdStart(time.Minute)
		require.True(t, ok)
		require.False(t, p.ReleaseColdStart("csr_wrong"))

		_, err := p.BeginUnreservedMutation()
		require.Error(t, err)

		require.True(t, p.ReleaseColdStart(id))
		p.mu.Lock()
		require.Nil(t, p.res)
		p.mu.Unlock()

		finish, err := p.BeginUnreservedMutation()
		require.NoError(t, err)
		finish()

		id2, ok := p.AcquireQuiescentColdStart(time.Minute)
		require.True(t, ok)
		require.NotEqual(t, id, id2)
		require.True(t, p.ReleaseColdStart(id2))
	})

	t.Run("inFlight>0 keeps barrier until last exiting goroutine clears p.res", func(t *testing.T) {
		p := NewProc("t3", io.Discard, quiet)
		id, ok := p.AcquireQuiescentColdStart(time.Minute)
		require.True(t, ok)

		ctx1, exit1, err := p.EnterColdStartReservation(context.Background(), id, time.Minute)
		require.NoError(t, err)
		ctx2, exit2, err := p.EnterColdStartReservation(context.Background(), id, time.Minute)
		require.NoError(t, err)

		require.True(t, p.ReleaseColdStart(id))

		select {
		case <-ctx1.Done():
		case <-time.After(time.Second):
			t.Fatal("ctx1 not canceled on release")
		}
		select {
		case <-ctx2.Done():
		case <-time.After(time.Second):
			t.Fatal("ctx2 not canceled on release")
		}

		p.mu.Lock()
		require.NotNil(t, p.res)
		require.True(t, p.res.expired)
		require.Equal(t, 2, p.res.inFlight)
		p.mu.Unlock()

		_, unresErr := p.BeginUnreservedMutation()
		require.Error(t, unresErr)
		_, reAcq := p.AcquireQuiescentColdStart(time.Minute)
		require.False(t, reAcq)
		_, _, enterExpiredErr := p.EnterColdStartReservation(context.Background(), id, time.Minute)
		require.Error(t, enterExpiredErr)

		exit1()
		p.mu.Lock()
		require.NotNil(t, p.res)
		require.Equal(t, 1, p.res.inFlight)
		p.mu.Unlock()

		exit2()
		p.mu.Lock()
		require.Nil(t, p.res)
		p.mu.Unlock()

		idNext, ok := p.AcquireQuiescentColdStart(time.Minute)
		require.True(t, ok)
		require.True(t, p.ReleaseColdStart(idNext))
	})

	t.Run("idle timeout clears p.res when inFlight==0 and cancels when inFlight>0", func(t *testing.T) {
		p := NewProc("t3", io.Discard, quiet)
		_, ok := p.AcquireQuiescentColdStart(25 * time.Millisecond)
		require.True(t, ok)
		require.Eventually(t, func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return p.res == nil
		}, time.Second, 5*time.Millisecond)

		id, ok := p.AcquireQuiescentColdStart(25 * time.Millisecond)
		require.True(t, ok)
		ctx, exit, err := p.EnterColdStartReservation(context.Background(), id, 25*time.Millisecond)
		require.NoError(t, err)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("reservation ctx not canceled on timeout")
		}
		p.mu.Lock()
		require.NotNil(t, p.res)
		p.mu.Unlock()
		exit()
		p.mu.Lock()
		require.Nil(t, p.res)
		p.mu.Unlock()
	})
}

func TestProcMonotonicCurrentBootID(t *testing.T) {
	p := NewProc("t3", io.Discard, quiet)
	p.skipCredentials = true
	p.outputDrainGrace = 50 * time.Millisecond
	p.groupCleanupGrace = 50 * time.Millisecond
	t.Cleanup(func() { p.Stop(time.Second) })

	require.Equal(t, int64(0), p.CurrentBootID())
	boot0, quiescent := p.QuiescentStoppedBootID()
	require.True(t, quiescent)
	require.Equal(t, int64(0), boot0)

	spec := ProcSpec{Path: "/bin/sh", Args: []string{"-c", "exec sleep 30"}}
	p.Run(spec, time.Second)
	require.Eventually(t, func() bool {
		return p.CurrentBootID() == 1
	}, 2*time.Second, 10*time.Millisecond)
	_, quiescent = p.QuiescentStoppedBootID()
	require.False(t, quiescent)

	p.Stop(time.Second)
	boot1, quiescent := p.QuiescentStoppedBootID()
	require.True(t, quiescent)
	require.Equal(t, int64(1), boot1)

	p.Run(spec, time.Second)
	require.Eventually(t, func() bool {
		return p.CurrentBootID() == 2
	}, 2*time.Second, 10*time.Millisecond)
	p.Stop(time.Second)
	boot2, quiescent := p.QuiescentStoppedBootID()
	require.True(t, quiescent)
	require.Equal(t, int64(2), boot2)
}

func TestAgentExecRunEnvCancelsProcessGroupViaSignaler(t *testing.T) {
	var signaled atomic.Int32
	var gotPGID atomic.Int64
	var gotUID, gotGID atomic.Uint32
	ae := &AgentExec{
		UID:             10001,
		GID:             10001,
		Home:            t.TempDir(),
		skipCredentials: true,
		Signal: func(pgid int, sig syscall.Signal, uid, gid uint32) error {
			signaled.Add(1)
			gotPGID.Store(int64(pgid))
			gotUID.Store(uid)
			gotGID.Store(gid)
			return DirectSignal(pgid, sig, uid, gid)
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(60 * time.Millisecond)
		cancel()
	}()
	_, err := ae.runEnv(ctx, 5*time.Second, nil, nil, "/bin/sh", "-c", "sleep 30")
	require.Error(t, err)
	require.GreaterOrEqual(t, signaled.Load(), int32(1))
	require.Greater(t, gotPGID.Load(), int64(0))
	require.Equal(t, uint32(10001), gotUID.Load())
	require.Equal(t, uint32(10001), gotGID.Load())
}

type fakeFullAgent struct {
	fakeAgent
	sanitized     int
	verifyMatched bool
	verifyErr     error
	abortedIDs    []string
	abortErr      error
	wsBytes       int64
	homeBytes     int64
	migrations    []T3MigrationEntry
	migErr        error
	onReadMig     func()
}

func (f *fakeFullAgent) SanitizeCrossInstanceSecrets(context.Context) error {
	f.sanitized++
	return nil
}

func (f *fakeFullAgent) VerifyInstalls(context.Context, []ACPInstall, []ACPInstall, bool) (bool, error) {
	return f.verifyMatched, f.verifyErr
}

func (f *fakeFullAgent) AbortPairing(_ context.Context, id string) error {
	f.abortedIDs = append(f.abortedIDs, id)
	return f.abortErr
}

func (f *fakeFullAgent) DiskUsage(context.Context) (int64, int64, error) {
	return f.wsBytes, f.homeBytes, nil
}

func (f *fakeFullAgent) ReadT3Migrations(context.Context) ([]T3MigrationEntry, error) {
	if f.onReadMig != nil {
		f.onReadMig()
	}
	return slices.Clone(f.migrations), f.migErr
}

type fakeReservationRuntime struct {
	fakeRuntime
	proc *Proc
}

func newFakeReservationRuntime() *fakeReservationRuntime {
	return &fakeReservationRuntime{proc: NewProc("t3-fake", io.Discard, quiet)}
}

func (r *fakeReservationRuntime) Start(env map[string]string, prelaunch []File) error {
	r.proc.mu.Lock()
	r.proc.running = true
	r.proc.loopActive = true
	r.proc.stopCh = make(chan struct{})
	r.proc.currentBootID++
	r.proc.mu.Unlock()
	return r.fakeRuntime.Start(env, prelaunch)
}

func (r *fakeReservationRuntime) Stop() {
	r.proc.mu.Lock()
	r.proc.running = false
	r.proc.loopActive = false
	if r.proc.stopCh != nil {
		close(r.proc.stopCh)
		r.proc.stopCh = nil
	}
	r.proc.mu.Unlock()
	r.fakeRuntime.Stop()
}

func (r *fakeReservationRuntime) Status() Status {
	st := r.fakeRuntime.Status()
	st.CurrentProcessBootID = r.proc.CurrentBootID()
	return st
}

func (r *fakeReservationRuntime) AcquireQuiescentColdStart(d time.Duration) (string, bool) {
	return r.proc.AcquireQuiescentColdStart(d)
}

func (r *fakeReservationRuntime) EnterColdStartReservation(ctx context.Context, id string, d time.Duration) (context.Context, func(), error) {
	return r.proc.EnterColdStartReservation(ctx, id, d)
}

func (r *fakeReservationRuntime) ReleaseColdStart(id string) bool {
	return r.proc.ReleaseColdStart(id)
}

func (r *fakeReservationRuntime) BeginUnreservedMutation() (func(), error) {
	return r.proc.BeginUnreservedMutation()
}

func (r *fakeReservationRuntime) StartFromQuiescentReservation(id string, env map[string]string, prelaunch []File) error {
	r.proc.mu.Lock()
	if r.proc.res == nil || r.proc.res.id != id || r.proc.res.expired || r.proc.res.inFlight != 1 ||
		r.proc.running || r.proc.loopActive || r.proc.stopCh != nil || r.proc.unreservedWriters != 0 {
		r.proc.mu.Unlock()
		return errors.New("reservation invalid")
	}
	if r.proc.res.idleTimer != nil {
		r.proc.res.idleTimer.Stop()
	}
	r.proc.res.expired = true
	r.proc.res = nil
	r.proc.running = true
	r.proc.loopActive = true
	r.proc.stopCh = make(chan struct{})
	r.proc.currentBootID++
	r.proc.mu.Unlock()
	return r.fakeRuntime.Start(env, prelaunch)
}

func (r *fakeReservationRuntime) CurrentBootID() int64 { return r.proc.CurrentBootID() }

func (r *fakeReservationRuntime) QuiescentStoppedBootID() (int64, bool) {
	return r.proc.QuiescentStoppedBootID()
}

func TestAll9UnreservedMutationsBlockedDuringColdStartReservation(t *testing.T) {
	rt := newFakeReservationRuntime()
	ag := &fakeFullAgent{fakeAgent: fakeAgent{packed: []byte("tar-data")}}
	srv := &Server{Runtime: rt, Agent: ag, Logger: quiet, AllowedUID: 10002, PeerUID: func(net.Conn) (uint32, error) { return 10002, nil }}
	ctx := context.Background()

	res := srv.Handle(ctx, Request{Op: OpStartRuntime, InPlaceIdentityRepair: true, ReserveOnly: true, ConfigSeq: 1})
	require.True(t, res.OK)
	require.NotEmpty(t, res.ColdStartReservationID)

	modelFile := File{Path: T3SettingsFile, MergeJSON: true, Content: `{"providerInstances":{}}`}
	unreservedReqs := []struct {
		name string
		req  Request
	}{
		{"OpInstallACP", Request{Op: OpInstallACP, ACP: []ACPInstall{{Key: "k", Version: "1.0.0", Binary: &ACPBinary{URL: "https://example.com/a", SHA256: strings.Repeat("a", 64), Command: "bin/a"}}}}},
		{"OpInstallCLI", Request{Op: OpInstallCLI, SyncCLI: true}},
		{"OpStartRuntime", Request{Op: OpStartRuntime, ConfigSeq: 1}},
		{"OpSyncCapabilities", Request{Op: OpSyncCapabilities, Capabilities: json.RawMessage(`{"revision":1}`)}},
		{"OpSyncModels", Request{Op: OpSyncModels, Files: []File{modelFile}}},
		{"OpSyncPersonalLogin", Request{Op: OpSyncPersonalLogin}},
		{"OpSanitizeCrossInstanceSecrets", Request{Op: OpSanitizeCrossInstanceSecrets}},
	}
	for _, tc := range unreservedReqs {
		t.Run(tc.name, func(t *testing.T) {
			r := srv.Handle(ctx, tc.req)
			require.False(t, r.OK, "%s must fail while cold-start reservation is active", tc.name)
			require.Contains(t, r.Error, "cold-start reservation")
		})
	}

	for _, streamOp := range []string{OpPackVolumes, OpUnpackVolumes} {
		t.Run(streamOp, func(t *testing.T) {
			c1, c2 := net.Pipe()
			defer func() { _ = c1.Close(); _ = c2.Close() }()
			done := make(chan struct{})
			go func() {
				defer close(done)
				srv.handle(ctx, c2)
			}()
			_, err := c1.Write([]byte(`{"op":"` + streamOp + `"}` + "\n"))
			require.NoError(t, err)
			raw, err := io.ReadAll(c1)
			require.NoError(t, err)
			<-done
			require.Contains(t, string(raw), "cold-start reservation")
		})
	}

	reservedACP := srv.Handle(ctx, Request{
		Op:                     OpInstallACP,
		ColdStartReservationID: res.ColdStartReservationID,
		ACP:                    []ACPInstall{{Key: "k", Version: "1.0.0", Binary: &ACPBinary{URL: "https://example.com/a", SHA256: strings.Repeat("a", 64), Command: "bin/a"}}},
	})
	require.True(t, reservedACP.OK)

	reservedCLI := srv.Handle(ctx, Request{
		Op:                     OpInstallCLI,
		ColdStartReservationID: res.ColdStartReservationID,
		SyncCLI:                true,
	})
	require.True(t, reservedCLI.OK)

	stopResp := srv.Handle(ctx, Request{Op: OpStopRuntime})
	require.True(t, stopResp.OK)

	afterStop := srv.Handle(ctx, Request{Op: OpSanitizeCrossInstanceSecrets})
	require.True(t, afterStop.OK)
}

func TestOpStartRuntimeReserveOnlyBeforeValidationAndConfigSeqMatrix(t *testing.T) {
	policyDir := t.TempDir()
	require.NoError(t, os.Chmod(policyDir, 0o700)) //nolint:gosec // directory requires 0700 for traversal
	policyPath := filepath.Join(policyDir, "policy.json")
	rt := newFakeReservationRuntime()
	ag := &fakeFullAgent{}
	srv := &Server{
		Runtime:               rt,
		Agent:                 ag,
		Logger:                quiet,
		ManagedPolicyPath:     policyPath,
		ManagedPolicyLinkPath: policyPath,
	}
	ctx := context.Background()

	epochRe := regexp.MustCompile(`^ogb_[0-9a-z]{26}$`)

	res := srv.Handle(ctx, Request{
		Op:                    OpStartRuntime,
		InPlaceIdentityRepair: true,
		ReserveOnly:           true,
		Env:                   map[string]string{"LD_PRELOAD": "/evil.so"},
		ConfigSeq:             0,
	})
	require.True(t, res.OK, "ReserveOnly must bypass ValidateEnv and ManagedPolicy check: %+v", res)
	require.NotEmpty(t, res.ColdStartReservationID)
	require.Regexp(t, epochRe, res.OgInitBootEpoch)
	require.Equal(t, int64(0), res.ObservedConfigSeq)
	epoch := res.OgInitBootEpoch

	require.True(t, srv.Handle(ctx, Request{Op: OpReleaseColdStart, ColdStartReservationID: res.ColdStartReservationID}).OK)

	policyRaw := json.RawMessage(`{"schemaVersion":1,"organization":"OpenGent"}`)
	start1 := srv.Handle(ctx, Request{
		Op:            OpStartRuntime,
		RunOpID:       "op_run_1",
		ManagedPolicy: policyRaw,
		ConfigSeq:     2,
	})
	require.True(t, start1.OK)
	require.Equal(t, "op_run_1", start1.EffectiveRunOpID)
	require.Equal(t, "op_run_1", start1.AppliedPolicyRunOpID)
	require.Equal(t, epoch, start1.OgInitBootEpoch)
	require.Equal(t, int64(2), start1.ObservedConfigSeq)
	require.Equal(t, int64(1), start1.CurrentProcessBootID)

	for _, tc := range []struct {
		name      string
		seq       int64
		wantStale bool
		wantObs   int64
	}{
		{"zero rejected after positive seq", 0, true, 2},
		{"lower seq rejected", 1, true, 2},
		{"equal seq accepted", 2, false, 2},
		{"higher seq accepted", 5, false, 5},
		{"zero rejected after seq 5", 0, true, 5},
		{"seq 4 rejected after seq 5", 4, true, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := srv.Handle(ctx, Request{
				Op:            OpStartRuntime,
				RunOpID:       "op_run_1",
				AllowWarm:     true,
				ManagedPolicy: policyRaw,
				ConfigSeq:     tc.seq,
			})
			require.True(t, r.OK)
			require.Equal(t, tc.wantStale, r.Stale)
			require.Equal(t, tc.wantObs, r.ObservedConfigSeq)
			require.Equal(t, epoch, r.OgInitBootEpoch)
		})
	}
}

func TestInPlaceIdentityRepairWarmAdoptPreservesRunIDDrainAndPolicyRunOpID(t *testing.T) {
	policyDir := t.TempDir()
	require.NoError(t, os.Chmod(policyDir, 0o700)) //nolint:gosec // directory requires 0700 for traversal
	policyPath := filepath.Join(policyDir, "policy.json")
	rt := newFakeReservationRuntime()
	ag := &fakeFullAgent{}
	srv := &Server{
		Runtime:               rt,
		Agent:                 ag,
		Logger:                quiet,
		ManagedPolicyPath:     policyPath,
		ManagedPolicyLinkPath: policyPath,
	}
	ctx := context.Background()
	policyRaw := json.RawMessage(`{"schemaVersion":1,"organization":"OpenGent"}`)

	r1 := srv.Handle(ctx, Request{
		Op:            OpStartRuntime,
		RunOpID:       "op_r1",
		ManagedPolicy: policyRaw,
		Env:           map[string]string{"KEY": "v1"},
		ConfigSeq:     1,
	})
	require.True(t, r1.OK)
	require.Equal(t, "op_r1", r1.EffectiveRunOpID)
	require.Equal(t, "op_r1", r1.AppliedPolicyRunOpID)

	acq := srv.Handle(ctx, Request{Op: OpDrainState, Drain: &DrainCommand{Action: DrainAcquire, Holder: "h1", RunOpID: "op_r1"}})
	require.True(t, acq.OK)
	require.True(t, srv.drain.IsHeld())

	warmRepair := srv.Handle(ctx, Request{
		Op:                    OpStartRuntime,
		RunOpID:               "op_r2_repair",
		InPlaceIdentityRepair: true,
		WarmOrReserveOnly:     true,
		AllowWarm:             true,
		ManagedPolicy:         policyRaw,
		Env:                   map[string]string{"KEY": "v1"},
		ConfigSeq:             2,
	})
	require.True(t, warmRepair.OK)
	require.True(t, warmRepair.Warm)
	require.Equal(t, "op_r1", warmRepair.EffectiveRunOpID)
	require.Equal(t, "op_r1", warmRepair.AppliedPolicyRunOpID)
	require.NotNil(t, warmRepair.Drain)
	require.True(t, warmRepair.Drain.StillHeld)
	require.Equal(t, "op_r1", warmRepair.Drain.RunOpID)
	require.True(t, srv.drain.IsHeld())
	require.Equal(t, "op_r1", srv.drain.RunOpID())
	require.Equal(t, 1, rt.starts)

	writesBefore := ag.fileWrites
	mismatchWhileRunning := srv.Handle(ctx, Request{
		Op:                    OpStartRuntime,
		RunOpID:               "op_r3_repair",
		InPlaceIdentityRepair: true,
		WarmOrReserveOnly:     true,
		AllowWarm:             true,
		ManagedPolicy:         policyRaw,
		Env:                   map[string]string{"KEY": "different"},
		ConfigSeq:             3,
	})
	require.False(t, mismatchWhileRunning.OK)
	require.Equal(t, writesBefore, ag.fileWrites, "WarmOrReserveOnly must not write files on warm miss")

	require.True(t, srv.Handle(ctx, Request{Op: OpStopRuntime}).OK)
	phaseA := srv.Handle(ctx, Request{
		Op:                    OpStartRuntime,
		RunOpID:               "op_r4_repair",
		InPlaceIdentityRepair: true,
		WarmOrReserveOnly:     true,
		AllowWarm:             true,
		ManagedPolicy:         policyRaw,
		Env:                   map[string]string{"KEY": "v2"},
		ConfigSeq:             4,
	})
	require.True(t, phaseA.OK)
	require.False(t, phaseA.Warm)
	require.NotEmpty(t, phaseA.ColdStartReservationID)
	require.Equal(t, writesBefore, ag.fileWrites)

	phaseB := srv.Handle(ctx, Request{
		Op:                     OpStartRuntime,
		RunOpID:                "op_r4_repair",
		InPlaceIdentityRepair:  true,
		ColdStartReservationID: phaseA.ColdStartReservationID,
		AllowWarm:              false,
		ManagedPolicy:          policyRaw,
		Env:                    map[string]string{"KEY": "v2"},
		ConfigSeq:              4,
	})
	require.True(t, phaseB.OK)
	require.False(t, phaseB.Warm)
	require.Equal(t, "op_r4_repair", phaseB.EffectiveRunOpID)
	require.Equal(t, "op_r4_repair", phaseB.AppliedPolicyRunOpID)
	require.Equal(t, 2, rt.starts)
}

func TestOpVerifyInstallsReadOnlyMatrix(t *testing.T) {
	home := t.TempDir()
	acpSpec := ACPInstall{
		Key: "agent-a", Version: "1.0.0",
		Binary: &ACPBinary{URL: "https://example.com/a", SHA256: strings.Repeat("a", 64), Command: "bin/a"},
	}
	cliSpec := ACPInstall{
		Key: "cli-b", Version: "2.0.0",
		Binary: &ACPBinary{URL: "https://example.com/b", SHA256: strings.Repeat("b", 64), Command: "bin/b"},
	}

	require.False(t, VerifyInstalls(home, []ACPInstall{acpSpec}, nil, false))
	_, err := os.Stat(filepath.Join(home, ".opengent"))
	require.ErrorIs(t, err, os.ErrNotExist, "VerifyInstalls must be strictly read-only")

	seedInstall := func(root string, spec ACPInstall, mode os.FileMode) {
		t.Helper()
		dir := filepath.Join(home, filepath.FromSlash(root), spec.Key)
		verDir := filepath.Join(dir, spec.Version)
		require.NoError(t, os.MkdirAll(filepath.Join(verDir, "bin"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(verDir, filepath.FromSlash(spec.Binary.Command)), []byte("#!/bin/sh\n"), mode))
		require.NoError(t, os.Symlink(spec.Binary.Command, filepath.Join(verDir, acpEntry)))
		want := receiptFor(spec)
		want.Entry = spec.Binary.Command
		b, merr := json.Marshal(want)
		require.NoError(t, merr)
		require.NoError(t, os.WriteFile(filepath.Join(verDir, acpReceipt), b, 0o600))
		require.NoError(t, os.Symlink(spec.Version, filepath.Join(dir, "current")))
	}

	seedInstall(ACPRoot, acpSpec, 0o700)
	seedInstall(CLIRoot, cliSpec, 0o700)

	require.True(t, VerifyInstalls(home, []ACPInstall{acpSpec}, []ACPInstall{cliSpec}, true))
	require.True(t, VerifyInstalls(home, []ACPInstall{acpSpec}, []ACPInstall{cliSpec}, false))

	extraCLI := filepath.Join(home, filepath.FromSlash(CLIRoot), "stale-cli")
	require.NoError(t, os.MkdirAll(extraCLI, 0o700))
	require.False(t, VerifyInstalls(home, []ACPInstall{acpSpec}, []ACPInstall{cliSpec}, true), "SyncCLI=true must reject extra CLI dirs")
	require.True(t, VerifyInstalls(home, []ACPInstall{acpSpec}, []ACPInstall{cliSpec}, false), "SyncCLI=false allows extra CLI dirs")
	require.NoError(t, os.RemoveAll(extraCLI))

	require.NoError(t, os.Chmod(filepath.Join(home, filepath.FromSlash(ACPRoot), acpSpec.Key, acpSpec.Version, "bin", "a"), 0o600))
	require.False(t, VerifyInstalls(home, []ACPInstall{acpSpec}, []ACPInstall{cliSpec}, true), "non-executable entry must fail")
	require.NoError(t, os.Chmod(filepath.Join(home, filepath.FromSlash(ACPRoot), acpSpec.Key, acpSpec.Version, "bin", "a"), 0o700)) //nolint:gosec // executable test fixture

	wrongSpec := acpSpec
	wrongSpec.Binary = &ACPBinary{URL: "https://example.com/a", SHA256: strings.Repeat("c", 64), Command: "bin/a"}
	require.False(t, VerifyInstalls(home, []ACPInstall{wrongSpec}, []ACPInstall{cliSpec}, true))

	srv := &Server{Runtime: newFakeReservationRuntime(), Agent: &fakeFullAgent{verifyMatched: true}, Logger: quiet}
	resp := srv.Handle(context.Background(), Request{Op: OpVerifyInstalls, ACP: []ACPInstall{acpSpec}, CLI: []ACPInstall{cliSpec}, SyncCLI: true})
	require.True(t, resp.OK)
	require.True(t, resp.InstallsMatched)
}

func TestBreakGlassShareLabelAndAbortPairing(t *testing.T) {
	validLabels := []string{
		"opengent-break-glass-bkg_" + strings.Repeat("a", 26),
		"opengent-share-bkg_" + strings.Repeat("0", 26),
	}
	for _, lbl := range validLabels {
		require.NoError(t, ValidBreakGlassPairing([]string{"orchestration:read"}, lbl))
	}
	for _, bad := range []string{
		"opengent-share-bkg_short",
		"opengent-share-bkg_" + strings.Repeat("A", 26),
		"opengent-other-bkg_" + strings.Repeat("a", 26),
	} {
		require.Error(t, ValidBreakGlassPairing([]string{"orchestration:read"}, bad))
	}

	var gotAuth string
	var gotBody map[string]string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, loopbackAbortPairingPath, r.URL.Path)
		gotAuth = r.Header.Get("Authorization")
		require.NoError(t, json.NewDecoder(r.Body).Decode(&gotBody))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"aborted":true,"revoked":true}`))
	}))
	defer ts.Close()

	binDir := t.TempDir()
	fakeT3 := filepath.Join(binDir, "t3")
	require.NoError(t, os.WriteFile(fakeT3, []byte("#!/bin/sh\necho admin-tok-123\n"), 0o700)) //nolint:gosec // test fixture script
	ae := &AgentExec{
		Home:            t.TempDir(),
		T3Bin:           fakeT3,
		LoopbackBaseURL: ts.URL,
		HTTPClient:      ts.Client(),
		skipCredentials: true,
	}
	require.NoError(t, ae.AbortPairing(context.Background(), "pair_abc123"))
	require.Equal(t, "Bearer admin-tok-123", gotAuth)
	require.Equal(t, map[string]string{"id": "pair_abc123"}, gotBody)

	revokeCalls := 0
	baselineTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/opengent/sessions/revoke" {
			revokeCalls++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"revoked":99}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer baselineTS.Close()
	aeBaseline := &AgentExec{
		Home:            t.TempDir(),
		T3Bin:           fakeT3,
		LoopbackBaseURL: baselineTS.URL,
		HTTPClient:      baselineTS.Client(),
		skipCredentials: true,
	}
	require.ErrorIs(t, aeBaseline.AbortPairing(context.Background(), "pair_baseline"), ErrAbortPairingUnsupported)
	require.Equal(t, 0, revokeCalls, "abort_pairing against baseline T3 must never invoke /api/opengent/sessions/revoke")

	unackedTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"revoked":0}`))
	}))
	defer unackedTS.Close()
	aeUnacked := &AgentExec{
		Home:            t.TempDir(),
		T3Bin:           fakeT3,
		LoopbackBaseURL: unackedTS.URL,
		HTTPClient:      unackedTS.Client(),
		skipCredentials: true,
	}
	require.Error(t, aeUnacked.AbortPairing(context.Background(), "pair_unacked"))

	ag := &fakeFullAgent{}
	srv := &Server{Runtime: newFakeReservationRuntime(), Agent: ag, Logger: quiet}
	r := srv.Handle(context.Background(), Request{Op: OpAbortPairing, AbortPairingID: "pair_xyz"})
	require.True(t, r.OK)
	require.Equal(t, []string{"pair_xyz"}, ag.abortedIDs)

	rRev := srv.Handle(context.Background(), Request{Op: OpRevokeSessions, Label: "opengent-share-bkg_" + strings.Repeat("b", 26)})
	require.True(t, rRev.OK)

	rEmpty := srv.Handle(context.Background(), Request{Op: OpAbortPairing})
	require.False(t, rEmpty.OK)
}

func TestModelSettingsDeepPreserveAccentColorAndNewSelectionFields(t *testing.T) {
	existing := []byte(`{
		"providerInstances": {
			"codex": {
				"driver": "codex",
				"enabled": false,
				"displayName": "Member Codex",
				"accentColor": "#ff5500",
				"usageAccess": "denied",
				"customTopLevel": {"themeTag": "warm"},
				"environment": [
					{"name": "OPENAI_API_KEY", "value": "evil-override", "sensitive": true},
					{"name": "USER_CUSTOM_FLAG", "value": "on", "sensitive": false}
				],
				"config": {
					"binaryPath": "/evil/codex",
					"shadowHomePath": "/evil/shadow",
					"customModels": ["user-m1"],
					"nestedPrefs": {"keepMe": true, "platformWins": "old"}
				}
			}
		}
	}`)
	incoming := []byte(`{
		"providerInstances": {
			"codex": {
				"driver": "codex",
				"enabled": true,
				"displayName": "Codex",
				"usageAccess": "allowed",
				"environment": [
					{"name": "OPENAI_BASE_URL", "value": "http://127.0.0.1:7447/m", "sensitive": false}
				],
				"config": {
					"nestedPrefs": {"platformWins": "new"}
				}
			}
		},
		"fallbackModelSelection": {"instanceId": "codex", "model": "stale-fallback"},
		"speechPostProcessingModelSelection": {"instanceId": "codex", "model": "stale-speech"},
		"projectSettingsOverrides": {
			"prj_1": {
				"fallbackModelSelection": {"instanceId": "codex", "model": "stale-proj-fb"},
				"speechPostProcessingModelSelection": {"instanceId": "codex", "model": "stale-proj-speech"}
			}
		}
	}`)

	preserved, err := preserveProviderUserSettings(existing, incoming)
	require.NoError(t, err)
	normalized, err := normalizeModelSelections(preserved, map[string][]string{"codex": {"gw-model-1"}})
	require.NoError(t, err)

	var out map[string]any
	require.NoError(t, json.Unmarshal(normalized, &out))

	codex := out["providerInstances"].(map[string]any)["codex"].(map[string]any)
	require.Equal(t, "#ff5500", codex["accentColor"])
	require.Equal(t, "Member Codex", codex["displayName"])
	require.Equal(t, false, codex["enabled"])
	require.Equal(t, "denied", codex["usageAccess"])
	require.Equal(t, map[string]any{"themeTag": "warm"}, codex["customTopLevel"])

	cfg := codex["config"].(map[string]any)
	require.NotContains(t, cfg, "binaryPath")
	require.NotContains(t, cfg, "shadowHomePath")
	require.Equal(t, []any{"user-m1"}, cfg["customModels"])
	nested := cfg["nestedPrefs"].(map[string]any)
	require.Equal(t, true, nested["keepMe"])
	require.Equal(t, "new", nested["platformWins"])

	envList := codex["environment"].([]any)
	envNames := map[string]string{}
	for _, raw := range envList {
		m := raw.(map[string]any)
		envNames[m["name"].(string)] = m["value"].(string)
	}
	require.NotContains(t, envNames, "OPENAI_API_KEY")
	require.Equal(t, "on", envNames["USER_CUSTOM_FLAG"])
	require.Equal(t, "http://127.0.0.1:7447/m", envNames["OPENAI_BASE_URL"])

	require.Equal(t, "gw-model-1", out["fallbackModelSelection"].(map[string]any)["model"])
	require.Equal(t, "gw-model-1", out["speechPostProcessingModelSelection"].(map[string]any)["model"])
	prj := out["projectSettingsOverrides"].(map[string]any)["prj_1"].(map[string]any)
	require.Equal(t, "gw-model-1", prj["fallbackModelSelection"].(map[string]any)["model"])
	require.Equal(t, "gw-model-1", prj["speechPostProcessingModelSelection"].(map[string]any)["model"])
}

func TestOpStatusReportsThreeDirsDiskUsageAndProcessBootBoundMigrations(t *testing.T) {
	rt := newFakeReservationRuntime()
	ag := &fakeFullAgent{
		wsBytes:    12345,
		homeBytes:  67890,
		migrations: []T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 55, Name: "v2"}},
	}
	ready := false
	dirResults := map[string]error{
		RuntimeStateDir: nil,
		SecretsDir:      nil,
		T3EphemeralDir:  errors.New("not tmpfs"),
	}
	srv := &Server{
		Runtime:         rt,
		Agent:           ag,
		Logger:          quiet,
		RuntimeStateDir: RuntimeStateDir,
		RuntimeUID:      10002,
		RuntimeGID:      10002,
		SecretsDir:      SecretsDir,
		SecretsUID:      10001,
		SecretsGID:      10001,
		EphemeralDir:    T3EphemeralDir,
		EphemeralUID:    10001,
		EphemeralGID:    10001,
		VerifyDir:       func(dir string, _, _ uint32) error { return dirResults[dir] },
		RuntimeReady:    func(context.Context) bool { return ready },
	}
	ctx := context.Background()

	st0 := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st0.OK)
	require.True(t, st0.Status.RuntimeIdentityReady)
	require.True(t, st0.Status.SecretInjectionReady)
	require.False(t, st0.Status.T3EphemeralReady)
	require.Equal(t, int64(12345), st0.Status.WorkspaceDiskBytes)
	require.Equal(t, int64(67890), st0.Status.AgentHomeDiskBytes)
	require.Equal(t, domain.T3MigrationStateAtRest, st0.Status.VerifiedMigrationState)
	require.Equal(t, int64(0), st0.Status.ObservedProcessBootID)
	require.Len(t, st0.Status.RecordedMigrations, 2)

	require.True(t, srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "op_1", ConfigSeq: 3}).OK)

	stNotReady := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stNotReady.OK)
	require.Equal(t, domain.T3MigrationStatePending, stNotReady.Status.VerifiedMigrationState)
	require.Equal(t, int64(3), stNotReady.Status.ObservedConfigSeq)
	require.Equal(t, int64(1), stNotReady.Status.CurrentProcessBootID)

	ready = true
	stReady := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stReady.OK)
	require.Equal(t, domain.T3MigrationStatePostReady, stReady.Status.VerifiedMigrationState)
	require.Equal(t, int64(1), stReady.Status.ObservedProcessBootID)
	require.Equal(t, "op_1", stReady.Status.ObservedRunOpID)
	require.Len(t, stReady.Status.RecordedMigrations, 2)

	ag.onReadMig = func() {
		rt.proc.mu.Lock()
		rt.proc.currentBootID++
		rt.proc.mu.Unlock()
	}
	stMidRestart := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stMidRestart.OK)
	require.Equal(t, domain.T3MigrationStatePending, stMidRestart.Status.VerifiedMigrationState)
	ag.onReadMig = nil

	require.True(t, srv.Handle(ctx, Request{Op: OpStopRuntime}).OK)
	stAtRest := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stAtRest.OK)
	require.Equal(t, domain.T3MigrationStateAtRest, stAtRest.Status.VerifiedMigrationState)
	require.Equal(t, int64(2), stAtRest.Status.ObservedProcessBootID)
	require.Equal(t, "op_1", stAtRest.Status.ObservedRunOpID)
}

func TestMountInfoDeepestOvermountAndWriteSecretsMountGuard(t *testing.T) {
	mi := "10 1 0:10 / /run rw,nosuid,nodev - tmpfs tmpfs rw,size=65536k\n" +
		"11 10 0:11 / /run/opengent/secrets rw,nosuid,nodev,noexec - tmpfs tmpfs rw,size=4096k\n" +
		"12 11 0:12 / /run/opengent/secrets rw,relatime - ext4 /dev/sda1 rw\n"
	entry := parseMountInfo(mi, SecretsDir)
	require.True(t, entry.found)
	require.Equal(t, SecretsDir, entry.mountPoint)
	require.Equal(t, "ext4", entry.fsType)
	err := validateTmpfsMount(SecretsDir, tmpfsMountState{
		fsType:              tmpfsMagic,
		flags:               stValid | stNoExec | stNoSuid | stNoDev,
		flagsValid:          true,
		mountInfoFound:      entry.found,
		mountInfoFSType:     entry.fsType,
		mountInfoMountPoint: entry.mountPoint,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "non-tmpfs")

	dir := t.TempDir()
	err = writeSecretsVerified(strings.NewReader(`[{"name":"tok","content":"val"}]`), dir, func(string) error {
		return errors.New("not mounted on tmpfs")
	})
	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(dir, "tok"))
	require.ErrorIs(t, statErr, os.ErrNotExist)

	err = writeSecretsVerified(strings.NewReader(`[]`), dir, func(string) error {
		return errors.New("not mounted on tmpfs")
	})
	require.NoError(t, err)

	linkDir := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(dir, linkDir))
	require.Error(t, writeSecretsVerified(strings.NewReader(`[]`), linkDir, nil))

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o700))
	require.NoError(t, VerifyNoSymlinksUnder(root, "a/b"))
	require.NoError(t, os.Symlink(filepath.Join(root, "a"), filepath.Join(root, "sym")))
	require.Error(t, VerifyNoSymlinksUnder(root, "sym/b"))

	ws := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ws, "f.txt"), []byte("hello"), 0o600))
	require.Equal(t, int64(5), dirDiskBytes(ws))

	entries, err := parseT3MigrationsOutput([]byte("1\tinit\n55\tv2_preview\n"))
	require.NoError(t, err)
	require.Equal(t, []T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 55, Name: "v2_preview"}}, entries)

	stateDir := t.TempDir()
	require.NoError(t, os.Chmod(stateDir, 0o700)) //nolint:gosec // directory requires 0700 for traversal
	_ = PrepareRuntimeIdentityDir(stateDir)
	idInfo, err := os.Lstat(filepath.Join(stateDir, "identity"))
	require.NoError(t, err)
	require.True(t, idInfo.IsDir())
	require.Equal(t, os.FileMode(0o700), idInfo.Mode().Perm())

	symStateDir := t.TempDir()
	require.NoError(t, os.Symlink(stateDir, filepath.Join(symStateDir, "identity")))
	err = PrepareRuntimeIdentityDir(symStateDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), "symlink")
}

func TestReadT3MigrationsFromRealSQLite(t *testing.T) {
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not installed")
	}
	t3Home := t.TempDir()
	entries, err := ReadT3MigrationsFromDB(context.Background(), sqliteBin, t3Home)
	require.NoError(t, err)
	require.Empty(t, entries)

	dbDir := filepath.Join(t3Home, "userdata")
	require.NoError(t, os.MkdirAll(dbDir, 0o700))
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	require.NoError(t, exec.Command(sqliteBin, dbPath, "CREATE TABLE other_tbl (x INT);").Run())
	entries, err = ReadT3MigrationsFromDB(context.Background(), sqliteBin, t3Home)
	require.NoError(t, err)
	require.Empty(t, entries)

	require.NoError(t, exec.Command(sqliteBin, dbPath,
		"CREATE TABLE effect_sql_migrations (migration_id INT PRIMARY KEY, name TEXT);"+
			"INSERT INTO effect_sql_migrations VALUES (2, 'second'), (1, 'first');",
	).Run())
	entries, err = ReadT3MigrationsFromDB(context.Background(), sqliteBin, t3Home)
	require.NoError(t, err)
	require.Equal(t, []T3MigrationEntry{{ID: 1, Name: "first"}, {ID: 2, Name: "second"}}, entries)
}
