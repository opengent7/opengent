package service

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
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
	mu          sync.Mutex
	rows        []sqlc.ListK8sAPITargetsRow
	onListRows  func()
	tokensAdded atomic.Int64
}

func (s *fakeK8sTargetStore) Queries() *sqlc.Queries { return sqlc.New(s) }

func (s *fakeK8sTargetStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s))
}

func (s *fakeK8sTargetStore) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "InsertAuditLog") || strings.Contains(query, "UpdateTargetK8sCredentialCheck") {
		return pgconn.NewCommandTag("OK"), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
}

func (s *fakeK8sTargetStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "CreateRegistrationToken") {
		s.tokensAdded.Add(1)
		tok := sqlc.RegistrationToken{ID: args[0].(string), TenantID: args[1].(string), TargetID: args[2].(string)}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(tok, dest...) }}
	}
	return errRow{err: errors.New("unexpected query row: " + query)}
}

func (s *fakeK8sTargetStore) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "ListK8sAPITargets") {
		s.mu.Lock()
		cp := append([]sqlc.ListK8sAPITargetsRow(nil), s.rows...)
		cb := s.onListRows
		s.mu.Unlock()
		if cb != nil {
			cb()
		}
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
	r.tunnelRegisteredFn = func(_ context.Context, _ sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
		return true, nil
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
		mu               sync.Mutex
		deployCalls      = map[string]int{}
		tunnelCheckCalls = map[string]int{}
		registered       = map[string]bool{}
		failTarget       string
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
	r.tunnelRegisteredFn = func(_ context.Context, row sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		tunnelCheckCalls[row.ID]++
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
		if tunnelCheckCalls[id] != 1 {
			t.Fatalf("tick 2: unchanged registered target %s must still verify tunnel registration, check count = %d", id, tunnelCheckCalls[id])
		}
	}
	if deployCalls["tgt_09"] != 2 {
		t.Fatalf("tick 2: unregistered target tgt_09 must keep deploying, count = %d", deployCalls["tgt_09"])
	}

	mu.Lock()
	registered["tgt_01"] = false
	mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_01"] != 2 {
		t.Fatalf("lost tunnel registration (true -> false) must trigger immediate redeploy on next tick: tgt_01=%d", deployCalls["tgt_01"])
	}
	if deployCalls["tgt_00"] != 1 {
		t.Fatalf("other unchanged registered targets must still skip deploy: tgt_00=%d", deployCalls["tgt_00"])
	}
	mu.Lock()
	registered["tgt_01"] = true
	mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_01"] != 3 {
		t.Fatalf("tgt_01 should deploy once while cached tunnelRegistered=false: count=%d", deployCalls["tgt_01"])
	}
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_01"] != 3 {
		t.Fatalf("tgt_01 should skip deploy once re-registered: count=%d", deployCalls["tgt_01"])
	}
	mu.Lock()
	registered["tgt_04"] = false
	failTarget = "tgt_04"
	mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_04"] != 2 {
		t.Fatalf("tgt_04 lost tunnel registration should attempt deploy even if deploy fails: count=%d", deployCalls["tgt_04"])
	}
	mu.Lock()
	registered["tgt_04"] = true
	failTarget = ""
	mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_04"] != 3 {
		t.Fatalf("tgt_04 must retry deploy on next tick after failed recovery: count=%d", deployCalls["tgt_04"])
	}

	mu.Lock()
	registered["tgt_09"] = true
	mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_09"] != 8 {
		t.Fatalf("tick 3: tgt_09 deploy count = %d, want 8", deployCalls["tgt_09"])
	}
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_09"] != 8 {
		t.Fatalf("tick 4: registered tgt_09 should now skip deploy, count = %d", deployCalls["tgt_09"])
	}

	rotated := makeEncryptedK8sTargets(t, box, 3, curTime, "v2")
	st.mu.Lock()
	st.rows[2].CredentialEnc = rotated[2].CredentialEnc
	st.mu.Unlock()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deployCalls["tgt_02"] != 2 || deployCalls["tgt_01"] != 3 {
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
	if deployCalls["tgt_00"] != 3 || deployCalls["tgt_01"] != 5 {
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
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	r, _, _ := newTestK8sRunner(t, 10, now)
	r.deployTimeout = 150 * time.Millisecond

	var healthyDeployed atomic.Int64
	stalledEntered := make(chan struct{})
	var stalledOnce sync.Once
	var stalledDone atomic.Bool
	r.deployFn = func(ctx context.Context, row sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
		if row.ID == "tgt_00" {
			stalledOnce.Do(func() { close(stalledEntered) })
			defer stalledDone.Store(true)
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
		healthyDeployed.Add(1)
		return true, nil
	}

	start := time.Now()
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)

	select {
	case <-stalledEntered:
	default:
		t.Fatal("stalled cluster deploy never started")
	}
	if !stalledDone.Load() {
		t.Fatal("stalled cluster deploy did not exit when deployTimeout elapsed")
	}
	if got := healthyDeployed.Load(); got != 9 {
		t.Fatalf("expected 9 healthy clusters deployed despite stalled tgt_00, got %d", got)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("stalled cluster blocked Sync for %v (want <1.5s)", elapsed)
	}

	r.mu.Lock()
	reconcilerDones := make([]<-chan struct{}, 0, len(r.running))
	for _, c := range r.running {
		reconcilerDones = append(reconcilerDones, c.done)
	}
	r.mu.Unlock()
	if len(reconcilerDones) != 10 {
		t.Fatalf("expected 10 active reconcilers before stopAll, got %d", len(reconcilerDones))
	}

	r.stopAll()
	for i, done := range reconcilerDones {
		select {
		case <-done:
		default:
			t.Fatalf("reconciler %d goroutine did not exit before stopAll returned", i)
		}
	}
	r.mu.Lock()
	remaining := len(r.running)
	r.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected all reconcilers cleared after stopAll, got %d remaining", remaining)
	}
}

func TestK8sAPIRunnerDetectsLostTunnelRegistrationWithCachedClient(t *testing.T) {
	var (
		identityExists   atomic.Bool
		discoveryCalls   atomic.Int64
		identityGetCalls atomic.Int64
		patchCalls       atomic.Int64
	)
	identityExists.Store(true)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/api":
			discoveryCalls.Add(1)
			_ = json.NewEncoder(w).Encode(&metav1.APIVersions{Versions: []string{"v1"}})
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1":
			discoveryCalls.Add(1)
			_ = json.NewEncoder(w).Encode(&metav1.APIResourceList{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{
					{Name: "secrets", Namespaced: true, Kind: "Secret", Verbs: []string{"get", "patch"}},
					{Name: "services", Namespaced: true, Kind: "Service", Verbs: []string{"get", "patch"}},
				},
			})
		case req.Method == http.MethodGet && req.URL.Path == "/apis":
			discoveryCalls.Add(1)
			_ = json.NewEncoder(w).Encode(&metav1.APIGroupList{
				Groups: []metav1.APIGroup{{
					Name:             "apps",
					Versions:         []metav1.GroupVersionForDiscovery{{GroupVersion: "apps/v1", Version: "v1"}},
					PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: "apps/v1", Version: "v1"},
				}},
			})
		case req.Method == http.MethodGet && req.URL.Path == "/apis/apps/v1":
			discoveryCalls.Add(1)
			_ = json.NewEncoder(w).Encode(&metav1.APIResourceList{
				GroupVersion: "apps/v1",
				APIResources: []metav1.APIResource{
					{Name: "deployments", Namespaced: true, Kind: "Deployment", Verbs: []string{"get", "patch"}},
					{Name: "daemonsets", Namespaced: true, Kind: "DaemonSet", Verbs: []string{"get", "patch"}},
				},
			})
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1/namespaces/"+k8s.SystemNamespace+"/secrets/"+k8s.TunnelIdentity:
			identityGetCalls.Add(1)
			if identityExists.Load() {
				_ = json.NewEncoder(w).Encode(&corev1.Secret{
					TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
					ObjectMeta: metav1.ObjectMeta{Name: k8s.TunnelIdentity, Namespace: k8s.SystemNamespace},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(&apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, k8s.TunnelIdentity).ErrStatus)
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1/namespaces/"+k8s.SystemNamespace+"/secrets/"+k8s.TunnelRegistration:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(&apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, k8s.TunnelRegistration).ErrStatus)
		case req.Method == http.MethodPatch && strings.HasPrefix(req.URL.Path, "/api/v1/namespaces/"+k8s.SystemNamespace+"/secrets/"):
			patchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(&corev1.Secret{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
				ObjectMeta: metav1.ObjectMeta{Name: k8s.TunnelRegistration, Namespace: k8s.SystemNamespace},
			})
		case req.Method == http.MethodPatch && strings.HasPrefix(req.URL.Path, "/api/v1/namespaces/"+k8s.SystemNamespace+"/services/"):
			patchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(&corev1.Service{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
				ObjectMeta: metav1.ObjectMeta{Name: k8s.EgressService, Namespace: k8s.SystemNamespace},
			})
		case req.Method == http.MethodPatch && strings.HasPrefix(req.URL.Path, "/apis/apps/v1/namespaces/"+k8s.SystemNamespace+"/daemonsets/"):
			patchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(&appsv1.DaemonSet{
				TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "DaemonSet"},
				ObjectMeta: metav1.ObjectMeta{Name: k8s.EgressProxyApp, Namespace: k8s.SystemNamespace},
			})
		case req.Method == http.MethodPatch && strings.HasPrefix(req.URL.Path, "/apis/apps/v1/namespaces/"+k8s.SystemNamespace+"/deployments/"):
			patchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(&appsv1.Deployment{
				TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
				ObjectMeta: metav1.ObjectMeta{Name: k8s.TunnelDeployment, Namespace: k8s.SystemNamespace},
			})
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	credRaw, err := json.Marshal(K8sCredentialInput{
		Kind:      "token",
		APIServer: srv.URL,
		CAPEM:     caPEM,
		Token:     "tok-live",
	})
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.Seal(credRaw, k8sCredentialPurpose("tnt_00", "tgt_00"))
	if err != nil {
		t.Fatal(err)
	}
	st := &fakeK8sTargetStore{
		rows: []sqlc.ListK8sAPITargetsRow{{
			ID:            "tgt_00",
			TenantID:      "tnt_00",
			Name:          "cluster-live",
			CredentialEnc: enc,
			CheckedAt:     pgtype.Timestamptz{Time: now, Valid: true},
			Healthy:       true,
		}},
	}
	targets := &TargetService{
		store: st,
		box:   box,
		audit: audit.NewRecorder(clock.Real{}),
		clock: clock.Real{},
		install: InstallInfo{
			EnrollAddr:      "enroll.example.com:443",
			HubAddr:         "hub.example.com:443",
			ServerName:      "opengent.example.com",
			CAFingerprint:   "sha256:test",
			RegistrationTTL: time.Hour,
		},
	}
	r := NewK8sAPIRunner(targets, K8sComponentImages{
		Operator: "ghcr.io/opengent/operator:v1",
		Egress:   "ghcr.io/opengent/egress:v1",
	}, 2*time.Minute, slog.New(slog.DiscardHandler))
	defer r.stopAll()
	curTime := now
	r.now = func() time.Time { return curTime }
	r.reconcile = func(ctx context.Context, _ *k8s.Parsed, _ *slog.Logger) error {
		<-ctx.Done()
		return ctx.Err()
	}

	if err := r.Sync(t.Context()); err != nil {
		t.Fatalf("tick 1 Sync: %v", err)
	}
	if got := patchCalls.Load(); got != 3 {
		t.Fatalf("tick 1: expected 3 SSA patches, got %d", got)
	}
	discAfterTick1 := discoveryCalls.Load()
	getsAfterTick1 := identityGetCalls.Load()

	curTime = now.Add(30 * time.Second)
	if err := r.Sync(t.Context()); err != nil {
		t.Fatalf("tick 2 Sync: %v", err)
	}
	if discoveryCalls.Load() != discAfterTick1 {
		t.Fatalf("tick 2: expected 0 discovery calls with cached client, delta=%d", discoveryCalls.Load()-discAfterTick1)
	}
	if patchCalls.Load() != 3 {
		t.Fatalf("tick 2: expected 0 SSA patches while tunnel remains registered, got total=%d", patchCalls.Load())
	}
	if identityGetCalls.Load() != getsAfterTick1+1 {
		t.Fatalf("tick 2: expected 1 lightweight TunnelIdentity GET, delta=%d", identityGetCalls.Load()-getsAfterTick1)
	}

	identityExists.Store(false)
	curTime = now.Add(60 * time.Second)
	if err := r.Sync(t.Context()); err != nil {
		t.Fatalf("tick 3 Sync: %v", err)
	}
	if got := st.tokensAdded.Load(); got != 1 {
		t.Fatalf("tick 3: expected 1 registration token issued on true->false loss, got %d", got)
	}
	if got := patchCalls.Load(); got != 7 {
		t.Fatalf("tick 3: expected 4 additional SSA patches (token secret + 3 components), got total=%d", got)
	}
	if discoveryCalls.Load() != discAfterTick1 {
		t.Fatalf("tick 3: expected 0 extra discovery calls with cached client, delta=%d", discoveryCalls.Load()-discAfterTick1)
	}
	r.mu.Lock()
	state := r.deployed["tgt_00"]
	r.mu.Unlock()
	if state.tunnelRegistered {
		t.Fatalf("tick 3: expected deployed state tunnelRegistered=false after identity loss")
	}
}

func TestK8sAPIRunnerCanceledSyncPreservesActiveReconcilersAndCache(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	t.Run("context canceled before credential loop completes preserves running reconcilers and caches", func(t *testing.T) {
		r, st, _ := newTestK8sRunner(t, 5, now)
		defer r.stopAll()
		r.deployFn = func(_ context.Context, _ sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
			return true, nil
		}

		if err := r.Sync(t.Context()); err != nil {
			t.Fatalf("initial Sync: %v", err)
		}
		r.mu.Lock()
		for i := range 5 {
			id := fmt.Sprintf("tgt_%02d", i)
			r.clients[id] = k8sCachedClient{credFP: r.deployed[id].credentialFingerprint}
		}
		initialClusters := make(map[string]*apiCluster, len(r.running))
		for id, c := range r.running {
			initialClusters[id] = c
		}
		r.mu.Unlock()

		syncCtx, cancel := context.WithCancel(t.Context())
		st.mu.Lock()
		st.onListRows = func() { cancel() }
		st.mu.Unlock()

		err := r.Sync(syncCtx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from canceled Sync, got %v", err)
		}

		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.running) != 5 || len(r.deployed) != 5 || len(r.clients) != 5 {
			t.Fatalf("canceled Sync must not prune state: running=%d deployed=%d clients=%d",
				len(r.running), len(r.deployed), len(r.clients))
		}
		for id, orig := range initialClusters {
			if r.running[id] != orig {
				t.Fatalf("reconciler %s was replaced/removed on canceled Sync", id)
			}
			select {
			case <-orig.done:
				t.Fatalf("reconciler %s was stopped on canceled Sync", id)
			default:
			}
		}
	})

	t.Run("context canceled mid-recheck preserves active reconcilers and deploy cache", func(t *testing.T) {
		var cancelOnce sync.Once
		var cancelRecheck context.CancelFunc
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			cancelOnce.Do(func() {
				if cancelRecheck != nil {
					cancelRecheck()
				}
			})
			<-req.Context().Done()
			w.WriteHeader(http.StatusRequestTimeout)
		}))
		defer srv.Close()

		box, err := secret.New(make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
		rows := make([]sqlc.ListK8sAPITargetsRow, 3)
		for i := range rows {
			tid := "tnt_00"
			id := fmt.Sprintf("tgt_%02d", i)
			raw, err := json.Marshal(K8sCredentialInput{
				Kind: "token", APIServer: srv.URL, CAPEM: caPEM, Token: fmt.Sprintf("tok-%d", i),
			})
			if err != nil {
				t.Fatal(err)
			}
			enc, err := box.Seal(raw, k8sCredentialPurpose(tid, id))
			if err != nil {
				t.Fatal(err)
			}
			rows[i] = sqlc.ListK8sAPITargetsRow{
				ID: id, TenantID: tid, Name: fmt.Sprintf("cluster-%d", i),
				CredentialEnc: enc, CheckedAt: pgtype.Timestamptz{Time: now, Valid: true}, Healthy: true,
			}
		}
		st := &fakeK8sTargetStore{rows: rows}
		targets := &TargetService{store: st, box: box, clock: clock.Real{}}
		r := NewK8sAPIRunner(targets, K8sComponentImages{Operator: "op:v1", Egress: "eg:v1"}, time.Minute, slog.New(slog.DiscardHandler))
		defer r.stopAll()
		curTime := now
		r.now = func() time.Time { return curTime }
		r.reconcile = func(ctx context.Context, _ *k8s.Parsed, _ *slog.Logger) error {
			<-ctx.Done()
			return ctx.Err()
		}
		r.deployFn = func(_ context.Context, _ sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
			return true, nil
		}
		r.tunnelRegisteredFn = func(_ context.Context, _ sqlc.ListK8sAPITargetsRow, _ *k8s.Parsed) (bool, error) {
			return true, nil
		}

		if err := r.Sync(t.Context()); err != nil {
			t.Fatalf("initial Sync: %v", err)
		}
		curTime = now.Add(r.recheck + time.Second)
		syncCtx, cancel := context.WithCancel(t.Context())
		cancelRecheck = cancel
		err = r.Sync(syncCtx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled during mid-recheck cancel, got %v", err)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.running) != 3 || len(r.deployed) != 3 {
			t.Fatalf("mid-recheck cancel must preserve all reconcilers and deploy cache: running=%d deployed=%d",
				len(r.running), len(r.deployed))
		}
		for id, c := range r.running {
			select {
			case <-c.done:
				t.Fatalf("reconciler %s was stopped on mid-recheck cancel", id)
			default:
			}
		}
	})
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
