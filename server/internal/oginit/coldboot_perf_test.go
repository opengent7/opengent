package oginit

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
)

type spyDiskUsageAgent struct {
	*fakeAgent
	wsDir       string
	homeDir     string
	delay       time.Duration
	calls       atomic.Int32
	enter       chan struct{}
	release     chan struct{}
	returnErr   atomic.Bool
	lastWS      atomic.Int64
	lastHome    atomic.Int64
	migDBPath   string
	migHasCreds bool
	migUID      uint32
	migGID      uint32
	migCalls    atomic.Int32
	migEntries  []T3MigrationEntry
	migMu       sync.Mutex
	migErr      error
	onReadMig   func()
	secretsCnt  atomic.Int32
}

func (a *spyDiskUsageAgent) DiskUsage(ctx context.Context) (int64, int64, error) {
	a.calls.Add(1)
	if a.enter != nil {
		select {
		case a.enter <- struct{}{}:
		default:
		}
	}
	if a.release != nil {
		select {
		case <-a.release:
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		}
	}
	if a.delay > 0 {
		timer := time.NewTimer(a.delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, 0, ctx.Err()
		case <-timer.C:
		}
	}
	if a.returnErr.Load() {
		return 0, 0, errors.New("disk usage unavailable")
	}
	ws := dirDiskBytes(a.wsDir)
	home := dirDiskBytes(a.homeDir)
	a.lastWS.Store(ws)
	a.lastHome.Store(home)
	return ws, home, nil
}

func (a *spyDiskUsageAgent) T3MigrationDBPath() string {
	return a.migDBPath
}

func (a *spyDiskUsageAgent) T3MigrationCredentials() (uint32, uint32) {
	if a.migHasCreds {
		return a.migUID, a.migGID
	}
	return uint32(os.Geteuid()), uint32(os.Getegid()) //nolint:gosec // effective uid/gid are non-negative on Unix
}

func realTempDir(tb testing.TB) string {
	tb.Helper()
	resolved, err := filepath.EvalSymlinks(tb.TempDir())
	require.NoError(tb, err)
	return resolved
}

func (a *spyDiskUsageAgent) ReadT3Migrations(_ context.Context) ([]T3MigrationEntry, error) {
	a.migCalls.Add(1)
	a.migMu.Lock()
	hook := a.onReadMig
	err := a.migErr
	out := make([]T3MigrationEntry, len(a.migEntries))
	copy(out, a.migEntries)
	a.migMu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (a *spyDiskUsageAgent) WriteSecrets(ctx context.Context, files []SecretFile) error {
	a.secretsCnt.Add(1)
	return a.fakeAgent.WriteSecrets(ctx, files)
}

func populateHugeWorkspace(tb testing.TB, root string, totalFiles int) int64 {
	tb.Helper()
	const dirs = 50
	perDir := totalFiles / dirs
	payload := []byte("0123456789abcdef")
	var expectedBytes int64
	for d := 0; d < dirs; d++ {
		sub := filepath.Join(root, fmt.Sprintf("pkg-%03d", d))
		require.NoError(tb, os.MkdirAll(sub, 0o750))
		for f := 0; f < perDir; f++ {
			p := filepath.Join(sub, fmt.Sprintf("f-%04d.txt", f))
			require.NoError(tb, os.WriteFile(p, payload, 0o600))
			expectedBytes += int64(len(payload))
		}
	}
	return expectedBytes
}

func TestOpStatusHugeWorkspaceNonBlockingAndSingleflight(t *testing.T) {
	wsDir := t.TempDir()
	homeDir := t.TempDir()
	expectedWS := populateHugeWorkspace(t, wsDir, 100)
	require.NoError(t, os.WriteFile(filepath.Join(homeDir, "profile"), []byte("agent-home"), 0o600))

	ag := &spyDiskUsageAgent{
		fakeAgent: &fakeAgent{},
		wsDir:     wsDir,
		homeDir:   homeDir,
		enter:     make(chan struct{}, 1),
		release:   make(chan struct{}),
	}
	srv := &Server{
		Runtime:      &fakeRuntime{},
		Agent:        ag,
		Logger:       quiet,
		DiskUsageTTL: 30 * time.Second,
	}

	resp := srv.Handle(context.Background(), Request{Op: OpStatus})
	require.True(t, resp.OK)

	select {
	case <-ag.enter:
	case <-time.After(2 * time.Second):
		t.Fatal("background DiskUsage refresh did not start")
	}

	respInFlight := srv.Handle(context.Background(), Request{Op: OpStatus})
	require.True(t, respInFlight.OK)
	require.Equal(t, int32(1), ag.calls.Load(), "in-flight DiskUsage refresh must coalesce via singleflight")

	close(ag.release)
	srv.waitDiskUsage()
	require.Equal(t, int32(1), ag.calls.Load())
	resp2 := srv.Handle(context.Background(), Request{Op: OpStatus})
	require.True(t, resp2.OK)
	require.Equal(t, expectedWS, resp2.Status.WorkspaceDiskBytes)
	require.Equal(t, int64(len("agent-home")), resp2.Status.AgentHomeDiskBytes)
	require.Equal(t, int32(1), ag.calls.Load())
}

func TestOpStatusDiskUsageSingleflight32ConcurrentAndCleanShutdown(t *testing.T) {
	ag := &spyDiskUsageAgent{
		fakeAgent: &fakeAgent{},
		wsDir:     t.TempDir(),
		homeDir:   t.TempDir(),
		enter:     make(chan struct{}, 1),
		release:   make(chan struct{}),
	}
	require.NoError(t, os.WriteFile(filepath.Join(ag.wsDir, "a.txt"), []byte("hello"), 0o600))
	srv := &Server{
		Runtime:      &fakeRuntime{},
		Agent:        ag,
		Logger:       quiet,
		DiskUsageTTL: 10 * time.Millisecond,
	}

	const concurrency = 32
	var wg sync.WaitGroup
	wg.Add(concurrency)
	start := time.Now()
	for i := 0; i < concurrency; i++ {
		go func() {
			defer wg.Done()
			res := srv.Handle(context.Background(), Request{Op: OpStatus})
			require.True(t, res.OK)
		}()
	}
	wg.Wait()
	require.Less(t, time.Since(start), 2*time.Second, "32 concurrent OpStatus calls must return without waiting for DiskUsage")

	select {
	case <-ag.enter:
	case <-time.After(time.Second):
		t.Fatal("background DiskUsage refresh did not start")
	}
	require.Equal(t, int32(1), ag.calls.Load(), "32 concurrent OpStatus calls must coalesce to a single DiskUsage refresh")

	close(ag.release)
	srv.waitDiskUsage()
	srv.diskMu.Lock()
	srv.diskLastElapsed = 0
	srv.diskMu.Unlock()
	res := srv.Handle(context.Background(), Request{Op: OpStatus})
	require.True(t, res.OK)
	require.Equal(t, int64(5), res.Status.WorkspaceDiskBytes)

	time.Sleep(15 * time.Millisecond)
	ag.release = make(chan struct{})
	ag.enter = make(chan struct{}, 1)
	require.NoError(t, os.WriteFile(filepath.Join(ag.wsDir, "b.txt"), []byte("world!"), 0o600))
	staleRes := srv.Handle(context.Background(), Request{Op: OpStatus})
	require.True(t, staleRes.OK)
	require.Equal(t, int64(5), staleRes.Status.WorkspaceDiskBytes, "TTL miss must immediately return last-known bytes")
	close(ag.release)
	srv.waitDiskUsage()
	srv.diskMu.Lock()
	srv.diskLastElapsed = 0
	srv.diskMu.Unlock()
	freshRes := srv.Handle(context.Background(), Request{Op: OpStatus})
	require.Equal(t, int64(11), freshRes.Status.WorkspaceDiskBytes)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	ag.release = make(chan struct{})
	ag.enter = make(chan struct{}, 1)
	srv.DiskUsageTTL = time.Millisecond
	srv.PeerUID = func(net.Conn) (uint32, error) { return 0, nil }

	baseG := runtime.NumGoroutine()
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.ServeContext(ctx, lis)
	}()
	time.Sleep(5 * time.Millisecond)
	srv.Handle(ctx, Request{Op: OpStatus})
	select {
	case <-ag.enter:
	case <-time.After(time.Second):
		t.Fatal("in-flight refresh did not enter")
	}
	cancel()
	_ = lis.Close()
	select {
	case err := <-serveDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("ServeContext did not exit cleanly after cancellation")
	}
	require.Eventually(t, func() bool {
		return runtime.NumGoroutine() <= baseG+1
	}, time.Second, 10*time.Millisecond, "background disk usage goroutine must not leak")
}

func sameMigrationKeyExceptAncestors(a, b t3MigrationCacheKey) bool {
	a.ancestors = [sha256.Size]byte{}
	b.ancestors = [sha256.Size]byte{}
	return a == b
}

func expectedMigrationBootID(srv *Server) int64 {
	if bootID, quiescent := srv.quiescentStoppedBootID(); quiescent {
		return bootID
	}
	return srv.currentBootID()
}

type migrationMissOutcome int

const (
	migrationMissFail migrationMissOutcome = iota
	migrationMissRetryHit
	migrationMissRetryRefill
)

type migrationMissState struct {
	attempt       int
	cachedValid   bool
	cachedKey     t3MigrationCacheKey
	pendingRefill bool
	refillBaseKey t3MigrationCacheKey
	okBefore      bool
	keyBefore     t3MigrationCacheKey
	okAfter       bool
	keyAfter      t3MigrationCacheKey
	afterValid    bool
	afterKey      t3MigrationCacheKey
}

func classifyMigrationCacheMiss(s migrationMissState) migrationMissOutcome {
	if !s.okBefore || !s.okAfter {
		return migrationMissFail
	}
	if !sameMigrationKeyExceptAncestors(s.keyBefore, s.keyAfter) {
		return migrationMissFail
	}
	if s.afterValid && !sameMigrationKeyExceptAncestors(s.keyAfter, s.afterKey) {
		return migrationMissFail
	}
	midReadAncestorDrift := s.keyAfter.ancestors != s.keyBefore.ancestors

	if s.cachedValid {
		if !sameMigrationKeyExceptAncestors(s.cachedKey, s.keyBefore) {
			return migrationMissFail
		}
		preCallAncestorDrift := s.keyBefore.ancestors != s.cachedKey.ancestors
		if !preCallAncestorDrift && !midReadAncestorDrift {
			return migrationMissFail
		}
		if s.afterValid {
			return migrationMissRetryHit
		}
		if midReadAncestorDrift {
			return migrationMissRetryRefill
		}
		return migrationMissFail
	}

	if s.pendingRefill {
		if !sameMigrationKeyExceptAncestors(s.refillBaseKey, s.keyBefore) {
			return migrationMissFail
		}
		if s.afterValid {
			return migrationMissRetryHit
		}
		if midReadAncestorDrift {
			return migrationMissRetryRefill
		}
		return migrationMissFail
	}

	if s.attempt == 0 {
		if s.afterValid {
			return migrationMissRetryHit
		}
		if midReadAncestorDrift {
			return migrationMissRetryRefill
		}
	}
	return migrationMissFail
}

// external: migrationCacheKey hashes ancestor directory mtime/ctime (including $TMPDIR and /tmp);
// concurrent `go test ./...` packages creating sibling temp dirs can bump an ancestor's mtime
// between or during consecutive OpStatus calls and trigger a legitimate fail-closed cache miss or clear.
func assertMigrationCacheHit(t *testing.T, srv *Server, ag *spyDiskUsageAgent, msg string) Response {
	t.Helper()
	uid, gid := ag.T3MigrationCredentials()
	hasACL := srv.migPathHasACL
	if hasACL == nil {
		hasACL = pathHasAccessACL
	}
	const maxAttempts = 30
	var (
		st            Response
		pendingRefill bool
		refillBaseKey t3MigrationCacheKey
	)
	for attempt := range maxAttempts {
		srv.migMu.Lock()
		cachedValid := srv.migCache.valid
		cachedKey := srv.migCache.key
		srv.migMu.Unlock()

		bootBefore := expectedMigrationBootID(srv)
		keyBefore, okBefore := migrationCacheKey(bootBefore, ag.T3MigrationDBPath(), uid, gid, hasACL)
		beforeCalls := ag.migCalls.Load()
		st = srv.Handle(context.Background(), Request{Op: OpStatus})
		require.True(t, st.OK)
		if ag.migCalls.Load() == beforeCalls {
			require.True(t, cachedValid, "%s: expected populated migration cache on cache hit", msg)
			return st
		}

		srv.migMu.Lock()
		afterValid := srv.migCache.valid
		afterKey := srv.migCache.key
		srv.migMu.Unlock()
		bootAfter := expectedMigrationBootID(srv)
		keyAfter, okAfter := migrationCacheKey(bootAfter, ag.T3MigrationDBPath(), uid, gid, hasACL)

		outcome := classifyMigrationCacheMiss(migrationMissState{
			attempt:       attempt,
			cachedValid:   cachedValid,
			cachedKey:     cachedKey,
			pendingRefill: pendingRefill,
			refillBaseKey: refillBaseKey,
			okBefore:      okBefore,
			keyBefore:     keyBefore,
			okAfter:       okAfter,
			keyAfter:      keyAfter,
			afterValid:    afterValid,
			afterKey:      afterKey,
		})
		switch outcome {
		case migrationMissRetryHit:
			pendingRefill = false
			if attempt >= 2 {
				time.Sleep(10 * time.Millisecond)
			}
			continue
		case migrationMissRetryRefill:
			pendingRefill = true
			refillBaseKey = keyAfter
			if attempt >= 2 {
				time.Sleep(10 * time.Millisecond)
			}
			continue
		default:
			require.Equal(t, beforeCalls, ag.migCalls.Load(), msg)
		}
	}
	t.Fatalf("%s: exhausted %d attempts without achieving a stable migration cache hit", msg, maxAttempts)
	return st
}

func TestClassifyMigrationCacheMiss(t *testing.T) {
	base := t3MigrationCacheKey{
		bootID:    1,
		dbPath:    "/tmp/t/userdata/statev2.sqlite",
		uid:       1000,
		gid:       1000,
		ancestors: sha256.Sum256([]byte("anc-1")),
		db:        fileStatKey{exists: true, ino: 10, size: 100},
		wal:       fileStatKey{exists: false},
		shm:       fileStatKey{exists: false},
	}
	anc2 := base
	anc2.ancestors = sha256.Sum256([]byte("anc-2"))
	anc3 := base
	anc3.ancestors = sha256.Sum256([]byte("anc-3"))

	changedDB := anc2
	changedDB.db.size = 200
	changedWAL := anc2
	changedWAL.wal = fileStatKey{exists: true, ino: 11, size: 16}
	changedSHM := anc2
	changedSHM.shm = fileStatKey{exists: true, ino: 12, size: 32}
	changedBoot := anc2
	changedBoot.bootID = 2
	changedPath := anc2
	changedPath.dbPath = "/tmp/other/userdata/statev2.sqlite"
	changedUID := anc2
	changedUID.uid = 1001
	changedGID := anc2
	changedGID.gid = 1001

	tests := []struct {
		name  string
		state migrationMissState
		want  migrationMissOutcome
	}{
		{
			name: "pre-call ancestor-only drift refills cache",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: anc2,
				okAfter: true, keyAfter: anc2,
				afterValid: true, afterKey: anc2,
			},
			want: migrationMissRetryHit,
		},
		{
			name: "mid-read ancestor-only drift clears cache and schedules refill",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: base,
				okAfter: true, keyAfter: anc2,
				afterValid: false,
			},
			want: migrationMissRetryRefill,
		},
		{
			name: "pre-call drift plus mid-read drift clears cache and schedules refill",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: anc2,
				okAfter: true, keyAfter: anc3,
				afterValid: false,
			},
			want: migrationMissRetryRefill,
		},
		{
			name: "pre-call drift without mid-read drift but empty cache fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: anc2,
				okAfter: true, keyAfter: anc2,
				afterValid: false,
			},
			want: migrationMissFail,
		},
		{
			name: "pending refill populates cache and requires hit next",
			state: migrationMissState{
				attempt: 1, cachedValid: false, pendingRefill: true, refillBaseKey: anc2,
				okBefore: true, keyBefore: anc2,
				okAfter: true, keyAfter: anc2,
				afterValid: true, afterKey: anc2,
			},
			want: migrationMissRetryHit,
		},
		{
			name: "pending refill fails when cache stays empty without drift",
			state: migrationMissState{
				attempt: 1, cachedValid: false, pendingRefill: true, refillBaseKey: anc2,
				okBefore: true, keyBefore: anc2,
				okAfter: true, keyAfter: anc2,
				afterValid: false,
			},
			want: migrationMissFail,
		},
		{
			name: "pending refill experiencing another mid-read ancestor drift stays bounded",
			state: migrationMissState{
				attempt: 1, cachedValid: false, pendingRefill: true, refillBaseKey: anc2,
				okBefore: true, keyBefore: anc2,
				okAfter: true, keyAfter: anc3,
				afterValid: false,
			},
			want: migrationMissRetryRefill,
		},
		{
			name: "warmup empty cache on attempt 0 refills cleanly",
			state: migrationMissState{
				attempt: 0, cachedValid: false,
				okBefore: true, keyBefore: base,
				okAfter: true, keyAfter: base,
				afterValid: true, afterKey: base,
			},
			want: migrationMissRetryHit,
		},
		{
			name: "warmup empty cache on attempt 0 fails if still unpopulated without drift",
			state: migrationMissState{
				attempt: 0, cachedValid: false,
				okBefore: true, keyBefore: base,
				okAfter: true, keyAfter: base,
				afterValid: false,
			},
			want: migrationMissFail,
		},
		{
			name: "empty cache on attempt > 0 without pendingRefill fails",
			state: migrationMissState{
				attempt: 1, cachedValid: false,
				okBefore: true, keyBefore: base,
				okAfter: true, keyAfter: base,
				afterValid: true, afterKey: base,
			},
			want: migrationMissFail,
		},
		{
			name: "persistent miss without any ancestor drift fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: base,
				okAfter: true, keyAfter: base,
				afterValid: true, afterKey: base,
			},
			want: migrationMissFail,
		},
		{
			name: "db file stat change fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: changedDB,
				okAfter: true, keyAfter: changedDB,
				afterValid: true, afterKey: changedDB,
			},
			want: migrationMissFail,
		},
		{
			name: "wal file stat change fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: changedWAL,
				okAfter: true, keyAfter: changedWAL,
				afterValid: true, afterKey: changedWAL,
			},
			want: migrationMissFail,
		},
		{
			name: "shm file stat change fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: changedSHM,
				okAfter: true, keyAfter: changedSHM,
				afterValid: true, afterKey: changedSHM,
			},
			want: migrationMissFail,
		},
		{
			name: "bootID change fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: changedBoot,
				okAfter: true, keyAfter: changedBoot,
				afterValid: true, afterKey: changedBoot,
			},
			want: migrationMissFail,
		},
		{
			name: "dbPath change fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: changedPath,
				okAfter: true, keyAfter: changedPath,
				afterValid: true, afterKey: changedPath,
			},
			want: migrationMissFail,
		},
		{
			name: "uid change fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: changedUID,
				okAfter: true, keyAfter: changedUID,
				afterValid: true, afterKey: changedUID,
			},
			want: migrationMissFail,
		},
		{
			name: "gid change fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: changedGID,
				okAfter: true, keyAfter: changedGID,
				afterValid: true, afterKey: changedGID,
			},
			want: migrationMissFail,
		},
		{
			name: "uncacheable before fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: false, keyBefore: anc2,
				okAfter: true, keyAfter: anc2,
				afterValid: true, afterKey: anc2,
			},
			want: migrationMissFail,
		},
		{
			name: "uncacheable after fails",
			state: migrationMissState{
				cachedValid: true, cachedKey: base,
				okBefore: true, keyBefore: anc2,
				okAfter: false, keyAfter: anc2,
				afterValid: false,
			},
			want: migrationMissFail,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, classifyMigrationCacheMiss(tc.state))
		})
	}
}

func TestOpStatusReadT3MigrationsCacheAncestorDriftRefillAndHit(t *testing.T) {
	newFixture := func(t *testing.T) (*Server, *spyDiskUsageAgent, func(string)) {
		t.Helper()
		t3Home := realTempDir(t)
		dbDir := filepath.Join(t3Home, "userdata")
		require.NoError(t, os.MkdirAll(dbDir, 0o700))
		dbPath := filepath.Join(dbDir, "statev2.sqlite")
		require.NoError(t, os.WriteFile(dbPath, []byte("sqlite-v1"), 0o600))

		var step atomic.Int64
		bumpAncestor := func(tag string) {
			t.Helper()
			n := step.Add(1)
			probe := filepath.Join(t3Home, "sibling-"+tag)
			require.NoError(t, os.WriteFile(probe, []byte(tag), 0o600))
			require.NoError(t, os.Remove(probe))
			ts := time.Now().Add(time.Duration(n) * 5 * time.Second)
			require.NoError(t, os.Chtimes(t3Home, ts, ts))
		}

		ag := &spyDiskUsageAgent{
			fakeAgent:  &fakeAgent{},
			migDBPath:  dbPath,
			migEntries: []T3MigrationEntry{{ID: 1, Name: "init"}},
		}
		srv := &Server{
			Runtime:      newFakeReservationRuntime(),
			Agent:        ag,
			Logger:       quiet,
			RuntimeReady: func(context.Context) bool { return true },
		}
		return srv, ag, bumpAncestor
	}

	t.Run("mid-read ancestor drift clears cache then refills and hits", func(t *testing.T) {
		srv, ag, bumpAncestor := newFixture(t)
		st1 := srv.Handle(context.Background(), Request{Op: OpStatus})
		require.True(t, st1.OK)
		require.Equal(t, int32(1), ag.migCalls.Load())

		var drifted atomic.Bool
		ag.migMu.Lock()
		ag.onReadMig = func() {
			if drifted.CompareAndSwap(false, true) {
				bumpAncestor("midread")
			}
		}
		ag.migMu.Unlock()

		bumpAncestor("precall")
		st2 := assertMigrationCacheHit(t, srv, ag, "ancestor-only mid-read drift must refill and then hit cache")
		require.True(t, st2.OK)
		require.True(t, drifted.Load())
		require.Len(t, st2.Status.RecordedMigrations, 1)
		require.Equal(t, "init", st2.Status.RecordedMigrations[0].Name)
		require.GreaterOrEqual(t, ag.migCalls.Load(), int32(3), "expected at least 1 initial + 1 mid-read drift miss + 1 refill before cache hit")
	})

	t.Run("warmup mid-read drift leaves empty cache then refills and hits", func(t *testing.T) {
		srv, ag, bumpAncestor := newFixture(t)
		var drifted atomic.Bool
		ag.migMu.Lock()
		ag.onReadMig = func() {
			if drifted.CompareAndSwap(false, true) {
				bumpAncestor("warmup")
			}
		}
		ag.migMu.Unlock()

		st1 := srv.Handle(context.Background(), Request{Op: OpStatus})
		require.True(t, st1.OK)
		require.True(t, drifted.Load())
		require.Equal(t, int32(1), ag.migCalls.Load())

		srv.migMu.Lock()
		validAfterWarmup := srv.migCache.valid
		srv.migMu.Unlock()
		require.False(t, validAfterWarmup, "mid-read ancestor drift during warmup must leave migration cache empty")

		st2 := assertMigrationCacheHit(t, srv, ag, "empty cache after warmup ancestor drift must refill and then hit cache")
		require.True(t, st2.OK)
		require.Len(t, st2.Status.RecordedMigrations, 1)
		require.Equal(t, "init", st2.Status.RecordedMigrations[0].Name)
		require.GreaterOrEqual(t, ag.migCalls.Load(), int32(2), "expected at least 1 warmup miss + 1 refill before cache hit")
	})
}

func TestOpStatusReadT3MigrationsCacheInvalidation(t *testing.T) {
	t3Home := realTempDir(t)
	dbDir := filepath.Join(t3Home, "userdata")
	require.NoError(t, os.MkdirAll(dbDir, 0o700))
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	walPath := dbPath + "-wal"
	require.NoError(t, os.WriteFile(dbPath, []byte("sqlite-v1"), 0o600))

	rt := newFakeReservationRuntime()
	ag := &spyDiskUsageAgent{
		fakeAgent:  &fakeAgent{},
		migDBPath:  dbPath,
		migEntries: []T3MigrationEntry{{ID: 1, Name: "init"}},
	}
	srv := &Server{
		Runtime:      rt,
		Agent:        ag,
		Logger:       quiet,
		RuntimeReady: func(context.Context) bool { return true },
	}
	ctx := context.Background()

	st1 := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st1.OK)
	require.Equal(t, domain.T3MigrationStateAtRest, st1.Status.VerifiedMigrationState)
	require.Equal(t, int32(1), ag.migCalls.Load())
	st1.Status.RecordedMigrations[0].Name = "mutated"

	for i := 0; i < 5; i++ {
		st := assertMigrationCacheHit(t, srv, ag, "unchanged sqlite file must not re-fork read-t3-migrations")
		require.Equal(t, "init", st.Status.RecordedMigrations[0].Name)
	}
	calls := ag.migCalls.Load()

	ag.migMu.Lock()
	ag.migEntries = []T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 2, Name: "wal_mig"}}
	ag.migMu.Unlock()
	require.NoError(t, os.WriteFile(walPath, []byte("wal-frame-1"), 0o600))

	stWal := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stWal.OK)
	require.Len(t, stWal.Status.RecordedMigrations, 2)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "WAL update must invalidate migration cache")

	stWal2 := assertMigrationCacheHit(t, srv, ag, "unchanged WAL must hit migration cache")
	require.Len(t, stWal2.Status.RecordedMigrations, 2)
	calls = ag.migCalls.Load()

	ag.migMu.Lock()
	ag.migEntries = []T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 2, Name: "wal_mig"}, {ID: 3, Name: "v3"}}
	ag.migMu.Unlock()
	require.NoError(t, os.WriteFile(dbPath, []byte("sqlite-v2-longer"), 0o600))
	stDB := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stDB.OK)
	require.Len(t, stDB.Status.RecordedMigrations, 3)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "main DB stat change must invalidate cache")

	require.True(t, srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "op_1", ConfigSeq: 1}).OK)
	stRunning := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stRunning.OK)
	require.NotNil(t, stRunning.Status.RuntimeReady)
	require.True(t, *stRunning.Status.RuntimeReady)
	require.Equal(t, domain.T3MigrationStatePostReady, stRunning.Status.VerifiedMigrationState)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "bootID advance must invalidate cache")

	assertMigrationCacheHit(t, srv, ag, "steady running state must hit migration cache")
	calls = ag.migCalls.Load()

	require.NoError(t, os.WriteFile(walPath, []byte("wal-frame-2-longer"), 0o600))
	stWalRunning := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stWalRunning.OK)
	require.Equal(t, domain.T3MigrationStatePostReady, stWalRunning.Status.VerifiedMigrationState)
	require.Equal(t, calls, ag.migCalls.Load(), "active WAL churn during PostReady must keep hitting migration cache")

	ag.migMu.Lock()
	ag.migErr = errors.New("sqlite locked")
	ag.migMu.Unlock()
	dbReplacement := filepath.Join(dbDir, "statev2.sqlite.replace")
	require.NoError(t, os.WriteFile(dbReplacement, []byte("sqlite-v3"), 0o600))
	require.NoError(t, os.Rename(dbReplacement, dbPath))
	stErr := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stErr.OK)
	require.Equal(t, domain.T3MigrationStatePending, stErr.Status.VerifiedMigrationState)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "DB inode replacement during PostReady must invalidate cache")

	ag.migMu.Lock()
	ag.migErr = nil
	ag.migMu.Unlock()
	stRecovered := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stRecovered.OK)
	require.Equal(t, domain.T3MigrationStatePostReady, stRecovered.Status.VerifiedMigrationState)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "error must not be cached")
}

func TestOpStartRuntimeEmptySecretsSkipPreservesCleanupAndSymlinkGuard(t *testing.T) {
	ctx := context.Background()

	emptyDir := t.TempDir()
	ag := &spyDiskUsageAgent{fakeAgent: &fakeAgent{}}
	srv := &Server{
		Runtime:    &fakeRuntime{},
		Agent:      ag,
		Logger:     quiet,
		SecretsDir: emptyDir,
		VerifyDir:  func(string, uint32, uint32) error { return nil },
	}
	res := srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "run-1"})
	require.True(t, res.OK, res.Error)
	require.Equal(t, int32(0), ag.secretsCnt.Load(), "empty secrets dir with 0 secrets should skip write-secrets fork")

	require.NoError(t, os.WriteFile(filepath.Join(emptyDir, "stale_secret"), []byte("old"), 0o400))
	res = srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "run-2"})
	require.True(t, res.OK, res.Error)
	require.Equal(t, int32(1), ag.secretsCnt.Load(), "stale secret file must still invoke WriteSecrets cleanup")

	symDir := filepath.Join(t.TempDir(), "secrets-link")
	require.NoError(t, os.Symlink(t.TempDir(), symDir))
	srv.SecretsDir = symDir
	res = srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "run-3"})
	require.True(t, res.OK, res.Error)
	require.Equal(t, int32(2), ag.secretsCnt.Load(), "symlink secrets dir must never skip WriteSecrets guard")

	srv.SecretsDir = t.TempDir()
	res = srv.Handle(ctx, Request{
		Op:      OpStartRuntime,
		RunOpID: "run-4",
		Secrets: []SecretFile{{Name: "API_KEY", Content: "val"}},
	})
	require.True(t, res.OK, res.Error)
	require.Equal(t, int32(3), ag.secretsCnt.Load())
}

func TestObserveProjectionSessionCache401InvalidationAndBootReplacement(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "t3")
	counterPath := filepath.Join(dir, "issue-count")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
if [ "$1" = "write-ephemeral-key" ]; then
    cat >/dev/null
    exit 0
fi
test "$1" = auth
test "$2 $3" = "session issue"
n=0
if [ -f %q ]; then
    n=$(cat %q)
fi
n=$((n + 1))
printf '%%d' "$n" > %q
printf '{"sessionId":"sess-%%d","token":"tok-%%d","expiresAt":"%s"}\n' "$n" "$n"
`, counterPath, counterPath, counterPath, time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339))
	require.NoError(t, os.WriteFile(bin, []byte(script), 0o700)) //nolint:gosec // test CLI stub

	p := testProjection(t, "run-1", 4)
	var activeToken atomic.Value
	activeToken.Store("tok-1")
	var httpCalls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		wantAuth := "Bearer " + activeToken.Load().(string)
		if r.Header.Get("Authorization") != wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"projection": p,
			"receipt":    t3Receipt(p),
		})
	}))
	defer ts.Close()

	a := &AgentExec{
		Home:            dir,
		T3Bin:           bin,
		Self:            bin,
		Port:            ts.Listener.Addr().(*net.TCPAddr).Port,
		skipCredentials: true,
	}
	rt := &T3Runtime{Agent: a, Proc: NewProc("auth", io.Discard, slog.Default())}
	rt.SetEphemeralKey(dir, "fixture-stdin-only")
	spec := rt.buildSpec(nil, nil)
	a.helperPath = filepath.Join(dir, "registry.json")
	_, err := spec.BeforeStart(t.Context())
	require.NoError(t, err)
	rt.Proc.currentBootID = 1
	rt.Proc.running = true
	t.Cleanup(rt.Stop)

	readIssueCount := func() int {
		b, rerr := os.ReadFile(counterPath) //nolint:gosec // test temp dir
		if errors.Is(rerr, os.ErrNotExist) {
			return 0
		}
		require.NoError(t, rerr)
		n, perr := strconv.Atoi(strings.TrimSpace(string(b)))
		require.NoError(t, perr)
		return n
	}

	for i := 0; i < 5; i++ {
		rec, rerr := a.readManagedProjection(t.Context(), p)
		require.NoError(t, rerr)
		require.True(t, projectionMatches(rec, p))
	}
	require.Equal(t, 1, readIssueCount(), "5 projection reads on same boot must fork t3 auth session issue only once")
	require.Equal(t, int32(5), httpCalls.Load())

	activeToken.Store("tok-2")
	rec, err := a.readManagedProjection(t.Context(), p)
	require.NoError(t, err)
	require.True(t, projectionMatches(rec, p))
	require.Equal(t, 2, readIssueCount(), "HTTP 401 must invalidate cached token and re-issue once")

	rec, err = a.readManagedProjection(t.Context(), p)
	require.NoError(t, err)
	require.True(t, projectionMatches(rec, p))
	require.Equal(t, 2, readIssueCount())

	oldBoot := a.authBoot()
	oldTokenRef := oldBoot.projToken
	require.NotEmpty(t, oldTokenRef)
	activeToken.Store("tok-3")
	spec.AfterAttempt()
	for _, b := range oldTokenRef {
		require.Zero(t, b, "old boot projection token bytes must be zeroed on replacement")
	}
	_, err = spec.BeforeStart(t.Context())
	require.NoError(t, err)
	rt.Proc.currentBootID = 2
	rt.Proc.running = true

	rec, err = a.readManagedProjection(t.Context(), p)
	require.NoError(t, err)
	require.True(t, projectionMatches(rec, p))
	require.Equal(t, 3, readIssueCount(), "new t3AuthBoot must mint a fresh session token")
}

func TestObserveProjectionProgressiveReadinessPoll(t *testing.T) {
	s, req := projectionServer(t)
	a := &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: s.ManagedProjectionPath}
	s.Agent = a
	var probeMu sync.Mutex
	var probeTimes []time.Time
	s.RuntimeReady = func(context.Context) bool {
		probeMu.Lock()
		probeTimes = append(probeTimes, time.Now())
		n := len(probeTimes)
		probeMu.Unlock()
		return n >= 3
	}
	require.NoError(t, writeManagedProjectionFile(s.ManagedProjectionPath, req.ManagedProjection))
	require.NoError(t, s.Runtime.Start(nil, nil))

	obs, err := s.observeProjection(context.Background(), req.ManagedProjection)
	require.NoError(t, err)
	require.NotNil(t, obs)
	probeMu.Lock()
	times := append([]time.Time(nil), probeTimes...)
	probeMu.Unlock()
	require.Len(t, times, 3)
	firstGap := times[1].Sub(times[0])
	totalPoll := times[2].Sub(times[0])
	require.Less(t, firstGap, 120*time.Millisecond, "first progressive poll gap should be well under legacy fixed 150ms interval (got %v)", firstGap)
	require.Less(t, totalPoll, 250*time.Millisecond, "first two progressive poll gaps should complete under legacy 2x150ms (got %v)", totalPoll)
}

func TestReadManagedProjectionInvalidatesCachedTokenOnSecond401And403(t *testing.T) {
	newFixture := func(t *testing.T, handler http.HandlerFunc) (*AgentExec, *domain.ManagedProjection, func() int) {
		t.Helper()
		dir := t.TempDir()
		bin := filepath.Join(dir, "t3")
		counterPath := filepath.Join(dir, "issue-count")
		script := fmt.Sprintf(`#!/bin/sh
set -eu
if [ "$1" = "write-ephemeral-key" ]; then
    cat >/dev/null
    exit 0
fi
test "$1" = auth
test "$2 $3" = "session issue"
n=0
if [ -f %q ]; then
    n=$(cat %q)
fi
n=$((n + 1))
printf '%%d' "$n" > %q
printf '{"sessionId":"sess-%%d","token":"tok-%%d","expiresAt":"%s"}\n' "$n" "$n"
`, counterPath, counterPath, counterPath, time.Now().Add(5*time.Minute).UTC().Format(time.RFC3339))
		require.NoError(t, os.WriteFile(bin, []byte(script), 0o700)) //nolint:gosec // test CLI stub

		ts := httptest.NewServer(handler)
		t.Cleanup(ts.Close)

		a := &AgentExec{
			Home:            dir,
			T3Bin:           bin,
			Self:            bin,
			Port:            ts.Listener.Addr().(*net.TCPAddr).Port,
			skipCredentials: true,
		}
		rt := &T3Runtime{Agent: a, Proc: NewProc("auth", io.Discard, slog.Default())}
		rt.SetEphemeralKey(dir, "fixture-stdin-only")
		spec := rt.buildSpec(nil, nil)
		a.helperPath = filepath.Join(dir, "registry.json")
		_, err := spec.BeforeStart(t.Context())
		require.NoError(t, err)
		rt.Proc.currentBootID = 1
		rt.Proc.running = true
		t.Cleanup(rt.Stop)

		readCount := func() int {
			b, rerr := os.ReadFile(counterPath) //nolint:gosec // test temp dir
			if errors.Is(rerr, os.ErrNotExist) {
				return 0
			}
			require.NoError(t, rerr)
			n, perr := strconv.Atoi(strings.TrimSpace(string(b)))
			require.NoError(t, perr)
			return n
		}
		return a, testProjection(t, "run-s1", 5), readCount
	}

	t.Run("two_consecutive_401s_clear_cached_token", func(t *testing.T) {
		var httpCalls atomic.Int32
		a, p, readCount := newFixture(t, func(w http.ResponseWriter, _ *http.Request) {
			httpCalls.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		})
		_, err := a.readManagedProjection(t.Context(), p)
		require.ErrorIs(t, err, errProjectionUnconfirmed)
		require.Equal(t, int32(2), httpCalls.Load(), "must attempt initial + 1 retry")
		require.Equal(t, 2, readCount())

		boot := a.authBoot()
		a.authMu.Lock()
		cached := append([]byte(nil), boot.projToken...)
		expiry := boot.projTokenExpiry
		a.authMu.Unlock()
		require.Empty(t, cached, "second 401 must clear cached boot.projToken")
		require.True(t, expiry.IsZero(), "second 401 must clear cached boot.projTokenExpiry")

		_, err = a.readManagedProjection(t.Context(), p)
		require.ErrorIs(t, err, errProjectionUnconfirmed)
		require.Equal(t, 4, readCount())
	})

	t.Run("403_invalidates_and_clears_on_second_rejection", func(t *testing.T) {
		var allowToken atomic.Value
		allowToken.Store("tok-2")
		var pRef atomic.Pointer[domain.ManagedProjection]
		a, p, readCount := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
			want := allowToken.Load().(string)
			if want == "" || r.Header.Get("Authorization") != "Bearer "+want {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			proj := pRef.Load()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"projection": proj,
				"receipt":    t3Receipt(proj),
			})
		})
		pRef.Store(p)

		rec, err := a.readManagedProjection(t.Context(), p)
		require.NoError(t, err)
		require.True(t, projectionMatches(rec, p))
		require.Equal(t, 2, readCount())

		allowToken.Store("")
		_, err = a.readManagedProjection(t.Context(), p)
		require.ErrorIs(t, err, errProjectionUnconfirmed)
		require.Equal(t, 3, readCount())

		boot := a.authBoot()
		a.authMu.Lock()
		cached := append([]byte(nil), boot.projToken...)
		expiry := boot.projTokenExpiry
		a.authMu.Unlock()
		require.Empty(t, cached, "second 403 must clear cached boot.projToken")
		require.True(t, expiry.IsZero(), "second 403 must clear cached boot.projTokenExpiry")
	})
}

func TestOpStatusReadT3MigrationsCacheSecurityAndIdentityInvalidation(t *testing.T) {
	t3Home := realTempDir(t)
	dbDir := filepath.Join(t3Home, "userdata")
	require.NoError(t, os.MkdirAll(dbDir, 0o700))
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	walPath := dbPath + "-wal"
	shmPath := dbPath + "-shm"
	require.NoError(t, os.WriteFile(dbPath, []byte("sqlite-v1"), 0o600))

	rt := newFakeReservationRuntime()
	ag := &spyDiskUsageAgent{
		fakeAgent:  &fakeAgent{},
		migDBPath:  dbPath,
		migEntries: []T3MigrationEntry{{ID: 1, Name: "init"}},
	}
	srv := &Server{
		Runtime:      rt,
		Agent:        ag,
		Logger:       quiet,
		RuntimeReady: func(context.Context) bool { return true },
	}
	ctx := context.Background()

	assertCacheHit := func(msg string) {
		t.Helper()
		assertMigrationCacheHit(t, srv, ag, msg)
	}

	st := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	require.Equal(t, int32(1), ag.migCalls.Load())
	assertCacheHit("repeat OpStatus with unchanged file and ancestors must hit cache")
	calls := ag.migCalls.Load()

	origInfo, err := os.Lstat(dbPath)
	require.NoError(t, err)
	replacement := filepath.Join(dbDir, "statev2.sqlite.new")
	require.NoError(t, os.WriteFile(replacement, []byte("sqlite-v2"), 0o600))
	require.NoError(t, os.Chtimes(replacement, origInfo.ModTime(), origInfo.ModTime()))
	require.NoError(t, os.Rename(replacement, dbPath))
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "same-size same-mtime inode replacement must invalidate cache")

	require.NoError(t, os.Chmod(dbPath, 0o644)) //nolint:gosec // test verifies mode-change cache invalidation
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "mode change must invalidate cache")

	require.NoError(t, os.Chmod(dbPath, 0o000))
	t.Cleanup(func() { _ = os.Chmod(dbPath, 0o600) })
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "unreadable file must invalidate cache")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "unreadable file must never hit cache")

	require.NoError(t, os.Chmod(dbPath, 0o600))
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load())
	assertCacheHit("readable file after chmod restore must hit cache")
	calls = ag.migCalls.Load()

	realTarget := filepath.Join(t.TempDir(), "real.sqlite")
	require.NoError(t, os.WriteFile(realTarget, []byte("sqlite-v2"), 0o600))
	require.NoError(t, os.Remove(dbPath))
	require.NoError(t, os.Symlink(realTarget, dbPath))
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "symlink DB must invalidate cache")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "symlink DB must never be cached")

	require.NoError(t, os.Remove(dbPath))
	require.NoError(t, os.WriteFile(dbPath, []byte("sqlite-v3"), 0o600))
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load())
	assertCacheHit("restored regular DB file must hit cache")
	calls = ag.migCalls.Load()

	require.NoError(t, os.WriteFile(walPath, []byte("wal-frame-A"), 0o600))
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load())
	walInfo, err := os.Lstat(walPath)
	require.NoError(t, err)
	walNew := filepath.Join(dbDir, "statev2.sqlite-wal.new")
	require.NoError(t, os.WriteFile(walNew, []byte("wal-frame-B"), 0o600))
	require.NoError(t, os.Chtimes(walNew, walInfo.ModTime(), walInfo.ModTime()))
	require.NoError(t, os.Rename(walNew, walPath))
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "same-size same-mtime WAL rebuild must invalidate cache")

	require.NoError(t, os.WriteFile(shmPath, []byte("shm-v1"), 0o600))
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "-shm creation must invalidate cache")

	require.NoError(t, os.Chmod(dbDir, 0o600))
	t.Cleanup(func() { _ = os.Chmod(dbDir, 0o700) }) //nolint:gosec // test restores directory execute permission
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "non-traversable parent dir must invalidate cache")
	require.NoError(t, os.Chmod(dbDir, 0o700)) //nolint:gosec // test restores directory execute permission

	realUserdata := filepath.Join(t.TempDir(), "real-userdata")
	require.NoError(t, os.MkdirAll(realUserdata, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(realUserdata, "statev2.sqlite"), []byte("sqlite-v3"), 0o600))
	require.NoError(t, os.RemoveAll(dbDir))
	require.NoError(t, os.Symlink(realUserdata, dbDir))
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "symlink parent dir must bypass cache")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "symlink parent dir must never be cached")
}

func TestMigrationAncestorDirsFullChainFromRoot(t *testing.T) {
	dirs, ok := migrationAncestorDirs("/home/agent/.t3/userdata/statev2.sqlite")
	require.True(t, ok)
	require.Equal(t, []string{
		"/",
		"/home",
		"/home/agent",
		"/home/agent/.t3",
		"/home/agent/.t3/userdata",
	}, dirs)

	rootDirs, ok := migrationAncestorDirs("/statev2.sqlite")
	require.True(t, ok)
	require.Equal(t, []string{"/"}, rootDirs)

	_, ok = migrationAncestorDirs("userdata/statev2.sqlite")
	require.False(t, ok, "relative path must not be cacheable")
}

func TestOpStatusReadT3MigrationsCacheFullAncestorPermissionsAndACL(t *testing.T) {
	// external: macOS maps /tmp to /private/tmp; resolve canonical /tmp so system
	// ancestors above test root are symlink-free and world-traversable (0755/1777).
	tmpRoot, err := filepath.EvalSymlinks("/tmp")
	require.NoError(t, err)
	baseDir, err := os.MkdirTemp(tmpRoot, "oginit-mig-ancestors-*")
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = filepath.WalkDir(baseDir, func(p string, d os.DirEntry, werr error) error {
			if werr == nil && d.Type()&os.ModeSymlink == 0 && d.IsDir() {
				_ = os.Chmod(p, 0o755) //nolint:gosec // test cleanup
			}
			return nil
		})
		_ = os.RemoveAll(baseDir)
	})
	require.NoError(t, os.Chmod(baseDir, 0o755)) //nolint:gosec // traversable test root

	homeParent := filepath.Join(baseDir, "home")
	agentHome := filepath.Join(homeParent, "agent")
	t3Dir := filepath.Join(agentHome, ".t3")
	dbDir := filepath.Join(t3Dir, "userdata")
	for _, d := range []string{homeParent, agentHome, t3Dir, dbDir} {
		require.NoError(t, os.MkdirAll(d, 0o755)) //nolint:gosec // traversable test hierarchy
		require.NoError(t, os.Chmod(d, 0o755))    //nolint:gosec // bypass umask
	}
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	require.NoError(t, os.WriteFile(dbPath, []byte("sqlite-v1"), 0o644)) //nolint:gosec // readable by non-owner agent UID
	require.NoError(t, os.Chmod(dbPath, 0o644))                          //nolint:gosec // bypass umask

	homeInfo, err := os.Lstat(homeParent)
	require.NoError(t, err)
	homeKey, ok := statFileKeyFromInfo(homeInfo)
	require.True(t, ok)
	homeGID := homeKey.gid

	curUID := uint32(os.Geteuid()) //nolint:gosec // effective uid is non-negative on Unix
	curGID := uint32(os.Getegid()) //nolint:gosec // effective gid is non-negative on Unix
	otherUID := curUID + 1000
	otherGID := max(curGID, homeGID) + 1000

	var aclTarget atomic.Value
	aclTarget.Store("")

	rt := newFakeReservationRuntime()
	ag := &spyDiskUsageAgent{
		fakeAgent:   &fakeAgent{},
		migDBPath:   dbPath,
		migHasCreds: true,
		migUID:      otherUID,
		migGID:      otherGID,
		migEntries:  []T3MigrationEntry{{ID: 1, Name: "init"}},
	}
	srv := &Server{
		Runtime:      rt,
		Agent:        ag,
		Logger:       quiet,
		RuntimeReady: func(context.Context) bool { return true },
		migPathHasACL: func(p string) bool {
			target, _ := aclTarget.Load().(string)
			return target != "" && p == target
		},
	}
	ctx := context.Background()

	st := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	require.Equal(t, int32(1), ag.migCalls.Load())
	assertMigrationCacheHit(t, srv, ag, "distinct agent UID/GID with traversable ancestors must hit cache")
	calls := ag.migCalls.Load()

	require.NoError(t, os.Chmod(homeParent, 0o750)) //nolint:gosec // revoke other execute bit on /home
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "revoking traverse on /home ancestor must invalidate cache")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "non-traversable /home ancestor must never hit cache")

	require.NoError(t, os.Chmod(homeParent, 0o755)) //nolint:gosec // restore other execute bit
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load())
	assertMigrationCacheHit(t, srv, ag, "restoring traverse on /home ancestor must hit cache")
	calls = ag.migCalls.Load()

	require.NoError(t, os.Chmod(agentHome, 0o750)) //nolint:gosec // revoke other execute bit on /home/agent
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "revoking traverse on /home/agent must invalidate cache")
	require.NoError(t, os.Chmod(agentHome, 0o755)) //nolint:gosec // restore

	require.NoError(t, os.Chmod(dbPath, 0o640)) //nolint:gosec // revoke other read bit on DB
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "revoking other read bit on DB must invalidate cache")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "unreadable DB for agent UID/GID must never hit cache")
	require.NoError(t, os.Chmod(dbPath, 0o644)) //nolint:gosec // restore

	ag.migGID = homeGID
	require.NoError(t, os.Chmod(homeParent, 0o750)) //nolint:gosec // group has x, other does not
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load())
	assertMigrationCacheHit(t, srv, ag, "matching group with x bit on /home must hit cache")
	calls = ag.migCalls.Load()

	require.NoError(t, os.Chmod(homeParent, 0o705)) //nolint:gosec // group lacks x even though other has x
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "POSIX group without x must deny even when other has x")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "denied group on /home must never hit cache")
	require.NoError(t, os.Chmod(homeParent, 0o755)) //nolint:gosec // restore
	ag.migGID = otherGID

	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load())
	assertMigrationCacheHit(t, srv, ag, "restoring other GID and traversable /home must hit cache")
	calls = ag.migCalls.Load()

	aclTarget.Store(homeParent)
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "ACL on /home ancestor must invalidate cache")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "ACL on /home ancestor must never hit cache")

	aclTarget.Store(dbPath)
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "ACL on DB file must bypass cache")

	aclTarget.Store("")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load())
	assertMigrationCacheHit(t, srv, ag, "clearing ACL must allow caching again")
	calls = ag.migCalls.Load()

	homeLink := filepath.Join(baseDir, "home-link")
	require.NoError(t, os.Symlink(homeParent, homeLink))
	ag.migDBPath = filepath.Join(homeLink, "agent", ".t3", "userdata", "statev2.sqlite")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "symlinked /home ancestor must invalidate cache")
	st = srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, st.OK)
	calls++
	require.Equal(t, calls, ag.migCalls.Load(), "symlinked /home ancestor must never hit cache")
}

func TestOpStatusRuntimeReadyClearedWhenProcessStopsOrRestartsDuringMigrationObservation(t *testing.T) {
	ctx := context.Background()

	t.Run("stops_during_migration_read", func(t *testing.T) {
		rt := newFakeReservationRuntime()
		ag := &spyDiskUsageAgent{
			fakeAgent:  &fakeAgent{},
			migEntries: []T3MigrationEntry{{ID: 1, Name: "init"}},
		}
		srv := &Server{
			Runtime:      rt,
			Agent:        ag,
			Logger:       quiet,
			RuntimeReady: func(context.Context) bool { return true },
		}
		require.True(t, srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "op_1", ConfigSeq: 1}).OK)

		ag.migMu.Lock()
		ag.onReadMig = func() { rt.Stop() }
		ag.migMu.Unlock()

		st := srv.Handle(ctx, Request{Op: OpStatus})
		require.True(t, st.OK)
		require.NotNil(t, st.Status.RuntimeReady)
		require.False(t, *st.Status.RuntimeReady, "RuntimeReady must be false when process stops before migration observation completes")
		require.Equal(t, domain.T3MigrationStatePending, st.Status.VerifiedMigrationState)
	})

	t.Run("restarts_during_migration_read", func(t *testing.T) {
		rt := newFakeReservationRuntime()
		ag := &spyDiskUsageAgent{
			fakeAgent:  &fakeAgent{},
			migEntries: []T3MigrationEntry{{ID: 1, Name: "init"}},
		}
		srv := &Server{
			Runtime:      rt,
			Agent:        ag,
			Logger:       quiet,
			RuntimeReady: func(context.Context) bool { return true },
		}
		require.True(t, srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "op_1", ConfigSeq: 1}).OK)

		ag.migMu.Lock()
		ag.onReadMig = func() {
			rt.proc.mu.Lock()
			rt.proc.currentBootID++
			rt.proc.mu.Unlock()
		}
		ag.migMu.Unlock()

		st := srv.Handle(ctx, Request{Op: OpStatus})
		require.True(t, st.OK)
		require.NotNil(t, st.Status.RuntimeReady)
		require.False(t, *st.Status.RuntimeReady, "RuntimeReady must be false when process boot changes during migration observation")
		require.Equal(t, domain.T3MigrationStatePending, st.Status.VerifiedMigrationState)
	})

	t.Run("run_op_changes_during_migration_read", func(t *testing.T) {
		rt := newFakeReservationRuntime()
		ag := &spyDiskUsageAgent{
			fakeAgent:  &fakeAgent{},
			migEntries: []T3MigrationEntry{{ID: 1, Name: "init"}},
		}
		srv := &Server{
			Runtime:      rt,
			Agent:        ag,
			Logger:       quiet,
			RuntimeReady: func(context.Context) bool { return true },
		}
		require.True(t, srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "op_1", ConfigSeq: 1}).OK)

		ag.migMu.Lock()
		ag.onReadMig = func() { srv.drain.ResetForRun("op_2") }
		ag.migMu.Unlock()

		st := srv.Handle(ctx, Request{Op: OpStatus})
		require.True(t, st.OK)
		require.NotNil(t, st.Status.RuntimeReady)
		require.False(t, *st.Status.RuntimeReady, "RuntimeReady must be false when run identity changes during migration observation")
		require.Equal(t, domain.T3MigrationStatePending, st.Status.VerifiedMigrationState)
	})

	t.Run("stops_during_readiness_probe", func(t *testing.T) {
		rt := newFakeReservationRuntime()
		ag := &spyDiskUsageAgent{
			fakeAgent:  &fakeAgent{},
			migEntries: []T3MigrationEntry{{ID: 1, Name: "init"}},
		}
		srv := &Server{
			Runtime: rt,
			Agent:   ag,
			Logger:  quiet,
			RuntimeReady: func(context.Context) bool {
				rt.Stop()
				return true
			},
		}
		require.True(t, srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "op_1", ConfigSeq: 1}).OK)

		st := srv.Handle(ctx, Request{Op: OpStatus})
		require.True(t, st.OK)
		require.NotNil(t, st.Status.RuntimeReady)
		require.False(t, *st.Status.RuntimeReady, "RuntimeReady must be false when process stops during readiness probe")
		require.Equal(t, domain.T3MigrationStatePending, st.Status.VerifiedMigrationState)
		require.Equal(t, int32(0), ag.migCalls.Load())
	})
}

func TestServeContextShutdownRacesInFlightConnOpStatusNoLeak(t *testing.T) {
	baseG := runtime.NumGoroutine()
	for iter := 0; iter < 10; iter++ {
		ag := &spyDiskUsageAgent{
			fakeAgent: &fakeAgent{},
			wsDir:     t.TempDir(),
			homeDir:   t.TempDir(),
			delay:     2 * time.Second,
		}
		accepted := make(chan struct{}, 1)
		srv := &Server{
			Runtime:      &fakeRuntime{},
			Agent:        ag,
			Logger:       quiet,
			DiskUsageTTL: time.Millisecond,
			PeerUID: func(net.Conn) (uint32, error) {
				select {
				case accepted <- struct{}{}:
				default:
				}
				return 0, nil
			},
		}
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)

		serveDone := make(chan error, 1)
		go func() {
			serveDone <- srv.ServeContext(context.Background(), lis)
		}()

		conn, err := net.Dial("tcp", lis.Addr().String())
		require.NoError(t, err)
		select {
		case <-accepted:
		case <-time.After(time.Second):
			t.Fatal("accepted connection did not enter handle")
		}

		if iter%2 == 0 {
			require.NoError(t, lis.Close())
			_, err = conn.Write([]byte(`{"op":"status"}` + "\n"))
			require.NoError(t, err)
		} else {
			go func() { _ = lis.Close() }()
			_, err = conn.Write([]byte(`{"op":"status"}` + "\n"))
			require.NoError(t, err)
		}

		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var resp Response
		_ = json.NewDecoder(conn).Decode(&resp)
		_ = conn.Close()

		select {
		case err := <-serveDone:
			require.NoError(t, err)
		case <-time.After(2 * time.Second):
			t.Fatal("ServeContext did not return promptly after listener close")
		}

		srv.diskMu.Lock()
		refreshing := srv.diskRefreshing
		shuttingDown := srv.diskShuttingDown
		srv.diskMu.Unlock()
		require.True(t, shuttingDown)
		require.False(t, refreshing, "no async disk-usage task may remain running after ServeContext returns")
	}

	require.Eventually(t, func() bool {
		return runtime.NumGoroutine() <= baseG+2
	}, 2*time.Second, 10*time.Millisecond, "in-flight OpStatus during shutdown must not leak goroutines")
}

func BenchmarkOpStatusHugeWorkspaceSyncBefore(b *testing.B) {
	wsDir := b.TempDir()
	homeDir := b.TempDir()
	populateHugeWorkspace(b, wsDir, 25000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = dirDiskBytes(wsDir)
		_ = dirDiskBytes(homeDir)
	}
}

func BenchmarkOpStatusHugeWorkspaceAsyncAfter(b *testing.B) {
	wsDir := b.TempDir()
	homeDir := b.TempDir()
	populateHugeWorkspace(b, wsDir, 25000)
	ag := &spyDiskUsageAgent{fakeAgent: &fakeAgent{}, wsDir: wsDir, homeDir: homeDir}
	srv := &Server{
		Runtime:      &fakeRuntime{},
		Agent:        ag,
		Logger:       quiet,
		DiskUsageTTL: 30 * time.Second,
	}
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		srv.diskMu.Lock()
		srv.diskCachedAt = time.Time{}
		srv.diskMu.Unlock()
		res := srv.Handle(ctx, Request{Op: OpStatus})
		if !res.OK {
			b.Fatal(res.Error)
		}
	}
	b.StopTimer()
	srv.waitDiskUsage()
}

func BenchmarkReadT3MigrationsUncachedBefore(b *testing.B) {
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		b.Skip("sqlite3 not installed")
	}
	t3Home := b.TempDir()
	dbDir := filepath.Join(t3Home, "userdata")
	require.NoError(b, os.MkdirAll(dbDir, 0o700))
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	require.NoError(b, exec.Command(sqliteBin, dbPath,
		"CREATE TABLE effect_sql_migrations (migration_id INT PRIMARY KEY, name TEXT);"+
			"INSERT INTO effect_sql_migrations VALUES (1, 'init'), (2, 'threads');",
	).Run())
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		entries, rerr := ReadT3MigrationsFromDB(ctx, sqliteBin, t3Home)
		if rerr != nil || len(entries) != 2 {
			b.Fatalf("entries=%v err=%v", entries, rerr)
		}
	}
}

type realSQLiteMigrationAgent struct {
	*fakeAgent
	sqliteBin string
	t3Home    string
}

func (a *realSQLiteMigrationAgent) T3MigrationDBPath() string {
	return filepath.Join(a.t3Home, "userdata", "statev2.sqlite")
}

func (a *realSQLiteMigrationAgent) ReadT3Migrations(ctx context.Context) ([]T3MigrationEntry, error) {
	return ReadT3MigrationsFromDB(ctx, a.sqliteBin, a.t3Home)
}

func BenchmarkReadT3MigrationsCachedAfter(b *testing.B) {
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		b.Skip("sqlite3 not installed")
	}
	t3Home := realTempDir(b)
	dbDir := filepath.Join(t3Home, "userdata")
	require.NoError(b, os.MkdirAll(dbDir, 0o700))
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	require.NoError(b, exec.Command(sqliteBin, dbPath,
		"CREATE TABLE effect_sql_migrations (migration_id INT PRIMARY KEY, name TEXT);"+
			"INSERT INTO effect_sql_migrations VALUES (1, 'init'), (2, 'threads');",
	).Run())
	rt := newFakeReservationRuntime()
	ag := &realSQLiteMigrationAgent{fakeAgent: &fakeAgent{}, sqliteBin: sqliteBin, t3Home: t3Home}
	srv := &Server{
		Runtime:      rt,
		Agent:        ag,
		Logger:       quiet,
		RuntimeReady: func(context.Context) bool { return true },
	}
	ctx := context.Background()
	st := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(b, st.OK)
	require.Len(b, st.Status.RecordedMigrations, 2)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := srv.Handle(ctx, Request{Op: OpStatus})
		if !res.OK || len(res.Status.RecordedMigrations) != 2 {
			b.Fatalf("res=%+v", res)
		}
	}
}

func BenchmarkReadManagedProjectionUncachedVsCached(b *testing.B) {
	dir := b.TempDir()
	bin := filepath.Join(dir, "t3")
	script := fmt.Sprintf(`#!/bin/sh
printf '{"sessionId":"sess-1","token":"tok-bench","expiresAt":"%s"}\n'
`, time.Now().Add(9*time.Minute).UTC().Format(time.RFC3339))
	require.NoError(b, os.WriteFile(bin, []byte(script), 0o700)) //nolint:gosec // benchmark CLI stub

	p := &domain.ManagedProjection{
		Version:          domain.ManagedProjectionVersion,
		RunOpID:          "run-bench",
		ConfigSeq:        1,
		PolicyGeneration: 1,
		Providers:        []domain.ProjectedProvider{},
		MCP:              domain.ProjectedMCP{Rules: []domain.ProjectedMCPRule{}},
	}
	digest, err := domain.ManagedProjectionDigest(p)
	require.NoError(b, err)
	p.NormalizedDigest = digest
	rec := t3Receipt(p)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-bench" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"projection": p, "receipt": rec})
	}))
	defer ts.Close()

	a := &AgentExec{
		Home:            dir,
		T3Bin:           bin,
		Self:            bin,
		Port:            ts.Listener.Addr().(*net.TCPAddr).Port,
		skipCredentials: true,
	}
	rt := &T3Runtime{Agent: a, Proc: NewProc("bench", io.Discard, slog.Default())}
	rt.SetEphemeralKey(dir, "bench-key")
	spec := rt.buildSpec(nil, nil)
	a.helperPath = filepath.Join(dir, "registry.json")
	_, err = spec.BeforeStart(context.Background())
	require.NoError(b, err)
	rt.Proc.currentBootID = 1
	rt.Proc.running = true
	b.Cleanup(rt.Stop)

	b.Run("UncachedBefore", func(b *testing.B) {
		ctx := context.Background()
		for i := 0; i < b.N; i++ {
			tok, err := a.IssueSession(ctx, DrainScopes, "10m", "opengent-drain")
			if err != nil {
				b.Fatal(err)
			}
			if _, _, err := fetchManagedProjectionWithClient(ctx, NewT3LoopbackClient(10*time.Second), a.Port, tok, p); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("CachedAfter", func(b *testing.B) {
		ctx := context.Background()
		if _, err := a.readManagedProjection(ctx, p); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := a.readManagedProjection(ctx, p); err != nil {
				b.Fatal(err)
			}
		}
	})
}
