package runtimeagent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestIdentityPlaceholderConcurrentRotationAndColdStart(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instID := ids.New(ids.Instance)
	issueCert := func() tls.Certificate {
		key, csr, err := pki.NewKeyAndCSR(instID)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := ca.SignInstance(csr, instID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}
	}

	dir := t.TempDir()
	id := &Identity{dir: dir, CA: ca.Certificate(), crt: issueCert()}

	if _, err := id.PlaceholderReadOnly(); !errors.Is(err, errPlaceholderUnavailable) {
		t.Fatalf("PlaceholderReadOnly before creation = %v, want errPlaceholderUnavailable", err)
	}

	const workers = 100
	coldResults := make([]string, workers)
	coldErrs := make([]error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			<-start
			coldResults[idx], coldErrs[idx] = id.Placeholder()
		}(i)
	}
	close(start)
	wg.Wait()

	first := coldResults[0]
	if !strings.HasPrefix(first, PlaceholderPrefix) {
		t.Fatalf("unexpected placeholder %q", first)
	}
	for i := range workers {
		if coldErrs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, coldErrs[i])
		}
		if coldResults[i] != first {
			t.Fatalf("worker %d got %q, want %q", i, coldResults[i], first)
		}
	}
	if ro, err := id.PlaceholderReadOnly(); err != nil || ro != first {
		t.Fatalf("PlaceholderReadOnly after creation = (%q, %v), want %q", ro, err, first)
	}

	stopReaders := make(chan struct{})
	var readerErr atomic.Value
	var rwg sync.WaitGroup
	rwg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer rwg.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				var (
					v   string
					err error
				)
				if idx%2 == 0 {
					v, err = id.Placeholder()
				} else {
					v, err = id.PlaceholderReadOnly()
				}
				if err != nil {
					readerErr.Store(err)
					return
				}
				if !strings.HasPrefix(v, PlaceholderPrefix) || len(v) <= len(PlaceholderPrefix) {
					readerErr.Store(errors.New("invalid placeholder returned: " + v))
					return
				}
				runtime.Gosched()
			}
		}(i)
	}

	const rotations = 12
	var finalToken string
	for r := range rotations {
		nextToken := PlaceholderPrefix + strings.Repeat("a", 40) + string(rune('a'+r))
		if err := writeFileAtomic(filepath.Join(dir, placeholderFile), []byte(nextToken), 0o600); err != nil {
			t.Fatal(err)
		}
		if r%2 == 0 {
			if err := id.Replace(issueCert()); err != nil {
				t.Fatal(err)
			}
		} else {
			id.InvalidatePlaceholder()
		}
		finalToken = nextToken
		time.Sleep(time.Millisecond)
	}
	close(stopReaders)
	rwg.Wait()

	if v := readerErr.Load(); v != nil {
		t.Fatalf("concurrent reader failed during rotation: %v", v)
	}
	got, err := id.Placeholder()
	if err != nil || got != finalToken {
		t.Fatalf("Placeholder after rotation = (%q, %v), want %q", got, err, finalToken)
	}
	gotRO, err := id.PlaceholderReadOnly()
	if err != nil || gotRO != finalToken {
		t.Fatalf("PlaceholderReadOnly after rotation = (%q, %v), want %q", gotRO, err, finalToken)
	}
}

func TestRotatingTransportIdlePoolAndModelProxyBufferPool(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instID := ids.New(ids.Instance)
	key, csr, err := pki.NewKeyAndCSR(instID)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.SignInstance(csr, instID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id := &Identity{
		dir: t.TempDir(),
		CA:  ca.Certificate(),
		crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf},
	}
	client, err := id.CredentialClient("credentials.test", "")
	if err != nil {
		t.Fatal(err)
	}
	rt, ok := client.Transport.(*rotatingTransport)
	if !ok {
		t.Fatalf("unexpected transport type %T", client.Transport)
	}
	tr, err := rt.current()
	if err != nil {
		t.Fatal(err)
	}
	if tr.MaxIdleConnsPerHost != rotatingTransportMaxIdleConnsPerHost {
		t.Fatalf("MaxIdleConnsPerHost = %d, want %d", tr.MaxIdleConnsPerHost, rotatingTransportMaxIdleConnsPerHost)
	}

	b := sharedModelProxyBufferPool.Get()
	if len(b) != modelProxyBufSize {
		t.Fatalf("buffer len = %d, want %d", len(b), modelProxyBufSize)
	}
	sharedModelProxyBufferPool.Put(b)
	sharedModelProxyBufferPool.Put(make([]byte, 16))
	b2 := sharedModelProxyBufferPool.Get()
	if len(b2) != modelProxyBufSize {
		t.Fatalf("buffer len after small put = %d, want %d", len(b2), modelProxyBufSize)
	}
	sharedModelProxyBufferPool.Put(b2)
}

func TestActivityDetachedCPUCacheSemanticsAndPIDReuse(t *testing.T) {
	root := t.TempDir()
	writeBenchProcStat(t, root, 1, "og-init", 'S', 0, 0, 0, 10, 1)
	writeBenchProcStat(t, root, 500, "worker", 'S', 1, 10001, 0, 100, 1000)

	const sampleWindow = 150 * time.Millisecond
	now := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	r := &activityReader{
		procRoot:        root,
		agentUID:        10001,
		cpuSampleWindow: sampleWindow,
		nowFunc:         func() time.Time { return now },
	}

	t0 := time.Now()
	n, err := r.terminalProcesses(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("cold sleeping poll = (%d, %v), want (0, nil)", n, err)
	}
	if elapsed := time.Since(t0); elapsed < sampleWindow/2 {
		t.Fatalf("cold first poll did not sample over window: elapsed=%v", elapsed)
	}

	now = now.Add(500 * time.Millisecond)
	t1 := time.Now()
	n, err = r.terminalProcesses(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("steady-state sleeping poll = (%d, %v), want (0, nil)", n, err)
	}
	if elapsed := time.Since(t1); elapsed >= sampleWindow {
		t.Fatalf("steady-state poll slept unexpectedly: elapsed=%v", elapsed)
	}

	writeBenchProcStat(t, root, 500, "worker", 'S', 1, 10001, 0, 115, 1000)
	now = now.Add(500 * time.Millisecond)
	t2 := time.Now()
	n, err = r.terminalProcesses(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("busy delta poll = (%d, %v), want (1, nil)", n, err)
	}
	if elapsed := time.Since(t2); elapsed >= sampleWindow {
		t.Fatalf("busy delta poll slept unexpectedly: elapsed=%v", elapsed)
	}

	now = now.Add(sampleWindow / 2)
	n, err = r.terminalProcesses(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("within quiet window poll = (%d, %v), want (1, nil)", n, err)
	}

	now = now.Add(sampleWindow)
	t3 := time.Now()
	n, err = r.terminalProcesses(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("after quiet window poll = (%d, %v), want (0, nil)", n, err)
	}
	if elapsed := time.Since(t3); elapsed >= sampleWindow {
		t.Fatalf("quiet transition poll slept unexpectedly: elapsed=%v", elapsed)
	}

	writeBenchProcStat(t, root, 500, "worker", 'S', 1, 10001, 0, 116, 1000)
	now = now.Add(maxPriorBusyWindow + time.Second)
	t4 := time.Now()
	n, err = r.terminalProcesses(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("stale delta poll on now-idle process = (%d, %v), want (0, nil)", n, err)
	}
	if elapsed := time.Since(t4); elapsed < sampleWindow/2 {
		t.Fatalf("stale delta poll must re-sample over cpuSampleWindow: elapsed=%v", elapsed)
	}

	writeBenchProcStat(t, root, 500, "worker", 'S', 1, 10001, 0, 116, 2000)
	now = now.Add(500 * time.Millisecond)
	t5 := time.Now()
	n, err = r.terminalProcesses(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("PID reuse sleeping poll = (%d, %v), want (0, nil)", n, err)
	}
	if elapsed := time.Since(t5); elapsed < sampleWindow/2 {
		t.Fatalf("PID reuse must re-sample over cpuSampleWindow: elapsed=%v", elapsed)
	}

	writeBenchProcStat(t, root, 501, "trainer", 'S', 1, 10001, 0, 10, 3000)
	go func() {
		time.Sleep(sampleWindow / 3)
		writeBenchProcStat(t, root, 501, "trainer", 'S', 1, 10001, 0, 25, 3000)
	}()
	now = now.Add(500 * time.Millisecond)
	n, err = r.terminalProcesses(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("cold burning process poll = (%d, %v), want (1, nil)", n, err)
	}

	writeBenchProcStat(t, root, 502, "new-proc", 'S', 1, 10001, 0, 5, 4000)
	ctx, cancel := context.WithTimeout(context.Background(), sampleWindow/4)
	defer cancel()
	if _, err := r.terminalProcesses(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled cold sample = %v, want DeadlineExceeded", err)
	}
}

func TestDrainIfIdleWithDetachedBurningVsSleepingProcess(t *testing.T) {
	var undrains atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/opengent/drain-if-idle":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(t3DrainIfIdleStatus{
				Draining: true, Drained: true, Settled: true, Busy: false,
				Activity: t3ActivityPayload{Version: 1, Known: true},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/opengent/drain":
			undrains.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	writeBenchProcStat(t, root, 1, "og-init", 'S', 0, 0, 0, 10, 1)
	writeBenchProcStat(t, root, 600, "bg-job", 'S', 1, 10001, 0, 10, 1000)

	init := &fakeInitWithDrain{fakeInit: &fakeInit{running: true}}
	_, _ = init.drain.StartRun("op_1")
	const sampleWindow = 150 * time.Millisecond
	now := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	reader := &activityReader{
		init:            init,
		runtimeAddr:     strings.TrimPrefix(srv.URL, "http://"),
		procRoot:        root,
		agentUID:        10001,
		cpuSampleWindow: sampleWindow,
		client:          srv.Client(),
		nowFunc:         func() time.Time { return now },
	}
	dr := &drainer{
		init:        init,
		runtimeAddr: strings.TrimPrefix(srv.URL, "http://"),
		timeout:     time.Second,
		client:      srv.Client(),
	}

	if n, err := reader.terminalProcesses(context.Background()); err != nil || n != 0 {
		t.Fatalf("warmup = (%d, %v)", n, err)
	}

	writeBenchProcStat(t, root, 600, "bg-job", 'S', 1, 10001, 0, 20, 1000)
	now = now.Add(200 * time.Millisecond)
	res, err := dr.drainIfIdle(context.Background(), "idle:h1", "op_1", reader, func() int { return 0 })
	if err != nil || res.Drained || !res.Busy || res.Activity.TerminalProcesses != 1 {
		t.Fatalf("expected busy rollback for burning detached job: res=%+v err=%v", res, err)
	}
	if undrains.Load() != 1 {
		t.Fatalf("expected 1 undrain on rollback, got %d", undrains.Load())
	}

	now = now.Add(sampleWindow + time.Millisecond)
	t0 := time.Now()
	res, err = dr.drainIfIdle(context.Background(), "idle:h2", "op_1", reader, func() int { return 0 })
	if err != nil || !res.Drained || res.Busy || !res.Settled {
		t.Fatalf("expected clean drain once bg-job is idle: res=%+v err=%v", res, err)
	}
	if elapsed := time.Since(t0); elapsed >= sampleWindow {
		t.Fatalf("steady-state drainIfIdle slept unexpectedly: elapsed=%v", elapsed)
	}
	_ = os.RemoveAll(filepath.Join(root, "600"))
}

func TestIdentityPlaceholderExternalMutationsWithoutExplicitInvalidation(t *testing.T) {
	dir := t.TempDir()
	id := &Identity{dir: dir}
	phPath := filepath.Join(dir, placeholderFile)

	ph1, err := id.Placeholder()
	if err != nil || !strings.HasPrefix(ph1, PlaceholderPrefix) {
		t.Fatalf("initial Placeholder = (%q, %v)", ph1, err)
	}
	if ro, err := id.PlaceholderReadOnly(); err != nil || ro != ph1 {
		t.Fatalf("initial PlaceholderReadOnly = (%q, %v), want %q", ro, err, ph1)
	}

	ph2 := PlaceholderPrefix + strings.Repeat("2", len(ph1)-len(PlaceholderPrefix))
	if err := writeFileAtomic(phPath, []byte(ph2), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := id.PlaceholderReadOnly(); err != nil || got != ph2 {
		t.Fatalf("PlaceholderReadOnly after atomic rename = (%q, %v), want %q", got, err, ph2)
	}
	if got, err := id.Placeholder(); err != nil || got != ph2 {
		t.Fatalf("Placeholder after atomic rename = (%q, %v), want %q", got, err, ph2)
	}

	ph3 := PlaceholderPrefix + strings.Repeat("3", len(ph1)-len(PlaceholderPrefix)+4)
	if err := os.WriteFile(phPath, []byte(ph3), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := id.Placeholder(); err != nil || got != ph3 {
		t.Fatalf("Placeholder after in-place overwrite = (%q, %v), want %q", got, err, ph3)
	}
	if got, err := id.PlaceholderReadOnly(); err != nil || got != ph3 {
		t.Fatalf("PlaceholderReadOnly after in-place overwrite = (%q, %v), want %q", got, err, ph3)
	}

	if err := os.WriteFile(phPath, []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := id.PlaceholderReadOnly(); !errors.Is(err, errPlaceholderUnavailable) || got != "" {
		t.Fatalf("PlaceholderReadOnly after corruption = (%q, %v), want errPlaceholderUnavailable", got, err)
	}
	ph4, err := id.Placeholder()
	if err != nil || !strings.HasPrefix(ph4, PlaceholderPrefix) || ph4 == ph3 {
		t.Fatalf("Placeholder after corruption = (%q, %v), want fresh token", ph4, err)
	}

	if err := os.Truncate(phPath, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := id.PlaceholderReadOnly(); !errors.Is(err, errPlaceholderUnavailable) || got != "" {
		t.Fatalf("PlaceholderReadOnly after truncate = (%q, %v), want errPlaceholderUnavailable", got, err)
	}
	ph5, err := id.Placeholder()
	if err != nil || !strings.HasPrefix(ph5, PlaceholderPrefix) || ph5 == ph4 {
		t.Fatalf("Placeholder after truncate = (%q, %v), want fresh token", ph5, err)
	}

	if err := os.Remove(phPath); err != nil {
		t.Fatal(err)
	}
	if got, err := id.PlaceholderReadOnly(); !errors.Is(err, errPlaceholderUnavailable) || got != "" {
		t.Fatalf("PlaceholderReadOnly after deletion = (%q, %v), want errPlaceholderUnavailable", got, err)
	}
	ph6, err := id.Placeholder()
	if err != nil || !strings.HasPrefix(ph6, PlaceholderPrefix) || ph6 == ph5 {
		t.Fatalf("Placeholder after deletion = (%q, %v), want fresh token", ph6, err)
	}
}

func TestIdentityPlaceholderGenerationRaceNeverBindsStaleValueToReplacedInode(t *testing.T) {
	t.Run("atomic replace between write and cache bind serves replacement", func(t *testing.T) {
		dir := t.TempDir()
		phPath := filepath.Join(dir, placeholderFile)
		replacedToken := PlaceholderPrefix + strings.Repeat("b", 48)
		id := &Identity{
			dir: dir,
			afterPlaceholderWrite: func() {
				if err := writeFileAtomic(phPath, []byte(replacedToken), 0o600); err != nil {
					t.Errorf("external replace failed: %v", err)
				}
			},
		}

		got, err := id.Placeholder()
		if err != nil || got != replacedToken {
			t.Fatalf("Placeholder during external replace = (%q, %v), want %q", got, err, replacedToken)
		}
		if got2, err := id.Placeholder(); err != nil || got2 != replacedToken {
			t.Fatalf("subsequent Placeholder = (%q, %v), want %q", got2, err, replacedToken)
		}
		if gotRO, err := id.PlaceholderReadOnly(); err != nil || gotRO != replacedToken {
			t.Fatalf("subsequent PlaceholderReadOnly = (%q, %v), want %q", gotRO, err, replacedToken)
		}
	})

	t.Run("external deletion between write and cache bind does not cache deleted token", func(t *testing.T) {
		dir := t.TempDir()
		phPath := filepath.Join(dir, placeholderFile)
		id := &Identity{
			dir: dir,
			afterPlaceholderWrite: func() {
				_ = os.Remove(phPath)
			},
		}

		if _, err := id.Placeholder(); err != nil {
			t.Fatalf("Placeholder failed: %v", err)
		}
		if gotRO, err := id.PlaceholderReadOnly(); !errors.Is(err, errPlaceholderUnavailable) || gotRO != "" {
			t.Fatalf("PlaceholderReadOnly after delete race = (%q, %v), want errPlaceholderUnavailable", gotRO, err)
		}
	})
}

func TestDrainIfIdleCatchesCachedProcBurningDuringWindowAndCommRename(t *testing.T) {
	var undrains atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/opengent/drain-if-idle":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(t3DrainIfIdleStatus{
				Draining: true, Drained: true, Settled: true, Busy: false,
				Activity: t3ActivityPayload{Version: 1, Known: true},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/opengent/drain":
			undrains.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	writeBenchProcStat(t, root, 1, "og-init", 'S', 0, 0, 0, 10, 1)
	writeBenchProcStat(t, root, 700, "cached-a", 'S', 1, 10001, 0, 100, 1000)

	init := &fakeInitWithDrain{fakeInit: &fakeInit{running: true}}
	_, _ = init.drain.StartRun("op_b2")
	const sampleWindow = 100 * time.Millisecond
	now := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	reader := &activityReader{
		init:            init,
		runtimeAddr:     strings.TrimPrefix(srv.URL, "http://"),
		procRoot:        root,
		agentUID:        10001,
		cpuSampleWindow: sampleWindow,
		client:          srv.Client(),
		nowFunc: func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		},
	}
	dr := &drainer{
		init:        init,
		runtimeAddr: strings.TrimPrefix(srv.URL, "http://"),
		timeout:     time.Second,
		client:      srv.Client(),
	}

	if n, err := reader.terminalProcesses(context.Background()); err != nil || n != 0 {
		t.Fatalf("warmup = (%d, %v)", n, err)
	}

	writeBenchProcStat(t, root, 701, "cold-b", 'S', 1, 10001, 0, 50, 2000)
	go func() {
		time.Sleep(sampleWindow / 3)
		writeBenchProcStat(t, root, 700, "cached-a", 'S', 1, 10001, 0, 120, 1000)
	}()
	nowMu.Lock()
	now = now.Add(500 * time.Millisecond)
	nowMu.Unlock()
	res, err := dr.drainIfIdle(context.Background(), "idle:b2-window", "op_b2", reader, func() int { return 0 })
	if err != nil || res.Drained || !res.Busy || res.Activity.TerminalProcesses != 1 {
		t.Fatalf("cached proc burning during cold sibling window must block drain: res=%+v err=%v", res, err)
	}
	if undrains.Load() != 1 {
		t.Fatalf("expected 1 undrain, got %d", undrains.Load())
	}

	nowMu.Lock()
	now = now.Add(sampleWindow + 100*time.Millisecond)
	nowMu.Unlock()
	writeBenchProcStat(t, root, 700, "renamed-exec", 'S', 1, 10001, 0, 135, 1000)
	res, err = dr.drainIfIdle(context.Background(), "idle:b2-rename", "op_b2", reader, func() int { return 0 })
	if err != nil || res.Drained || !res.Busy || res.Activity.TerminalProcesses != 1 {
		t.Fatalf("renamed detached proc burning CPU must block drain: res=%+v err=%v", res, err)
	}
	if undrains.Load() != 2 {
		t.Fatalf("expected 2 undrains, got %d", undrains.Load())
	}

	nowMu.Lock()
	older := now.Add(-time.Second)
	nowMu.Unlock()
	reader.mu.Lock()
	reader.prevDetachedSampledAt = now.Add(time.Minute)
	sentinel := map[int]procCPUSample{999: {startTime: 42, cpuTicks: 77}}
	reader.prevDetachedSamples = sentinel
	reader.mu.Unlock()
	nowMu.Lock()
	now = older
	nowMu.Unlock()
	if _, err := reader.terminalProcesses(context.Background()); err != nil {
		t.Fatal(err)
	}
	reader.mu.Lock()
	gotSample, ok := reader.prevDetachedSamples[999]
	reader.mu.Unlock()
	if !ok || gotSample.cpuTicks != 77 {
		t.Fatalf("older scan must not overwrite newer chronological snapshot: %+v", gotSample)
	}
}
