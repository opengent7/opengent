package magpieplugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

	started, err := mgr.StartOAuth(ctx, Target{TenantID: "ten_a", Spec: spec}, 1, nil)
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
			TenantID:   "ten_a",
			Spec:       spec,
			ProviderID: "fixture-vendor",
			Model:      "fixture-free",
			URL:        blockedURL,
			Method:     http.MethodGet,
			AuthJSON:   finished.Auth,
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
	if _, err := mgr.InstallAndInspect(ctx, Target{TenantID: "ten_node", Spec: spec}); err != nil {
		t.Fatalf("node InstallAndInspect: %v", err)
	}
	res, err := mgr.Fetch(ctx, FetchRequest{
		TenantID:   "ten_node",
		Spec:       spec,
		ProviderID: "hoisted",
		Model:      "m1",
		NPM:        "@ai-sdk/openai-compatible",
		URL:        "https://magpie-plugin.opengent.invalid/v1/chat/completions",
		Method:     http.MethodPost,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"model":"m1"}`),
		AuthJSON:   json.RawMessage(`{"type":"api","key":"k"}`),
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
