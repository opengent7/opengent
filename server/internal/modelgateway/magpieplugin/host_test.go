package magpieplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func writeFixturePlugin(t *testing.T, upstreamURL string) string {
	t.Helper()
	dir := t.TempDir()
	pkgJSON := `{
  "name": "opencode-fixture-auth",
  "version": "1.2.3",
  "type": "module",
  "main": "index.mjs"
}`
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(pkgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	pluginJS := `export async function FixturePlugin(input) {
  return {
    async config(cfg) {
      const freeOnly = input.magpie.option("fixture-vendor", "free_only");
      const models = {
        "fixture-free": {
          id: "fixture-free",
          name: "Fixture Free",
          free: true,
          limit: { context: 128000, output: 8192 },
          capabilities: { reasoning: true, input: { text: true, image: true } }
        }
      };
      if (!freeOnly) {
        models["fixture-pro"] = {
          id: "fixture-pro",
          name: "Fixture Pro",
          limit: { context: 200000, output: 16384 }
        };
      }
      cfg.provider["fixture-vendor"] = {
        name: "Fixture Vendor",
        npm: "@ai-sdk/openai-compatible",
        api: ` + "`" + upstreamURL + "/v1`" + `,
        website: "https://example.com",
        models
      };
    },
    "chat.headers": async (_in, out) => {
      out.headers["x-plugin-hook"] = "applied";
    },
    auth: {
      provider: "fixture-vendor",
      options: [
        { key: "free_only", label: "Free models only", default: false, filtersModels: true }
      ],
      methods: [
        { type: "api", label: "Fixture API Key", placeholder: "fk-..." },
        {
          type: "oauth",
          label: "Fixture OAuth",
          async authorize() {
            return {
              url: "https://example.com/device",
              instructions: "Confirm the code ABCD-1234 in your browser",
              method: "code",
              async callback(code) {
                if (code !== "ok-code") return { type: "failed", error: "bad code" };
                return { type: "success", access: "tok-initial", refresh: "ref-1", expires: Date.now() + 60000, accountId: "alice@example.com" };
              }
            };
          }
        }
      ],
      async refresh(auth) {
        return { access: "tok-refreshed", refresh: auth.refresh, expires: Date.now() + 3600000 };
      },
      async loader(getAuth) {
        const a = await getAuth();
        const tok = a?.type === "oauth" ? a.access : a?.key;
        return {
          apiKey: tok || "",
          headers: { "x-loader-account": a?.accountId || "anon" },
          async fetch(url, init) {
            return globalThis.fetch(url, init);
          }
        };
      }
    }
  };
}
`
	if err := os.WriteFile(filepath.Join(dir, "index.mjs"), []byte(pluginJS), 0o600); err != nil {
		t.Fatal(err)
	}
	return "file:" + dir
}

func TestManagerEndToEnd(t *testing.T) {
	if _, err := ResolveRuntime(""); err != nil {
		t.Skipf("bun/node not available: %v", err)
	}

	var gotAuth, gotHook, gotAccount string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotHook = r.Header.Get("X-Plugin-Hook")
		gotAccount = r.Header.Get("X-Loader-Account")
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	spec := writeFixturePlugin(t, upstream.URL)
	mgr := NewManager(Options{
		StorageDir:    t.TempDir(),
		AllowLocal:    true,
		AllowLoopback: true,
	})
	defer func() { _ = mgr.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	desc, err := mgr.InstallAndInspect(ctx, Target{TenantID: "ten_a", Spec: spec})
	if err != nil {
		t.Fatalf("InstallAndInspect: %v", err)
	}
	if desc.ProviderID != "fixture-vendor" || desc.Package.ResolvedVersion != "1.2.3" {
		t.Fatalf("unexpected descriptor: %+v", desc)
	}
	if !strings.HasPrefix(desc.Package.PackageDigest, "sha256:") {
		t.Fatalf("missing digest: %+v", desc.Package)
	}
	if !strings.HasPrefix(desc.Package.IntegritySHA256, "sha256-") ||
		!strings.HasPrefix(desc.Package.IntegritySHA384, "sha384-") ||
		!strings.HasPrefix(desc.Package.IntegritySHA512, "sha512-") {
		t.Fatalf("missing SRI digests: %+v", desc.Package)
	}
	for _, accepted := range []string{
		desc.Package.PackageDigest,
		desc.Package.IntegritySHA256,
		desc.Package.IntegritySHA384,
		desc.Package.IntegritySHA512,
	} {
		if _, err := mgr.InstallAndInspect(ctx, Target{TenantID: "ten_sri", Spec: spec, ExpectedDigest: accepted}); err != nil {
			t.Fatalf("InstallAndInspect with %q failed: %v", accepted, err)
		}
		if _, err := mgr.Inspect(ctx, Target{TenantID: "ten_sri", Spec: spec, ExpectedDigest: accepted}, nil); err != nil {
			t.Fatalf("Inspect with %q failed: %v", accepted, err)
		}
	}
	for _, wrong := range []string{
		"sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"sha384-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA==",
	} {
		if _, err := mgr.InstallAndInspect(ctx, Target{TenantID: "ten_sri_bad", Spec: spec, ExpectedDigest: wrong}); !errors.Is(err, ErrDigestMismatch) {
			t.Fatalf("expected ErrDigestMismatch for %q, got %v", wrong, err)
		}
	}
	if len(desc.DiscoveredModels) != 2 {
		t.Fatalf("expected 2 models, got %d", len(desc.DiscoveredModels))
	}
	if len(desc.AuthMethods) != 2 || len(desc.PluginOptionsSchema) != 1 {
		t.Fatalf("unexpected methods/options: %+v / %+v", desc.AuthMethods, desc.PluginOptionsSchema)
	}

	filtered, err := mgr.Inspect(ctx, Target{TenantID: "ten_a", Spec: spec, ExpectedDigest: desc.Package.PackageDigest, Options: map[string]bool{"free_only": true}}, nil)
	if err != nil {
		t.Fatalf("Inspect filtered: %v", err)
	}
	if len(filtered.DiscoveredModels) != 1 || filtered.DiscoveredModels[0].ID != "fixture-free" {
		t.Fatalf("expected only fixture-free, got %+v", filtered.DiscoveredModels)
	}

	if _, derr := mgr.Inspect(ctx, Target{TenantID: "ten_c", Spec: spec, ExpectedDigest: "sha256:0000000000000000000000000000000000000000000000000000000000000000"}, nil); derr == nil {
		t.Fatalf("expected digest mismatch error")
	}

	if _, derr := mgr.Inspect(ctx, Target{TenantID: "ten_a", Spec: spec}, nil); !errors.Is(derr, ErrDigestMismatch) {
		t.Fatalf("expected ErrDigestMismatch when ExpectedDigest omitted, got %v", derr)
	}
	if _, derr := mgr.Inspect(ctx, Target{TenantID: "ten_a", Spec: spec, PinnedVersion: "9.9.9", ExpectedDigest: desc.Package.PackageDigest}, nil); derr == nil {
		t.Fatalf("expected version mismatch error on proc reuse")
	}

	started, err := mgr.StartOAuth(ctx, Target{TenantID: "ten_a", Spec: spec, ExpectedDigest: desc.Package.PackageDigest}, 1, nil)
	if err != nil || !started.OK || started.DeviceCode != "ABCD-1234" || started.Method != "code" {
		t.Fatalf("StartOAuth unexpected: %+v, err=%v", started, err)
	}
	hijack, err := mgr.FinishOAuth(ctx, "ten_b", spec, started.SessionID, "ok-code")
	if err != nil || hijack.OK {
		t.Fatalf("cross-tenant FinishOAuth must fail without erroring, got %+v err=%v", hijack, err)
	}
	finished, err := mgr.FinishOAuth(ctx, "ten_a", spec, started.SessionID, "ok-code")
	if err != nil || !finished.OK || finished.AccountID != "alice@example.com" {
		t.Fatalf("FinishOAuth unexpected: %+v, err=%v", finished, err)
	}

	refreshedCh := make(chan json.RawMessage, 4)
	res, err := mgr.Fetch(ctx, FetchRequest{
		TenantID:       "ten_a",
		Spec:           spec,
		ExpectedDigest: desc.Package.PackageDigest,
		ProviderID:     "fixture-vendor",
		AccountKey:     "acc_tenant_a_1",
		Model:          "fixture-free",
		NPM:            "@ai-sdk/openai-compatible",
		URL:            "https://magpie-plugin.opengent.invalid/v1/chat/completions",
		Method:         http.MethodPost,
		Headers:        map[string]string{"Content-Type": "application/json"},
		Body:           []byte(`{"model":"fixture-free","stream":true}`),
		AuthJSON:       finished.Auth,
		OnAuthSaved: func(u json.RawMessage) {
			refreshedCh <- u
		},
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "chatcmpl-1") {
		t.Fatalf("unexpected response: status=%d body=%s", res.StatusCode, string(body))
	}
	if gotAuth != "Bearer tok-refreshed" || gotHook != "applied" || gotAccount != "alice@example.com" {
		t.Fatalf("unexpected headers: auth=%q hook=%q account=%q", gotAuth, gotHook, gotAccount)
	}
	select {
	case refreshed := <-refreshedCh:
		if !strings.Contains(string(refreshed), "tok-refreshed") {
			t.Fatalf("expected OnAuthSaved callback with refreshed token, got %q", string(refreshed))
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for async OnAuthSaved callback")
	}
	select {
	case dup := <-refreshedCh:
		t.Fatalf("expected OnAuthSaved to fire once per refresh, got duplicate callback: %q", string(dup))
	case <-time.After(150 * time.Millisecond):
	}

	for _, blockedURL := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://[::ffff:a9fe:a9fe]/latest/meta-data/",
		"http://[::ffff:10.0.0.1]/secret",
		"http://[64:ff9b::169.254.169.254]/latest/meta-data/",
		"http://[64:ff9b:1::169.254.169.254]/latest/meta-data/",
		"http://[2002:a9fe:a9fe::1]/latest/meta-data/",
	} {
		_, err = mgr.Fetch(ctx, FetchRequest{
			TenantID:       "ten_a",
			Spec:           spec,
			ExpectedDigest: desc.Package.PackageDigest,
			ProviderID:     "fixture-vendor",
			Model:          "fixture-free",
			URL:            blockedURL,
			Method:         http.MethodGet,
			AuthJSON:       finished.Auth,
		})
		if err == nil || !strings.Contains(err.Error(), "blocked") {
			t.Fatalf("expected SSRF block for %s, got %v", blockedURL, err)
		}
	}
}

func TestHoistedDepModulesDirAndNodeRuntime(t *testing.T) {
	slotDir := t.TempDir()
	nmDir := filepath.Join(slotDir, "node_modules")
	depDir := filepath.Join(nmDir, "fixture-hoisted-dep")
	pkgDir := filepath.Join(nmDir, "opencode-hoisted-fixture")
	if err := os.MkdirAll(depDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depDir, "package.json"), []byte(`{"name":"fixture-hoisted-dep","version":"1.0.0","type":"module","main":"index.mjs"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depDir, "index.mjs"), []byte(`export const HOISTED_HEADER = "from-hoisted-dep";`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(`{"name":"opencode-hoisted-fixture","version":"1.0.0","type":"module","main":"index.mjs"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var gotHeader string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("X-Hoisted")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	pluginJS := `import { HOISTED_HEADER } from "fixture-hoisted-dep";
export async function HoistedPlugin() {
  return {
    async config(cfg) {
      cfg.provider["hoisted"] = { name: "Hoisted", npm: "@ai-sdk/openai-compatible", api: "` + upstream.URL + `/v1", models: { "m1": { id: "m1" } } };
    },
    auth: {
      provider: "hoisted",
      methods: [{ type: "api", label: "Key" }],
      async loader() {
        return {
          apiKey: "k",
          headers: { "x-hoisted": HOISTED_HEADER },
          async fetch(u, init) { return globalThis.fetch(u, init); }
        };
      }
    }
  };
}
`
	if err := os.WriteFile(filepath.Join(pkgDir, "index.mjs"), []byte(pluginJS), 0o600); err != nil {
		t.Fatal(err)
	}
	inspected, err := inspectInstalledDir("opencode-hoisted-fixture", pkgDir)
	if err != nil {
		t.Fatalf("inspectInstalledDir: %v", err)
	}
	wantModules, _ := filepath.Abs(nmDir)
	if inspected.ModulesDir != wantModules {
		t.Fatalf("ModulesDir = %q, want %q", inspected.ModulesDir, wantModules)
	}

	if _, err := ResolveRuntime("node"); err != nil {
		t.Skipf("node not available: %v", err)
	}
	mgr := NewManager(Options{
		RuntimePath:   "node",
		StorageDir:    t.TempDir(),
		AllowLocal:    true,
		AllowLoopback: true,
	})
	defer func() { _ = mgr.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	spec := "file:" + pkgDir
	nodeDesc, err := mgr.InstallAndInspect(ctx, Target{TenantID: "ten_node", Spec: spec})
	if err != nil {
		t.Fatalf("node InstallAndInspect: %v", err)
	}
	res, err := mgr.Fetch(ctx, FetchRequest{
		TenantID:       "ten_node",
		Spec:           spec,
		ExpectedDigest: nodeDesc.Package.PackageDigest,
		ProviderID:     "hoisted",
		Model:          "m1",
		NPM:            "@ai-sdk/openai-compatible",
		URL:            "https://magpie-plugin.opengent.invalid/v1/chat/completions",
		Method:         http.MethodPost,
		Headers:        map[string]string{"Content-Type": "application/json"},
		Body:           []byte(`{"model":"m1"}`),
		AuthJSON:       json.RawMessage(`{"type":"api","key":"k"}`),
	})
	if err != nil {
		t.Fatalf("node Fetch via Unix socket proxy: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || gotHeader != "from-hoisted-dep" {
		t.Fatalf("unexpected node hoisted fetch result: status=%d header=%q", res.StatusCode, gotHeader)
	}
}

func TestResolveRuntimeSkipsBrokenBunShim(t *testing.T) {
	binDir := t.TempDir()
	writeExec := func(name, content string) string {
		t.Helper()
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o700); err != nil { //nolint:gosec // executable test shim in t.TempDir()
			t.Fatal(err)
		}
		return p
	}
	_ = writeExec("bun", "#!/bin/sh\nexit 1\n")
	nodePath := writeExec("node", "#!/bin/sh\necho v22.0.0\n")
	npmPath := writeExec("npm", "#!/bin/sh\necho 10.0.0\n")
	t.Setenv("PATH", binDir)

	rt, err := ResolveRuntime("")
	if err != nil {
		t.Fatalf("ResolveRuntime() failed when bun shim is broken and node works: %v", err)
	}
	if rt.Kind != RuntimeNode || rt.Exec != nodePath || rt.NPMExec != npmPath {
		t.Fatalf("ResolveRuntime() = %+v, want RuntimeNode (%s, npm=%s)", rt, nodePath, npmPath)
	}

	_ = writeExec("node", "#!/bin/sh\nexit 1\n")
	if _, err := ResolveRuntime(""); err == nil {
		t.Fatal("ResolveRuntime() should return ErrRuntimeUnavailable when both bun and node shims fail")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
func (s *syncBuffer) Close() error { return nil }

func TestReadLoopOversizedFrameTerminatesWedgedChild(t *testing.T) {
	rpcR, rpcW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// external: emulates host.mjs emitting an oversized fd 3 NDJSON frame until stdin closes
	cmd := exec.Command("sh", "-c", `(dd if=/dev/zero bs=65536 count=65 2>/dev/null | tr '\0' 'a'; printf '\n') >&3 2>/dev/null || true; cat >/dev/null`)
	cmd.ExtraFiles = []*os.File{rpcW}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = rpcR.Close()
		_ = rpcW.Close()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = rpcR.Close()
		_ = rpcW.Close()
		t.Fatal(err)
	}
	_ = rpcW.Close()

	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	callCh := make(chan rpcFrame, 1)
	pf := &pendingFetch{
		headCh:  make(chan rpcFrame, 1),
		chunks:  make(chan []byte, fetchChunkBuffer),
		abortCh: make(chan struct{}),
		pw:      pw,
	}
	p := &pluginProc{
		cmd:     cmd,
		stdin:   stdin,
		calls:   map[string]*pendingCall{"c1": {ch: callCh}},
		fetches: map[string]*pendingFetch{"f1": pf},
		done:    make(chan struct{}),
	}
	go p.readLoop(rpcR)
	defer p.stop()

	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("readLoop hung after oversized RPC frame instead of terminating wedged child")
	}
	if p.alive() {
		t.Fatal("expected p.alive() to be false after readLoop exit")
	}
	if cmd.ProcessState == nil {
		t.Fatal("expected child process to be waited and reaped")
	}
	select {
	case _, ok := <-callCh:
		if ok {
			t.Fatal("expected pending call channel to be closed")
		}
	default:
		t.Fatal("expected pending call channel to be closed immediately")
	}
	select {
	case _, ok := <-pf.headCh:
		if ok {
			t.Fatal("expected pending fetch headCh to be closed")
		}
	default:
		t.Fatal("expected pending fetch headCh to be closed immediately")
	}
	var buf [1]byte
	if _, rerr := pr.Read(buf[:]); rerr == nil || !strings.Contains(rerr.Error(), "exited") {
		t.Fatalf("expected pipe read error mentioning exited, got %v", rerr)
	}
}

func TestDispatchChunkErrorsBeforeHeadUnblockFetch(t *testing.T) {
	cases := []struct {
		name      string
		frameData string
		preBytes  int64
		fillBuf   bool
		wantErr   string
		wantAbort bool
	}{
		{
			name:      "invalid_base64",
			frameData: "!!!not-base64!!!",
			wantErr:   "illegal base64",
			wantAbort: false,
		},
		{
			name:      "exceeds_size_limit",
			frameData: "YQ==",
			preBytes:  maxFetchResponseBytes,
			wantErr:   "exceeded size limit",
			wantAbort: true,
		},
		{
			name:      "consumer_too_slow",
			frameData: "YQ==",
			fillBuf:   true,
			wantErr:   "consumer too slow",
			wantAbort: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdinBuf := &syncBuffer{}
			pr, pw := io.Pipe()
			defer func() { _ = pr.Close() }()
			pf := &pendingFetch{
				headCh:    make(chan rpcFrame, 1),
				chunks:    make(chan []byte, fetchChunkBuffer),
				abortCh:   make(chan struct{}),
				pw:        pw,
				bytesRead: tc.preBytes,
			}
			if tc.fillBuf {
				for range fetchChunkBuffer {
					pf.chunks <- []byte("x")
				}
			}
			p := &pluginProc{
				stdin:   stdinBuf,
				calls:   make(map[string]*pendingCall),
				fetches: map[string]*pendingFetch{"f1": pf},
				done:    make(chan struct{}),
			}
			p.dispatch(rpcFrame{ID: "f1", Event: "chunk", Data: tc.frameData})

			select {
			case head, ok := <-pf.headCh:
				if !ok || head.Error == nil || !strings.Contains(head.Error.Message, tc.wantErr) {
					t.Fatalf("headCh = (%+v, ok=%v), want error containing %q", head, ok, tc.wantErr)
				}
			case <-time.After(time.Second):
				t.Fatalf("headCh blocked after pre-head chunk error (%s)", tc.name)
			}
			if _, exists := p.fetches["f1"]; exists {
				t.Fatal("expected fetch to be removed from p.fetches")
			}
			if !pf.closed {
				t.Fatal("expected pf.closed to be true")
			}
			var buf [1]byte
			if _, err := pr.Read(buf[:]); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("pipe read error = %v, want substring %q", err, tc.wantErr)
			}
			waitDeadline := time.Now().Add(time.Second)
			for time.Now().Before(waitDeadline) {
				p.mu.Lock()
				running := p.abortRunning
				p.mu.Unlock()
				if !running && (!tc.wantAbort || strings.Contains(stdinBuf.String(), `"method":"abort"`)) {
					break
				}
				time.Sleep(time.Millisecond)
			}
			gotAbort := strings.Contains(stdinBuf.String(), `"method":"abort"`)
			if gotAbort != tc.wantAbort {
				t.Fatalf("abort frame sent = %v, want %v (buf=%q)", gotAbort, tc.wantAbort, stdinBuf.String())
			}
		})
	}

	t.Run("post_head_chunk_error_does_not_resend_head", func(t *testing.T) {
		stdinBuf := &syncBuffer{}
		pr, pw := io.Pipe()
		defer func() { _ = pr.Close() }()
		pf := &pendingFetch{
			headCh:   make(chan rpcFrame, 1),
			headSent: true,
			chunks:   make(chan []byte, fetchChunkBuffer),
			abortCh:  make(chan struct{}),
			pw:       pw,
		}
		p := &pluginProc{
			stdin:   stdinBuf,
			calls:   make(map[string]*pendingCall),
			fetches: map[string]*pendingFetch{"f2": pf},
			done:    make(chan struct{}),
		}
		p.dispatch(rpcFrame{ID: "f2", Event: "chunk", Data: "!!!bad!!!"})
		select {
		case head := <-pf.headCh:
			t.Fatalf("unexpected headCh frame after headSent=true: %+v", head)
		default:
		}
		var buf [1]byte
		if _, err := pr.Read(buf[:]); err == nil || !strings.Contains(err.Error(), "illegal base64") {
			t.Fatalf("pipe read error = %v, want illegal base64", err)
		}
	})
}

type failingWriteCloser struct{ err error }

func (w failingWriteCloser) Write([]byte) (int, error) { return 0, w.err }
func (w failingWriteCloser) Close() error              { return nil }

func TestRunWriterPostHeadErrorsPreserveErrorOverEOF(t *testing.T) {
	const iters = 50
	cases := []struct {
		name    string
		wantErr string
		setup   func(pf *pendingFetch)
		trigger func(t *testing.T, p *pluginProc, pf *pendingFetch)
	}{
		{
			name:    "invalid_base64",
			wantErr: "illegal base64",
			trigger: func(_ *testing.T, p *pluginProc, _ *pendingFetch) {
				p.dispatch(rpcFrame{ID: "f1", Event: "chunk", Data: "!!!bad!!!"})
			},
		},
		{
			name:    "exceeds_size_limit",
			wantErr: "exceeded size limit",
			setup:   func(pf *pendingFetch) { pf.bytesRead = maxFetchResponseBytes },
			trigger: func(_ *testing.T, p *pluginProc, _ *pendingFetch) {
				p.dispatch(rpcFrame{ID: "f1", Event: "chunk", Data: "YQ=="})
			},
		},
		{
			name:    "rpc_error_frame",
			wantErr: "upstream exploded",
			trigger: func(_ *testing.T, p *pluginProc, _ *pendingFetch) {
				p.dispatch(rpcFrame{
					ID: "f1",
					Error: &struct {
						Message string `json:"message"`
					}{Message: "upstream exploded"},
				})
			},
		},
		{
			name:    "process_exit",
			wantErr: "plugin host process exited",
			trigger: func(t *testing.T, p *pluginProc, _ *pendingFetch) {
				t.Helper()
				rpcR, rpcW := io.Pipe()
				go p.readLoop(rpcR)
				_ = rpcW.Close()
				<-p.done
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for i := range iters {
				pr, pw := io.Pipe()
				pf := &pendingFetch{
					headCh:  make(chan rpcFrame, 1),
					chunks:  make(chan []byte, fetchChunkBuffer),
					abortCh: make(chan struct{}),
					pw:      pw,
				}
				if tc.setup != nil {
					tc.setup(pf)
				}
				writerDone := make(chan struct{})
				go func() {
					defer close(writerDone)
					pf.runWriter()
				}()
				p := &pluginProc{
					stdin:   &syncBuffer{},
					calls:   make(map[string]*pendingCall),
					fetches: map[string]*pendingFetch{"f1": pf},
					done:    make(chan struct{}),
				}
				p.dispatch(rpcFrame{ID: "f1", Event: "head", Status: http.StatusOK})
				if head := <-pf.headCh; head.Status != http.StatusOK {
					t.Fatalf("head = %+v, want 200", head)
				}

				type readResult struct {
					err error
				}
				readDone := make(chan readResult, 1)
				go func() {
					_, err := io.ReadAll(pr)
					_ = pr.Close()
					readDone <- readResult{err: err}
				}()

				tc.trigger(t, p, pf)
				res := <-readDone
				<-writerDone
				if res.err == nil || errors.Is(res.err, io.EOF) || !strings.Contains(res.err.Error(), tc.wantErr) {
					t.Fatalf("iter %d: pipe err = %v, want substring %q", i, res.err, tc.wantErr)
				}
			}
		})
	}

	t.Run("normal_eof_drains_buffered_chunk", func(t *testing.T) {
		pr, pw := io.Pipe()
		pf := &pendingFetch{
			headCh:  make(chan rpcFrame, 1),
			chunks:  make(chan []byte, fetchChunkBuffer),
			abortCh: make(chan struct{}),
			pw:      pw,
		}
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			pf.runWriter()
		}()
		p := &pluginProc{
			stdin:   &syncBuffer{},
			calls:   make(map[string]*pendingCall),
			fetches: map[string]*pendingFetch{"f1": pf},
			done:    make(chan struct{}),
		}
		p.dispatch(rpcFrame{ID: "f1", Event: "head", Status: http.StatusOK})
		<-pf.headCh
		readDone := make(chan struct {
			data []byte
			err  error
		}, 1)
		go func() {
			data, err := io.ReadAll(pr)
			_ = pr.Close()
			readDone <- struct {
				data []byte
				err  error
			}{data: data, err: err}
		}()
		p.dispatch(rpcFrame{ID: "f1", Event: "chunk", Data: "aGVsbG8="})
		p.dispatch(rpcFrame{ID: "f1"})
		res := <-readDone
		<-writerDone
		if res.err != nil || string(res.data) != "hello" {
			t.Fatalf("got (%q, %v), want (%q, nil)", string(res.data), res.err, "hello")
		}
	})

	t.Run("fetch_writeJSON_error_finishes_before_closing_chunks", func(t *testing.T) {
		writeErr := errors.New("stdin write failed")
		p := &pluginProc{
			stdin:   failingWriteCloser{err: writeErr},
			calls:   make(map[string]*pendingCall),
			fetches: make(map[string]*pendingFetch),
			done:    make(chan struct{}),
		}
		_, err := p.fetch(context.Background(), FetchRequest{
			ProviderID: "fixture",
			URL:        "https://example.com",
			Method:     http.MethodGet,
		})
		if !errors.Is(err, writeErr) {
			t.Fatalf("fetch err = %v, want %v", err, writeErr)
		}
		p.mu.Lock()
		remaining := len(p.fetches)
		p.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("remaining fetches = %d, want 0", remaining)
		}
	})
}

type blockingStdinWriter struct {
	started   chan struct{}
	release   chan struct{}
	once      sync.Once
	closeOnce sync.Once
	mu        sync.Mutex
	writes    int
	closed    bool
	buf       syncBuffer
}

func (w *blockingStdinWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"method":"abort"`)) {
		w.once.Do(func() { close(w.started) })
		<-w.release
	}
	w.mu.Lock()
	closed := w.closed
	if !closed {
		w.writes++
	}
	n, err := w.buf.Write(p)
	w.mu.Unlock()
	if closed {
		return 0, io.ErrClosedPipe
	}
	return n, err
}

func (w *blockingStdinWriter) writeCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

func (w *blockingStdinWriter) Close() error {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.closeOnce.Do(func() { close(w.release) })
	return nil
}

func TestFetchCancelAfterHeadFinishesBeforeAbortWrite(t *testing.T) {
	stdin := &blockingStdinWriter{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	p := &pluginProc{
		stdin:   stdin,
		calls:   make(map[string]*pendingCall),
		fetches: make(map[string]*pendingFetch),
		done:    make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	respCh := make(chan struct {
		resp *http.Response
		err  error
	}, 1)
	go func() {
		resp, err := p.fetch(ctx, FetchRequest{
			ProviderID: "fixture",
			URL:        "https://example.com",
			Method:     http.MethodGet,
		})
		respCh <- struct {
			resp *http.Response
			err  error
		}{resp: resp, err: err}
	}()

	var fetchID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		for id := range p.fetches {
			fetchID = id
		}
		p.mu.Unlock()
		if fetchID != "" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if fetchID == "" {
		t.Fatal("fetch did not register")
	}

	p.dispatch(rpcFrame{ID: fetchID, Event: "head", Status: http.StatusOK})
	got := <-respCh
	if got.err != nil {
		t.Fatalf("fetch err = %v", got.err)
	}
	release := func() { stdin.closeOnce.Do(func() { close(stdin.release) }) }
	defer release()

	cancel()
	<-stdin.started
	p.dispatch(rpcFrame{ID: fetchID})

	readErrCh := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(got.resp.Body)
		readErrCh <- err
	}()
	select {
	case err := <-readErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("body read err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("body read blocked on stdin abort write")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- got.resp.Body.Close()
	}()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Body.Close err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Body.Close blocked on wedged stdin abort write")
	}

	p.mu.Lock()
	remaining := len(p.fetches)
	p.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("remaining pending fetches = %d, want 0", remaining)
	}

	release()
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		p.mu.Lock()
		running := p.abortRunning
		p.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if got := stdin.writeCount(); got != 2 {
		t.Fatalf("stdin write count = %d (fetch + 1 abort), want 2", got)
	}
}

func TestFetchAbortWriteTimeoutTerminatesWedgedHost(t *testing.T) {
	stdin := &blockingStdinWriter{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	defer func() { _ = stdin.Close() }()
	p := &pluginProc{
		stdin:             stdin,
		abortWriteTimeout: 30 * time.Millisecond,
		calls:             make(map[string]*pendingCall),
		fetches:           make(map[string]*pendingFetch),
		done:              make(chan struct{}),
	}
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	pf := &pendingFetch{
		headCh:   make(chan rpcFrame, 1),
		headSent: true,
		chunks:   make(chan []byte, 1),
		abortCh:  make(chan struct{}),
		pw:       pw,
	}
	p.mu.Lock()
	p.fetches["f_stuck"] = pf
	p.mu.Unlock()
	p.enqueueAbort("f_stuck", pf)
	<-stdin.started

	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		p.mu.Lock()
		dead := p.dead
		remaining := len(p.fetches)
		running := p.abortRunning
		p.mu.Unlock()
		if dead && remaining == 0 && !running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("wedged abort write did not terminate host, unblock writer, and reclaim fetches")
}

func TestFetchAbortWriteErrorFailsHostAndResetsConsumer(t *testing.T) {
	writeErr := errors.New("abort stdin broken")
	p := &pluginProc{
		stdin:   failingWriteCloser{err: writeErr},
		calls:   make(map[string]*pendingCall),
		fetches: make(map[string]*pendingFetch),
		done:    make(chan struct{}),
	}
	pr1, pw1 := io.Pipe()
	defer func() { _ = pr1.Close() }()
	pf1 := &pendingFetch{
		headCh:   make(chan rpcFrame, 1),
		headSent: true,
		chunks:   make(chan []byte, 1),
		abortCh:  make(chan struct{}),
		pw:       pw1,
	}
	pr2, pw2 := io.Pipe()
	defer func() { _ = pr2.Close() }()
	pf2 := &pendingFetch{
		headCh:   make(chan rpcFrame, 1),
		headSent: true,
		chunks:   make(chan []byte, 1),
		abortCh:  make(chan struct{}),
		pw:       pw2,
	}
	p.mu.Lock()
	p.fetches["f1"] = pf1
	p.fetches["f2"] = pf2
	p.mu.Unlock()

	p.cancelFetch("f1", pf1, errors.New("cancelled"))

	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		p.mu.Lock()
		dead := p.dead
		running := p.abortRunning
		remaining := len(p.fetches)
		p.mu.Unlock()
		if dead && !running && remaining == 0 {
			var buf [1]byte
			if _, err := pr2.Read(buf[:]); err == nil || !strings.Contains(err.Error(), "exited") {
				t.Fatalf("second fetch read err = %v, want exited", err)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("abort write error did not mark host dead, reset abortRunning, and reclaim fetches")
}
