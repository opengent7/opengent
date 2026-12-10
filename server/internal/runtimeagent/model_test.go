package runtimeagent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

func TestModelEndpointSubstitutesCredentials(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instanceID := ids.New(ids.Instance)
	type seen struct{ path, auth, apiKey, client, body string }
	got := make(chan seen, 4)
	cred := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := pki.InstanceIDFromCertificate(r.TLS.PeerCertificates[0])
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"), id, string(b)}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: ok\n\n")
	}))
	serverCert, _ := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	cred.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool()}
	cred.StartTLS()
	defer cred.Close()

	init := &fakeInit{}
	a, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1", CA: ca.Certificate(), Init: init,
		Version: "test", Logger: quiet, ModelAddr: "127.0.0.1:0",
		CredentialEndpoint: strings.TrimPrefix(cred.URL, "https://"), CredentialServerName: "credentials.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = a.Serve(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	providers := []adapter.ModelProvider{
		{ID: "mdp_anthropic", Substitute: true, Type: "anthropic", Models: []adapter.Model{{Slug: "claude-x"}}},
		{ID: "mdp_openai", Substitute: true, Type: "openai", Models: []adapter.Model{{Slug: "gpt-x"}}},
	}
	if a.credentialProxyState() != CredentialProxyPending {
		t.Fatalf("state before identity: %q", a.credentialProxyState())
	}
	if _, _, err := a.substituteProviders(providers); err == nil {
		t.Fatal("substitution must wait for the instance certificate")
	}

	key, csr, _ := pki.NewKeyAndCSR(instanceID)
	leaf, err := ca.SignInstance(csr, instanceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id := &Identity{dir: t.TempDir(), CA: ca.Certificate(), crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}}
	a.SetIdentity(id)
	if a.credentialProxyState() != CredentialProxyReady {
		t.Fatalf("state after identity: %q", a.credentialProxyState())
	}

	pc, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	platform := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, Certificates: []tls.Certificate{pc}}}} //nolint:gosec // 测试：自签名服务端
	defer platform.CloseIdleConnections()
	defer http.DefaultClient.CloseIdleConnections()
	_, ctl := a.Addrs()
	body, _ := json.Marshal(ConfigRequest{ModelProviders: providers})
	if code := do(t, platform, http.MethodPut, "https://"+ctl+"/v1/config", body); code != http.StatusNoContent {
		t.Fatalf("put config: %d", code)
	}
	init.mu.Lock()
	env := init.reqs[len(init.reqs)-1].Env
	init.mu.Unlock()
	if err := oginit.ValidateEnv(env); err != nil {
		t.Fatalf("og-init would reject the environment: %v", err)
	}
	ph, _ := id.Placeholder()
	local := a.modelBaseURL()
	if !strings.HasPrefix(ph, PlaceholderPrefix) || env["ANTHROPIC_BASE_URL"] != local+"/p/mdp_anthropic" ||
		env["ANTHROPIC_AUTH_TOKEN"] != ph || env["OPENAI_API_KEY"] != ph || !strings.Contains(env["NO_PROXY"], "127.0.0.1") {
		t.Fatalf("agent environment: %v", env)
	}
	if again, _ := id.Placeholder(); again != ph {
		t.Fatal("the placeholder must stay the same for the container's lifetime")
	}

	req, _ := http.NewRequest(http.MethodPost, local+"/p/mdp_anthropic/v1/messages", strings.NewReader(`{"stream":true}`))
	req.Header.Set("Authorization", "Bearer "+ph)
	req.Header.Set("Proxy-Authorization", "x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(out) != "data: ok\n\n" {
		t.Fatalf("local endpoint: %d %q", resp.StatusCode, out)
	}
	if s := <-got; s.path != "/p/mdp_anthropic/v1/messages" || s.auth != "" || s.apiKey != "" || s.client != instanceID || s.body != `{"stream":true}` {
		t.Fatalf("credential endpoint saw %+v", s)
	}
	req, _ = http.NewRequest(http.MethodPost, local+"/m/anthropic/v1/messages", strings.NewReader(`{"stream":true}`))
	req.Header.Set("X-Api-Key", ph)
	if resp, err = http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if s := <-got; resp.StatusCode != http.StatusOK || s.path != "/m/anthropic/v1/messages" || s.apiKey != "" || s.client != instanceID {
		t.Fatalf("model gateway path: %d, credential endpoint saw %+v", resp.StatusCode, s)
	}
	req, _ = http.NewRequest(http.MethodGet, local+"/x/anything", nil)
	req.Header.Set("X-Api-Key", ph)
	if resp, err = http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown loopback path: %d", resp.StatusCode)
	}
	for header, want := range map[string]int{"X-Api-Key " + ph: http.StatusOK, "Authorization Bearer og-ph-wrong": http.StatusUnauthorized, "": http.StatusUnauthorized} {
		req, _ := http.NewRequest(http.MethodGet, local+"/p/mdp_openai/models", nil)
		if name, value, ok := strings.Cut(header, " "); ok {
			req.Header.Set(name, value)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%q: %d, want %d", header, resp.StatusCode, want)
		}
		if want == http.StatusOK {
			<-got
		}
	}
	direct, used, err := a.substituteProviders([]adapter.ModelProvider{{ID: "mdp_x", Type: "openai", APIKey: "sk-direct"}})
	if err != nil || used || direct[0].APIKey != "sk-direct" || direct[0].BaseURL != "" {
		t.Fatalf("direct provider changed: %+v %v", direct, err)
	}
	gw, used, err := a.substituteProviders([]adapter.ModelProvider{
		{Gateway: adapter.GatewayAnthropic, Type: "anthropic"},
		{Gateway: adapter.GatewayResponses, Type: "openai"},
		{Gateway: adapter.GatewayChat, Type: "openai"},
	})
	if err != nil || !used || gw[0].BaseURL != local+"/m/anthropic" || gw[1].BaseURL != local+"/m/responses/v1" ||
		gw[2].BaseURL != local+"/m/chat/v1" || gw[0].APIKey != ph || gw[2].APIKey != ph {
		t.Fatalf("gateway entries: %+v %v", gw, err)
	}
	for _, bad := range []adapter.ModelProvider{
		{Gateway: "gemini", Type: "openai"},
		{Gateway: adapter.GatewayChat, Type: "anthropic"},
		{Gateway: adapter.GatewayAnthropic, Type: "anthropic", Substitute: true, ID: "mdp_x"},
	} {
		if _, _, err := a.substituteProviders([]adapter.ModelProvider{bad}); err == nil {
			t.Fatalf("invalid gateway entry accepted: %+v", bad)
		}
	}
	var st StatusResponse
	if getJSON(t, platform, "https://"+ctl+"/v1/status", &st); !st.ModelGateway {
		t.Fatalf("status must advertise model gateway entries: %+v", st)
	}
}

func TestAgentProxyEnvKeepsAdminProxies(t *testing.T) {
	env := map[string]string{"HTTP_PROXY": "http://corp:8080"}
	agentProxyEnv(env, "http://127.0.0.1:3128")
	noProxyLoopback(env)
	if env["HTTPS_PROXY"] != "http://127.0.0.1:3128" || env["HTTP_PROXY"] != "http://corp:8080" ||
		env["NODE_USE_ENV_PROXY"] != "1" || env["NO_PROXY"] != "127.0.0.1,localhost" {
		t.Fatalf("agent environment: %v", env)
	}
	if err := oginit.ValidateEnv(env); err != nil {
		t.Fatalf("og-init would reject the environment: %v", err)
	}
}

func TestModelProxyPreservesMCPQuerySemicolonsAndEscapedPaths(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instanceID := ids.New(ids.Instance)
	type seen struct {
		escapedPath string
		rawQuery    string
		auth        string
	}
	got := make(chan seen, 4)
	cred := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{escapedPath: r.URL.EscapedPath(), rawQuery: r.URL.RawQuery, auth: r.Header.Get("Authorization")}
		w.WriteHeader(http.StatusAccepted)
	}))
	serverCert, _ := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	cred.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool()}
	cred.StartTLS()
	defer cred.Close()

	a, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1", CA: ca.Certificate(), Init: &fakeInit{},
		Version: "test", Logger: quiet, ModelAddr: "127.0.0.1:0",
		CredentialEndpoint: strings.TrimPrefix(cred.URL, "https://"), CredentialServerName: "credentials.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = a.Serve(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	key, csr, _ := pki.NewKeyAndCSR(instanceID)
	leaf, err := ca.SignInstance(csr, instanceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id := &Identity{dir: t.TempDir(), CA: ca.Certificate(), crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}}
	a.SetIdentity(id)
	ph, err := id.Placeholder()
	if err != nil {
		t.Fatal(err)
	}

	rawTarget := a.ModelBaseURL() + "/mcp/mcp_01j9z3k6x8q2w5e7r9t1y3u5i7/__ep/sig123/messages/acct%3A42?session=part1;part2&v=1"
	req, err := http.NewRequest(http.MethodPost, rawTarget, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+ph)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", resp.StatusCode)
	}
	s := <-got
	wantPath := "/mcp/mcp_01j9z3k6x8q2w5e7r9t1y3u5i7/__ep/sig123/messages/acct%3A42"
	wantQuery := "session=part1;part2&v=1"
	if s.escapedPath != wantPath || s.rawQuery != wantQuery || s.auth != "" {
		t.Fatalf("credential endpoint saw %+v, want path=%q query=%q auth=%q", s, wantPath, wantQuery, "")
	}

	// /m/gemini accepts X-Goog-Api-Key and ?key= placeholder auth and strips both before forwarding.
	for _, tc := range []struct {
		name      string
		target    string
		googHdr   string
		wantQuery string
	}{
		{name: "header", target: "/m/gemini/v1beta/models/gemini-2.5-pro:generateContent?alt=sse", googHdr: ph, wantQuery: "alt=sse"},
		{name: "query", target: "/m/gemini/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse;key=" + ph, wantQuery: "alt=sse"},
		{name: "passthrough_semicolons", target: "/p/prov_1/v1/chat/completions?q=a;b&c=1", googHdr: ph, wantQuery: "q=a;b&c=1"},
		{name: "strip_keeps_semicolon", target: "/p/prov_1/v1/chat/completions?key=" + ph + ";q=a;b", wantQuery: "q=a;b"},
	} {
		greq, err := http.NewRequest(http.MethodPost, a.ModelBaseURL()+tc.target, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if tc.googHdr != "" {
			greq.Header.Set("X-Goog-Api-Key", tc.googHdr)
		}
		gresp, err := http.DefaultClient.Do(greq)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, gresp.Body)
		_ = gresp.Body.Close()
		if gresp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s: status = %d, want 202", tc.name, gresp.StatusCode)
		}
		gs := <-got
		if gs.rawQuery != tc.wantQuery || gs.auth != "" {
			t.Fatalf("%s: credential endpoint saw %+v, want query=%q auth=%q", tc.name, gs, tc.wantQuery, "")
		}
	}
}
