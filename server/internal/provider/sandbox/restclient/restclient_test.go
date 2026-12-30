package restclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

type secretFailMarshaler struct {
	secret string
}

func (s secretFailMarshaler) MarshalJSON() ([]byte, error) {
	return nil, errors.New("marshal boom with " + s.secret)
}

type secretFailUnmarshaler struct {
	secret string
}

func (s *secretFailUnmarshaler) UnmarshalJSON([]byte) error {
	return errors.New("unmarshal boom with " + s.secret)
}

func TestNetguardBlockedCIDRsIsolation(t *testing.T) {
	t.Parallel()

	first := NetguardBlockedCIDRs()
	if len(first) != 11 {
		t.Fatalf("NetguardBlockedCIDRs len = %d, want 11", len(first))
	}
	first[0] = "mutated"
	second := NetguardBlockedCIDRs()
	if second[0] != "169.254.0.0/16" {
		t.Fatalf("NetguardBlockedCIDRs leaked backing slice: got %q", second[0])
	}
}

func TestClientTransportAuthorizationRedirectsAndSecretHygiene(t *testing.T) {
	t.Parallel()

	t.Run("empty APIKey omits Authorization header and non-empty sets Bearer", func(t *testing.T) {
		var (
			mu      sync.Mutex
			present []bool
			values  []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			_, ok := r.Header["Authorization"]
			present = append(present, ok)
			values = append(values, r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		c := Client{
			Driver:          "testdrv",
			DefaultEndpoint: srv.URL,
			ResourcePath:    "/v1/items",
			ResourceNoun:    "item",
			HTTP:            srv.Client(),
		}
		if _, err := c.DoJSON(context.Background(), sandbox.Target{Endpoint: srv.URL + "///"}, http.MethodGet, "/v1/health", nil, nil); err != nil {
			t.Fatalf("DoJSON without key: %v", err)
		}
		if _, err := c.DoJSON(context.Background(), sandbox.Target{Endpoint: srv.URL, APIKey: "sk-key-123"}, http.MethodGet, "/v1/health", nil, nil); err != nil {
			t.Fatalf("DoJSON with key: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(present) != 2 || present[0] || !present[1] || values[0] != "" || values[1] != "Bearer sk-key-123" {
			t.Fatalf("Authorization headers = present:%v values:%q", present, values)
		}
	})

	t.Run("marshal, unmarshal, transport, and status errors redact APIKey and extra secrets", func(t *testing.T) {
		const (
			apiKey   = "sk-top-secret-api-key"
			extraTok = "ogi-top-secret-bootstrap-tok"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/status-err":
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("raw body " + apiKey + " " + extraTok))
			case "/unmarshal-err":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"ok":true}`))
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer srv.Close()

		c := Client{
			Driver:          "testdrv",
			DefaultEndpoint: srv.URL,
			ResourcePath:    "/v1/items",
			ResourceNoun:    "item",
			HTTP:            srv.Client(),
		}
		tgt := sandbox.Target{Endpoint: srv.URL, APIKey: apiKey}

		if _, err := c.DoJSON(context.Background(), tgt, http.MethodPost, "/ok", secretFailMarshaler{secret: extraTok}, nil, extraTok); err == nil ||
			strings.Contains(err.Error(), extraTok) || strings.Contains(err.Error(), apiKey) || !strings.Contains(err.Error(), "[redacted]") {
			t.Fatalf("marshal error must redact extra secret, got %v", err)
		}

		out := &secretFailUnmarshaler{secret: extraTok}
		if _, err := c.DoJSON(context.Background(), tgt, http.MethodGet, "/unmarshal-err", nil, out, extraTok); err == nil ||
			strings.Contains(err.Error(), extraTok) || strings.Contains(err.Error(), apiKey) || !strings.Contains(err.Error(), "[redacted]") {
			t.Fatalf("unmarshal error must redact extra secret, got %v", err)
		}

		if _, err := c.DoJSON(context.Background(), tgt, http.MethodGet, "/status-err", nil, nil, extraTok); err == nil ||
			strings.Contains(err.Error(), extraTok) || strings.Contains(err.Error(), apiKey) || strings.Contains(err.Error(), "raw body") {
			t.Fatalf("status error must omit body and redact secrets, got %v", err)
		}

		errClient := c
		errClient.HTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial failed with " + apiKey + " and " + extraTok)
		})}
		if _, err := errClient.DoJSON(context.Background(), tgt, http.MethodGet, "/ok", nil, nil, extraTok); err == nil ||
			strings.Contains(err.Error(), apiKey) || strings.Contains(err.Error(), extraTok) {
			t.Fatalf("transport error must redact secrets, got %v", err)
		}
	})

	t.Run("request buffer is zeroed after DoJSON completes", func(t *testing.T) {
		var getBody func() (io.ReadCloser, error)
		var sawSecretInFlight bool
		const secret = "ogi_zero_me_immediately_123456"
		hc := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			getBody = req.GetBody
			bodyBytes, _ := io.ReadAll(req.Body)
			sawSecretInFlight = bytes.Contains(bodyBytes, []byte(secret))
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
		})}
		c := Client{
			Driver:          "testdrv",
			DefaultEndpoint: "https://example.invalid",
			ResourcePath:    "/v1/items",
			ResourceNoun:    "item",
			HTTP:            hc,
		}
		if err := c.DeliverBootstrapToken(context.Background(), sandbox.Target{APIKey: "sk-1"}, "item_1", secret); err != nil {
			t.Fatalf("DeliverBootstrapToken: %v", err)
		}
		if !sawSecretInFlight {
			t.Fatal("expected request body in flight to carry bootstrap token")
		}
		if getBody == nil {
			t.Fatal("expected http.Request.GetBody to be set for bytes.Reader")
		}
		rc, err := getBody()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close() }()
		after, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		if len(after) == 0 {
			t.Fatal("expected non-empty request buffer")
		}
		for i, b := range after {
			if b != 0 {
				t.Fatalf("request buffer byte %d = %d, want 0 (buffer not cleared)", i, b)
			}
		}
	})

	t.Run("HTTPClientFor selects self-hosted vs saas and enforces NoRedirect without mutating caller client", func(t *testing.T) {
		var saasHits, selfHits int
		saas := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			saasHits++
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
		})}
		self := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			selfHits++
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
		})}
		c := Client{
			Driver:          "testdrv",
			DefaultEndpoint: "https://example.invalid",
			HTTP:            saas,
			SelfHostedHTTP:  self,
		}
		if _, err := c.DoJSON(context.Background(), sandbox.Target{Hosting: domain.SandboxSelfHosted}, http.MethodGet, "/v1/health", nil, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := c.DoJSON(context.Background(), sandbox.Target{Hosting: domain.SandboxSaaS}, http.MethodGet, "/v1/health", nil, nil); err != nil {
			t.Fatal(err)
		}
		if selfHits != 1 || saasHits != 1 {
			t.Fatalf("hits = (self:%d, saas:%d), want (1, 1)", selfHits, saasHits)
		}
		if saas.CheckRedirect != nil || self.CheckRedirect != nil {
			t.Fatal("HTTPClientFor must not mutate caller http.Client.CheckRedirect")
		}
	})
}

func TestLifecycleDelete202VerifyHandleAndIsStoppedMatrix(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		exists   = true
		respID   = "h_1"
		state    = "running"
		delCode  = http.StatusAccepted
		delPaths []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(Resource{ID: respID, State: state})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			delPaths = append(delPaths, r.URL.RequestURI())
			if delCode == http.StatusAccepted && state == "running" {
				state = "deleting"
			} else if delCode == http.StatusNoContent {
				exists = false
			}
			w.WriteHeader(delCode)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := Client{
		Driver:           "testdrv",
		DefaultEndpoint:  srv.URL,
		ResourcePath:     "/v1/sandboxes",
		ResourceNoun:     "sandbox",
		ErrMissing:       errors.New("missing"),
		HTTP:             srv.Client(),
		SupportsKeepData: false,
	}
	tgt := sandbox.Target{Endpoint: srv.URL, APIKey: "sk-test"}
	inst := provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}

	if err := c.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst, KeepData: true}); !errors.Is(err, provider.ErrDataNotProtected) {
		t.Fatalf("Delete KeepData when unsupported = %v, want ErrDataNotProtected", err)
	}

	if err := c.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: "h_1"}); err == nil || !strings.Contains(err.Error(), "h_1") {
		t.Fatalf("handle Delete 202 while deleting must fail referencing h_1, got %v", err)
	}

	mu.Lock()
	state = "destroyed"
	mu.Unlock()
	if err := c.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: "h_1"}); err != nil {
		t.Fatalf("handle Delete 202 when state is destroyed must succeed, got %v", err)
	}

	mu.Lock()
	respID = "h_wrong"
	state = "deleted"
	mu.Unlock()
	if err := c.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: "h_1"}); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("handle Delete 202 when VerifyEphemeralAbsent sees mismatched ID must fail, got %v", err)
	}

	mu.Lock()
	respID = ""
	state = "deleted"
	mu.Unlock()
	if absent, err := c.VerifyEphemeralAbsent(context.Background(), tgt, inst, "h_1"); err == nil || absent {
		t.Fatalf("VerifyEphemeralAbsent with empty ID for explicit handle = (%v, %v), want (false, err)", absent, err)
	}

	mu.Lock()
	respID = "h_1"
	mu.Unlock()
	for _, tc := range []struct {
		state       string
		wantStopped bool
		wantKnown   bool
	}{
		{"stopped", true, true},
		{"paused", true, true},
		{"suspended", true, true},
		{"terminated", true, true},
		{"exited", true, true},
		{"deleted", true, true},
		{"destroyed", true, true},
		{"running", false, true},
		{"starting", false, false},
		{"deleting", false, false},
	} {
		mu.Lock()
		state = tc.state
		mu.Unlock()
		stopped, known, err := c.IsStopped(context.Background(), tgt, inst)
		if err != nil || stopped != tc.wantStopped || known != tc.wantKnown {
			t.Fatalf("IsStopped(%q) = (%v, %v, %v), want (%v, %v, nil)", tc.state, stopped, known, err, tc.wantStopped, tc.wantKnown)
		}
	}

	mu.Lock()
	exists = false
	mu.Unlock()
	if stopped, known, err := c.IsStopped(context.Background(), tgt, inst); err != nil || !stopped || !known {
		t.Fatalf("IsStopped(404) = (%v, %v, %v), want (true, true, nil)", stopped, known, err)
	}
	if absent, err := c.VerifyEphemeralAbsent(context.Background(), tgt, inst, "h_1"); err != nil || !absent {
		t.Fatalf("VerifyEphemeralAbsent(404) = (%v, %v), want (true, nil)", absent, err)
	}
}

func TestClientCheckEnsureStopDiscoverAndInspect(t *testing.T) {
	t.Parallel()

	var (
		mu          sync.Mutex
		healthCode  = http.StatusOK
		state       = "stopped"
		respID      = "h_live"
		exists      = true
		stopActions []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(healthCode)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			exists = true
			state = "running"
			_ = json.NewEncoder(w).Encode(Resource{ID: respID, State: state})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			state = "running"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/drain") || strings.HasSuffix(r.URL.Path, "/suspend")):
			parts := strings.Split(r.URL.Path, "/")
			stopActions = append(stopActions, parts[len(parts)-1])
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(Resource{ID: respID, State: state})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	errMissing := errors.New("missing")
	c := Client{
		Driver:          "testdrv",
		DefaultEndpoint: srv.URL,
		ResourcePath:    "/v1/sandboxes",
		ResourceNoun:    "sandbox",
		ErrMissing:      errMissing,
		HTTP:            srv.Client(),
	}
	tgt := sandbox.Target{ID: "tgt_1", Endpoint: srv.URL, APIKey: "sk-1"}
	inst := provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}

	if chk := c.Check(context.Background(), tgt, nil); !chk.OK() {
		t.Fatalf("Check 200: %+v", chk)
	}
	mu.Lock()
	healthCode = http.StatusUnauthorized
	mu.Unlock()
	if chk := c.Check(context.Background(), tgt, nil); !chk.Reachable || chk.Authorized {
		t.Fatalf("Check 401 = %+v, want Reachable=true Authorized=false", chk)
	}
	if chk := c.Check(context.Background(), tgt, func(context.Context, sandbox.Target) error { return errors.New("blocked") }); chk.Reachable || chk.Authorized {
		t.Fatalf("Check preCheck err = %+v, want Reachable=false Authorized=false", chk)
	}

	var gotCB string
	afterCalled := false
	h, err := c.EnsureHandle(context.Background(), tgt, provider.EnsureRequest{
		Instance:               inst,
		ExpectedProviderHandle: "h_live",
		OnCreatedHandle:        func(id string) { gotCB = id },
	}, EnsureOptions{
		StrictExisting: true,
		AfterEnsure: func(_ context.Context, _ sandbox.Target, handle string) error {
			afterCalled = handle == "h_live"
			return nil
		},
	})
	if err != nil || h != "h_live" || gotCB != "h_live" || !afterCalled {
		t.Fatalf("EnsureHandle wake = (h=%q cb=%q after=%v err=%v)", h, gotCB, afterCalled, err)
	}

	var gate sandbox.AttemptGate
	afterStopCalled := false
	if err := c.Stop(context.Background(), tgt, provider.StopRequest{
		Instance:       inst,
		ProviderHandle: "h_live",
		AttemptID:      "op.1",
		FenceSeq:       1,
	}, &gate, StopOptions{
		Actions: []string{"drain", "suspend"},
		AfterStop: func(_ context.Context, _ sandbox.Target, targetID string) error {
			afterStopCalled = targetID == "h_live"
			return nil
		},
	}); err != nil || !afterStopCalled {
		t.Fatalf("Stop multi-action: err=%v afterStop=%v", err, afterStopCalled)
	}
	mu.Lock()
	gotActions := append([]string(nil), stopActions...)
	mu.Unlock()
	if len(gotActions) != 2 || gotActions[0] != "drain" || gotActions[1] != "suspend" {
		t.Fatalf("stopActions = %v, want [drain suspend]", gotActions)
	}

	if id, found, err := c.DiscoverHandle(context.Background(), tgt, inst); err != nil || !found || id != "h_live" {
		t.Fatalf("DiscoverHandle = (%q, %v, %v), want (h_live, true, nil)", id, found, err)
	}
	if st, err := c.InspectHandleState(context.Background(), tgt, inst, "h_live"); err != nil || st != sandbox.HandleStateRunning {
		t.Fatalf("InspectHandleState = (%q, %v), want running", st, err)
	}
	if _, err := c.InspectHandleState(context.Background(), tgt, inst, ""); err == nil {
		t.Fatal("InspectHandleState with empty handle must fail")
	}

	mu.Lock()
	exists = false
	mu.Unlock()
	if err := c.Stop(context.Background(), tgt, provider.StopRequest{
		Instance:       inst,
		ProviderHandle: "h_live",
		AllowAbsent:    false,
	}, &gate, StopOptions{Actions: []string{"drain", "suspend"}}); !errors.Is(err, errMissing) {
		t.Fatalf("Stop 404 with ProviderHandle and AllowAbsent=false = %v, want errMissing", err)
	}
	if err := c.DeliverBootstrapToken(context.Background(), tgt, "h_live", ""); err == nil {
		t.Fatal("DeliverBootstrapToken with empty token must fail")
	}
}
