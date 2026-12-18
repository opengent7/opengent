package runtimeagent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type directRuntime struct {
	running bool
	starts  int
}

func (r *directRuntime) Start(map[string]string, []oginit.File) error {
	r.running = true
	r.starts++
	return nil
}

func (r *directRuntime) Status() oginit.Status { return oginit.Status{RuntimeRunning: r.running} }

func (r *directRuntime) Stop() { r.running = false }

type directCapabilityAgent struct {
	fail      bool
	syncs     int
	reloads   int
	reloadErr error
	removed   []string
	plan      capsync.Plan
}

func (*directCapabilityAgent) ScrubSubscriptions(context.Context, bool, []string) ([]string, error) {
	return nil, nil
}

func (a *directCapabilityAgent) SignalProviderReload(context.Context, int64) error {
	a.reloads++
	return a.reloadErr
}

func (*directCapabilityAgent) WriteFiles(context.Context, []oginit.File) error { return nil }

func (*directCapabilityAgent) PackVolumes(context.Context, io.Writer, int) error { return nil }

func (*directCapabilityAgent) UnpackVolumes(context.Context, io.Reader, int) error { return nil }

func (*directCapabilityAgent) WriteSecrets(context.Context, []oginit.SecretFile) error {
	return nil
}

func (a *directCapabilityAgent) SyncCapabilities(_ context.Context, raw json.RawMessage) (oginit.CapabilityReport, error) {
	a.syncs++
	if err := json.Unmarshal(raw, &a.plan); err != nil {
		return oginit.CapabilityReport{}, err
	}
	report := oginit.CapabilityReport{Removed: a.removed}
	if a.fail {
		return report, &oginit.CapabilityApplyError{Failures: []string{"plugin install failed"}}
	}
	return report, nil
}

func (*directCapabilityAgent) IssuePairing(context.Context, []string, string) (*oginit.Pairing, error) {
	return nil, nil
}

func (*directCapabilityAgent) RevokeSessions(context.Context, string) (int, error) { return 0, nil }

func (*directCapabilityAgent) NextScheduledRun(context.Context) (*time.Time, error) { return nil, nil }

func (*directCapabilityAgent) InstallACP(context.Context, []oginit.ACPInstall, map[string]string) []oginit.ACPInstallResult {
	return nil
}

func (*directCapabilityAgent) InstallCLI(context.Context, []oginit.ACPInstall, bool, map[string]string) []oginit.ACPInstallResult {
	return nil
}

func (*directCapabilityAgent) ListCLIOverrides(context.Context) ([]string, error) {
	return nil, nil
}

func (*directCapabilityAgent) IssueSession(context.Context, []string, string, string) (string, error) {
	return "", nil
}

type directInit struct {
	server *oginit.Server
}

func (d directInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	resp := d.server.Handle(ctx, req)
	if !resp.OK {
		return &resp, fmt.Errorf("og-init: %s", resp.Error)
	}
	return &resp, nil
}

type fakeInit struct {
	mu           sync.Mutex
	reqs         []oginit.Request
	running      bool
	restarts     int
	runRestarts  int
	lastExitCode *int
	tokens       int
	staleStart   bool
	ideStarts    int
	drain        oginit.DrainTracker
	baseline     json.RawMessage
	scrubbed     map[string][]string
}

func (f *fakeInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	switch req.Op {
	case oginit.OpStartRuntime:
		if f.staleStart {
			return &oginit.Response{OK: true, Stale: true}, nil
		}
		if _, err := f.drain.StartRun(req.RunOpID); err != nil {
			return &oginit.Response{Error: err.Error()}, err
		}
		f.running = true
		f.baseline = append(json.RawMessage(nil), req.CapabilityBaseline...)
		return &oginit.Response{OK: true, ScrubbedSubscriptions: f.scrubbed[req.Op]}, nil
	case oginit.OpDrainState:
		if req.Drain == nil {
			return &oginit.Response{Error: "drain command is required"}, nil
		}
		resp := f.drain.Handle(*req.Drain, f.running)
		return &resp, nil
	case oginit.OpCapabilityBaseline:
		if !f.running {
			return &oginit.Response{OK: true}, nil
		}
		return &oginit.Response{OK: true, CapabilityBaseline: append(json.RawMessage(nil), f.baseline...)}, nil
	case oginit.OpIssuePairing:
		return &oginit.Response{OK: true, Pairing: &oginit.Pairing{ID: "p1", Credential: "cred-1", Scopes: oginit.MemberScopes}}, nil
	case oginit.OpRevokeSessions:
		return &oginit.Response{OK: true, Revoked: 2}, nil
	case oginit.OpLogs:
		return &oginit.Response{OK: true, Logs: &oginit.LogTail{Lines: []string{"line " + strconv.Itoa(req.Tail)}, Truncated: true}}, nil
	case oginit.OpSelfCheck:
		return &oginit.Response{OK: true, Checks: []oginit.Check{{Name: "t3", Status: "pass", Detail: "1.0.0"}}}, nil
	case oginit.OpStatus:
		var code *int
		if f.lastExitCode != nil {
			v := *f.lastExitCode
			code = &v
		}
		return &oginit.Response{OK: true, Status: &oginit.Status{
			RuntimeRunning: f.running,
			Restarts:       f.restarts,
			RunRestarts:    f.runRestarts,
			LastExitCode:   code,
			RunOpID:        f.drain.RunOpID(),
		}}, nil
	case oginit.OpSyncModels:
		if len(req.CapabilityBaseline) > 0 {
			f.baseline = append(json.RawMessage(nil), req.CapabilityBaseline...)
		}
		return &oginit.Response{OK: true}, nil
	case oginit.OpSyncPersonalLogin:
		return &oginit.Response{OK: true, ScrubbedSubscriptions: f.scrubbed[req.Op]}, nil
	case oginit.OpStartIDE:
		f.ideStarts++
		return &oginit.Response{OK: true, IDE: &oginit.IDEStatus{Running: true, Port: oginit.IDEPort, Started: f.ideStarts == 1}}, nil
	case oginit.OpIssueReaderSession:
		f.tokens++
		return &oginit.Response{OK: true, Token: fmt.Sprintf("reader-%d", f.tokens)}, nil
	}
	return &oginit.Response{Error: "unknown"}, nil
}

func TestPutConfigDoesNotCacheStaleConfiguration(t *testing.T) {
	init := &fakeInit{staleStart: true}
	provider := &capsync.CodexProvider{Model: "current", BaseURL: "https://current.example.com", EnvKey: "CURRENT_KEY"}
	agent := &Agent{
		cfg:    Config{Init: init, Logger: quiet},
		runEnv: map[string]string{"MODEL": "current"}, provider: provider,
	}
	body, err := json.Marshal(ConfigRequest{
		Env:          map[string]string{"MODEL": "stale"},
		Capabilities: &Capabilities{Revision: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	agent.putConfig(recorder, req)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if agent.runEnv["MODEL"] != "current" || agent.provider != provider {
		t.Fatalf("stale config changed cached runtime state: env=%v provider=%+v", agent.runEnv, agent.provider)
	}
}

func TestCapabilityFailureDoesNotBlockReadyAndHotSyncRecovers(t *testing.T) {
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer t3.Close()
	runtime := &directRuntime{}
	capAgent := &directCapabilityAgent{fail: true}
	init := directInit{server: &oginit.Server{Runtime: runtime, Agent: capAgent, Logger: quiet}}
	agent := &Agent{cfg: Config{Init: init, Logger: quiet, RuntimeAddr: strings.TrimPrefix(t3.URL, "http://"), Version: "test"}}

	body, err := json.Marshal(ConfigRequest{Env: map[string]string{}, Capabilities: &Capabilities{Revision: 7}})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	agent.putConfig(recorder, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK || !runtime.running {
		t.Fatalf("capability failure blocked startup: status=%d body=%s running=%v", recorder.Code, recorder.Body.String(), runtime.running)
	}
	recorder = httptest.NewRecorder()
	agent.status(recorder, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	var status StatusResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &status); err != nil || !status.Ready {
		t.Fatalf("started runtime must become ready: status=%+v err=%v", status, err)
	}

	capsBody, err := json.Marshal(Capabilities{Revision: 7})
	if err != nil {
		t.Fatal(err)
	}
	recorder = httptest.NewRecorder()
	agent.putCapabilities(recorder, httptest.NewRequest(http.MethodPut, "/v1/capabilities", bytes.NewReader(capsBody)))
	if recorder.Code != http.StatusUnprocessableEntity || capAgent.syncs != 2 {
		t.Fatalf("hot sync failure must request a retry: status=%d syncs=%d", recorder.Code, capAgent.syncs)
	}
	capAgent.fail = false
	recorder = httptest.NewRecorder()
	agent.putCapabilities(recorder, httptest.NewRequest(http.MethodPut, "/v1/capabilities", bytes.NewReader(capsBody)))
	if recorder.Code != http.StatusOK || capAgent.syncs != 3 {
		t.Fatalf("same revision did not recover: status=%d body=%s syncs=%d", recorder.Code, recorder.Body.String(), capAgent.syncs)
	}
	if capAgent.reloads != 2 {
		t.Fatalf("hot syncs must signal a provider session reload: reloads=%d", capAgent.reloads)
	}
	capAgent.reloadErr = errors.New("permission denied")
	changedBody, err := json.Marshal(Capabilities{Revision: 8, MCP: []MCPPayload{{ID: "mcp_1", Name: "docs", Kind: "stdio", Command: "docs-mcp"}}})
	if err != nil {
		t.Fatal(err)
	}
	recorder = httptest.NewRecorder()
	agent.putCapabilities(recorder, httptest.NewRequest(http.MethodPut, "/v1/capabilities", bytes.NewReader(changedBody)))
	var res SyncResult
	if err := json.Unmarshal(recorder.Body.Bytes(), &res); recorder.Code != http.StatusOK || err != nil ||
		len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "reload was not signalled") {
		t.Fatalf("a failed reload signal must be a sync warning: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

type harness struct {
	ca       *pki.CA
	init     *fakeInit
	fwd, ctl string
}

func start(t *testing.T) *harness {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	go func() {
		for {
			c, err := rt.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				buf := make([]byte, 256)
				n, err := c.Read(buf)
				if n > 0 {
					if bytes.HasPrefix(buf[:n], []byte("GET ")) {
						_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
						return
					}
					if _, werr := c.Write(buf[:n]); werr != nil {
						return
					}
				}
				if err != nil {
					return
				}
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	h := &harness{ca: ca, init: &fakeInit{}}
	a, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: rt.Addr().String(),
		CA: ca.Certificate(), Init: h.init, Version: "test", Logger: quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(); err != nil {
		t.Fatal(err)
	}
	h.fwd, h.ctl = a.Addrs()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = a.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return h
}

func (h *harness) platformCert(t *testing.T) tls.Certificate {
	c, err := h.ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (h *harness) nodeCert(t *testing.T) tls.Certificate {
	key, csr, _ := pki.NewKeyAndCSR("node")
	leaf, err := h.ca.SignNode(csr, ids.New(ids.Node), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}
}

func clientTLS(certs ...tls.Certificate) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, Certificates: certs} //nolint:gosec // 见上
}

func (h *harness) http(cert *tls.Certificate) *http.Client {
	cfg := clientTLS()
	if cert != nil {
		cfg = clientTLS(*cert)
	}
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
}

func TestForwardRequiresPlatformCertificate(t *testing.T) {
	h := start(t)
	pc := h.platformCert(t)
	conn, err := tls.Dial("tcp", h.fwd, clientTLS(pc))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte("hello t3"))
	buf := make([]byte, 8)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "hello t3" {
		t.Fatalf("forward: %q %v", buf, err)
	}
	_ = conn.Close()

	other, _, _, _ := pki.GenerateCA("other", clock.Real{})
	foreign, _ := other.IssuePlatformClient("x", time.Hour)
	for name, cfg := range map[string]*tls.Config{"no cert": clientTLS(), "foreign CA": clientTLS(foreign)} {
		c, err := tls.Dial("tcp", h.fwd, cfg)
		if err == nil {
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = c.Write([]byte("x"))
			_, err = c.Read(make([]byte, 1))
			_ = c.Close()
		}
		if err == nil {
			t.Errorf("%s: connection must be rejected", name)
		}
	}
}

func TestControlAPI(t *testing.T) {
	h := start(t)
	pc, nc := h.platformCert(t), h.nodeCert(t)
	platform, node := h.http(&pc), h.http(&nc)
	base := "https://" + h.ctl

	var st StatusResponse
	getJSON(t, node, base+"/v1/status", &st)
	if st.Ready || st.RuntimeRunning {
		t.Fatalf("before config: %+v", st)
	}

	body, _ := json.Marshal(ConfigRequest{Env: map[string]string{"OPENAI_API_KEY": "sk-test"}, Files: []oginit.File{{Path: ".codex/config.toml", Content: "x"}}})
	if code := do(t, node, http.MethodPut, base+"/v1/config", body); code != http.StatusForbidden {
		t.Fatalf("node put config: %d", code)
	}
	if code := do(t, node, http.MethodPost, base+"/v1/pairing", nil); code != http.StatusForbidden {
		t.Fatalf("node pairing: %d", code)
	}

	if code := do(t, platform, http.MethodPut, base+"/v1/config", body); code != http.StatusOK {
		t.Fatalf("platform put config: %d", code)
	}
	h.init.mu.Lock()
	last := h.init.reqs[len(h.init.reqs)-1]
	h.init.mu.Unlock()
	if last.Op != oginit.OpStartRuntime || last.Env["OPENAI_API_KEY"] != "sk-test" {
		t.Fatalf("config must be passed to og-init: %+v", last)
	}
	files := make(map[string]oginit.File, len(last.Files))
	for _, f := range last.Files {
		files[f.Path] = f
	}
	if files[".codex/config.toml"].Content != "x" || files[T3SettingsPath].Path == "" || !files[T3SettingsPath].MergeJSON {
		t.Fatalf("config files must preserve explicit files and merge settings: %+v", last.Files)
	}
	getJSON(t, node, base+"/v1/status", &st)
	if !st.Ready || !st.RuntimeRunning || st.Version != "test" {
		t.Fatalf("after config: %+v", st)
	}

	var p map[string]any
	resp, err := platform.Post(base+"/v1/pairing", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&p)
	_ = resp.Body.Close()
	if p["credential"] != "cred-1" || len(p["scopes"].([]any)) != 12 {
		t.Fatalf("pairing: %v", p)
	}
	var rv map[string]int
	resp, _ = platform.Post(base+"/v1/sessions:revoke", "application/json", nil)
	_ = json.NewDecoder(resp.Body).Decode(&rv)
	_ = resp.Body.Close()
	if rv["revoked"] != 2 {
		t.Fatalf("revoke: %v", rv)
	}
	if resp, err := h.http(nil).Get(base + "/v1/status"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("control API without a client certificate must be rejected")
	}
}

func do(t *testing.T, c *http.Client, method, url string, body []byte) int {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func getJSON(t *testing.T, c *http.Client, url string, v any) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}

func TestReadinessRequiresAResponse(t *testing.T) {
	oldTimeout := readinessProbeTimeout
	readinessProbeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { readinessProbeTimeout = oldTimeout })

	ca, _, _, _ := pki.GenerateCA("test", clock.Real{})
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }()
		}
	}()
	a, err := New(Config{RuntimeAddr: silent.Addr().String(), CA: ca.Certificate(), Init: &fakeInit{}, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if a.runtimeAnswers() {
		t.Fatal("a runtime that accepts but never answers must not be ready")
	}
	if time.Since(start) > 4*time.Second {
		t.Fatal("readiness probe must be bounded")
	}
}

func TestReadinessWaitsForT3ToServe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		ready  bool
	}{
		{"serving", http.StatusOK, true},
		{"redirect", http.StatusFound, true},
		{"trimmed static client (non-static route 404)", http.StatusNotFound, true},
		{"internal server error", http.StatusInternalServerError, false},
		{"bad gateway", http.StatusBadGateway, false},
		{"listening before handlers attach", http.StatusServiceUnavailable, false},
		{"gateway timeout", http.StatusGatewayTimeout, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer t3.Close()
			a := &Agent{cfg: Config{RuntimeAddr: strings.TrimPrefix(t3.URL, "http://"), Logger: quiet}}
			if got := a.runtimeAnswers(); got != tc.ready {
				t.Fatalf("ready = %v, want %v", got, tc.ready)
			}
		})
	}
}

func TestReadinessRejectsMalformedAndEmptyResponses(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response string
	}{
		{name: "empty response", response: ""},
		{name: "single token", response: "MALFORMED\r\n"},
		{name: "non-HTTP prefix", response: "GET /.well-known/t3/desktop-readiness HTTP/1.1\r\n"},
		{name: "invalid HTTP version", response: "HTTP/invalid 200 OK\r\n"},
		{name: "informational 100", response: "HTTP/1.1 100 Continue\r\n\r\n"},
		{name: "non-numeric status", response: "HTTP/1.1 abc OK\r\n"},
		{name: "signed 3-char status", response: "HTTP/1.1 +20 OK\r\n"},
		{name: "four-digit status", response: "HTTP/1.1 0200 OK\r\n"},
		{name: "incomplete line without newline", response: "HTTP/1.1 200 OK"},
		{name: "raw 500", response: "HTTP/1.1 500 Internal Server Error\r\n\r\n"},
		{name: "raw 502", response: "HTTP/1.1 502 Bad Gateway\r\n\r\n"},
		{name: "raw 503", response: "HTTP/1.1 503 Service Unavailable\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lis.Close() }()
			go func() {
				c, err := lis.Accept()
				if err != nil {
					return
				}
				defer func() { _ = c.Close() }()
				// Read request headers briefly before replying.
				buf := make([]byte, 256)
				_, _ = c.Read(buf)
				if tc.response != "" {
					_, _ = io.WriteString(c, tc.response)
				}
			}()
			a := &Agent{cfg: Config{RuntimeAddr: lis.Addr().String(), Logger: quiet}}
			if a.runtimeAnswers() {
				t.Fatalf("runtimeAnswers() = true for %q, want false", tc.response)
			}
		})
	}
}

func TestStatusPropagatesRunRestartsAndLastExitCode(t *testing.T) {
	exitCode := 76
	init := &fakeInit{
		running:      false,
		restarts:     4,
		runRestarts:  2,
		lastExitCode: &exitCode,
	}
	a := &Agent{cfg: Config{Init: init, Version: "test", Logger: quiet}}
	rec := httptest.NewRecorder()
	a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var got StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Restarts != 4 || got.RunRestarts != 2 || got.LastExitCode == nil || *got.LastExitCode != 76 {
		t.Fatalf("unexpected status response: %+v", got)
	}
}

type timedInit struct {
	fakeInit
	timings *oginit.ConfigureTimings
}

func (t *timedInit) Do(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
	if req.Op == oginit.OpInstallCLI {
		time.Sleep(5 * time.Millisecond)
		return &oginit.Response{OK: true}, nil
	}
	resp, err := t.fakeInit.Do(ctx, req)
	if req.Op == oginit.OpStartRuntime && resp != nil && t.timings != nil {
		cp := *t.timings
		resp.Timings = &cp
	}
	return resp, err
}

func TestPutConfigReturnsMergedConfigureTimings(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	init := &timedInit{
		timings: &oginit.ConfigureTimings{
			ScrubMS:        ms(3),
			FilesSecretsMS: ms(7),
			CapSyncMS:      ms(11),
			StartRuntimeMS: ms(13),
			TotalMS:        ms(34),
		},
	}
	a := &Agent{cfg: Config{Init: init, Version: "test", Logger: quiet}}
	body, err := json.Marshal(ConfigRequest{Env: map[string]string{"FOO": "bar"}})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Timings == nil {
		t.Fatalf("expected Timings in SyncResult, got %+v", res)
	}
	if res.Timings.ScrubMS == nil || *res.Timings.ScrubMS != 3 ||
		res.Timings.FilesSecretsMS == nil || *res.Timings.FilesSecretsMS != 7 ||
		res.Timings.CapSyncMS == nil || *res.Timings.CapSyncMS != 11 ||
		res.Timings.StartRuntimeMS == nil || *res.Timings.StartRuntimeMS != 13 {
		t.Fatalf("oginit timings not merged: %+v", res.Timings)
	}
	if res.Timings.CLIOverrideMS == nil || *res.Timings.CLIOverrideMS < 1 || res.Timings.TotalMS == nil || *res.Timings.TotalMS < *res.Timings.CLIOverrideMS {
		t.Fatalf("runtimeagent timings not measured: %+v", res.Timings)
	}
}

func TestPutConfigSameRunAdoptWhenAppliedNilAndFallbackPreservesReceipts(t *testing.T) {
	t.Run("cold-start retry adopts warm og-init state even when a.applied is nil", func(t *testing.T) {
		t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer t3.Close()
		rt := &directRuntime{}
		capAgent := &directCapabilityAgent{removed: []string{"codex mcp personal"}}
		initSrv := &oginit.Server{Runtime: rt, Agent: capAgent, Logger: quiet}
		init := directInit{server: initSrv}

		// Simulate Attempt 1: og-init finished OpStartRuntime (removing capability & setting RunOpID),
		// but runtime-agent never populated a.applied (e.g. request timed out or runtime-agent restarted).
		firstAgent := &Agent{cfg: Config{Init: init, RuntimeAddr: strings.TrimPrefix(t3.URL, "http://"), Logger: quiet}}
		body, _ := json.Marshal(ConfigRequest{
			RunOpID:      "op_same_1",
			Env:          map[string]string{"FOO": "bar"},
			Capabilities: &Capabilities{Revision: 1, ManagedOnly: true},
		})
		rec1 := httptest.NewRecorder()
		firstAgent.putConfig(rec1, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
		if rec1.Code != http.StatusOK || rt.starts != 1 {
			t.Fatalf("attempt 1: code=%d starts=%d body=%s", rec1.Code, rt.starts, rec1.Body.String())
		}

		// Simulate Attempt 2 on a fresh Agent (a.applied == nil) with AllowWarm=true and matching RunOpID.
		capAgent.removed = nil
		freshAgent := &Agent{cfg: Config{Init: init, RuntimeAddr: strings.TrimPrefix(t3.URL, "http://"), Logger: quiet}}
		body2, _ := json.Marshal(ConfigRequest{
			RunOpID:      "op_same_1",
			AllowWarm:    true,
			Env:          map[string]string{"FOO": "bar"},
			Capabilities: &Capabilities{Revision: 1, ManagedOnly: true},
		})
		rec2 := httptest.NewRecorder()
		freshAgent.putConfig(rec2, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body2)))
		if rec2.Code != http.StatusOK || rt.starts != 1 {
			t.Fatalf("attempt 2 must warm-adopt without restarting T3: code=%d starts=%d body=%s", rec2.Code, rt.starts, rec2.Body.String())
		}
		var res2 SyncResult
		if err := json.Unmarshal(rec2.Body.Bytes(), &res2); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res2.Removed, []string{"codex mcp personal"}) {
			t.Fatalf("attempt 2 lost removed audit receipts: %+v", res2.Removed)
		}
	})

	t.Run("warm readiness failure cold-fallback preserves receipts", func(t *testing.T) {
		// Unreachable RuntimeAddr forces verifyAndUndrainWarmRuntime to fail and fall back to cold restart.
		rt := &directRuntime{}
		capAgent := &directCapabilityAgent{removed: []string{"claude-code skill personal"}}
		initSrv := &oginit.Server{Runtime: rt, Agent: capAgent, Logger: quiet}
		init := directInit{server: initSrv}
		a := &Agent{cfg: Config{Init: init, RuntimeAddr: "127.0.0.1:1", Logger: quiet}}

		body1, _ := json.Marshal(ConfigRequest{
			RunOpID:      "op_fallback_1",
			Env:          map[string]string{"FOO": "bar"},
			Capabilities: &Capabilities{Revision: 1, ManagedOnly: true},
		})
		rec1 := httptest.NewRecorder()
		a.putConfig(rec1, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body1)))
		if rec1.Code != http.StatusOK || rt.starts != 1 {
			t.Fatalf("attempt 1: code=%d starts=%d", rec1.Code, rt.starts)
		}

		capAgent.removed = nil
		body2, _ := json.Marshal(ConfigRequest{
			RunOpID:      "op_fallback_1",
			AllowWarm:    true,
			Env:          map[string]string{"FOO": "bar"},
			Capabilities: &Capabilities{Revision: 1, ManagedOnly: true},
		})
		rec2 := httptest.NewRecorder()
		a.putConfig(rec2, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body2)))
		if rec2.Code != http.StatusOK || rt.starts != 2 {
			t.Fatalf("warm fallback must cold-restart T3: code=%d starts=%d body=%s", rec2.Code, rt.starts, rec2.Body.String())
		}
		var res2 SyncResult
		if err := json.Unmarshal(rec2.Body.Bytes(), &res2); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res2.Removed, []string{"claude-code skill personal"}) {
			t.Fatalf("cold fallback lost removed audit receipts: %+v", res2.Removed)
		}
	})
}

func TestManagedOnlyCapabilityResultsReachControlPlane(t *testing.T) {
	removed := []string{"claude-code skill personal", "codex mcp notes", "claude-code plugin demo@example"}
	for _, operation := range []string{"start", "sync", "partial failure"} {
		t.Run(operation, func(t *testing.T) {
			capAgent := &directCapabilityAgent{removed: removed, fail: operation == "partial failure"}
			init := directInit{server: &oginit.Server{Runtime: &directRuntime{}, Agent: capAgent, Logger: quiet}}
			agent := &Agent{cfg: Config{Init: init, Logger: quiet}, runEnv: map[string]string{}}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/config" {
					agent.putConfig(w, r)
					return
				}
				agent.putCapabilities(w, r)
			}))
			defer srv.Close()
			client := &Client{Dial: func(ctx context.Context) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "tcp", srv.Listener.Addr().String())
			}}
			caps := Capabilities{Revision: 3, ManagedOnly: true}
			var result SyncResult
			var err error
			if operation == "start" {
				result, err = client.PutConfigWithResult(context.Background(), ConfigRequest{Capabilities: &caps})
			} else {
				result, err = client.PutCapabilities(context.Background(), caps)
			}
			if (err != nil) != (operation == "partial failure") {
				t.Fatalf("unexpected sync error: %v", err)
			}
			if !capAgent.plan.ManagedOnly || !slices.Equal(result.Removed, removed) {
				t.Fatalf("managed policy or removals lost: plan=%+v result=%+v", capAgent.plan, result)
			}
		})
	}
}

func (*directCapabilityAgent) SelfCheck(context.Context) ([]oginit.Check, error) {
	return []oginit.Check{{Name: "t3", Status: "pass", Detail: "1.0.0"}}, nil
}

func TestAgentPipeCancellationClosesIdleConnections(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	a := &Agent{cfg: Config{RuntimeAddr: listener.Addr().String(), Logger: quiet}}
	conn, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		a.pipe(ctx, conn)
		close(done)
	}()
	upstream, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upstream.Close() }()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not interrupt idle runtime forwarding")
	}
}

type warmCapAgent struct {
	directCapabilityAgent
}

func (*warmCapAgent) IssueSession(context.Context, []string, string, string) (string, error) {
	return "drain-tok", nil
}

type countingDirectRuntime struct {
	directRuntime
	starts int
}

func (r *countingDirectRuntime) Start(env map[string]string, pre []oginit.File) error {
	r.starts++
	return r.directRuntime.Start(env, pre)
}

func TestPutConfigWarmResumeUndrainsAndFallsBackOnFailure(t *testing.T) {
	var failUndrain bool
	var undrainCalls int
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/api/opengent/drain" {
			undrainCalls++
			if failUndrain {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer t3.Close()

	ca, _, _, err := pki.GenerateCA("test-ca", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	rt := &countingDirectRuntime{}
	ogSrv := &oginit.Server{Runtime: rt, Agent: &warmCapAgent{}, Logger: quiet}
	agent, err := New(Config{
		RuntimeAddr: strings.TrimPrefix(t3.URL, "http://"),
		CA:          ca.Certificate(),
		Init:        directInit{server: ogSrv},
		Logger:      quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(agent.putConfig))
	defer srv.Close()

	put := func(runOpID string, allowWarm bool) {
		t.Helper()
		body, _ := json.Marshal(ConfigRequest{
			RunOpID:   runOpID,
			AllowWarm: allowWarm,
			Env:       map[string]string{"FOO": "bar"},
			Capabilities: &Capabilities{
				Revision: 1,
			},
		})
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/config", bytes.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT /v1/config status = %d", resp.StatusCode)
		}
	}

	// 1. Cold start.
	put("op_1", false)
	if rt.starts != 1 || undrainCalls != 0 {
		t.Fatalf("after cold start: starts=%d undrainCalls=%d", rt.starts, undrainCalls)
	}

	// 2. Warm wake keeps T3 alive and calls DELETE /api/opengent/drain.
	put("op_2", true)
	if rt.starts != 1 || undrainCalls != 1 {
		t.Fatalf("after warm wake: starts=%d (want 1) undrainCalls=%d (want 1)", rt.starts, undrainCalls)
	}

	// 3. If undrain fails, runtime-agent automatically falls back to cold restart.
	failUndrain = true
	put("op_3", true)
	if rt.starts != 2 || undrainCalls != 2 {
		t.Fatalf("after failed warm undrain fallback: starts=%d (want 2) undrainCalls=%d (want 2)", rt.starts, undrainCalls)
	}
}

type stubAccessInit struct {
	mu               sync.Mutex
	adminTokens      int
	failAdminWithErr bool
	fallbackPairs    int
	fallbackRevs     int
}

func (s *stubAccessInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch req.Op {
	case oginit.OpIssueAdminSession:
		if s.failAdminWithErr {
			return &oginit.Response{OK: false, Error: "t3 auth: exit status 2"}, errors.New("og-init: t3 auth: exit status 2")
		}
		s.adminTokens++
		return &oginit.Response{OK: true, Token: fmt.Sprintf("adm-%d", s.adminTokens)}, nil
	case oginit.OpIssuePairing:
		s.fallbackPairs++
		return &oginit.Response{OK: true, Pairing: &oginit.Pairing{ID: "fb-1", Credential: "fb-cred", Scopes: oginit.MemberScopes, ExpiresAt: "2026-12-12T00:00:00Z"}}, nil
	case oginit.OpRevokeSessions:
		s.fallbackRevs++
		return &oginit.Response{OK: true, Revoked: 4}, nil
	default:
		return &oginit.Response{Error: "unexpected op"}, nil
	}
}

func TestAccessManagerLoopbackPairingRevokeAndFallback(t *testing.T) {
	init := &stubAccessInit{}
	var (
		mu           sync.Mutex
		validToken   = "adm-1"
		return404    = false
		revokeGate   = make(chan struct{})
		gateEnabled  = false
		loopbackRevs = 0
	)
	rt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		fourOhFour := return404
		wantTok := validToken
		gated := gateEnabled
		mu.Unlock()
		if fourOhFour {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+wantTok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case runtimePairingPath:
			writeJSON(w, http.StatusOK, map[string]any{
				"id":         "lp-1",
				"credential": "lp-cred",
				"scopes":     oginit.MemberScopes,
				"expiresAt":  "2026-12-12T00:00:00Z",
			})
		case runtimeRevokeSessionsPath:
			if gated {
				<-revokeGate
			}
			mu.Lock()
			loopbackRevs++
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]int{"revoked": 3})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer rt.Close()

	mgr := newAccessManager(init, strings.TrimPrefix(rt.URL, "http://"))

	// 1. Fast loopback pairing issues 1 cached admin token and skips CLI fallback.
	p, err := mgr.issuePairing(context.Background(), nil, "")
	if err != nil || p.ID != "lp-1" || p.Credential != "lp-cred" {
		t.Fatalf("loopback pairing = (%+v, %v)", p, err)
	}
	if init.adminTokens != 1 || init.fallbackPairs != 0 {
		t.Fatalf("tokens=%d fallbackPairs=%d", init.adminTokens, init.fallbackPairs)
	}

	// 2. Expired/rejected admin token renews once automatically on 401.
	mu.Lock()
	validToken = "adm-2"
	mu.Unlock()
	p2, err := mgr.issuePairing(context.Background(), nil, "")
	if err != nil || p2.ID != "lp-1" || init.adminTokens != 2 {
		t.Fatalf("renewed pairing = (%+v, %v), tokens=%d", p2, err, init.adminTokens)
	}

	// 3. Mid-flight full revocations coalesce into 1 follow-up pass so sessions created after
	// an active pass started are still revoked before mid-flight callers return.
	mu.Lock()
	gateEnabled = true
	mu.Unlock()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		if n, rerr := mgr.revokeSessions(context.Background(), ""); rerr != nil || n != 3 {
			t.Errorf("first revoke = (%d, %v), want (3, nil)", n, rerr)
		}
	}()
	time.Sleep(20 * time.Millisecond)

	var wg sync.WaitGroup
	results := make([]int, 5)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			n, rerr := mgr.revokeSessions(context.Background(), "")
			if rerr != nil {
				t.Errorf("revoke %d: %v", idx, rerr)
			}
			results[idx] = n
		}(i)
	}
	time.Sleep(30 * time.Millisecond)
	close(revokeGate)
	<-firstDone
	wg.Wait()
	for i, n := range results {
		if n != 3 {
			t.Fatalf("result[%d] = %d, want 3", i, n)
		}
	}
	if loopbackRevs != 2 || init.fallbackRevs != 0 {
		t.Fatalf("loopbackRevs=%d (want 2: 1 active + 1 coalesced follow-up), fallbackRevs=%d (want 0)", loopbackRevs, init.fallbackRevs)
	}

	// 4. Older Runtime image returning 404 seamlessly falls back to og-init CLI.
	mu.Lock()
	return404 = true
	gateEnabled = false
	mu.Unlock()
	p3, err := mgr.issuePairing(context.Background(), nil, "")
	if err != nil || p3.ID != "fb-1" || init.fallbackPairs != 1 {
		t.Fatalf("404 fallback pairing = (%+v, %v), fallbackPairs=%d", p3, err, init.fallbackPairs)
	}
	rev3, err := mgr.revokeSessions(context.Background(), "")
	if err != nil || rev3 != 4 || init.fallbackRevs != 1 {
		t.Fatalf("404 fallback revoke = (%d, %v), fallbackRevs=%d", rev3, err, init.fallbackRevs)
	}

	// 5. SocketInit.Do returns (&Response{OK:false}, err) when og-init/T3 lacks issue_admin_session;
	// accessManager must still fall back to CLI pairing/revoke rather than aborting.
	legacyInit := &stubAccessInit{failAdminWithErr: true}
	legacyMgr := newAccessManager(legacyInit, strings.TrimPrefix(rt.URL, "http://"))
	p4, err := legacyMgr.issuePairing(context.Background(), nil, "")
	if err != nil || p4.ID != "fb-1" || legacyInit.fallbackPairs != 1 {
		t.Fatalf("legacy issue_admin_session error fallback pairing = (%+v, %v), fallbackPairs=%d", p4, err, legacyInit.fallbackPairs)
	}
	rev4, err := legacyMgr.revokeSessions(context.Background(), "")
	if err != nil || rev4 != 4 || legacyInit.fallbackRevs != 1 {
		t.Fatalf("legacy issue_admin_session error fallback revoke = (%d, %v), fallbackRevs=%d", rev4, err, legacyInit.fallbackRevs)
	}
}
