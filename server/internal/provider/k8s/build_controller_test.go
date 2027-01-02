package k8s

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	authorizationv1client "k8s.io/client-go/kubernetes/typed/authorization/v1"
	"k8s.io/client-go/rest"

	"github.com/opengent7/opengent/server/internal/egress"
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
	for _, want := range reconcilerBuildAccess {
		found := slices.ContainsFunc(f.reviews, func(a authorizationv1.ResourceAttributes) bool {
			return a.Group == want.group && a.Resource == want.resource && a.Subresource == want.subresource && a.Verb == want.verb
		})
		if !found {
			t.Fatalf("missing reconciler build access review for %+v in %+v", want, f.reviews)
		}
	}
}

type fakeSSARClient struct {
	create func(ctx context.Context, review *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error)
}

var _ authorizationv1client.SelfSubjectAccessReviewInterface = (*fakeSSARClient)(nil)

func (f *fakeSSARClient) Create(ctx context.Context, review *authorizationv1.SelfSubjectAccessReview, _ metav1.CreateOptions) (*authorizationv1.SelfSubjectAccessReview, error) {
	return f.create(ctx, review)
}

func TestMissingBuildAccessParallelSemantics(t *testing.T) {
	t.Run("empty checks", func(t *testing.T) {
		var calls atomic.Int32
		cl := &fakeSSARClient{create: func(_ context.Context, _ *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error) {
			calls.Add(1)
			return &authorizationv1.SelfSubjectAccessReview{Status: authorizationv1.SubjectAccessReviewStatus{Allowed: true}}, nil
		}}
		reason, err := missingBuildAccess(context.Background(), cl, nil)
		if err != nil || reason != "" || calls.Load() != 0 {
			t.Fatalf("empty checks = (%q, %v, calls=%d)", reason, err, calls.Load())
		}
	})

	t.Run("single check", func(t *testing.T) {
		single := []buildAccess{{resource: "pods", verb: "create"}}
		cl := &fakeSSARClient{create: func(_ context.Context, r *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error) {
			out := r.DeepCopy()
			out.Status.Allowed = false
			return out, nil
		}}
		reason, err := missingBuildAccess(context.Background(), cl, single)
		if err != nil || reason != "no permission to create pods in namespace opengent-builds" {
			t.Fatalf("single check = (%q, %v)", reason, err)
		}
	})

	t.Run("deterministic lowest missing index under inverted delays", func(t *testing.T) {
		cl := &fakeSSARClient{create: func(ctx context.Context, r *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error) {
			a := r.Spec.ResourceAttributes
			out := r.DeepCopy()
			switch {
			case a.Resource == "imagebuilds" && a.Verb == "watch":
				time.Sleep(8 * time.Millisecond)
				out.Status.Allowed = false
			case a.Resource == "pods" && a.Verb == "create":
				out.Status.Allowed = false
			default:
				out.Status.Allowed = true
			}
			return out, ctx.Err()
		}}
		for run := range 30 {
			reason, err := missingBuildAccess(context.Background(), cl, reconcilerBuildAccess)
			if err != nil || reason != "no permission to watch imagebuilds in namespace opengent-builds" {
				t.Fatalf("run %d missingBuildAccess = (%q, %v), want watch imagebuilds", run, reason, err)
			}
		}
	})

	t.Run("real error wins over sibling cancellation and aborts promptly", func(t *testing.T) {
		boom := errors.New("apiserver 500")
		cl := &fakeSSARClient{create: func(ctx context.Context, r *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error) {
			a := r.Spec.ResourceAttributes
			if a.Resource == "pods" && a.Verb == "list" {
				return nil, boom
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(3 * time.Second):
				return nil, errors.New("sibling was not canceled")
			}
		}}
		for run := range 30 {
			start := time.Now()
			reason, err := missingBuildAccess(context.Background(), cl, reconcilerBuildAccess)
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("run %d took too long to abort siblings: %v", run, elapsed)
			}
			if reason != "" || !errors.Is(err, boom) || !strings.Contains(err.Error(), "list pods") {
				t.Fatalf("run %d missingBuildAccess = (%q, %v), want list pods boom error", run, reason, err)
			}
		}
	})

	t.Run("denied before later error matches sequential", func(t *testing.T) {
		boom := errors.New("late boom")
		deniedReady := make(chan struct{})
		cl := &fakeSSARClient{create: func(ctx context.Context, r *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error) {
			a := r.Spec.ResourceAttributes
			out := r.DeepCopy()
			switch {
			case a.Resource == "imagebuilds" && a.Verb == "list":
				out.Status.Allowed = true
				return out, nil
			case a.Resource == "imagebuilds" && a.Verb == "watch":
				out.Status.Allowed = false
				close(deniedReady)
				return out, nil
			case a.Resource == "pods" && a.Verb == "create":
				select {
				case <-deniedReady:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return nil, boom
			default:
				out.Status.Allowed = true
				return out, nil
			}
		}}
		reason, err := missingBuildAccess(context.Background(), cl, reconcilerBuildAccess)
		if err != nil || reason != "no permission to watch imagebuilds in namespace opengent-builds" {
			t.Fatalf("missingBuildAccess = (%q, %v), want denied watch imagebuilds", reason, err)
		}
	})

	t.Run("error before later denied matches sequential", func(t *testing.T) {
		boom := errors.New("early boom")
		cl := &fakeSSARClient{create: func(_ context.Context, r *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error) {
			a := r.Spec.ResourceAttributes
			out := r.DeepCopy()
			switch {
			case a.Resource == "imagebuilds" && a.Verb == "watch":
				return nil, boom
			case a.Resource == "pods" && a.Verb == "create":
				out.Status.Allowed = false
				return out, nil
			default:
				out.Status.Allowed = true
				return out, nil
			}
		}}
		reason, err := missingBuildAccess(context.Background(), cl, reconcilerBuildAccess)
		if reason != "" || !errors.Is(err, boom) || !strings.Contains(err.Error(), "watch imagebuilds") {
			t.Fatalf("missingBuildAccess = (%q, %v), want early boom on watch imagebuilds", reason, err)
		}
	})

	t.Run("pre-canceled context makes zero calls", func(t *testing.T) {
		var calls atomic.Int32
		cl := &fakeSSARClient{create: func(_ context.Context, _ *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error) {
			calls.Add(1)
			return &authorizationv1.SelfSubjectAccessReview{Status: authorizationv1.SubjectAccessReviewStatus{Allowed: true}}, nil
		}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		reason, err := missingBuildAccess(ctx, cl, reconcilerBuildAccess)
		if reason != "" || !errors.Is(err, context.Canceled) || calls.Load() != 0 {
			t.Fatalf("pre-canceled = (%q, %v, calls=%d)", reason, err, calls.Load())
		}
	})

	t.Run("mid-flight caller cancel never reports allowed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		started := make(chan struct{}, len(reconcilerBuildAccess))
		cl := &fakeSSARClient{create: func(callCtx context.Context, _ *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error) {
			started <- struct{}{}
			<-callCtx.Done()
			return nil, callCtx.Err()
		}}
		go func() {
			<-started
			cancel()
		}()
		reason, err := missingBuildAccess(ctx, cl, reconcilerBuildAccess)
		if reason != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-flight cancel = (%q, %v), want context.Canceled", reason, err)
		}
	})

	t.Run("concurrency bounded by checkMaxConcurrency", func(t *testing.T) {
		checks := make([]buildAccess, checkMaxConcurrency+16)
		for i := range checks {
			checks[i] = buildAccess{resource: "pods", verb: "get"}
		}
		var inFlight, peak atomic.Int32
		cl := &fakeSSARClient{create: func(_ context.Context, r *authorizationv1.SelfSubjectAccessReview) (*authorizationv1.SelfSubjectAccessReview, error) {
			cur := inFlight.Add(1)
			for {
				prev := peak.Load()
				if cur <= prev || peak.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			inFlight.Add(-1)
			out := r.DeepCopy()
			out.Status.Allowed = true
			return out, nil
		}}
		reason, err := missingBuildAccess(context.Background(), cl, checks)
		if err != nil || reason != "" {
			t.Fatalf("bounded checks = (%q, %v)", reason, err)
		}
		if got := int(peak.Load()); got > checkMaxConcurrency {
			t.Fatalf("peak concurrency = %d, want <= %d", got, checkMaxConcurrency)
		}
	})
}

func TestBuildsReadyRespectsContextCancelDuringDiscovery(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/opengent.io/v1alpha1" {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := BuildsReady(ctx, testRESTConfig(srv.URL))
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("BuildsReady did not reach discovery endpoint")
	}
	cancelStart := time.Now()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("BuildsReady err = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(cancelStart); elapsed > time.Second {
			t.Fatalf("BuildsReady took too long to abort discovery: %v", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("BuildsReady ignored context cancellation during discovery")
	}
}

func TestBuildsReadyAndImageBuildsInstalledHardenedConfig(t *testing.T) {
	t.Run("preserves noProxy and closes connections on ParseWithOptions config", func(t *testing.T) {
		f := &fakeAPIServer{}
		f.crd.Store(true)
		f.allowed.Store(true)
		srv := httptest.NewUnstartedServer(f)
		srv.EnableHTTP2 = true
		srv.StartTLS()
		defer srv.Close()

		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
		t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")

		caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
		parsed, err := ParseWithOptions(Credential{
			Kind:      CredentialToken,
			APIServer: srv.URL,
			Token:     "hardened-token-1234",
			CAPEM:     caPEM,
		}, ParseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		parsed.Config.ContentType = "application/json"
		parsed.Config.AcceptContentTypes = "application/json"

		before := baselineHTTPTransportGoroutines(t, 2*time.Second)
		if ok, err := ImageBuildsInstalled(parsed.Config); err != nil || !ok {
			t.Fatalf("ImageBuildsInstalled(hardened) = (%v, %v)", ok, err)
		}
		if reason, err := BuildsReady(context.Background(), parsed.Config); err != nil || reason != "" {
			t.Fatalf("BuildsReady(hardened) = (%q, %v)", reason, err)
		}
		if delta := waitHTTPTransportGoroutineDelta(before, 2*time.Second); delta > 0 {
			t.Fatalf("hardened BuildsReady/ImageBuildsInstalled leaked %d HTTP transport goroutines", delta)
		}
	})

	t.Run("preserves GuardedDialer private-IP block from ParseWithOptions", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
		parsed, err := ParseWithOptions(Credential{
			Kind:      CredentialToken,
			APIServer: "https://10.255.255.1:6443",
			Token:     "private-token-1234",
			CAPEM:     caPEM,
		}, ParseOptions{BlockLoopback: true, BlockPrivate: true})
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := ImageBuildsInstalled(parsed.Config); ok || !errors.Is(err, egress.ErrForbiddenDestination) {
			t.Fatalf("ImageBuildsInstalled(BlockPrivate) = (%v, %v), want ErrForbiddenDestination", ok, err)
		}
		if reason, err := BuildsReady(context.Background(), parsed.Config); reason != "" || !errors.Is(err, egress.ErrForbiddenDestination) {
			t.Fatalf("BuildsReady(BlockPrivate) = (%q, %v), want ErrForbiddenDestination", reason, err)
		}
	})

	t.Run("preserves noRedirectRoundTripper and CheckRedirect on ParseWithOptions config", func(t *testing.T) {
		const bearerToken = "hardened-secret-token-xyz"
		var sinkHits atomic.Int32
		var leakedAuth atomic.Value
		sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sinkHits.Add(1)
			leakedAuth.Store(r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusOK)
		}))
		defer sink.Close()

		redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, sink.URL+"/steal", http.StatusFound)
		}))
		defer redirector.Close()
		caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: redirector.Certificate().Raw}))

		parsed, err := ParseWithOptions(Credential{
			Kind:      CredentialToken,
			APIServer: redirector.URL,
			Token:     bearerToken,
			CAPEM:     caPEM,
		}, ParseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := ImageBuildsInstalled(parsed.Config); ok || !errors.Is(err, errRedirectNotAllowed) {
			t.Fatalf("ImageBuildsInstalled(hardened redirect) = (%v, %v), want errRedirectNotAllowed", ok, err)
		}
		if reason, err := BuildsReady(context.Background(), parsed.Config); reason != "" || !errors.Is(err, errRedirectNotAllowed) {
			t.Fatalf("BuildsReady(hardened redirect) = (%q, %v), want errRedirectNotAllowed", reason, err)
		}
		if sinkHits.Load() != 0 || leakedAuth.Load() != nil {
			t.Fatalf("redirect target was hit (%d) or leaked auth (%v)", sinkHits.Load(), leakedAuth.Load())
		}
	})
}

func TestBuildsReadyAndImageBuildsInstalledRejectRawConfigRedirects(t *testing.T) {
	const bearerToken = "raw-config-secret-token-xyz"
	var sinkHits atomic.Int32
	var leakedAuth atomic.Value
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinkHits.Add(1)
		leakedAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	t.Run("raw TLS rest.Config rejects redirect without leaking bearer token", func(t *testing.T) {
		redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, sink.URL+"/steal", http.StatusFound)
		}))
		defer redirector.Close()
		caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: redirector.Certificate().Raw})
		cfg := &rest.Config{
			Host:            redirector.URL,
			BearerToken:     bearerToken,
			TLSClientConfig: rest.TLSClientConfig{CAData: caPEM},
			ContentConfig:   rest.ContentConfig{ContentType: "application/json"},
		}
		if ok, err := ImageBuildsInstalled(cfg); ok || !errors.Is(err, errRedirectNotAllowed) {
			t.Fatalf("ImageBuildsInstalled(raw TLS redirect) = (%v, %v), want errRedirectNotAllowed", ok, err)
		}
		if reason, err := BuildsReady(context.Background(), cfg); reason != "" || !errors.Is(err, errRedirectNotAllowed) {
			t.Fatalf("BuildsReady(raw TLS redirect) = (%q, %v), want errRedirectNotAllowed", reason, err)
		}
		if sinkHits.Load() != 0 || leakedAuth.Load() != nil {
			t.Fatalf("redirect target was hit (%d) or leaked auth (%v)", sinkHits.Load(), leakedAuth.Load())
		}
	})

	t.Run("raw plain HTTP rest.Config rejects redirect without mutating http.DefaultClient", func(t *testing.T) {
		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, sink.URL+"/steal", http.StatusFound)
		}))
		defer redirector.Close()
		cfg := &rest.Config{
			Host:          redirector.URL,
			ContentConfig: rest.ContentConfig{ContentType: "application/json"},
		}
		origCheckRedirect := http.DefaultClient.CheckRedirect
		if ok, err := ImageBuildsInstalled(cfg); ok || !errors.Is(err, errRedirectNotAllowed) {
			t.Fatalf("ImageBuildsInstalled(raw HTTP redirect) = (%v, %v), want errRedirectNotAllowed", ok, err)
		}
		if reason, err := BuildsReady(context.Background(), cfg); reason != "" || !errors.Is(err, errRedirectNotAllowed) {
			t.Fatalf("BuildsReady(raw HTTP redirect) = (%q, %v), want errRedirectNotAllowed", reason, err)
		}
		if (origCheckRedirect == nil) != (http.DefaultClient.CheckRedirect == nil) {
			t.Fatal("ephemeralHTTPClient mutated global http.DefaultClient.CheckRedirect")
		}
		if sinkHits.Load() != 0 {
			t.Fatalf("redirect target was hit %d times", sinkHits.Load())
		}
	})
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
