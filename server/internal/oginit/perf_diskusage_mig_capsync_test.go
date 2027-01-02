package oginit

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func populateNestedWorkspaceDepth6(tb testing.TB, root string, totalFiles int) int64 {
	tb.Helper()
	payload := []byte("0123456789abcdef0123456789abcdef")
	const branch = 2
	const depth = 6
	var leafDirs []string
	var buildDirs func(cur string, level int)
	buildDirs = func(cur string, level int) {
		if level == depth {
			leafDirs = append(leafDirs, cur)
			return
		}
		for b := range branch {
			next := filepath.Join(cur, fmt.Sprintf("d%d_%d", level, b))
			require.NoError(tb, os.MkdirAll(next, 0o750))
			buildDirs(next, level+1)
		}
	}
	buildDirs(root, 0)
	var expected int64
	for i := range totalFiles {
		dir := leafDirs[i%len(leafDirs)]
		p := filepath.Join(dir, fmt.Sprintf("file-%05d.txt", i))
		require.NoError(tb, os.WriteFile(p, payload, 0o600))
		expected += int64(len(payload))
	}
	return expected
}

func referenceWalkDiskBytes(root string) int64 {
	if root == "" {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best-effort usage collection
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func TestDirDiskBytesMatchesReferenceAndSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "big.bin"), bytes.Repeat([]byte("Z"), 4096), 0o600))

	expected := populateNestedWorkspaceDepth6(t, root, 400)
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "link-dir")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "big.bin"), filepath.Join(root, "link-file")))

	require.Equal(t, expected, referenceWalkDiskBytes(root))
	require.Equal(t, expected, dirDiskBytes(root))
	require.Equal(t, int64(0), dirDiskBytes(""))
	require.Equal(t, int64(0), dirDiskBytes(filepath.Join(root, "link-dir")))
	require.Equal(t, int64(4096), dirDiskBytes(filepath.Join(outside, "big.bin")))
}

func BenchmarkDirDiskBytes15kNestedDepth6(b *testing.B) {
	root := b.TempDir()
	expected := populateNestedWorkspaceDepth6(b, root, 15000)
	require.Equal(b, expected, dirDiskBytes(root))

	b.Run("before_reference_walkdir", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if got := referenceWalkDiskBytes(root); got != expected {
				b.Fatalf("got %d, want %d", got, expected)
			}
		}
	})

	b.Run("default_gomaxprocs", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if got := dirDiskBytes(root); got != expected {
				b.Fatalf("got %d, want %d", got, expected)
			}
		}
	})

	b.Run("gomaxprocs_1", func(b *testing.B) {
		prev := runtime.GOMAXPROCS(1)
		defer runtime.GOMAXPROCS(prev)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if got := dirDiskBytes(root); got != expected {
				b.Fatalf("got %d, want %d", got, expected)
			}
		}
	})
}

type fakeTimedDiskUsageAgent struct {
	*fakeAgent
	mu          sync.Mutex
	calls       int
	returnErr   error
	wsBytes     int64
	homeBytes   int64
	advanceTime func(time.Duration)
	simElapsed  time.Duration
}

func (a *fakeTimedDiskUsageAgent) DiskUsage(_ context.Context) (int64, int64, error) {
	a.mu.Lock()
	a.calls++
	err := a.returnErr
	ws, home := a.wsBytes, a.homeBytes
	adv := a.advanceTime
	el := a.simElapsed
	a.mu.Unlock()
	if adv != nil && el > 0 {
		adv(el)
	}
	return ws, home, err
}

func TestPopulateDiskUsageTimeoutExponentialBackoff(t *testing.T) {
	var nowMu sync.Mutex
	curTime := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		curTime = curTime.Add(d)
		nowMu.Unlock()
	}

	ag := &fakeTimedDiskUsageAgent{
		fakeAgent:   &fakeAgent{},
		returnErr:   context.DeadlineExceeded,
		advanceTime: advance,
		simElapsed:  diskUsageRefreshTimeout,
	}
	srv := &Server{
		Runtime:      &fakeRuntime{},
		Agent:        ag,
		Logger:       quiet,
		DiskUsageTTL: 30 * time.Second,
		diskNow:      getNow,
	}
	ctx := context.Background()

	expectedBackoffs := []time.Duration{
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		32 * time.Second,
		64 * time.Second,
		128 * time.Second,
		256 * time.Second,
		5 * time.Minute,
		5 * time.Minute,
	}
	for i, wantBackoff := range expectedBackoffs {
		res := srv.Handle(ctx, Request{Op: OpStatus})
		require.True(t, res.OK)
		srv.waitDiskUsage()
		ag.mu.Lock()
		require.Equal(t, i+1, ag.calls)
		ag.mu.Unlock()

		srv.diskMu.Lock()
		retryAfter := srv.diskRetryAfter
		consec := srv.diskConsecutiveErr
		srv.diskMu.Unlock()
		require.Equal(t, i+1, consec)
		require.Equal(t, wantBackoff, retryAfter.Sub(getNow()))

		advance(wantBackoff - time.Millisecond)
		resCooldown := srv.Handle(ctx, Request{Op: OpStatus})
		require.True(t, resCooldown.OK)
		srv.waitDiskUsage()
		ag.mu.Lock()
		require.Equal(t, i+1, ag.calls, "must stay in exponential backoff cooldown before %v", wantBackoff)
		ag.mu.Unlock()

		advance(time.Millisecond)
	}

	startWindow := getNow()
	const simWindow = 10 * time.Minute
	callsBefore := ag.calls
	for getNow().Sub(startWindow) < simWindow {
		res := srv.Handle(ctx, Request{Op: OpStatus})
		require.True(t, res.OK)
		srv.waitDiskUsage()
		advance(time.Second)
	}
	windowCalls := ag.calls - callsBefore
	require.LessOrEqual(t, windowCalls, 2, "capped 5m backoff must keep 10s-timeout duty cycle <= 3.3% (<=2 runs per 10m)")

	ag.mu.Lock()
	ag.returnErr = nil
	ag.wsBytes = 4200
	ag.homeBytes = 800
	ag.simElapsed = 4 * time.Second
	ag.mu.Unlock()

	advance(5 * time.Minute)
	resOK := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, resOK.OK)
	srv.waitDiskUsage()

	srv.diskMu.Lock()
	require.Equal(t, 0, srv.diskConsecutiveErr, "success must reset consecutive error count")
	require.True(t, srv.diskRetryAfter.IsZero())
	require.Equal(t, 4*time.Second, srv.diskLastElapsed)
	srv.diskMu.Unlock()

	callsAfterSuccess := ag.calls
	advance(79 * time.Second)
	resScaled := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, resScaled.OK)
	require.Equal(t, int64(4200), resScaled.Status.WorkspaceDiskBytes)
	srv.waitDiskUsage()
	require.Equal(t, callsAfterSuccess, ag.calls, "4s scan must scale effective TTL to 20*4s=80s (<=5% CPU duty cycle)")

	advance(2 * time.Second)
	resRefresh := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, resRefresh.OK)
	srv.waitDiskUsage()
	require.Equal(t, callsAfterSuccess+1, ag.calls, "refresh must run once 80s scaled TTL expires")
}

func TestAgentExecReadT3MigrationsDirectSQLite(t *testing.T) {
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not installed")
	}
	t3Home := realTempDir(t)
	a := &AgentExec{
		Home:            t3Home,
		T3Home:          t3Home,
		Self:            "/nonexistent/og-init-should-not-be-invoked",
		skipCredentials: true,
		sqliteBin:       sqliteBin,
	}

	entries, err := a.ReadT3Migrations(context.Background())
	require.NoError(t, err)
	require.Empty(t, entries)

	dbDir := filepath.Join(t3Home, "userdata")
	require.NoError(t, os.MkdirAll(dbDir, 0o700))
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	require.NoError(t, exec.Command(sqliteBin, dbPath, "CREATE TABLE other_table (id INT);").Run())

	entries, err = a.ReadT3Migrations(context.Background())
	require.NoError(t, err)
	require.Empty(t, entries)

	require.NoError(t, exec.Command(sqliteBin, dbPath,
		"CREATE TABLE effect_sql_migrations (migration_id INT PRIMARY KEY, name TEXT);"+
			"INSERT INTO effect_sql_migrations VALUES (1, 'init'), (2, 'threads');",
	).Run())

	entries, err = a.ReadT3Migrations(context.Background())
	require.NoError(t, err)
	require.Equal(t, []T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 2, Name: "threads"}}, entries)
}

type countingSQLiteMigrationAgent struct {
	*fakeAgent
	sqliteBin string
	t3Home    string
	calls     atomic.Int64
}

func (a *countingSQLiteMigrationAgent) T3MigrationDBPath() string {
	return filepath.Join(a.t3Home, "userdata", "statev2.sqlite")
}

func (a *countingSQLiteMigrationAgent) ReadT3Migrations(ctx context.Context) ([]T3MigrationEntry, error) {
	a.calls.Add(1)
	return ReadT3MigrationsFromDB(ctx, a.sqliteBin, a.t3Home)
}

func TestObserveT3MigrationsPostReadyActiveWALChurnZeroForks(t *testing.T) {
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not installed")
	}
	t3Home := realTempDir(t)
	dbDir := filepath.Join(t3Home, "userdata")
	require.NoError(t, os.MkdirAll(dbDir, 0o700))
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	require.NoError(t, exec.Command(sqliteBin, dbPath,
		"PRAGMA journal_mode=WAL;"+
			"CREATE TABLE effect_sql_migrations (migration_id INT PRIMARY KEY, name TEXT);"+
			"INSERT INTO effect_sql_migrations VALUES (1, 'init'), (2, 'wal_ready');"+
			"CREATE TABLE activity (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT);",
	).Run())

	rt := newFakeReservationRuntime()
	ag := &countingSQLiteMigrationAgent{fakeAgent: &fakeAgent{}, sqliteBin: sqliteBin, t3Home: t3Home}
	srv := &Server{
		Runtime:      rt,
		Agent:        ag,
		Logger:       quiet,
		RuntimeReady: func(context.Context) bool { return true },
	}
	ctx := context.Background()
	require.True(t, srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "run_wal", ConfigSeq: 1}).OK)

	first := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, first.OK)
	require.Equal(t, domain.T3MigrationStatePostReady, first.Status.VerifiedMigrationState)
	require.Len(t, first.Status.RecordedMigrations, 2)
	require.Equal(t, int64(1), ag.calls.Load())

	for i := range 10 {
		require.NoError(t, exec.Command(sqliteBin, dbPath,
			fmt.Sprintf("INSERT INTO activity(body) VALUES ('payload-%d-%s');", i, strings.Repeat("x", 256)),
		).Run())
		st := srv.Handle(ctx, Request{Op: OpStatus})
		require.True(t, st.OK)
		require.Equal(t, domain.T3MigrationStatePostReady, st.Status.VerifiedMigrationState)
		require.Len(t, st.Status.RecordedMigrations, 2)
	}
	require.Equal(t, int64(1), ag.calls.Load(), "active SQLite WAL writes during PostReady must trigger 0 extra forks")

	require.NoError(t, exec.Command(sqliteBin, dbPath, "PRAGMA wal_checkpoint(TRUNCATE);").Run())
	stCheckpoint := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stCheckpoint.OK)
	require.Equal(t, domain.T3MigrationStatePostReady, stCheckpoint.Status.VerifiedMigrationState)
	require.Equal(t, int64(1), ag.calls.Load(), "SQLite WAL checkpoint changing DB size/mtime on same inode must not re-fork")

	require.NoError(t, os.Chmod(dbPath, 0o600))
	stChmod := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stChmod.OK)
	require.Equal(t, int64(2), ag.calls.Load(), "DB mode change must immediately invalidate PostReady cache")

	require.True(t, srv.Handle(ctx, Request{Op: OpStopRuntime}).OK)
	stStopped := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stStopped.OK)
	require.Equal(t, domain.T3MigrationStateAtRest, stStopped.Status.VerifiedMigrationState)
	require.Equal(t, int64(3), ag.calls.Load(), "quiescent stop must immediately invalidate PostReady cache")
}

func BenchmarkObserveT3MigrationsActiveWAL(b *testing.B) {
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		b.Skip("sqlite3 not installed")
	}
	t3Home := realTempDir(b)
	dbDir := filepath.Join(t3Home, "userdata")
	require.NoError(b, os.MkdirAll(dbDir, 0o700))
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	require.NoError(b, exec.Command(sqliteBin, dbPath,
		"PRAGMA journal_mode=WAL;"+
			"CREATE TABLE effect_sql_migrations (migration_id INT PRIMARY KEY, name TEXT);"+
			"INSERT INTO effect_sql_migrations VALUES (1, 'init'), (2, 'threads');",
	).Run())
	walPath := dbPath + "-wal"
	shmPath := dbPath + "-shm"
	require.NoError(b, os.WriteFile(walPath, []byte("wal-seed"), 0o600))
	require.NoError(b, os.WriteFile(shmPath, []byte("shm-seed"), 0o600))

	rt := newFakeReservationRuntime()
	ag := &countingSQLiteMigrationAgent{fakeAgent: &fakeAgent{}, sqliteBin: sqliteBin, t3Home: t3Home}
	srv := &Server{
		Runtime:      rt,
		Agent:        ag,
		Logger:       quiet,
		RuntimeReady: func(context.Context) bool { return true },
	}
	ctx := context.Background()
	require.True(b, srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "bench_wal", ConfigSeq: 1}).OK)
	st := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(b, st.OK)
	require.Equal(b, domain.T3MigrationStatePostReady, st.Status.VerifiedMigrationState)

	walBuf := make([]byte, 64)
	beforeCalls := ag.calls.Load()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		walBuf[0] = byte(i)
		if werr := os.WriteFile(walPath, walBuf[:(i%len(walBuf))+1], 0o600); werr != nil {
			b.Fatal(werr)
		}
		res := srv.Handle(ctx, Request{Op: OpStatus})
		if !res.OK || res.Status.VerifiedMigrationState != domain.T3MigrationStatePostReady {
			b.Fatalf("res=%+v", res)
		}
	}
	b.StopTimer()
	forks := ag.calls.Load() - beforeCalls
	b.ReportMetric(float64(forks)/float64(b.N), "forks/op")
}

func TestWriteCapabilitiesSubprocessHelper(t *testing.T) {
	home := os.Getenv("OG_TEST_CAPAPPLY_HOME")
	if home == "" {
		return
	}
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	if logPath := os.Getenv("OG_TEST_CAPAPPLY_STDIN_BYTES_FILE"); logPath != "" {
		_ = os.WriteFile(logPath, []byte(fmt.Sprintf("%d", len(raw))), 0o600)
	}
	var plan capsync.Plan
	if err := json.Unmarshal(raw, &plan); err != nil {
		_, _ = os.Stderr.WriteString("decode plan: " + err.Error() + "\n")
		os.Exit(1)
	}
	rep := capsync.Report{}
	e := capsync.Env{Home: home, Runner: noCapRunner{}, Report: &rep, PreVerifiedSkills: plan.PreVerifiedSkills}
	if _, err := capsync.SyncSkillDirs(e, capsync.SkillStore, plan.Skills); err != nil {
		rep.Fail("skills: %v", err)
	}
	_ = json.NewEncoder(os.Stdout).Encode(rep)
	os.Exit(0)
}

type noCapRunner struct{}

func (noCapRunner) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }
func (noCapRunner) Has(string) bool                                        { return false }

func makeWriteCapabilitiesWrapper(tb testing.TB, home, stdinBytesFile string) string {
	tb.Helper()
	wrapper := filepath.Join(tb.TempDir(), "og-init-cap-helper.sh")
	script := fmt.Sprintf("#!/bin/sh\nexec env OG_TEST_CAPAPPLY_HOME=%q OG_TEST_CAPAPPLY_STDIN_BYTES_FILE=%q %q -test.run=^TestWriteCapabilitiesSubprocessHelper$\n",
		home, stdinBytesFile, os.Args[0])
	require.NoError(tb, os.WriteFile(wrapper, []byte(script), 0o700)) //nolint:gosec // test helper script
	return wrapper
}

func zipBytesForOGInitTest(tb testing.TB, files map[string]struct {
	data string
	exec bool
},
) []byte {
	tb.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, f := range files {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		mode := uint32(0o644)
		if f.exec {
			mode = 0o755
		}
		h.ExternalAttrs = (0o100000 | mode) << 16
		h.CreatorVersion = 3 << 8
		w, err := zw.CreateHeader(h)
		require.NoError(tb, err)
		_, err = w.Write([]byte(f.data))
		require.NoError(tb, err)
	}
	require.NoError(tb, zw.Close())
	return buf.Bytes()
}

func TestAgentExecSyncCapabilitiesStatCacheAndTamperMatrix(t *testing.T) {
	home := realTempDir(t)
	stdinLog := filepath.Join(t.TempDir(), "stdin-bytes")
	wrapper := makeWriteCapabilitiesWrapper(t, home, stdinLog)

	var clockMu sync.Mutex
	curTime := time.Now().Add(time.Minute)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	a := &AgentExec{
		Home:            home,
		Self:            wrapper,
		skipCredentials: true,
		skillNow:        getNow,
	}

	origMD := "# review skill\n" + strings.Repeat("rule-line\n", 400)
	origScript := "#!/bin/sh\necho ok\n"
	skillZip := zipBytesForOGInitTest(t, map[string]struct {
		data string
		exec bool
	}{
		"SKILL.md":       {data: origMD, exec: false},
		"scripts/run.sh": {data: origScript, exec: true},
	})
	planStruct := capsync.Plan{
		Skills: []capsync.Skill{{
			ID:   "skl_cached",
			Name: "review",
			Tag:  "1.0.0-og.1",
			Zip:  skillZip,
		}},
	}
	planBytes, err := json.Marshal(planStruct)
	require.NoError(t, err)
	ctx := context.Background()

	readStdinBytes := func() int {
		b, rerr := os.ReadFile(stdinLog) //nolint:gosec // test temp dir
		require.NoError(t, rerr)
		var n int
		_, perr := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &n)
		require.NoError(t, perr)
		return n
	}

	_, err = a.SyncCapabilities(ctx, planBytes)
	require.NoError(t, err)
	require.GreaterOrEqual(t, readStdinBytes(), len(planBytes), "fresh install must send full zip")

	a.skillCacheMu.Lock()
	require.Empty(t, a.skillCache, "fresh install must not cache without pre-verified snapshot")
	a.skillCacheMu.Unlock()

	markerInfo, err := os.Lstat(filepath.Join(home, capsync.SkillStore, "review", capsync.MarkerFile))
	require.NoError(t, err)
	markerKey, ok := statFileKeyFromInfo(markerInfo)
	require.True(t, ok)
	racyTime := time.Unix(markerKey.chgTimeSec, markerKey.chgTimeNsec).Add(skillStatCacheRacyGuard / 2)
	clockMu.Lock()
	curTime = racyTime
	clockMu.Unlock()
	_, err = a.SyncCapabilities(ctx, planBytes)
	require.NoError(t, err)
	a.skillCacheMu.Lock()
	require.Empty(t, a.skillCache, "racy ctime within guard window must not populate stat cache")
	a.skillCacheMu.Unlock()

	advance(time.Second)
	_, err = a.SyncCapabilities(ctx, planBytes)
	require.NoError(t, err)
	a.skillCacheMu.Lock()
	require.Contains(t, a.skillCache, "review", "verified non-racy skill must populate root-trusted stat cache")
	a.skillCacheMu.Unlock()

	_, err = a.SyncCapabilities(ctx, planBytes)
	require.NoError(t, err)
	require.Less(t, readStdinBytes(), len(planBytes)/2, "steady-state stat-cache hit must strip Zip transfer")

	injected := planStruct
	injected.Skills[0].Zip = nil
	injected.PreVerifiedSkills = map[string]string{"review": "forged-digest"}
	injectedBytes, err := json.Marshal(injected)
	require.NoError(t, err)
	_, err = a.SyncCapabilities(ctx, injectedBytes)
	require.Error(t, err, "untrusted pre_verified_skills in incoming plan must be stripped")

	skillDir := filepath.Join(home, capsync.SkillStore, "review")
	mdPath := filepath.Join(skillDir, "SKILL.md")
	scriptPath := filepath.Join(skillDir, "scripts", "run.sh")
	markerPath := filepath.Join(skillDir, capsync.MarkerFile)

	setClockFuture := func() {
		clockMu.Lock()
		curTime = time.Now().Add(time.Minute)
		clockMu.Unlock()
	}

	populateCache := func(t *testing.T) {
		t.Helper()
		setClockFuture()
		_, rerr := a.SyncCapabilities(ctx, planBytes)
		require.NoError(t, rerr)
		a.skillCacheMu.Lock()
		_, cached := a.skillCache["review"]
		a.skillCacheMu.Unlock()
		require.True(t, cached, "expected cache populated before tamper")
	}

	tamperCases := []struct {
		name   string
		tamper func(t *testing.T)
		verify func(t *testing.T)
	}{
		{
			name: "chmod_file",
			tamper: func(t *testing.T) {
				require.NoError(t, os.Chmod(scriptPath, 0o444)) //nolint:gosec // test tamper
			},
			verify: func(t *testing.T) {
				fi, serr := os.Lstat(scriptPath)
				require.NoError(t, serr)
				require.Equal(t, os.FileMode(0o555), fi.Mode().Perm())
			},
		},
		{
			name: "same_length_write_restored_mtime",
			tamper: func(t *testing.T) {
				fi, serr := os.Lstat(mdPath)
				require.NoError(t, serr)
				require.NoError(t, os.Chmod(mdPath, 0o600))
				require.NoError(t, os.WriteFile(mdPath, bytes.Repeat([]byte("X"), len(origMD)), 0o600))
				require.NoError(t, os.Chmod(mdPath, 0o444)) //nolint:gosec // restore perm
				require.NoError(t, os.Chtimes(mdPath, fi.ModTime(), fi.ModTime()))
			},
			verify: func(t *testing.T) {
				got, rerr := os.ReadFile(mdPath) //nolint:gosec // test temp dir
				require.NoError(t, rerr)
				require.Equal(t, origMD, string(got))
			},
		},
		{
			name: "symlink_file_replacement",
			tamper: func(t *testing.T) {
				ext := filepath.Join(t.TempDir(), "ext.md")
				require.NoError(t, os.WriteFile(ext, []byte(origMD), 0o444)) //nolint:gosec // test fixture
				require.NoError(t, os.Chmod(skillDir, 0o755))                //nolint:gosec // test tamper
				require.NoError(t, os.Remove(mdPath))
				require.NoError(t, os.Symlink(ext, mdPath))
			},
			verify: func(t *testing.T) {
				fi, serr := os.Lstat(mdPath)
				require.NoError(t, serr)
				require.True(t, fi.Mode().IsRegular())
			},
		},
		{
			name: "extra_file",
			tamper: func(t *testing.T) {
				require.NoError(t, os.Chmod(skillDir, 0o755)) //nolint:gosec // test tamper
				require.NoError(t, os.WriteFile(filepath.Join(skillDir, "evil.txt"), []byte("x"), 0o600))
			},
			verify: func(t *testing.T) {
				_, serr := os.Lstat(filepath.Join(skillDir, "evil.txt"))
				require.ErrorIs(t, serr, os.ErrNotExist)
			},
		},
		{
			name: "corrupt_marker_rebuilds",
			tamper: func(t *testing.T) {
				require.NoError(t, os.Chmod(markerPath, 0o600))
				require.NoError(t, os.WriteFile(markerPath, []byte(`{"source":"opengent","id":"skl_cached","tag":"stale"}`), 0o444)) //nolint:gosec // test tamper
			},
			verify: func(t *testing.T) {
				got, rerr := os.ReadFile(markerPath) //nolint:gosec // test temp dir
				require.NoError(t, rerr)
				require.Contains(t, string(got), `"tag":"1.0.0-og.1"`)
			},
		},
	}

	for _, tc := range tamperCases {
		t.Run(tc.name, func(t *testing.T) {
			populateCache(t)
			tc.tamper(t)
			setClockFuture()
			_, rerr := a.SyncCapabilities(ctx, planBytes)
			require.NoError(t, rerr)
			require.GreaterOrEqual(t, readStdinBytes(), len(planBytes), "tamper must bypass stat cache and send full zip")
			tc.verify(t)
		})
	}
}

func build30SkillsPlanJSON(tb testing.TB) json.RawMessage {
	tb.Helper()
	const (
		numSkills    = 30
		filesPerDir  = 50
		bytesPerFile = 8 * 1024
	)
	skills := make([]capsync.Skill, 0, numSkills)
	for s := range numSkills {
		name := fmt.Sprintf("skill-%02d", s)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for f := range filesPerDir {
			sub := fmt.Sprintf("dir%d/file-%02d.md", f%5, f)
			if f == 0 {
				sub = "SKILL.md"
			}
			w, err := zw.Create(sub)
			require.NoError(tb, err)
			body := fmt.Sprintf("# %s %s\n", name, sub)
			pad := strings.Repeat("abcdefghij", (bytesPerFile/10)+1)
			_, err = w.Write([]byte(body + pad[:bytesPerFile-len(body)]))
			require.NoError(tb, err)
		}
		require.NoError(tb, zw.Close())
		skills = append(skills, capsync.Skill{
			ID:   fmt.Sprintf("skl_%02d", s),
			Name: name,
			Tag:  "1.0.0-og.1",
			Zip:  buf.Bytes(),
		})
	}
	b, err := json.Marshal(capsync.Plan{Skills: skills})
	require.NoError(tb, err)
	return b
}

func BenchmarkAgentExecSyncCapabilities30SkillsSteadyState(b *testing.B) {
	home := realTempDir(b)
	wrapper := makeWriteCapabilitiesWrapper(b, home, "")
	planBytes := build30SkillsPlanJSON(b)
	future := time.Now().Add(time.Hour)
	a := &AgentExec{
		Home:            home,
		Self:            wrapper,
		skipCredentials: true,
		skillNow:        func() time.Time { return future },
	}
	ctx := context.Background()
	_, err := a.SyncCapabilities(ctx, planBytes)
	require.NoError(b, err)
	_, err = a.SyncCapabilities(ctx, planBytes)
	require.NoError(b, err)
	a.skillCacheMu.Lock()
	require.Len(b, a.skillCache, 30)
	cachedSnaps := make(map[string]skillDirSnapshot, 30)
	for name, fp := range a.skillCache {
		cachedSnaps[name] = fp.snap
	}
	a.skillCacheMu.Unlock()

	b.Run("stat_snapshot_verify_30_skills", func(b *testing.B) {
		cutoff := future.Add(-skillStatCacheRacyGuard)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for name, wantSnap := range cachedSnaps {
				gotSnap, ok := captureSkillDirSnapshot(home, name)
				if !ok || !snapshotEqual(wantSnap, gotSnap) || !snapshotCtimOlderThan(gotSnap, cutoff) {
					b.Fatalf("snapshot mismatch for %s", name)
				}
			}
		}
	})

	b.Run("end_to_end_subprocess", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := a.SyncCapabilities(ctx, planBytes); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestObserveT3MigrationsPostReadyEmptyAndTTLRefresh(t *testing.T) {
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not installed")
	}
	t3Home := realTempDir(t)
	dbDir := filepath.Join(t3Home, "userdata")
	require.NoError(t, os.MkdirAll(dbDir, 0o700))
	dbPath := filepath.Join(dbDir, "statev2.sqlite")
	require.NoError(t, exec.Command(sqliteBin, dbPath,
		"PRAGMA journal_mode=WAL;"+
			"CREATE TABLE effect_sql_migrations (migration_id INT PRIMARY KEY, name TEXT);",
	).Run())

	var clockMu sync.Mutex
	curTime := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	var failRead atomic.Bool
	ag := &countingSQLiteMigrationAgent{fakeAgent: &fakeAgent{}, sqliteBin: sqliteBin, t3Home: t3Home}
	wrapped := &fallibleMigrationAgent{countingSQLiteMigrationAgent: ag, fail: &failRead}
	srv := &Server{
		Runtime:         newFakeReservationRuntime(),
		Agent:           wrapped,
		Logger:          quiet,
		RuntimeReady:    func(context.Context) bool { return true },
		migNow:          getNow,
		migPostReadyTTL: 60 * time.Second,
	}
	ctx := context.Background()
	require.True(t, srv.Handle(ctx, Request{Op: OpStartRuntime, RunOpID: "run_ttl", ConfigSeq: 1}).OK)

	stEmpty := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stEmpty.OK)
	require.Equal(t, domain.T3MigrationStatePostReady, stEmpty.Status.VerifiedMigrationState)
	require.Empty(t, stEmpty.Status.RecordedMigrations)
	require.Equal(t, int64(1), ag.calls.Load())

	require.NoError(t, exec.Command(sqliteBin, dbPath,
		"INSERT INTO effect_sql_migrations VALUES (1, 'init');",
	).Run())
	stPopulated := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stPopulated.OK)
	require.Equal(t, domain.T3MigrationStatePostReady, stPopulated.Status.VerifiedMigrationState)
	require.Equal(t, []T3MigrationEntry{{ID: 1, Name: "init"}}, stPopulated.Status.RecordedMigrations)
	require.Equal(t, int64(2), ag.calls.Load(), "empty PostReady result must not suppress immediate refresh when migrations appear")

	require.NoError(t, exec.Command(sqliteBin, dbPath,
		"INSERT INTO effect_sql_migrations VALUES (2, 'late_in_place');",
	).Run())
	advance(30 * time.Second)
	stCached := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stCached.OK)
	require.Equal(t, domain.T3MigrationStatePostReady, stCached.Status.VerifiedMigrationState)
	require.Equal(t, int64(2), ag.calls.Load(), "non-empty PostReady entry must stay cached within TTL")

	advance(31 * time.Second)
	stRefreshed := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stRefreshed.OK)
	require.Equal(t, domain.T3MigrationStatePostReady, stRefreshed.Status.VerifiedMigrationState)
	require.Equal(t, []T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 2, Name: "late_in_place"}}, stRefreshed.Status.RecordedMigrations)
	require.Equal(t, int64(3), ag.calls.Load(), "PostReady cache must refresh authoritatively after TTL expiry on same inode")

	advance(-5 * time.Second)
	stBackward := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stBackward.OK)
	require.Equal(t, int64(4), ag.calls.Load(), "backward clock jump must fail closed and revalidate")

	failRead.Store(true)
	advance(61 * time.Second)
	stFailed := srv.Handle(ctx, Request{Op: OpStatus})
	require.True(t, stFailed.OK)
	require.Equal(t, domain.T3MigrationStatePending, stFailed.Status.VerifiedMigrationState, "failed authoritative refresh must yield Pending")
	require.Equal(t, int64(5), ag.calls.Load())
}

type fallibleMigrationAgent struct {
	*countingSQLiteMigrationAgent
	fail *atomic.Bool
}

func (a *fallibleMigrationAgent) ReadT3Migrations(ctx context.Context) ([]T3MigrationEntry, error) {
	a.calls.Add(1)
	if a.fail.Load() {
		return nil, errors.New("sqlite busy")
	}
	return ReadT3MigrationsFromDB(ctx, a.sqliteBin, a.t3Home)
}

func TestAgentExecReadT3MigrationsAmbiguousMissingDBFallsBackToHelper(t *testing.T) {
	t3Home := realTempDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(t3Home, "userdata"), 0o700))

	helperCallsFile := filepath.Join(t.TempDir(), "helper-calls")
	helperScript := filepath.Join(t.TempDir(), "og-init-helper.sh")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
test "$1" = "read-t3-migrations"
n=0
if [ -f %q ]; then
	n=$(cat %q)
fi
n=$((n + 1))
printf '%%d' "$n" > %q
printf '{"migrations":null}\n'
`, helperCallsFile, helperCallsFile, helperCallsFile)
	require.NoError(t, os.WriteFile(helperScript, []byte(script), 0o700)) //nolint:gosec // test helper script

	readCalls := func() int {
		b, err := os.ReadFile(helperCallsFile) //nolint:gosec // test temp dir
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		require.NoError(t, err)
		n, err := strconv.Atoi(strings.TrimSpace(string(b)))
		require.NoError(t, err)
		return n
	}

	a := &AgentExec{
		Home:            t3Home,
		T3Home:          t3Home,
		Self:            helperScript,
		skipCredentials: true,
		sqliteBin:       "/nonexistent/sqlite3-must-not-be-invoked-for-ambiguous-missing-db",
		migPathHasACL:   func(string) bool { return true },
	}

	entries, err := a.ReadT3Migrations(context.Background())
	require.NoError(t, err)
	require.Empty(t, entries)
	require.Equal(t, 1, readCalls(), "ambiguous missing DB (ACL) must fall back to read-t3-migrations helper and return empty list")

	a.migPathHasACL = func(string) bool { return false }
	dangling := filepath.Join(t3Home, "userdata", "statev2.sqlite")
	require.NoError(t, os.Symlink(filepath.Join(t3Home, "userdata", "nonexistent.sqlite"), dangling))
	entries, err = a.ReadT3Migrations(context.Background())
	require.NoError(t, err)
	require.Empty(t, entries)
	require.Equal(t, 2, readCalls(), "non-regular/symlink DB path must fall back to read-t3-migrations helper")
}

func TestAgentExecSyncCapabilitiesRetryPolicyAndReceiptMerge(t *testing.T) {
	setupFixture := func(t *testing.T, scriptBody string) (*AgentExec, json.RawMessage, func() int) {
		t.Helper()
		home := realTempDir(t)
		skillZip := zipBytesForOGInitTest(t, map[string]struct {
			data string
			exec bool
		}{
			"SKILL.md": {data: "# cached skill\n", exec: false},
		})
		sum := sha256.Sum256(skillZip)
		zipHex := hex.EncodeToString(sum[:])

		skillDir := filepath.Join(home, capsync.SkillStore, "review")
		require.NoError(t, os.MkdirAll(skillDir, 0o755))                                                                                                                       //nolint:gosec // test fixture
		require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# cached skill\n"), 0o444))                                                               //nolint:gosec // test fixture
		require.NoError(t, os.WriteFile(filepath.Join(skillDir, capsync.MarkerFile), []byte(`{"source":"opengent","id":"skl_1","tag":"1","zip_sha256":"`+zipHex+`"}`), 0o444)) //nolint:gosec // test fixture

		planStruct := capsync.Plan{
			Skills: []capsync.Skill{{
				ID:   "skl_1",
				Name: "review",
				Tag:  "1",
				Zip:  skillZip,
			}},
		}
		planBytes, err := json.Marshal(planStruct)
		require.NoError(t, err)

		var rawMap map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(planBytes, &rawMap))
		var skills []skillPlanEntry
		require.NoError(t, json.Unmarshal(rawMap["skills"], &skills))
		rawZipDigest := sha256.Sum256(bytes.TrimSpace(skills[0].Zip))

		snap, ok := captureSkillDirSnapshot(home, "review")
		require.True(t, ok)

		callsFile := filepath.Join(t.TempDir(), "calls")
		scriptPath := filepath.Join(t.TempDir(), "mock-write-capabilities.sh")
		fullScript := fmt.Sprintf("#!/bin/sh\nset -eu\nCALLS_FILE=%q\nn=0\nif [ -f \"$CALLS_FILE\" ]; then n=$(cat \"$CALLS_FILE\"); fi\nn=$((n + 1))\nprintf '%%d' \"$n\" > \"$CALLS_FILE\"\n%s\n", callsFile, scriptBody)
		require.NoError(t, os.WriteFile(scriptPath, []byte(fullScript), 0o700)) //nolint:gosec // test helper script

		future := time.Now().Add(time.Hour)
		a := &AgentExec{
			Home:            home,
			Self:            scriptPath,
			skipCredentials: true,
			skillNow:        func() time.Time { return future },
			skillCache: map[string]cachedSkillFingerprint{
				"review": {
					id:           "skl_1",
					tag:          "1",
					rawZipDigest: rawZipDigest,
					zipHex:       zipHex,
					snap:         snap,
				},
			},
		}
		readCalls := func() int {
			b, rerr := os.ReadFile(callsFile) //nolint:gosec // test temp dir
			if errors.Is(rerr, os.ErrNotExist) {
				return 0
			}
			require.NoError(t, rerr)
			n, perr := strconv.Atoi(strings.TrimSpace(string(b)))
			require.NoError(t, perr)
			return n
		}
		return a, planBytes, readCalls
	}

	t.Run("recoverable_preverified_miss_retries_once_and_merges_removed_and_warnings", func(t *testing.T) {
		stdinLog := filepath.Join(t.TempDir(), "attempt2-stdin.json")
		script := fmt.Sprintf(`
body=$(cat)
if [ "$n" -eq 1 ]; then
	printf '{"removed":["codex mcp personal-a","claude mcp shared"],"warnings":["warn-a","shared-warn"],"failures":["skill review: pre-verified skill cache mismatch"],"pre_verified_skill_misses":["review"]}\n'
	exit 0
fi
printf '%%s' "$body" > %q
printf '{"removed":["claude mcp shared","opencode mcp personal-b"],"warnings":["shared-warn","warn-b"]}\n'
`, stdinLog)
		a, planBytes, readCalls := setupFixture(t, script)

		rep, err := a.SyncCapabilities(context.Background(), planBytes)
		require.NoError(t, err)
		require.Equal(t, 2, readCalls(), "explicit pre_verified_skill_misses must retry once with full plan")
		require.Equal(t, []string{"claude mcp shared", "codex mcp personal-a", "opencode mcp personal-b"}, rep.Removed)
		require.Equal(t, []string{"warn-a", "shared-warn", "warn-b"}, rep.Warnings)

		attempt2Raw, err := os.ReadFile(stdinLog) //nolint:gosec // test temp dir
		require.NoError(t, err)
		require.NotContains(t, string(attempt2Raw), "pre_verified_skills")
		require.GreaterOrEqual(t, len(attempt2Raw), len(planBytes))

		a.skillCacheMu.Lock()
		_, stillCached := a.skillCache["review"]
		a.skillCacheMu.Unlock()
		require.False(t, stillCached, "missed skill must be invalidated from cache before retry")
	})

	t.Run("unrelated_adapter_failure_does_not_retry", func(t *testing.T) {
		script := `
cat >/dev/null
printf '{"removed":["codex mcp personal-a"],"warnings":["warn-a"],"failures":["codex: plugin install failed"]}\n'
`
		a, planBytes, readCalls := setupFixture(t, script)

		rep, err := a.SyncCapabilities(context.Background(), planBytes)
		var applyErr *CapabilityApplyError
		require.ErrorAs(t, err, &applyErr)
		require.Equal(t, []string{"codex: plugin install failed"}, applyErr.Failures)
		require.Equal(t, []string{"codex mcp personal-a"}, rep.Removed)
		require.Equal(t, []string{"warn-a"}, rep.Warnings)
		require.Equal(t, 1, readCalls(), "unrelated adapter failure must not trigger full-plan retry")
	})

	t.Run("decode_error_does_not_retry", func(t *testing.T) {
		script := `
cat >/dev/null
printf 'not-valid-json\n'
`
		a, planBytes, readCalls := setupFixture(t, script)

		_, err := a.SyncCapabilities(context.Background(), planBytes)
		require.Error(t, err)
		require.Equal(t, 1, readCalls(), "decode failure must not trigger full-plan retry")
	})

	t.Run("canceled_context_does_not_retry", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		started := filepath.Join(t.TempDir(), "started")
		release := filepath.Join(t.TempDir(), "release")
		script := fmt.Sprintf(`
cat >/dev/null
touch %q
while [ ! -f %q ]; do sleep 0.01; done
printf '{"removed":["codex mcp personal-a"],"failures":["skill review: pre-verified skill cache mismatch"],"pre_verified_skill_misses":["review"]}\n'
`, started, release)
		a, planBytes, readCalls := setupFixture(t, script)

		done := make(chan struct{})
		var (
			rep CapabilityReport
			err error
		)
		go func() {
			defer close(done)
			rep, err = a.SyncCapabilities(ctx, planBytes)
		}()
		require.Eventually(t, func() bool {
			_, serr := os.Stat(started)
			return serr == nil
		}, 2*time.Second, 5*time.Millisecond)
		cancel()
		_ = os.WriteFile(release, []byte("go"), 0o600)
		<-done

		require.Error(t, err)
		_ = rep
		require.Equal(t, 1, readCalls(), "canceled context must never trigger a retry")
	})
}
