package agentartifact

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setupBenchDiamondRegistry(tb testing.TB, latency time.Duration) *httptest.Server {
	tb.Helper()
	versions := map[string]map[string]map[string]any{}
	tarballs := map[string][]byte{}
	var srvURL string

	addPkg := func(name, ver string, doc map[string]any, files []tarEntry) {
		tgz := makeTarGzBench(tb, files)
		key := name + "@" + ver
		tarballs[key] = tgz
		if doc == nil {
			doc = map[string]any{}
		}
		doc["name"], doc["version"] = name, ver
		doc["dist"] = map[string]any{
			"tarball":   srvURL + "/-/tarball/" + tarballKey(key),
			"integrity": integrityOf(tgz),
		}
		if versions[name] == nil {
			versions[name] = map[string]map[string]any{}
		}
		versions[name][ver] = doc
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if latency > 0 {
			timer := time.NewTimer(latency)
			select {
			case <-req.Context().Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		p := req.URL.EscapedPath()
		if rest, ok := strings.CutPrefix(p, "/-/tarball/"); ok {
			for key, b := range tarballs {
				if tarballKey(key) == rest {
					_, _ = w.Write(b)
					return
				}
			}
			http.NotFound(w, req)
			return
		}
		parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
		name := strings.Replace(parts[0], "%2f", "/", 1)
		vs := versions[name]
		if vs == nil {
			http.NotFound(w, req)
			return
		}
		if len(parts) == 2 {
			doc, ok := vs[parts[1]]
			if !ok {
				http.NotFound(w, req)
				return
			}
			_ = json.NewEncoder(w).Encode(doc)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"dist-tags": map[string]string{},
			"versions":  vs,
		})
	}))
	srv.Start()
	tb.Cleanup(srv.Close)
	srvURL = srv.URL

	for i := range 4 {
		name := fmt.Sprintf("shared-%d", i)
		for _, v := range []string{"1.0.0", "1.1.0", "1.2.0"} {
			addPkg(name, v, nil, []tarEntry{{name: "package/index.js", body: fmt.Sprintf("module.exports=%q\n", name+"@"+v)}})
		}
	}
	rootDeps := map[string]string{}
	for i := range 12 {
		name := fmt.Sprintf("mid-%02d", i)
		rootDeps[name] = "^1.0.0"
		addPkg(name, "1.0.0", map[string]any{
			"dependencies": map[string]string{
				fmt.Sprintf("shared-%d", i%4):     "^1.0.0",
				fmt.Sprintf("shared-%d", (i+1)%4): "^1.1.0",
			},
		}, []tarEntry{{name: "package/index.js", body: fmt.Sprintf("module.exports=%q\n", name)}})
	}
	optDeps := map[string]string{
		"@bench/agent-linux-x64":    "1.0.0",
		"@bench/agent-linux-arm64":  "1.0.0",
		"@bench/agent-darwin-x64":   "1.0.0",
		"@bench/agent-darwin-arm64": "1.0.0",
	}
	for _, spec := range []struct{ suffix, osName, cpu string }{
		{"linux-x64", "linux", "x64"},
		{"linux-arm64", "linux", "arm64"},
		{"darwin-x64", "darwin", "x64"},
		{"darwin-arm64", "darwin", "arm64"},
	} {
		addPkg("@bench/agent-"+spec.suffix, "1.0.0", map[string]any{
			"os":  []string{spec.osName},
			"cpu": []string{spec.cpu},
		}, []tarEntry{{name: "package/bin", body: "bin-" + spec.suffix, mode: 0o755}})
	}
	addPkg("@bench/agent", "1.0.0", map[string]any{
		"bin":                  map[string]string{"agent": "cli.js"},
		"dependencies":         rootDeps,
		"optionalDependencies": optDeps,
	}, []tarEntry{
		{name: "package/cli.js", body: "#!/usr/bin/env node\n", mode: 0o755},
	})
	return srv
}

func makeTarGzBench(tb testing.TB, entries []tarEntry) []byte {
	tb.Helper()
	return makeTarGz(&testing.T{}, entries)
}

func BenchmarkNPMBuildDiamondDAG(b *testing.B) {
	srv := setupBenchDiamondRegistry(b, 8*time.Millisecond)
	builder := &NPMBuilder{
		Registry: srv.URL,
		HTTP: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        32,
				MaxIdleConnsPerHost: 32,
			},
		},
	}
	req := BuildRequest{
		Agent:      "bench-agent",
		Version:    "1.0.0",
		Platform:   "linux-x64",
		Package:    "@bench/agent",
		Executable: "agent",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		res, err := builder.Build(context.Background(), req, io.Discard)
		if err != nil {
			b.Fatal(err)
		}
		if len(res.Manifest.Sources) != 18 {
			b.Fatalf("sources = %d, want 18", len(res.Manifest.Sources))
		}
	}
}

func BenchmarkNPMDiscoverVersions20(b *testing.B) {
	const latency = 8 * time.Millisecond
	platSuffixes := []struct{ suffix, osName, cpu string }{
		{"linux-x64", "linux", "x64"},
		{"linux-arm64", "linux", "arm64"},
		{"darwin-x64", "darwin", "x64"},
		{"darwin-arm64", "darwin", "arm64"},
		{"win32-x64", "win32", "x64"},
		{"linux-x64-musl", "linux", "x64"},
	}
	versionsDoc := map[string]any{}
	timesDoc := map[string]string{}
	platDocs := map[string]map[string]any{}
	for v := 1; v <= 20; v++ {
		ver := fmt.Sprintf("1.0.%d", v)
		opt := map[string]string{}
		for _, ps := range platSuffixes {
			pkgName := "@bench/cli-" + ps.suffix
			opt[pkgName] = ver
			doc := map[string]any{
				"name":    pkgName,
				"version": ver,
				"os":      []string{ps.osName},
				"cpu":     []string{ps.cpu},
				"dist":    map[string]string{"integrity": testSHA512(pkgName + "@" + ver)},
			}
			if ps.suffix == "linux-x64-musl" {
				doc["libc"] = []string{"musl"}
			}
			platDocs["/"+strings.Replace(pkgName, "/", "%2f", 1)+"/"+ver] = doc
			platDocs["/"+pkgName+"/"+ver] = doc
		}
		versionsDoc[ver] = map[string]any{
			"name":                 "@bench/cli",
			"version":              ver,
			"dist":                 map[string]string{"integrity": testSHA512("cli@" + ver)},
			"optionalDependencies": opt,
		}
		timesDoc[ver] = fmt.Sprintf("2026-12-%02dT00:00:00Z", v)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timer := time.NewTimer(latency)
		select {
		case <-r.Context().Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		p := r.URL.EscapedPath()
		if p == "/@bench%2fcli" || p == "/@bench/cli" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dist-tags": map[string]string{"latest": "1.0.20"},
				"time":      timesDoc,
				"versions":  versionsDoc,
			})
			return
		}
		if doc, ok := platDocs[p]; ok {
			_ = json.NewEncoder(w).Encode(doc)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	builder := &NPMBuilder{
		Registry: srv.URL,
		HTTP: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        32,
				MaxIdleConnsPerHost: 32,
			},
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		got, _, err := builder.DiscoverVersions(context.Background(), "@bench/cli", "", nil, true)
		if err != nil || len(got) != 20 {
			b.Fatalf("DiscoverVersions = (%d, %v)", len(got), err)
		}
	}
}
