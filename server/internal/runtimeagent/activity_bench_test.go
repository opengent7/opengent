package runtimeagent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeBenchProcStat(tb testing.TB, root string, pid int, comm string, state byte, ppid, uid, tty int, cpuTicks, startTime uint64) {
	tb.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		tb.Fatal(err)
	}
	stat := strconv.Itoa(pid) + " (" + comm + ") " + string(state) + " " +
		strconv.Itoa(ppid) + " " + strconv.Itoa(pid) + " " + strconv.Itoa(pid) + " " +
		strconv.Itoa(tty) + " -1 4194304 0 0 0 0 " +
		strconv.FormatUint(cpuTicks, 10) + " 0 0 0 20 0 1 0 " +
		strconv.FormatUint(startTime, 10) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o600); err != nil {
		tb.Fatal(err)
	}
	status := "Name:\t" + comm + "\nUid:\t" + strconv.Itoa(uid) + "\t" + strconv.Itoa(uid) + "\t" + strconv.Itoa(uid) + "\t" + strconv.Itoa(uid) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o600); err != nil {
		tb.Fatal(err)
	}
}

func setupBenchProcRoot(tb testing.TB) string {
	tb.Helper()
	root := tb.TempDir()
	writeBenchProcStat(tb, root, 1, "og-init", 'S', 0, 0, 0, 10, 1)
	writeBenchProcStat(tb, root, 10, "t3", 'S', 1, 10001, 0, 50, 100)
	writeBenchProcStat(tb, root, 11, "node", 'S', 10, 10001, 0, 80, 110)
	writeBenchProcStat(tb, root, 20, "bash", 'S', 1, 10001, 34816, 5, 200)
	for i := range 10 {
		writeBenchProcStat(tb, root, 500+i, "daemon-"+strconv.Itoa(i), 'S', 1, 10001, 0, 100+uint64(i), 1000+uint64(i))
	}
	return root
}

func BenchmarkActivityTerminalProcessesDetachedSteadyState(b *testing.B) {
	root := setupBenchProcRoot(b)
	r := &activityReader{
		procRoot:        root,
		agentUID:        10001,
		cpuSampleWindow: defaultCPUSampleWindow,
	}
	ctx := context.Background()
	if n, err := r.terminalProcesses(ctx); err != nil || n != 0 {
		b.Fatalf("warmup terminalProcesses = (%d, %v)", n, err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		n, err := r.terminalProcesses(ctx)
		if err != nil || n != 0 {
			b.Fatalf("terminalProcesses = (%d, %v)", n, err)
		}
	}
}

func BenchmarkDrainIfIdleDetachedSteadyState(b *testing.B) {
	root := setupBenchProcRoot(b)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/opengent/drain-if-idle":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(t3DrainIfIdleStatus{
				Draining: true, Drained: true, Settled: true, Busy: false,
				Activity: t3ActivityPayload{Version: 1, Known: true},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/opengent/drain":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	init := &fakeInitWithDrain{fakeInit: &fakeInit{running: true}}
	_, _ = init.drain.StartRun("op_bench")
	reader := &activityReader{
		init:            init,
		runtimeAddr:     strings.TrimPrefix(srv.URL, "http://"),
		procRoot:        root,
		agentUID:        10001,
		cpuSampleWindow: defaultCPUSampleWindow,
		client:          srv.Client(),
	}
	dr := &drainer{
		init:        init,
		runtimeAddr: strings.TrimPrefix(srv.URL, "http://"),
		timeout:     time.Second,
		client:      srv.Client(),
	}
	ctx := context.Background()
	if _, err := reader.terminalProcesses(ctx); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		res, err := dr.drainIfIdle(ctx, "idle:bench", "op_bench", reader, func() int { return 0 })
		if err != nil || !res.Drained || res.Busy {
			b.Fatalf("drainIfIdle = (%+v, %v)", res, err)
		}
	}
}
