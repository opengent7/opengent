package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

type fakeAPIServer struct {
	crd     atomic.Bool
	allowed atomic.Bool
	mu      sync.Mutex
	reviews []authorizationv1.ResourceAttributes
	lists   atomic.Int32
}

func (f *fakeAPIServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	writeJSON := func(code int, v string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, v)
	}
	switch {
	case r.URL.Path == "/api":
		writeJSON(http.StatusOK, `{"kind":"APIVersions","versions":["v1"],"serverAddressByClientCIDRs":[]}`)
	case r.URL.Path == "/apis":
		groups := `{"name":"authorization.k8s.io","versions":[{"groupVersion":"authorization.k8s.io/v1","version":"v1"}],
			"preferredVersion":{"groupVersion":"authorization.k8s.io/v1","version":"v1"}}`
		if f.crd.Load() {
			groups += `,{"name":"opengent.io","versions":[{"groupVersion":"opengent.io/v1alpha1","version":"v1alpha1"}],
				"preferredVersion":{"groupVersion":"opengent.io/v1alpha1","version":"v1alpha1"}}`
		}
		writeJSON(http.StatusOK, `{"kind":"APIGroupList","apiVersion":"v1","groups":[`+groups+`]}`)
	case r.URL.Path == "/api/v1":
		writeJSON(http.StatusOK, `{"kind":"APIResourceList","groupVersion":"v1","resources":[
			{"name":"pods","namespaced":true,"kind":"Pod","verbs":["get","list","watch","create","delete"]}]}`)
	case r.URL.Path == "/apis/opengent.io/v1alpha1":
		if !f.crd.Load() {
			http.NotFound(w, r)
			return
		}
		writeJSON(http.StatusOK, `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"opengent.io/v1alpha1","resources":[
			{"name":"agentinstances","namespaced":true,"kind":"AgentInstance","verbs":["get","list","watch"]},
			{"name":"imagebuilds","namespaced":true,"kind":"ImageBuild","verbs":["get","list","watch"]},
			{"name":"imagebuilds/status","namespaced":true,"kind":"ImageBuild","verbs":["get","update"]}]}`)
	case r.Method == http.MethodPost && r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
		review := &authorizationv1.SelfSubjectAccessReview{}
		if err := json.NewDecoder(r.Body).Decode(review); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.reviews = append(f.reviews, *review.Spec.ResourceAttributes)
		f.mu.Unlock()
		review.Status.Allowed = f.allowed.Load()
		raw, _ := json.Marshal(review)
		writeJSON(http.StatusCreated, string(raw))
	default:
		if strings.Contains(r.URL.Path, "/imagebuilds") || strings.Contains(r.URL.Path, "/pods") {
			f.lists.Add(1)
		}
		writeJSON(http.StatusForbidden, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,
			"message":"imagebuilds.opengent.io is forbidden: User \"system:serviceaccount:opengent-system:opengent-operator\" cannot list resource \"imagebuilds\" in API group \"opengent.io\" in the namespace \"opengent-builds\""}`)
	}
}

func testRESTConfig(host string) *rest.Config {
	return &rest.Config{Host: host, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
}

func TestBuildsReady(t *testing.T) {
	f := &fakeAPIServer{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	cfg := testRESTConfig(srv.URL)
	ctx := context.Background()

	if reason, err := BuildsReady(ctx, cfg); err != nil || reason != ErrNoBuildCRD.Error() {
		t.Fatalf("without the CRD: %q %v", reason, err)
	}
	f.crd.Store(true)
	reason, err := BuildsReady(ctx, cfg)
	if err != nil || reason != "no permission to list imagebuilds in namespace opengent-builds" {
		t.Fatalf("default install: %q %v", reason, err)
	}
	f.allowed.Store(true)
	if reason, err := BuildsReady(ctx, cfg); err != nil || reason != "" {
		t.Fatalf("builds enabled: %q %v", reason, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.reviews {
		if a.Namespace != BuildNamespace {
			t.Fatalf("access must be reviewed in %s: %+v", BuildNamespace, a)
		}
	}
	if got := f.reviews[len(f.reviews)-1]; got.Resource != "pods" || got.Verb != "create" {
		t.Fatalf("the reconciler also needs to create build pods: %+v", f.reviews)
	}
}

type countingHandler struct {
	mu   sync.Mutex
	msgs map[string]int
}

func (h *countingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.msgs[r.Message]++
	return nil
}
func (h *countingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countingHandler) WithGroup(string) slog.Handler      { return h }
func (h *countingHandler) count(msg string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.msgs[msg]
}

func TestBuildControllerNeverStopsTheManager(t *testing.T) {
	f := &fakeAPIServer{}
	f.crd.Store(true)
	srv := httptest.NewServer(f)
	defer srv.Close()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if !(&BuildController{}).NeedLeaderElection() {
		t.Fatal("builds must only be reconciled by the leader")
	}

	run := func(c *BuildController, d time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.Start(ctx) }()
		select {
		case err := <-done:
			if ctx.Err() == nil {
				t.Fatalf("Start returned before ctx was cancelled: %v", err)
			}
			return err
		case <-time.After(d + 30*time.Second):
			t.Fatal("Start did not return after ctx was cancelled")
			return nil
		}
	}

	runUntil := func(c *BuildController, maxWait time.Duration, ready func() bool) error {
		ctx, cancel := context.WithTimeout(context.Background(), maxWait)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.Start(ctx) }()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			if ready() {
				cancel()
				break
			}
			select {
			case err := <-done:
				if ctx.Err() == nil {
					t.Fatalf("Start returned before ctx was cancelled: %v", err)
				}
				return err
			case <-ctx.Done():
				goto waitDone
			case <-ticker.C:
			}
		}
	waitDone:
		select {
		case err := <-done:
			return err
		case <-time.After(30 * time.Second):
			t.Fatal("Start did not return after ctx was cancelled")
			return nil
		}
	}

	t.Run("not ready: waits without watching", func(t *testing.T) {
		h := &countingHandler{msgs: map[string]int{}}
		c := &BuildController{Config: testRESTConfig(srv.URL), Scheme: scheme, Logger: slog.New(h), Interval: 10 * time.Millisecond}
		before := f.lists.Load()
		if err := run(c, 80*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if f.lists.Load() != before {
			t.Fatal("must not list or watch image builds without access")
		}
		if n := h.count("image builds are not reconciled on this cluster; checking again periodically"); n != 1 {
			t.Fatalf("reason logged %d times", n)
		}
	})

	t.Run("cache never syncs: retries itself", func(t *testing.T) {
		h := &countingHandler{msgs: map[string]int{}}
		c := &BuildController{
			Config: testRESTConfig(srv.URL), Scheme: scheme, Logger: slog.New(h), Interval: 10 * time.Millisecond,
			CacheSyncTimeout: 50 * time.Millisecond,
			Ready:            func(context.Context) (string, error) { return "", nil },
		}
		if err := runUntil(c, 2*time.Second, func() bool {
			return h.count("image build reconciler stopped; retrying") >= 2
		}); err != nil {
			t.Fatal(err)
		}
		if n := h.count("image build reconciler stopped; retrying"); n < 2 {
			t.Fatalf("the reconciler should have failed and been retried, got %d retries", n)
		}
		if f.lists.Load() == 0 {
			t.Fatal("the forced run should have tried to list image builds")
		}
	})

	t.Run("probe errors are retried", func(t *testing.T) {
		var calls atomic.Int32
		c := &BuildController{
			Config: testRESTConfig(srv.URL), Scheme: scheme, Logger: slog.New(slog.DiscardHandler), Interval: 10 * time.Millisecond,
			Ready: func(context.Context) (string, error) { calls.Add(1); return "", errors.New("api server unavailable") },
		}
		if err := runUntil(c, 2*time.Second, func() bool { return calls.Load() >= 3 }); err != nil {
			t.Fatal(err)
		}
		if calls.Load() < 3 {
			t.Fatalf("probe calls: %d", calls.Load())
		}
	})
}
