package agentartifact

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func BenchmarkPerf10WHNPMResolveWithCache(b *testing.B) {
	versions := make(map[string]npmVersion, 2000)
	for major := range 10 {
		for minor := range 20 {
			for patch := range 10 {
				v := fmt.Sprintf("%d.%d.%d", major, minor, patch)
				versions[v] = npmVersion{Name: "big-pkg", Version: v}
			}
		}
	}
	cache := newNPMResolveCache()
	cache.packuments["big-pkg"] = &npmPackument{
		DistTags: map[string]string{"latest": "9.19.9"},
		Versions: versions,
	}
	builder := &NPMBuilder{Registry: "https://registry.example.invalid"}
	specs := []string{
		"^0.1.0", "^1.0.0", "^2.5.0", "^3.10.0", "^4.0.0",
		"^5.15.0", "^6.2.0", "^7.0.0", "^8.19.0", "^9.0.0",
		"~1.4.0", "~2.8.0", "~3.12.0", "~4.19.0", "~5.0.0",
		">=2.0.0 <3.5.0", ">=4.0.0 <6.0.0", ">=7.5.0 <=8.10.5", "*", ">=0.0.0",
	}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, spec := range specs {
			meta, err := builder.resolveWithCache(ctx, cache, "big-pkg", spec)
			if err != nil || meta.Version == "" {
				b.Fatalf("resolveWithCache(%q): %v", spec, err)
			}
		}
	}
}

func makeRealisticJSBundle(size int, seed uint64) string {
	const snippet = "export function handleRequest(ctx, payload, options) { const id = ctx.tenantId + ':' + payload.id; if (!options || options.strict) { return Object.freeze({ id, ok: true, count: payload.items.length }); } return { id, ok: false, fallback: true }; }\n"
	var sb strings.Builder
	sb.Grow(size + len(snippet) + 32)
	for i := 0; sb.Len() < size; i++ {
		fmt.Fprintf(&sb, "// chunk %d-%d\n", seed, i)
		sb.WriteString(snippet)
	}
	return sb.String()[:size]
}

func makeRealisticMixedBundle(size int, seed uint64) string {
	const (
		wordsLen = 64
	)
	words := [wordsLen]string{
		"function ", "const ", "return ", "async ", "await ", "export ", "import ", "class ",
		"interface ", "type ", "tenantId", "workspace", "instance", "gateway", "payload", "headers",
		"response", "request", "timeout", "retries", "handler", "context", "metadata", "artifact",
		"checksum", "manifest", "platform", "runtime", "provider", "endpoint", "snapshot", "session",
		"if (x !== null) {", "for (let i = 0; i < n; i++) {", "} catch (err) {", "throw new Error(",
		"JSON.stringify(", "Object.keys(", "Promise.all(", "Math.min(", "Buffer.from(", "new Map()",
		"0x1f8b", "0xdead", "true", "false", "undefined", "null", " => ", " === ",
		" && ", " || ", " + ", " - ", ";\n", ", ", ": ", ".\n",
		"/* block */ ", "alpha", "beta", "gamma", "delta", "omega",
	}
	var sb strings.Builder
	sb.Grow(size + 64)
	state := seed*6364136223846793005 + 1442695040888963407
	for sb.Len() < size {
		state = state*6364136223846793005 + 1442695040888963407
		w := words[(state>>33)%wordsLen]
		sb.WriteString(w)
		if (state>>24)&0x7 == 0 {
			fmt.Fprintf(&sb, "_v%x", (state>>12)&0xffff)
		}
	}
	return sb.String()[:size]
}

func BenchmarkPerf10WHNPMBuildCompress(b *testing.B) {
	const (
		numDeps       = 16
		fileSizeBytes = 3 << 20
	)
	for _, tc := range []struct {
		name string
		gen  func(size int, seed uint64) string
	}{
		{name: "RepetitiveJS48MB", gen: makeRealisticJSBundle},
		{name: "MixedSource48MB", gen: makeRealisticMixedBundle},
	} {
		b.Run(tc.name, func(b *testing.B) {
			versions := map[string]map[string]map[string]any{}
			tarballs := map[string][]byte{}
			var srvURL string

			addPkg := func(name, ver string, doc map[string]any, files []tarEntry) {
				tgz := makeTarGzBench(b, files)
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
				p := req.URL.EscapedPath()
				if rest, ok := strings.CutPrefix(p, "/-/tarball/"); ok {
					for key, data := range tarballs {
						if tarballKey(key) == rest {
							_, _ = w.Write(data)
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
				_ = json.NewEncoder(w).Encode(map[string]any{"dist-tags": map[string]string{}, "versions": vs})
			}))
			srv.Start()
			b.Cleanup(srv.Close)
			srvURL = srv.URL

			rootDeps := make(map[string]string, numDeps)
			for i := range uint64(numDeps) {
				name := fmt.Sprintf("dep-%02d", i)
				rootDeps[name] = "1.0.0"
				body := tc.gen(fileSizeBytes, i)
				addPkg(name, "1.0.0", nil, []tarEntry{{name: "package/bundle.js", body: body}})
			}
			addPkg("@bench/heavy", "1.0.0", map[string]any{
				"bin":          map[string]string{"heavy": "cli.js"},
				"dependencies": rootDeps,
			}, []tarEntry{{name: "package/cli.js", body: "#!/usr/bin/env node\nconsole.log('ok');\n", mode: 0o755}})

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
				Agent:      "bench-heavy",
				Version:    "1.0.0",
				Platform:   "linux-x64",
				Package:    "@bench/heavy",
				Executable: "heavy",
			}

			var verifyBuf bytes.Buffer
			if _, err := builder.Build(context.Background(), req, &verifyBuf); err != nil {
				b.Fatal(err)
			}
			if _, err := Inspect(bytes.NewReader(verifyBuf.Bytes())); err != nil {
				b.Fatalf("Inspect built archive: %v", err)
			}

			b.SetBytes(int64(numDeps * fileSizeBytes))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				res, err := builder.Build(context.Background(), req, io.Discard)
				if err != nil {
					b.Fatal(err)
				}
				if res.Size == 0 {
					b.Fatal("empty archive")
				}
			}
		})
	}
}
