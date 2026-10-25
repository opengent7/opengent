package agentartifact

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type tarEntry struct {
	name, link string
	typ        byte
	mode       int64
	body       string
}

func makeTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: mode, Linkname: e.link}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func integrityOf(b []byte) string {
	s := sha512.Sum512(b)
	return "sha512-" + base64.StdEncoding.EncodeToString(s[:])
}

// fakeRegistry 是一个最小的 npm 源：版本文档、abbreviated packument 与 tarball。
type fakeRegistry struct {
	srv      *httptest.Server
	versions map[string]map[string]map[string]any // name → version → doc
	tarballs map[string][]byte
	// corrupt 中的 tarball 返回与 integrity 不符的内容。
	corrupt map[string]bool
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	r := &fakeRegistry{versions: map[string]map[string]map[string]any{}, tarballs: map[string][]byte{}, corrupt: map[string]bool{}}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *fakeRegistry) add(t *testing.T, name, version string, doc map[string]any, files []tarEntry) {
	t.Helper()
	tgz := makeTarGz(t, files)
	key := name + "@" + version
	r.tarballs[key] = tgz
	if doc == nil {
		doc = map[string]any{}
	}
	doc["name"], doc["version"] = name, version
	doc["dist"] = map[string]any{"tarball": r.srv.URL + "/-/tarball/" + tarballKey(key), "integrity": integrityOf(tgz)}
	if r.versions[name] == nil {
		r.versions[name] = map[string]map[string]any{}
	}
	r.versions[name][version] = doc
}

func tarballKey(s string) string { return strings.NewReplacer("/", "_", "@", "~").Replace(s) }

func (r *fakeRegistry) serve(w http.ResponseWriter, req *http.Request) {
	p := req.URL.EscapedPath()
	if rest, ok := strings.CutPrefix(p, "/-/tarball/"); ok {
		for key, b := range r.tarballs {
			if tarballKey(key) == rest {
				if r.corrupt[key] {
					b = append([]byte{}, b...)
					b[len(b)-1] ^= 0xff
				}
				_, _ = w.Write(b)
				return
			}
		}
		http.NotFound(w, req)
		return
	}
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	name := strings.Replace(parts[0], "%2f", "/", 1)
	versions := r.versions[name]
	if versions == nil {
		http.NotFound(w, req)
		return
	}
	if len(parts) == 2 {
		doc, ok := versions[parts[1]]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_ = json.NewEncoder(w).Encode(doc)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"dist-tags": map[string]string{}, "versions": versions})
}

func setupAgent(t *testing.T) *fakeRegistry {
	r := newFakeRegistry(t)
	r.add(t, "@acme/agent", "1.2.3", map[string]any{
		"bin":          map[string]string{"agent": "bin/agent.exe"},
		"dependencies": map[string]string{"helper": "^2.0.0"},
		"optionalDependencies": map[string]string{
			"@acme/agent-linux-x64": "1.2.3", "@acme/agent-linux-arm64": "1.2.3", "@acme/agent-darwin-arm64": "1.2.3",
			"@acme/agent-linux-x64-musl": "1.2.3",
		},
	}, []tarEntry{
		{name: "package/package.json", body: `{"name":"@acme/agent"}`},
		{name: "package/bin/agent.exe", body: "stub", mode: 0o755},
	})
	for _, p := range []struct{ suffix, os, cpu, libc string }{
		{"linux-x64", "linux", "x64", "glibc"},
		{"linux-arm64", "linux", "arm64", ""},
		{"darwin-arm64", "darwin", "arm64", ""},
		{"linux-x64-musl", "linux", "x64", "musl"},
	} {
		doc := map[string]any{"os": []string{p.os}, "cpu": []string{p.cpu}}
		if p.libc != "" {
			doc["libc"] = []string{p.libc}
		}
		r.add(t, "@acme/agent-"+p.suffix, "1.2.3", doc, []tarEntry{
			{name: "package/package.json", body: "{}"},
			{name: "package/agent", body: "binary-" + p.suffix},
		})
	}
	for _, v := range []string{"2.0.0", "2.1.0", "3.0.0"} {
		r.add(t, "helper", v, nil, []tarEntry{{name: "package/index.js", body: "helper " + v}, {name: "package/link", typ: tar.TypeSymlink, link: "index.js"}})
	}
	return r
}

func TestBuildFromNPM(t *testing.T) {
	r := setupAgent(t)
	b := &NPMBuilder{Registry: r.srv.URL + "/"}
	req := BuildRequest{
		Agent: "acme", Version: "1.2.3", Platform: "linux-x64", Package: "@acme/agent", Executable: "agent",
		EntryTemplate: "node_modules/@acme/agent-{platform}/agent",
	}
	var out bytes.Buffer
	res, err := b.Build(context.Background(), req, &out)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(out.Bytes())
	if res.SHA256 != hex.EncodeToString(sum[:]) || res.Size != int64(out.Len()) {
		t.Fatalf("result digest/size mismatch: %+v", res)
	}
	if res.Manifest.Entry != "node_modules/@acme/agent-linux-x64/agent" {
		t.Fatalf("entry: %q", res.Manifest.Entry)
	}
	var dirs []string
	for _, s := range res.Manifest.Sources {
		dirs = append(dirs, s.Dir+"@"+s.Version)
	}
	if got := strings.Join(dirs, ","); got != "@acme/agent@1.2.3,@acme/agent-linux-x64@1.2.3,helper@2.1.0" {
		t.Fatalf("sources: %s", got)
	}

	// 确定性：同样的输入得到同样的摘要。
	var again bytes.Buffer
	res2, err := b.Build(context.Background(), req, &again)
	if err != nil || res2.SHA256 != res.SHA256 {
		t.Fatalf("build is not deterministic: %v %s %s", err, res2.SHA256, res.SHA256)
	}

	m, err := Inspect(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Expect("acme", "1.2.3", "linux-x64"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := Extract(bytes.NewReader(out.Bytes()), dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, EntryLink)) //nolint:gosec // 测试临时目录
	if err != nil || string(got) != "binary-linux-x64" {
		t.Fatalf("entry link: %q %v", got, err)
	}
	st, err := os.Stat(filepath.Join(dir, EntryLink))
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("entry mode: %v %v", st.Mode(), err)
	}
	if link, err := os.Readlink(filepath.Join(dir, "node_modules/helper/link")); err != nil || link != "index.js" {
		t.Fatalf("package link: %q %v", link, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules/@acme/agent-darwin-arm64")); !os.IsNotExist(err) {
		t.Fatalf("darwin package should be excluded: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules/@acme/agent-linux-x64-musl")); !os.IsNotExist(err) {
		t.Fatalf("musl package should be excluded: %v", err)
	}

	// 默认入口：主包 bin 中的命令。
	req.EntryTemplate, req.Platform = "", "linux-arm64"
	res, err = b.Build(context.Background(), req, &bytes.Buffer{})
	if err != nil || res.Manifest.Entry != "node_modules/@acme/agent/bin/agent.exe" {
		t.Fatalf("default entry: %+v %v", res.Manifest, err)
	}
}

func TestBuildFailures(t *testing.T) {
	r := setupAgent(t)
	b := &NPMBuilder{Registry: r.srv.URL}
	base := BuildRequest{Agent: "acme", Version: "1.2.3", Platform: "linux-x64", Package: "@acme/agent", Executable: "agent"}
	cases := map[string]func(*BuildRequest){
		"unknown version": func(q *BuildRequest) { q.Version = "9.9.9" },
		"bad platform":    func(q *BuildRequest) { q.Platform = "windows-x64" },
		"missing entry":   func(q *BuildRequest) { q.EntryTemplate = "node_modules/nope/{platform}" },
		"bad template":    func(q *BuildRequest) { q.EntryTemplate = "../etc/passwd" },
		"no command":      func(q *BuildRequest) { q.Executable = "other"; q.Package = "helper"; q.Version = "2.0.0" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			q := base
			mutate(&q)
			if _, err := b.Build(context.Background(), q, &bytes.Buffer{}); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
	t.Run("integrity mismatch", func(t *testing.T) {
		r.corrupt["helper@2.1.0"] = true
		defer delete(r.corrupt, "helper@2.1.0")
		_, err := b.Build(context.Background(), base, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "integrity") {
			t.Fatalf("want integrity error, got %v", err)
		}
	})
	t.Run("escaping link chain", func(t *testing.T) {
		r.add(t, "chain", "1.0.0", map[string]any{"bin": "cli.js"}, []tarEntry{
			{name: "package/cli.js", body: "x", mode: 0o755},
			// 两个链接按字面都在包目录内：s 指向 node_modules/chain/e，t 指向 node_modules/chain/d1；
			// 但 t 实际经过 s（浅三层），再上四层就越出制品目录。
			{name: "package/e/f", body: "x"},
			{name: "package/d1/d2/d3/d4/s", typ: tar.TypeSymlink, link: "../../../../e"},
			{name: "package/d1/d2/d3/d4/t", typ: tar.TypeSymlink, link: "s/../../../.."},
		})
		q := BuildRequest{Agent: "chain", Version: "1.0.0", Platform: "linux-x64", Package: "chain", Executable: "chain"}
		_, err := b.Build(context.Background(), q, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "escapes") {
			t.Fatalf("want escaping link error, got %v", err)
		}
	})
	t.Run("version conflict", func(t *testing.T) {
		r.add(t, "conflict", "1.0.0", map[string]any{
			"bin": "cli.js", "dependencies": map[string]string{"helper": "2.0.0", "other": "1.0.0"},
		}, []tarEntry{{name: "package/cli.js", body: "x", mode: 0o755}})
		r.add(t, "other", "1.0.0", map[string]any{"dependencies": map[string]string{"helper": "3.0.0"}}, []tarEntry{{name: "package/x", body: "y"}})
		q := BuildRequest{Agent: "conflict", Version: "1.0.0", Platform: "linux-x64", Package: "conflict", Executable: "conflict"}
		_, err := b.Build(context.Background(), q, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "upload the package manually") {
			t.Fatalf("want conflict error, got %v", err)
		}
	})
}

func manifestJSON(entry string) string {
	b, _ := json.Marshal(Manifest{Format: Format, Agent: "cursor", Version: "1.0.0", Platform: "linux-x64", Entry: entry})
	return string(b)
}

func TestInspectRejects(t *testing.T) {
	good := []tarEntry{{name: ManifestName, body: manifestJSON("bin/cursor-agent")}, {name: "bin/cursor-agent", body: "x", mode: 0o755}}
	if m, err := Inspect(bytes.NewReader(makeTarGz(t, good))); err != nil || m.Entry != "bin/cursor-agent" {
		t.Fatalf("good archive: %+v %v", m, err)
	}
	cases := map[string][]tarEntry{
		"no manifest":    {{name: "bin/cursor-agent", body: "x", mode: 0o755}},
		"missing entry":  {{name: ManifestName, body: manifestJSON("bin/cursor-agent")}},
		"not executable": {{name: ManifestName, body: manifestJSON("bin/a")}, {name: "bin/a", body: "x"}},
		"dot dot":        append([]tarEntry{{name: "../evil", body: "x"}}, good...),
		"absolute":       append([]tarEntry{{name: "/etc/evil", body: "x"}}, good...),
		"hard link":      append([]tarEntry{{name: "h", typ: tar.TypeLink, link: "bin/cursor-agent"}}, good...),
		"device":         append([]tarEntry{{name: "d", typ: tar.TypeChar}}, good...),
		"absolute link":  append([]tarEntry{{name: "l", typ: tar.TypeSymlink, link: "/etc/passwd"}}, good...),
		"escaping link":  append([]tarEntry{{name: "a/l", typ: tar.TypeSymlink, link: "../../x"}}, good...),
		// 每个链接按字面都在制品内，但 t 经过链接 s（实际指向 x）后的 ../.. 越出制品目录。
		"escaping link chain": append([]tarEntry{
			{name: "x/y/s", typ: tar.TypeSymlink, link: "../../x"}, {name: "x/y/t", typ: tar.TypeSymlink, link: "s/../.."},
		}, good...),
		"link loop":         append([]tarEntry{{name: "p", typ: tar.TypeSymlink, link: "q"}, {name: "q", typ: tar.TypeSymlink, link: "p"}}, good...),
		"duplicate":         append([]tarEntry{{name: "bin/cursor-agent", body: "y", mode: 0o755}}, good...),
		"entry link target": append([]tarEntry{{name: EntryLink, typ: tar.TypeSymlink, link: "other"}}, good...),
		"bad manifest":      {{name: ManifestName, body: `{"format":2}`}},
		"entry is manifest": {{name: ManifestName, body: manifestJSON(ManifestName)}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Inspect(bytes.NewReader(makeTarGz(t, entries))); err == nil {
				t.Fatal("expected an error")
			}
			if _, err := Extract(bytes.NewReader(makeTarGz(t, entries)), t.TempDir()); err == nil {
				t.Fatal("expected an extract error")
			}
		})
	}
	if _, err := Inspect(strings.NewReader("not gzip")); err == nil {
		t.Fatal("expected an error for non-gzip input")
	}
}

func TestObjectKeyAndTemplate(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	if k, err := ObjectKey(sha); err != nil || k != "platform/agent-artifacts/sha256/"+sha+".tar.gz" {
		t.Fatalf("key: %q %v", k, err)
	}
	if _, err := ObjectKey("../x"); err == nil {
		t.Fatal("invalid sha accepted")
	}
	if e, err := EntryFromTemplate("node_modules/a-{platform}/bin/a", "linux-arm64"); err != nil || e != "node_modules/a-linux-arm64/bin/a" {
		t.Fatalf("template: %q %v", e, err)
	}
	for _, bad := range []string{"bin/a", "node_modules/../../a", "/node_modules/a"} {
		if _, err := EntryFromTemplate(bad, "linux-x64"); err == nil {
			t.Fatalf("template %q accepted", bad)
		}
	}
	if !listAllows([]string{"!win32"}, "linux") || listAllows([]string{"!linux"}, "linux") || listAllows([]string{"darwin"}, "linux") {
		t.Fatal("listAllows")
	}
}

// 第 264 项：部署配置 agents.npm_tarball_hosts。为空时不限制；设置后只允许这些主机与 npm 源的主机（含重定向目标）。
func TestTarballHosts(t *testing.T) {
	parse := func(s string) *url.URL {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	open := &NPMBuilder{Registry: "https://registry.npmjs.org/"}
	if !open.tarballHostAllowed(parse("http://10.0.0.5/x.tgz")) {
		t.Fatal("default must allow any host")
	}
	b := &NPMBuilder{Registry: "https://registry.npmmirror.com/", TarballHosts: []string{"cdn.npmmirror.com", "mirror.internal:8443", "[fd00::1]:443"}}
	for _, tc := range []struct {
		u    string
		want bool
	}{
		{"https://registry.npmmirror.com/a/-/a-1.tgz", true},
		{"https://REGISTRY.npmmirror.com/a.tgz", true},
		{"http://registry.npmmirror.com/a.tgz", false}, // 端口不同（80 与 443）
		{"https://cdn.npmmirror.com/a.tgz", true},
		{"http://cdn.npmmirror.com:8080/a.tgz", true}, // 条目不带端口时匹配任何端口
		{"https://mirror.internal:8443/a.tgz", true},
		{"https://mirror.internal/a.tgz", false},
		{"https://[fd00::1]/a.tgz", true},
		{"https://evil.example/a.tgz", false},
		{"http://10.0.0.5/a.tgz", false},
	} {
		if got := b.tarballHostAllowed(parse(tc.u)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.u, got, tc.want)
		}
	}

	// 构建：npm 源自己的主机总是允许；重定向到不允许的主机时失败。
	r := setupAgent(t)
	req := BuildRequest{Agent: "acme", Version: "1.2.3", Platform: "linux-x64", Package: "@acme/agent", Executable: "agent"}
	if _, err := (&NPMBuilder{Registry: r.srv.URL, TarballHosts: []string{"cdn.example"}}).Build(context.Background(), req, &bytes.Buffer{}); err != nil {
		t.Fatalf("registry host must stay allowed: %v", err)
	}
	redirect := httptest.NewServer(http.RedirectHandler("http://evil.example/x.tgz", http.StatusFound))
	defer redirect.Close()
	rb := &NPMBuilder{Registry: redirect.URL, TarballHosts: []string{"cdn.example"}}
	req2, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, redirect.URL+"/x.tgz", nil)
	if _, err := rb.tarballClient().Do(req2); !errors.Is(err, ErrTarballHostNotAllowed) {
		t.Fatalf("redirect to a disallowed host: %v", err)
	}
}

func TestObjectKeyRoundTrip(t *testing.T) {
	sha := strings.Repeat("ef", 32)
	key, _ := ObjectKey(sha)
	if got, ok := SHA256FromObjectKey(key); !ok || got != sha {
		t.Fatalf("round trip: %q %v", got, ok)
	}
	for _, bad := range []string{"platform/agent-artifacts/sha256/x.tar.gz", "platform/other/" + sha + ".tar.gz", ObjectPrefix() + "/" + sha} {
		if _, ok := SHA256FromObjectKey(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}
