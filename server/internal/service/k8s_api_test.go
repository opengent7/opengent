package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type k8sAPITargetRows struct {
	rows []sqlc.ListK8sAPITargetsRow
	idx  int
}

func (*k8sAPITargetRows) Close()                                       {}
func (*k8sAPITargetRows) Err() error                                   { return nil }
func (*k8sAPITargetRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*k8sAPITargetRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*k8sAPITargetRows) RawValues() [][]byte                          { return nil }
func (*k8sAPITargetRows) Conn() *pgx.Conn                              { return nil }
func (*k8sAPITargetRows) TypeMap() *pgtype.Map                         { return nil }
func (r *k8sAPITargetRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *k8sAPITargetRows) Values() ([]any, error)                     { return nil, nil }
func (r *k8sAPITargetRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Name
	*dest[3].(*[]byte) = row.CredentialEnc
	*dest[4].(*[]byte) = row.CheckResult
	*dest[5].(*pgtype.Timestamptz) = row.CheckedAt
	*dest[6].(*bool) = row.Healthy
	return nil
}

type fakeK8sTargetStore struct {
	Store
	mu   sync.Mutex
	rows []sqlc.ListK8sAPITargetsRow
}

func (s *fakeK8sTargetStore) Queries() *sqlc.Queries { return sqlc.New(s) }

func (s *fakeK8sTargetStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s))
}

func (s *fakeK8sTargetStore) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
}

func (s *fakeK8sTargetStore) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	return errRow{err: errors.New("unexpected query row: " + query)}
}

func (s *fakeK8sTargetStore) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "ListK8sAPITargets") {
		s.mu.Lock()
		cp := append([]sqlc.ListK8sAPITargetsRow(nil), s.rows...)
		s.mu.Unlock()
		return &k8sAPITargetRows{rows: cp, idx: -1}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}

func makeEncryptedK8sTargets(t testing.TB, box *secret.Box, count int, checkedAt time.Time, tokenSuffix string) []sqlc.ListK8sAPITargetsRow {
	t.Helper()
	rows := make([]sqlc.ListK8sAPITargetsRow, count)
	for i := range count {
		tid := fmt.Sprintf("tnt_%02d", i%3)
		targetID := fmt.Sprintf("tgt_%02d", i)
		cred := K8sCredentialInput{
			Kind:      "token",
			APIServer: fmt.Sprintf("https://k8s-%02d.example.com:6443", i),
			CAPEM:     "-----BEGIN CERTIFICATE-----\nMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8A\n-----END CERTIFICATE-----\n",
			Token:     fmt.Sprintf("tok-%02d-%s", i, tokenSuffix),
		}
		raw, err := json.Marshal(cred)
		if err != nil {
			t.Fatal(err)
		}
		enc, err := box.Seal(raw, k8sCredentialPurpose(tid, targetID))
		if err != nil {
			t.Fatal(err)
		}
		rows[i] = sqlc.ListK8sAPITargetsRow{
			ID:            targetID,
			TenantID:      tid,
			Name:          fmt.Sprintf("cluster-%02d", i),
			CredentialEnc: enc,
			CheckedAt:     pgtype.Timestamptz{Time: checkedAt, Valid: true},
			Healthy:       true,
		}
	}
	return rows
}

func newTestK8sRunner(t testing.TB, numClusters int, now time.Time) (*K8sAPIRunner, *fakeK8sTargetStore, *secret.Box) {
	t.Helper()
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	st := &fakeK8sTargetStore{
		rows: makeEncryptedK8sTargets(t, box, numClusters, now, "v1"),
	}
	targets := &TargetService{
		store: st,
		box:   box,
		install: InstallInfo{
			EnrollAddr:    "enroll.example.com:443",
			HubAddr:       "hub.example.com:443",
			ServerName:    "opengent.example.com",
			CAFingerprint: "sha256:test",
		},
	}
	r := NewK8sAPIRunner(targets, K8sComponentImages{
		Operator: "ghcr.io/opengent/operator:v1",
		Egress:   "ghcr.io/opengent/egress:v1",
	}, 2*time.Minute, slog.New(slog.DiscardHandler))
	r.now = func() time.Time { return now }
	r.reconcile = func(ctx context.Context, _ *k8s.Parsed, _ *slog.Logger) error {
		<-ctx.Done()
		return ctx.Err()
	}
	return r, st, box
}

func TestK8sAPIRunnerSyncChangeTrackingAndDriftReconcile(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	r, st, box := newTestK8sRunner(t, 10, now)
	defer r.stopAll()

	var curTimeMu sync.Mutex
	curTime := now
	r.now = func() time.Time {
		curTimeMu.Lock()
		defer curTimeMu.Unlock()
		return curTime
	}

	var (
		mu          sync.Mutex
		deployCalls = map[string]int{}
		registered  = map[string]bool{}
		failTarget  string
	)
	for i := range 10 {
		registered[fmt.Sprintf("tgt_%02d", i)] = true
	}
	registered["tgt_09"] = false

	r.deployFn = func(_ context.Context, row sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		deployCalls[row.ID]++
		if failTarget == row.ID {
			return false, errors.New("api server unavailable")
		}
		return registered[row.ID], nil
	}

	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		id := fmt.Sprintf("tgt_%02d", i)
		if deployCalls[id] != 1 {
			t.Fatalf("tick 1: target %s deploy count = %d, want 1", id, deployCalls[id])
		}
	}

	curTimeMu.Lock()
	curTime = now.Add(30 * time.Second)
	curTimeMu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range 9 {
		id := fmt.Sprintf("tgt_%02d", i)
		if deployCalls[id] != 1 {
			t.Fatalf("tick 2: unchanged registered target %s should skip deploy, count = %d", id, deployCalls[id])
		}
	}
	if deployCalls["tgt_09"] != 2 {
		t.Fatalf("tick 2: unregistered target tgt_09 must keep deploying, count = %d", deployCalls["tgt_09"])
	}

	mu.Lock()
	registered["tgt_09"] = true
	mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_09"] != 3 {
		t.Fatalf("tick 3: tgt_09 deploy count = %d, want 3", deployCalls["tgt_09"])
	}
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_09"] != 3 {
		t.Fatalf("tick 4: registered tgt_09 should now skip deploy, count = %d", deployCalls["tgt_09"])
	}

	rotated := makeEncryptedK8sTargets(t, box, 3, curTime, "v2")
	st.mu.Lock()
	st.rows[2].CredentialEnc = rotated[2].CredentialEnc
	st.mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_02"] != 2 || deployCalls["tgt_01"] != 1 {
		t.Fatalf("credential rotation should only redeploy tgt_02: tgt_02=%d tgt_01=%d", deployCalls["tgt_02"], deployCalls["tgt_01"])
	}

	r.images.Operator = "ghcr.io/opengent/operator:v2"
	failTarget = "tgt_03"
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_00"] != 2 || deployCalls["tgt_03"] != 2 {
		t.Fatalf("image change should redeploy all targets: tgt_00=%d tgt_03=%d", deployCalls["tgt_00"], deployCalls["tgt_03"])
	}

	mu.Lock()
	failTarget = ""
	mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_03"] != 3 || deployCalls["tgt_00"] != 2 {
		t.Fatalf("failed target must retry while succeeded skip: tgt_03=%d tgt_00=%d", deployCalls["tgt_03"], deployCalls["tgt_00"])
	}

	curTimeMu.Lock()
	curTime = curTime.Add(k8sDriftReconcileInterval + time.Second)
	for i := range st.rows {
		st.rows[i].CheckedAt = pgtype.Timestamptz{Time: curTime, Valid: true}
	}
	curTimeMu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_00"] != 3 || deployCalls["tgt_01"] != 3 {
		t.Fatalf("drift reconcile should redeploy after interval: tgt_00=%d tgt_01=%d", deployCalls["tgt_00"], deployCalls["tgt_01"])
	}

	st.mu.Lock()
	removed := st.rows[5]
	st.rows = append(st.rows[:5], st.rows[6:]...)
	st.mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	_, runningRemoved := r.running[removed.ID]
	_, deployedRemoved := r.deployed[removed.ID]
	r.mu.Unlock()
	if runningRemoved || deployedRemoved {
		t.Fatalf("removed target must be cleaned from running (%v) and deployed (%v)", runningRemoved, deployedRemoved)
	}
}

func TestK8sAPIRunnerStalledClusterDoesNotBlockReconcileOrHealthyDeploys(t *testing.T) {
	before := runtime.NumGoroutine()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	r, _, _ := newTestK8sRunner(t, 10, now)
	r.deployTimeout = 150 * time.Millisecond

	var healthyDeployed atomic.Int64
	r.deployFn = func(ctx context.Context, row sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
		if row.ID == "tgt_00" {
			r.mu.Lock()
			runningCount := len(r.running)
			r.mu.Unlock()
			if runningCount != 10 {
				return false, fmt.Errorf("expected all 10 reconcilers started before deploy, got %d", runningCount)
			}
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(2 * time.Second):
				return true, nil
			}
		}
		time.Sleep(15 * time.Millisecond)
		healthyDeployed.Add(1)
		return true, nil
	}

	start := time.Now()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)

	if got := healthyDeployed.Load(); got != 9 {
		t.Fatalf("expected 9 healthy clusters deployed despite stalled tgt_00, got %d", got)
	}
	if elapsed > 600*time.Millisecond {
		t.Fatalf("stalled cluster blocked Sync for %v (want <600ms)", elapsed)
	}

	r.stopAll()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before+4 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("goroutine leak after K8sAPIRunner.stopAll: before=%d after=%d", before, runtime.NumGoroutine())
}

func BenchmarkK8sAPIRunnerSync(b *testing.B) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	b.Run("10clusters-unchanged/before-serial-unconditional-25ms", func(b *testing.B) {
		r, st, _ := newTestK8sRunner(b, 10, now)
		defer r.stopAll()
		r.now = func() time.Time { return now }
		var deploys atomic.Int64
		b.ResetTimer()
		for b.Loop() {
			deploys.Store(0)
			for _, row := range st.rows {
				if _, err := r.targets.openK8sCredential(sqlc.TargetK8sCredential{
					TargetID: row.ID, TenantID: row.TenantID, CredentialEnc: row.CredentialEnc,
				}); err != nil {
					b.Fatal(err)
				}
				time.Sleep(25 * time.Millisecond)
				deploys.Add(1)
			}
		}
		b.ReportMetric(float64(deploys.Load()), "deploys/op")
	})

	b.Run("10clusters-unchanged/after-change-tracked", func(b *testing.B) {
		r, _, _ := newTestK8sRunner(b, 10, now)
		defer r.stopAll()
		r.now = func() time.Time { return now }
		var deploys atomic.Int64
		r.deployFn = func(_ context.Context, _ sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
			time.Sleep(25 * time.Millisecond)
			deploys.Add(1)
			return true, nil
		}
		if err := r.Sync(b.Context()); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for b.Loop() {
			deploys.Store(0)
			if err := r.Sync(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(deploys.Load()), "deploys/op")
	})

	b.Run("10clusters-cold-deploy/after-concurrent-25ms", func(b *testing.B) {
		r, _, _ := newTestK8sRunner(b, 10, now)
		defer r.stopAll()
		r.now = func() time.Time { return now }
		var deploys atomic.Int64
		r.deployFn = func(_ context.Context, _ sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
			time.Sleep(25 * time.Millisecond)
			deploys.Add(1)
			return true, nil
		}
		b.ResetTimer()
		for b.Loop() {
			deploys.Store(0)
			r.mu.Lock()
			r.deployed = map[string]k8sDeployedState{}
			r.mu.Unlock()
			if err := r.Sync(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(deploys.Load()), "deploys/op")
	})
}
