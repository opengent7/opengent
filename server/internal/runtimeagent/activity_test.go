package runtimeagent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

func fakeT3(t *testing.T, snapshot string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == runtimeActivityPath {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		if r.URL.Path != "/api/orchestration/shell" || r.Header.Get(orchestrationProtocolHeader) != orchestrationProtocolVersion {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer reader-2" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, snapshot)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestActivityFromPlatformEndpoint(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != runtimeActivityPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer reader-2" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{
			"version": 1,
			"known": true,
			"activeRuns": 2,
			"queuedRuns": 1,
			"backgroundTasks": 3,
			"outstandingEffects": 1,
			"activeWorkflows": 1,
			"activeScheduledTasks": 1,
			"terminalSubprocesses": 2,
			"pendingApprovalSince": "2026-10-12T08:01:00Z",
			"latestPendingApprovalAt": "2026-10-12T08:05:00Z",
			"nextScheduledRunAt": "2026-10-12T09:00:00Z",
			"lastWorkEndedAt": "2026-10-12T08:10:00Z",
			"reasons": ["active_run", "background_task"]
		}`)
	}))
	t.Cleanup(srv.Close)
	init := &fakeInit{}
	r := &activityReader{init: init, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), procRoot: t.TempDir(), client: srv.Client()}
	a := r.read(context.Background())
	if !a.Known || a.Coverage != 2 || a.ActiveRuns != 2 || a.QueuedRuns != 1 || a.BackgroundTasks != 3 ||
		a.OutstandingEffects != 1 || a.ActiveWorkflows != 1 || a.ActiveScheduledTasks != 1 || a.TerminalProcesses != 2 {
		t.Fatalf("unexpected platform activity: %+v", a)
	}
	wantEarliest := time.Date(2026, 10, 12, 8, 1, 0, 0, time.UTC)
	wantLatest := time.Date(2026, 10, 12, 8, 5, 0, 0, time.UTC)
	wantNext := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	wantEnded := time.Date(2026, 10, 12, 8, 10, 0, 0, time.UTC)
	if a.PendingApprovalSince == nil || !a.PendingApprovalSince.Equal(wantEarliest) ||
		a.LatestPendingApprovalAt == nil || !a.LatestPendingApprovalAt.Equal(wantLatest) ||
		a.NextScheduledRunAt == nil || !a.NextScheduledRunAt.Equal(wantNext) ||
		a.LastWorkEndedAt == nil || !a.LastWorkEndedAt.Equal(wantEnded) {
		t.Fatalf("unexpected timestamps: %+v", a)
	}
	if calls.Load() != 2 || init.tokens != 2 {
		t.Fatalf("token renewal: tokens %d, calls %d", init.tokens, calls.Load())
	}
}

func TestActivityFromOrchestrationState(t *testing.T) {
	snapshot := `{"schemaVersion":1,"snapshotSequence":4,"projects":[],"archivedThreads":[],"threads":[
		{"id":"t1","activeRunId":"run-1","status":"running","pendingRuntimeRequest":null},
		{"id":"t2","activeRunId":null,"status":"waiting","pendingRuntimeRequest":{"id":"rq","kind":"approval","createdAt":"2026-10-12T08:05:00Z"}},
		{"id":"t3","activeRunId":null,"status":"waiting","pendingRuntimeRequest":{"id":"rq2","kind":"approval","createdAt":"2026-10-12T08:01:00Z"}},
		{"id":"t4","activeRunId":null,"status":"idle","pendingBackgroundTasks":[{"taskId":"bg-1"},{"taskId":"bg-user","needsUserAction":true}],"runningSubagentCount":2,"latestRunCompletedAt":"2026-10-12T08:12:00Z"},
		{"id":"t5","activeRunId":null,"status":"queued","pendingRuntimeRequest":null},
		{"id":"t6","activeRunId":null,"status":"idle","activityRunStatus":"running","pendingRuntimeRequest":null},
		{"id":"t7","activeRunId":null,"status":"waiting","pendingRuntimeRequest":null}]}`
	srv, calls := fakeT3(t, snapshot)
	init := &fakeInit{}
	r := &activityReader{init: init, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), procRoot: t.TempDir(), client: srv.Client()}
	a := r.read(context.Background())
	wantEarliest := time.Date(2026, 10, 12, 8, 1, 0, 0, time.UTC)
	wantLatest := time.Date(2026, 10, 12, 8, 5, 0, 0, time.UTC)
	wantEnded := time.Date(2026, 10, 12, 8, 12, 0, 0, time.UTC)
	// t1 (activeRunId) + t6 (runless activityRunStatus=running) + t7 (waiting without approval) = 3 active runs.
	if !a.Known || a.ActiveRuns != 3 || a.QueuedRuns != 1 || a.BackgroundTasks != 2 ||
		a.PendingApprovalSince == nil || !a.PendingApprovalSince.Equal(wantEarliest) ||
		a.LatestPendingApprovalAt == nil || !a.LatestPendingApprovalAt.Equal(wantLatest) ||
		a.LastWorkEndedAt == nil || !a.LastWorkEndedAt.Equal(wantEnded) {
		t.Fatalf("activity: %+v", a)
	}
	if init.tokens != 2 || calls.Load() != 2 {
		t.Fatalf("token renewal: tokens %d, calls %d", init.tokens, calls.Load())
	}
	r.read(context.Background())
	if init.tokens != 2 {
		t.Fatalf("the reader token must be reused: %d", init.tokens)
	}
}

func TestActivityFailsClosedOnScheduledRunQueryError(t *testing.T) {
	srv, _ := fakeT3(t, `{"threads":[]}`)
	init := &failingScheduledInit{fakeInit: &fakeInit{}}
	r := &activityReader{init: init, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), procRoot: t.TempDir(), client: srv.Client()}
	if a := r.read(context.Background()); a.Known {
		t.Fatalf("scheduled run SQLite failure must fail closed: %+v", a)
	}
}

type failingScheduledInit struct{ *fakeInit }

func (f *failingScheduledInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	if req.Op == oginit.OpNextScheduledRun {
		return &oginit.Response{OK: false, Error: "sqlite database is locked"}, nil
	}
	return f.fakeInit.Do(ctx, req)
}

func TestActivityUnknownWhenRuntimeUnreadable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	r := &activityReader{init: &fakeInit{}, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), procRoot: t.TempDir(), client: srv.Client()}
	if a := r.read(context.Background()); a.Known {
		t.Fatalf("unreadable runtime must be unknown: %+v", a)
	}
}

func writeProc(t *testing.T, root string, pid, comm string, uid, pgrp, tty, tpgid int) {
	t.Helper()
	writeProcFull(t, root, pid, comm, 'S', 1, uid, pgrp, 1, tty, tpgid, 0, "")
}

func writeProcFull(t *testing.T, root string, pid, comm string, state byte, ppid, uid, pgrp, sid, tty, tpgid int, cpuTicks uint64, cmdline string) {
	t.Helper()
	dir := filepath.Join(root, pid)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	stat := pid + " (" + comm + ") " + string(state) + " " + itoa(ppid) + " " + itoa(pgrp) + " " + itoa(sid) + " " +
		itoa(tty) + " " + itoa(tpgid) + " 4194304 0 0 0 0 " + strconv.FormatUint(cpuTicks, 10) + " 0"
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o600); err != nil {
		t.Fatal(err)
	}
	status := "Name:\t" + comm + "\nUid:\t" + itoa(uid) + "\t" + itoa(uid) + "\t" + itoa(uid) + "\t" + itoa(uid) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o600); err != nil {
		t.Fatal(err)
	}
	if cmdline != "" {
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestTerminalForegroundProcesses(t *testing.T) {
	root := t.TempDir()
	const pts = 34816
	writeProcFull(t, root, "1", "og-init", 'S', 0, 0, 1, 1, 0, -1, 0, "og-init\x00")                                    // PID 1 must NOT hide orphaned user jobs
	writeProc(t, root, "100", "bash", 10001, 100, pts, 100)                                                             // idle interactive shell
	writeProcFull(t, root, "101", "zsh", 'S', 1, 10001, 101, 101, pts, 101, 0, "zsh\x00-o\x00nopromptsp\x00")           // T3 idle zsh -o nopromptsp (ignored)
	writeProcFull(t, root, "102", "bash", 'S', 1, 10001, 102, 102, pts, 102, 0, "bash\x00--rcfile\x00/etc/profile\x00") // idle bash --rcfile (ignored)
	writeProc(t, root, "200", "bash", 10001, 200, pts+1, 210)                                                           // shell owning foreground job
	writeProc(t, root, "210", "npm test", 10001, 210, pts+1, 210)                                                       // foreground job (#1)
	writeProc(t, root, "211", "node", 10001, 210, pts+1, 210)                                                           // foreground job child (#2)
	writeProc(t, root, "300", "sleep", 10001, 300, pts+2, 310)                                                          // PTY background job `sleep &` (#3)
	writeProc(t, root, "400", "t3", 10001, 400, 0, -1)                                                                  // supervised daemon
	writeProcFull(t, root, "401", "node", 'S', 400, 10001, 401, 400, 0, -1, 10, "node\x00lsp\x00")                      // idle child under t3 (ignored)
	writeProc(t, root, "500", "make", 0, 500, pts+3, 500)                                                               // root uid (ignored for agentUID=10001)
	writeProc(t, root, "600", "python (x) y", 10001, 600, pts+4, 600)                                                   // foreground job (#4)
	writeProcFull(t, root, "700", "bash", 'S', 100, 10001, 700, 100, pts, 700, 0, "bash\x00build.sh\x00")               // script (#5)
	writeProcFull(t, root, "701", "bash", 'S', 100, 10001, 701, 100, pts, 701, 0, "bash\x00-lc\x00sleep 60\x00")        // -lc command (#6)
	writeProcFull(t, root, "750", "defunct", 'Z', 100, 10001, 750, 100, pts, 750, 0, "")                                // zombie (ignored)
	writeProcFull(t, root, "800", "python3", 'R', 1, 10001, 800, 800, 0, -1, 50, "python3\x00train.py\x00")             // orphan adopted by PID 1 og-init (#7)
	if err := os.MkdirAll(filepath.Join(root, "self"), 0o750); err != nil {
		t.Fatal(err)
	}
	r := &activityReader{procRoot: root, agentUID: 10001}
	// Counted for uid 10001: 210, 211, 300 (PTY bg), 600, 700 (bash build.sh), 701 (bash -lc), 800 (detached running python3 under PID 1) = 7.
	if n, err := r.terminalProcesses(context.Background()); err != nil || n != 7 {
		t.Fatalf("terminal processes: got %d err=%v, want 7", n, err)
	}
	r.agentUID = -1
	if n, err := r.terminalProcesses(context.Background()); err != nil || n != 8 {
		t.Fatalf("without uid filter: got %d err=%v, want 8", n, err)
	}
}

func TestActivityUnknownWhenProcUnreadable(t *testing.T) {
	srv, _ := fakeT3(t, `{"threads":[]}`)
	r := &activityReader{
		init: &fakeInit{}, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"),
		procRoot: filepath.Join(t.TempDir(), "missing"), client: srv.Client(),
	}
	if a := r.read(context.Background()); a.Known {
		t.Fatalf("unreadable proc must keep the instance active: %+v", a)
	}

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "100"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.procRoot = root
	if a := r.read(context.Background()); a.Known {
		t.Fatalf("systematically unreadable process files must keep the instance active: %+v", a)
	}
}

func TestActivityEndpointIsPlatformOnly(t *testing.T) {
	h := start(t)
	pc, nc := h.platformCert(t), h.nodeCert(t)
	resp, err := h.http(&pc).Get("https://" + h.ctl + "/v1/activity")
	if err != nil {
		t.Fatal(err)
	}
	var a Activity
	_ = json.NewDecoder(resp.Body).Decode(&a)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || a.Known {
		t.Fatalf("activity: %d %+v", resp.StatusCode, a)
	}
	resp, err = h.http(&nc).Get("https://" + h.ctl + "/v1/activity")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("node certificate must be rejected: %d", resp.StatusCode)
	}
}

func TestDrainIfIdleRollsBackOnLocalProcessOrBusyT3(t *testing.T) {
	var t3Busy atomic.Bool
	var undrains atomic.Int32
	t3Busy.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/opengent/drain-if-idle":
			if t3Busy.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"draining": false, "drained": false, "settled": false, "busy": true,
					"activity": map[string]any{"version": 1, "known": true, "activeRuns": 1},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"draining": true, "drained": true, "settled": true, "busy": false,
				"activity": map[string]any{"version": 1, "known": true, "nextScheduledRunAt": "2026-10-12T10:00:00Z"},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/opengent/drain":
			undrains.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	init := &fakeInitWithDrain{fakeInit: &fakeInit{running: true}}
	_, _ = init.drain.StartRun("op_1")
	root := t.TempDir()
	reader := &activityReader{init: init, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), procRoot: root, agentUID: 10001, client: srv.Client()}
	dr := &drainer{init: init, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), timeout: time.Second, client: srv.Client()}

	// 1. Busy in T3: never undrains T3 (T3 never closed gate), rolls back og-init holder.
	res, err := dr.drainIfIdle(context.Background(), "idle:h1", "op_1", reader, func() int { return 0 })
	if err != nil || res.Drained || !res.Busy || res.Activity.ActiveRuns != 1 {
		t.Fatalf("expected busy T3 rejection: res=%+v err=%v", res, err)
	}
	if undrains.Load() != 0 {
		t.Fatalf("expected 0 T3 undrains when T3 stayed open, got %d", undrains.Load())
	}

	// 2. Idle in T3 but active IDE connection: must roll back T3 drain + og-init holder.
	t3Busy.Store(false)
	res, err = dr.drainIfIdle(context.Background(), "idle:h2", "op_1", reader, func() int { return 1 })
	if err != nil || res.Drained || !res.Busy || res.Activity.IDEConnections != 1 {
		t.Fatalf("expected IDE busy rejection: res=%+v err=%v", res, err)
	}
	if undrains.Load() != 1 {
		t.Fatalf("expected 1 T3 undrain when local IDE was active, got %d", undrains.Load())
	}

	// 3. Completely idle: drains cleanly and preserves NextScheduledRunAt.
	res, err = dr.drainIfIdle(context.Background(), "idle:h3", "op_1", reader, func() int { return 0 })
	if err != nil || !res.Drained || res.Busy || !res.Settled || res.Activity.NextScheduledRunAt == nil {
		t.Fatalf("expected clean conditional drain: res=%+v err=%v", res, err)
	}
}

func TestActivityFallsBackOnOldT3HTMLCatchAll(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case runtimeActivityPath:
			// 旧版 T3 的静态通配路由会为未知路径返回 200 text/html。
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, "<!doctype html><html><body>T3</body></html>")
		case "/api/orchestration/shell":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"threads":[{"id":"t1","activeRunId":"run_1"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	init := &fakeInitWithDrain{fakeInit: &fakeInit{running: true}}
	r := &activityReader{init: init, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), procRoot: t.TempDir(), client: srv.Client()}
	got := r.read(context.Background())
	if !got.Known || got.Coverage != 1 || got.ActiveRuns != 1 {
		t.Fatalf("HTML catch-all from old T3 must fall back to shell snapshot: %+v", got)
	}
}

func TestDrainIfIdleFlagsRollbackPendingWhenUndrainFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/opengent/drain-if-idle":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(t3DrainIfIdleStatus{
				Draining: true, Drained: true, Settled: true,
				Activity: t3ActivityPayload{Version: 1, Known: true},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/opengent/drain":
			http.Error(w, "t3 undrain failed", http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	init := &fakeInitWithDrain{fakeInit: &fakeInit{running: true}}
	_, _ = init.drain.StartRun("op_1")
	dr := &drainer{init: init, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), timeout: time.Second, client: srv.Client()}
	reader := &activityReader{init: init, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), procRoot: t.TempDir(), client: srv.Client()}
	res, err := dr.drainIfIdle(context.Background(), "idle:op_rb", "op_1", reader, func() int { return 1 })
	if err != nil {
		t.Fatal(err)
	}
	if res.Drained || !res.Busy || !res.RollbackPending {
		t.Fatalf("failed undrain rollback must set RollbackPending=true: %+v", res)
	}
}

func TestDrainerClearsHeldAfterUndrainLockedAndLeaseExpiry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/opengent/drain":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"settled":true,"runningEffects":0,"effectsDue":false}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/opengent/drain":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	initClient := &fakeInitWithDrain{fakeInit: &fakeInit{running: true}}
	_, _ = initClient.drain.StartRun("run-1")
	d := &drainer{
		init:        initClient,
		runtimeAddr: strings.TrimPrefix(srv.URL, "http://"),
		client:      srv.Client(),
		timeout:     time.Second,
	}
	if _, err := d.drain(context.Background(), "idle:snap_warm", "run-1"); err != nil {
		t.Fatal(err)
	}
	if !d.isDraining() {
		t.Fatal("expected drainer to report draining after drain()")
	}
	if err := d.undrainLocked(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.isDraining() {
		t.Fatal("undrainLocked (warm resume after snapshot) must clear held drain flag so IDE preview is allowed")
	}

	// Lease expiry also clears draining even without an explicit undrain.
	d.heldUntil.Store(time.Now().Add(-time.Second).UnixNano())
	if d.isDraining() {
		t.Fatal("expired drain lease must not report draining")
	}
}

type fakeInitWithDrain struct{ *fakeInit }

func (f *fakeInitWithDrain) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	if req.Op == oginit.OpIssueDrainSession {
		return &oginit.Response{OK: true, Token: "drain-token"}, nil
	}
	return f.fakeInit.Do(ctx, req)
}
