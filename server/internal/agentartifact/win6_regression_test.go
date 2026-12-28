package agentartifact

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNPMBuildDiamondDeduplicatesPackumentsAndIsDeterministic(t *testing.T) {
	var (
		mu       sync.Mutex
		reqCount = map[string]int{}
	)
	r := &fakeRegistry{versions: map[string]map[string]map[string]any{}, tarballs: map[string][]byte{}, corrupt: map[string]bool{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p := req.URL.EscapedPath()
		mu.Lock()
		reqCount[p]++
		mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		r.serve(w, req)
	}))
	t.Cleanup(r.srv.Close)

	r.add(t, "shared-leaf", "1.0.0", nil, []tarEntry{{name: "package/index.js", body: "v1.0.0"}})
	r.add(t, "shared-leaf", "1.2.0", nil, []tarEntry{{name: "package/index.js", body: "v1.2.0"}})
	rootDeps := map[string]string{}
	for i := range 8 {
		name := fmt.Sprintf("branch-%d", i)
		rootDeps[name] = "1.0.0"
		r.add(t, name, "1.0.0", map[string]any{
			"dependencies": map[string]string{"shared-leaf": "^1.0.0"},
		}, []tarEntry{{name: "package/index.js", body: name}})
	}
	r.add(t, "diamond-root", "1.0.0", map[string]any{
		"bin":          "cli.js",
		"dependencies": rootDeps,
	}, []tarEntry{{name: "package/cli.js", body: "#!/bin/sh\n", mode: 0o755}})

	b := &NPMBuilder{Registry: r.srv.URL}
	req := BuildRequest{Agent: "diamond", Version: "1.0.0", Platform: "linux-x64", Package: "diamond-root", Executable: "diamond-root"}

	var out1, out2 bytes.Buffer
	res1, err := b.Build(context.Background(), req, &out1)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	sharedHits := reqCount["/shared-leaf"]
	mu.Unlock()
	if sharedHits != 1 {
		t.Fatalf("expected shared-leaf packument to be fetched exactly once via cache+singleflight, got %d", sharedHits)
	}

	res2, err := b.Build(context.Background(), req, &out2)
	if err != nil {
		t.Fatal(err)
	}
	if res1.SHA256 != res2.SHA256 || !bytes.Equal(out1.Bytes(), out2.Bytes()) {
		t.Fatalf("concurrent builds produced non-deterministic archives: %s vs %s", res1.SHA256, res2.SHA256)
	}
}

func TestNPMBuildPartialFailureCancelsSiblingsAndReportsRootCause(t *testing.T) {
	t.Run("metadata failure cancels slow sibling resolves", func(t *testing.T) {
		slowStarted := make(chan struct{})
		var slowOnce sync.Once
		canceledSlow := make(chan struct{}, 4)
		r := &fakeRegistry{versions: map[string]map[string]map[string]any{}, tarballs: map[string][]byte{}, corrupt: map[string]bool{}}
		r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p := req.URL.EscapedPath()
			switch {
			case strings.HasPrefix(p, "/slow-dep"):
				slowOnce.Do(func() { close(slowStarted) })
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				select {
				case <-req.Context().Done():
					canceledSlow <- struct{}{}
					return
				case <-timer.C:
				}
			case strings.HasPrefix(p, "/broken-dep"):
				select {
				case <-slowStarted:
				case <-req.Context().Done():
					return
				}
				http.Error(w, "registry boom", http.StatusInternalServerError)
				return
			}
			r.serve(w, req)
		}))
		t.Cleanup(r.srv.Close)

		r.add(t, "root", "1.0.0", map[string]any{
			"bin": "cli.js",
			"dependencies": map[string]string{
				"slow-dep-a": "1.0.0",
				"broken-dep": "1.0.0",
				"slow-dep-b": "1.0.0",
			},
		}, []tarEntry{{name: "package/cli.js", body: "ok", mode: 0o755}})

		b := &NPMBuilder{Registry: r.srv.URL}
		t0 := time.Now()
		_, err := b.Build(context.Background(), BuildRequest{
			Agent: "root", Version: "1.0.0", Platform: "linux-x64", Package: "root", Executable: "root",
		}, io.Discard)
		elapsed := time.Since(t0)
		if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("expected HTTP 500 root cause, got %v", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("slow sibling resolve was not canceled promptly: elapsed=%v", elapsed)
		}
		select {
		case <-canceledSlow:
		case <-time.After(time.Second):
			t.Fatal("expected slow sibling HTTP request to observe context cancellation")
		}
	})

	t.Run("tarball integrity failure cancels slow sibling downloads", func(t *testing.T) {
		slowStarted := make(chan struct{})
		var slowOnce sync.Once
		canceledSlow := make(chan struct{}, 4)
		r := &fakeRegistry{versions: map[string]map[string]map[string]any{}, tarballs: map[string][]byte{}, corrupt: map[string]bool{}}
		r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p := req.URL.EscapedPath()
			switch {
			case strings.Contains(p, "/-/tarball/slow-pkg"):
				slowOnce.Do(func() { close(slowStarted) })
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				select {
				case <-req.Context().Done():
					canceledSlow <- struct{}{}
					return
				case <-timer.C:
				}
			case strings.Contains(p, "/-/tarball/bad-pkg"):
				select {
				case <-slowStarted:
				case <-req.Context().Done():
					return
				}
			}
			r.serve(w, req)
		}))
		t.Cleanup(r.srv.Close)

		r.add(t, "slow-pkg", "1.0.0", nil, []tarEntry{{name: "package/a.js", body: "a"}})
		r.add(t, "bad-pkg", "1.0.0", nil, []tarEntry{{name: "package/b.js", body: "b"}})
		r.setCorrupt("bad-pkg@1.0.0", true)
		r.add(t, "root", "1.0.0", map[string]any{
			"bin": "cli.js",
			"dependencies": map[string]string{
				"slow-pkg": "1.0.0",
				"bad-pkg":  "1.0.0",
			},
		}, []tarEntry{{name: "package/cli.js", body: "ok", mode: 0o755}})

		b := &NPMBuilder{Registry: r.srv.URL}
		t0 := time.Now()
		_, err := b.Build(context.Background(), BuildRequest{
			Agent: "root", Version: "1.0.0", Platform: "linux-x64", Package: "root", Executable: "root",
		}, io.Discard)
		elapsed := time.Since(t0)
		if err == nil || !strings.Contains(err.Error(), "integrity mismatch") {
			t.Fatalf("expected integrity mismatch error, got %v", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("slow sibling tarball download was not canceled promptly: elapsed=%v", elapsed)
		}
		select {
		case <-canceledSlow:
		case <-time.After(time.Second):
			t.Fatal("expected slow sibling tarball download to observe context cancellation")
		}
	})
}

func TestDiscoverVersionsConcurrentDeduplicationAndPartialOptionalErrors(t *testing.T) {
	var (
		mu          sync.Mutex
		hits        = map[string]int{}
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
	)
	sharedSum := testSHA512("shared-linux-x64")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.EscapedPath()
		mu.Lock()
		hits[p]++
		mu.Unlock()

		if p == "/@acme%2ftool" || p == "/@acme/tool" {
			versions := map[string]any{}
			for i := 1; i <= 6; i++ {
				ver := fmt.Sprintf("1.0.%d", i)
				versions[ver] = map[string]any{
					"name":    "@acme/tool",
					"version": ver,
					"dist":    map[string]string{"integrity": testSHA512("tool@" + ver)},
					"optionalDependencies": map[string]string{
						"@acme/tool-linux-x64":              "1.0.0",
						"@acme/tool-missing":                ver,
						fmt.Sprintf("@acme/tool-arm-%d", i): ver,
					},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"versions": versions})
			return
		}

		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		time.Sleep(25 * time.Millisecond)

		switch {
		case strings.Contains(p, "tool-linux-x64"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "@acme/tool-linux-x64", "version": "1.0.0",
				"os": []string{"linux"}, "cpu": []string{"x64"},
				"dist": map[string]string{"integrity": sharedSum},
			})
		case strings.Contains(p, "tool-arm-"):
			parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
			pkgName := strings.Replace(parts[0], "%2f", "/", 1)
			ver := parts[1]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": pkgName, "version": ver,
				"os": []string{"linux"}, "cpu": []string{"arm64"},
				"dist": map[string]string{"integrity": testSHA512(pkgName + "@" + ver)},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	builder := &NPMBuilder{Registry: srv.URL, HTTP: srv.Client()}
	got, _, err := builder.DiscoverVersions(context.Background(), "@acme/tool", "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 {
		t.Fatalf("expected 6 versions, got %d", len(got))
	}
	for i, v := range got {
		wantVer := fmt.Sprintf("1.0.%d", 6-i)
		if v.Version != wantVer {
			t.Fatalf("got[%d].Version = %q, want %q", i, v.Version, wantVer)
		}
		if len(v.PlatformPackages["linux-x64"]) != 1 || v.PlatformPackages["linux-x64"][0].Integrity != sharedSum {
			t.Fatalf("version %s linux-x64 = %+v", v.Version, v.PlatformPackages["linux-x64"])
		}
		if len(v.PlatformPackages["linux-arm64"]) != 1 {
			t.Fatalf("version %s linux-arm64 = %+v", v.Version, v.PlatformPackages["linux-arm64"])
		}
	}
	mu.Lock()
	sharedHits := hits["/@acme%2ftool-linux-x64/1.0.0"] + hits["/@acme/tool-linux-x64/1.0.0"]
	mu.Unlock()
	if sharedHits != 1 {
		t.Fatalf("expected shared optional dep to be fetched once across 6 versions, got %d", sharedHits)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent optional dep resolution, maxInFlight=%d", maxInFlight.Load())
	}
}

func TestNPMBuildMixedExactAndRangeDiamondIsOrderIndependent(t *testing.T) {
	exactTarball := makeTarGz(t, []tarEntry{{name: "package/index.js", body: "exact-endpoint-body"}})
	rangeTarball := makeTarGz(t, []tarEntry{{name: "package/index.js", body: "range-endpoint-body"}})
	rootTarball := makeTarGz(t, []tarEntry{{name: "package/cli.js", body: "#!/bin/sh\n", mode: 0o755}})
	aTarball := makeTarGz(t, []tarEntry{{name: "package/index.js", body: "a"}})
	bTarball := makeTarGz(t, []tarEntry{{name: "package/index.js", body: "b"}})

	runWithOrder := func(exactFirst bool) (string, []byte) {
		exactStarted := make(chan struct{}, 2)
		rangeStarted := make(chan struct{}, 2)
		var srvURL string
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := r.URL.EscapedPath()
			switch p {
			case "/root/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "root", "version": "1.0.0", "bin": "cli.js",
					"dependencies": map[string]string{"a-dep": "1.0.0", "b-dep": "1.0.0"},
					"dist":         map[string]any{"tarball": srvURL + "/t/root.tgz", "integrity": integrityOf(rootTarball)},
				})
			case "/a-dep/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "a-dep", "version": "1.0.0",
					"dependencies": map[string]string{"shared": "1.0.0"},
					"dist":         map[string]any{"tarball": srvURL + "/t/a.tgz", "integrity": integrityOf(aTarball)},
				})
			case "/b-dep/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "b-dep", "version": "1.0.0",
					"dependencies": map[string]string{"shared": "^1.0.0"},
					"dist":         map[string]any{"tarball": srvURL + "/t/b.tgz", "integrity": integrityOf(bTarball)},
				})
			case "/shared/1.0.0":
				select {
				case exactStarted <- struct{}{}:
				default:
				}
				if !exactFirst {
					select {
					case <-rangeStarted:
					case <-time.After(100 * time.Millisecond):
					}
					time.Sleep(25 * time.Millisecond)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "shared", "version": "1.0.0",
					"dist": map[string]any{"tarball": srvURL + "/t/exact.tgz", "integrity": integrityOf(exactTarball)},
				})
			case "/shared":
				select {
				case rangeStarted <- struct{}{}:
				default:
				}
				if exactFirst {
					select {
					case <-exactStarted:
					case <-time.After(100 * time.Millisecond):
					}
					time.Sleep(25 * time.Millisecond)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"dist-tags": map[string]string{},
					"versions": map[string]any{
						"1.0.0": map[string]any{
							"name": "shared", "version": "1.0.0",
							"dist": map[string]any{"tarball": srvURL + "/t/range.tgz", "integrity": integrityOf(rangeTarball)},
						},
					},
				})
			case "/t/root.tgz":
				_, _ = w.Write(rootTarball)
			case "/t/a.tgz":
				_, _ = w.Write(aTarball)
			case "/t/b.tgz":
				_, _ = w.Write(bTarball)
			case "/t/exact.tgz":
				_, _ = w.Write(exactTarball)
			case "/t/range.tgz":
				_, _ = w.Write(rangeTarball)
			default:
				http.NotFound(w, r)
			}
		}))
		srv.Start()
		defer srv.Close()
		srvURL = srv.URL

		b := &NPMBuilder{Registry: srv.URL, HTTP: srv.Client()}
		var out bytes.Buffer
		res, err := b.Build(context.Background(), BuildRequest{
			Agent: "root", Version: "1.0.0", Platform: "linux-x64", Package: "root", Executable: "root",
		}, &out)
		if err != nil {
			t.Fatalf("exactFirst=%v: %v", exactFirst, err)
		}
		return res.SHA256, out.Bytes()
	}

	sha1, bytes1 := runWithOrder(true)
	sha2, bytes2 := runWithOrder(false)
	if sha1 != sha2 || !bytes.Equal(bytes1, bytes2) {
		t.Fatalf("mixed exact/range diamond output depended on HTTP timing: %s vs %s", sha1, sha2)
	}
}

func TestNPMResolveCacheExactEndpointIgnoresPrewarmedPackumentAndChecksIdentity(t *testing.T) {
	exactTarball := makeTarGz(t, []tarEntry{{name: "package/index.js", body: "exact-body"}})
	rangeTarball := makeTarGz(t, []tarEntry{{name: "package/index.js", body: "range-body"}})
	exactIntegrity := integrityOf(exactTarball)
	rangeIntegrity := integrityOf(rangeTarball)

	var (
		rangeHits atomic.Int32
		exactHits atomic.Int32
		srvURL    string
	)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/shared":
			rangeHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dist-tags": map[string]string{},
				"versions": map[string]any{
					"1.0.0": map[string]any{
						"name": "shared", "version": "1.0.0",
						"dist": map[string]any{"tarball": srvURL + "/t/range.tgz", "integrity": rangeIntegrity},
					},
				},
			})
		case "/shared/1.0.0":
			exactHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "shared", "version": "1.0.0",
				"dist": map[string]any{"tarball": srvURL + "/t/exact.tgz", "integrity": exactIntegrity},
			})
		case "/bad-exact":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dist-tags": map[string]string{},
				"versions": map[string]any{
					"1.0.0": map[string]any{
						"name": "bad-exact", "version": "1.0.0",
						"dist": map[string]any{"tarball": srvURL + "/t/range.tgz", "integrity": rangeIntegrity},
					},
				},
			})
		case "/bad-exact/1.0.0":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "bad-exact", "version": "9.9.9",
				"dist": map[string]any{"tarball": srvURL + "/t/exact.tgz", "integrity": exactIntegrity},
			})
		case "/bad-name":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dist-tags": map[string]string{},
				"versions": map[string]any{
					"1.0.0": map[string]any{
						"name": "bad-name", "version": "1.0.0",
						"dist": map[string]any{"tarball": srvURL + "/t/range.tgz", "integrity": rangeIntegrity},
					},
				},
			})
		case "/bad-name/1.0.0":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "wrong-pkg", "version": "1.0.0",
				"dist": map[string]any{"tarball": srvURL + "/t/exact.tgz", "integrity": exactIntegrity},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	srv.Start()
	defer srv.Close()
	srvURL = srv.URL

	b := &NPMBuilder{Registry: srv.URL, HTTP: srv.Client()}
	cache := newNPMResolveCache()

	rangeMeta, err := b.resolveWithCache(context.Background(), context.Background(), cache, "shared", "^1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if rangeMeta.Dist.Integrity != rangeIntegrity || rangeHits.Load() != 1 || exactHits.Load() != 0 {
		t.Fatalf("range resolve = (%+v, rangeHits=%d, exactHits=%d)", rangeMeta, rangeHits.Load(), exactHits.Load())
	}

	exactMeta, err := b.resolveWithCache(context.Background(), context.Background(), cache, "shared", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if exactHits.Load() != 1 {
		t.Fatalf("exact endpoint must be hit even when packument is prewarmed: exactHits=%d", exactHits.Load())
	}
	if exactMeta.Dist.Integrity != exactIntegrity || exactMeta.Dist.Tarball != srvURL+"/t/exact.tgz" {
		t.Fatalf("exact resolve returned packument metadata instead of exact endpoint: %+v", exactMeta)
	}

	if _, err := b.resolveWithCache(context.Background(), context.Background(), cache, "bad-exact", "^1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.resolveWithCache(context.Background(), context.Background(), cache, "bad-exact", "1.0.0"); err == nil || !strings.Contains(err.Error(), "npm registry returned") {
		t.Fatalf("mismatched exact version must be rejected even with prewarmed packument: err=%v", err)
	}
	if _, err := b.resolveWithCache(context.Background(), context.Background(), cache, "bad-name", "^1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.resolveWithCache(context.Background(), context.Background(), cache, "bad-name", "1.0.0"); err == nil || !strings.Contains(err.Error(), "npm registry returned") {
		t.Fatalf("mismatched exact name must be rejected even with prewarmed packument: err=%v", err)
	}
}

func TestNPMBuildBoundsBFSRequestsAgainstMaxPackages(t *testing.T) {
	var metadataReqs atomic.Int32
	r := &fakeRegistry{versions: map[string]map[string]map[string]any{}, tarballs: map[string][]byte{}, corrupt: map[string]bool{}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		metadataReqs.Add(1)
		r.serve(w, req)
	}))
	t.Cleanup(r.srv.Close)

	deps := map[string]string{}
	for i := range 500 {
		name := fmt.Sprintf("dep-%04d", i)
		deps[name] = "1.0.0"
		r.add(t, name, "1.0.0", nil, []tarEntry{{name: "package/index.js", body: name}})
	}
	r.add(t, "huge-root", "1.0.0", map[string]any{
		"bin":          "cli.js",
		"dependencies": deps,
	}, []tarEntry{{name: "package/cli.js", body: "ok", mode: 0o755}})

	b := &NPMBuilder{Registry: r.srv.URL, MaxPackages: 20}
	_, err := b.Build(context.Background(), BuildRequest{
		Agent: "huge", Version: "1.0.0", Platform: "linux-x64", Package: "huge-root", Executable: "huge-root",
	}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "more than 20 dependencies") {
		t.Fatalf("expected MaxPackages error, got %v", err)
	}
	gotReqs := metadataReqs.Load()
	if gotReqs > 25 {
		t.Fatalf("expected metadata requests tightly bounded near MaxPackages=20, got %d", gotReqs)
	}
}

type failingWriter struct {
	limit int
	n     int
	err   error
}

func (f *failingWriter) Write(p []byte) (int, error) {
	if f.n >= f.limit {
		return 0, f.err
	}
	f.n += len(p)
	return len(p), nil
}

func TestNPMBuildDiskSpillAndTempFileCleanup(t *testing.T) {
	incompressible := make([]byte, maxInMemTarballBytes+512*1024)
	if _, err := rand.Read(incompressible); err != nil {
		t.Fatal(err)
	}
	largeTarball := makeTarGz(t, []tarEntry{
		{name: "package/payload.bin", body: string(incompressible)},
	})
	if int64(len(largeTarball)) <= maxInMemTarballBytes {
		t.Fatalf("test fixture tarball size %d must exceed maxInMemTarballBytes %d", len(largeTarball), maxInMemTarballBytes)
	}
	rootTarball := makeTarGz(t, []tarEntry{
		{name: "package/cli.js", body: "#!/bin/sh\n", mode: 0o755},
	})
	malformedLarge := append([]byte(nil), incompressible...)

	assertZeroTempFiles := func(t *testing.T, spillDir string) {
		t.Helper()
		entries, err := os.ReadDir(spillDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Fatalf("leftover temp files in spillDir: %v", names)
		}
	}

	makeServer := func(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, srvURL string)) string {
		t.Helper()
		var srvURL string
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler(w, r, srvURL)
		}))
		srv.Start()
		t.Cleanup(srv.Close)
		srvURL = srv.URL
		return srvURL
	}

	t.Run("success", func(t *testing.T) {
		spillDir := t.TempDir()
		t.Setenv("TMPDIR", spillDir)
		srvURL := makeServer(t, func(w http.ResponseWriter, r *http.Request, base string) {
			switch r.URL.Path {
			case "/root/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "root", "version": "1.0.0", "bin": "cli.js",
					"dependencies": map[string]string{"large-dep": "1.0.0"},
					"dist":         map[string]any{"tarball": base + "/t/root.tgz", "integrity": integrityOf(rootTarball)},
				})
			case "/large-dep/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "large-dep", "version": "1.0.0",
					"dist": map[string]any{"tarball": base + "/t/large.tgz", "integrity": integrityOf(largeTarball)},
				})
			case "/t/root.tgz":
				_, _ = w.Write(rootTarball)
			case "/t/large.tgz":
				_, _ = w.Write(largeTarball)
			default:
				http.NotFound(w, r)
			}
		})
		b := &NPMBuilder{Registry: srvURL}
		res, err := b.Build(context.Background(), BuildRequest{
			Agent: "spill", Version: "1.0.0", Platform: "linux-x64", Package: "root", Executable: "root",
		}, io.Discard)
		if err != nil || len(res.Manifest.Sources) != 2 {
			t.Fatalf("spill build = (%+v, %v)", res, err)
		}
		assertZeroTempFiles(t, spillDir)
	})

	t.Run("integrity mismatch after spilling", func(t *testing.T) {
		spillDir := t.TempDir()
		t.Setenv("TMPDIR", spillDir)
		corrupted := append([]byte(nil), largeTarball...)
		corrupted[len(corrupted)-1] ^= 0xff
		srvURL := makeServer(t, func(w http.ResponseWriter, r *http.Request, base string) {
			switch r.URL.Path {
			case "/root/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "root", "version": "1.0.0", "bin": "cli.js",
					"dependencies": map[string]string{"large-dep": "1.0.0"},
					"dist":         map[string]any{"tarball": base + "/t/root.tgz", "integrity": integrityOf(rootTarball)},
				})
			case "/large-dep/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "large-dep", "version": "1.0.0",
					"dist": map[string]any{"tarball": base + "/t/large.tgz", "integrity": integrityOf(largeTarball)},
				})
			case "/t/root.tgz":
				_, _ = w.Write(rootTarball)
			case "/t/large.tgz":
				_, _ = w.Write(corrupted)
			default:
				http.NotFound(w, r)
			}
		})
		b := &NPMBuilder{Registry: srvURL}
		_, err := b.Build(context.Background(), BuildRequest{
			Agent: "spill", Version: "1.0.0", Platform: "linux-x64", Package: "root", Executable: "root",
		}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "integrity mismatch") {
			t.Fatalf("want integrity mismatch, got %v", err)
		}
		assertZeroTempFiles(t, spillDir)
	})

	t.Run("canceled download mid-spill", func(t *testing.T) {
		spillDir := t.TempDir()
		t.Setenv("TMPDIR", spillDir)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		srvURL := makeServer(t, func(w http.ResponseWriter, r *http.Request, base string) {
			switch r.URL.Path {
			case "/root/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "root", "version": "1.0.0", "bin": "cli.js",
					"dependencies": map[string]string{"large-dep": "1.0.0"},
					"dist":         map[string]any{"tarball": base + "/t/root.tgz", "integrity": integrityOf(rootTarball)},
				})
			case "/large-dep/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "large-dep", "version": "1.0.0",
					"dist": map[string]any{"tarball": base + "/t/large.tgz", "integrity": integrityOf(largeTarball)},
				})
			case "/t/root.tgz":
				_, _ = w.Write(rootTarball)
			case "/t/large.tgz":
				flusher, _ := w.(http.Flusher)
				_, _ = w.Write(largeTarball[:maxInMemTarballBytes+64*1024])
				if flusher != nil {
					flusher.Flush()
				}
				deadline := time.Now().Add(time.Second)
				for time.Now().Before(deadline) {
					if entries, err := os.ReadDir(spillDir); err == nil && len(entries) > 0 {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				cancel()
				<-r.Context().Done()
			default:
				http.NotFound(w, r)
			}
		})
		b := &NPMBuilder{Registry: srvURL}
		if _, err := b.Build(ctx, BuildRequest{
			Agent: "spill", Version: "1.0.0", Platform: "linux-x64", Package: "root", Executable: "root",
		}, io.Discard); err == nil {
			t.Fatal("expected cancellation error")
		}
		assertZeroTempFiles(t, spillDir)
	})

	t.Run("malformed archive after spilling", func(t *testing.T) {
		spillDir := t.TempDir()
		t.Setenv("TMPDIR", spillDir)
		srvURL := makeServer(t, func(w http.ResponseWriter, r *http.Request, base string) {
			switch r.URL.Path {
			case "/root/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "root", "version": "1.0.0", "bin": "cli.js",
					"dependencies": map[string]string{"large-dep": "1.0.0"},
					"dist":         map[string]any{"tarball": base + "/t/root.tgz", "integrity": integrityOf(rootTarball)},
				})
			case "/large-dep/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "large-dep", "version": "1.0.0",
					"dist": map[string]any{"tarball": base + "/t/bad.tgz", "integrity": integrityOf(malformedLarge)},
				})
			case "/t/root.tgz":
				_, _ = w.Write(rootTarball)
			case "/t/bad.tgz":
				_, _ = w.Write(malformedLarge)
			default:
				http.NotFound(w, r)
			}
		})
		b := &NPMBuilder{Registry: srvURL}
		_, err := b.Build(context.Background(), BuildRequest{
			Agent: "spill", Version: "1.0.0", Platform: "linux-x64", Package: "root", Executable: "root",
		}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "read gzip") {
			t.Fatalf("want read gzip error, got %v", err)
		}
		assertZeroTempFiles(t, spillDir)
	})

	t.Run("output writer failure cleans up spilled file", func(t *testing.T) {
		spillDir := t.TempDir()
		t.Setenv("TMPDIR", spillDir)
		srvURL := makeServer(t, func(w http.ResponseWriter, r *http.Request, base string) {
			switch r.URL.Path {
			case "/root/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "root", "version": "1.0.0", "bin": "cli.js",
					"dependencies": map[string]string{"large-dep": "1.0.0"},
					"dist":         map[string]any{"tarball": base + "/t/root.tgz", "integrity": integrityOf(rootTarball)},
				})
			case "/large-dep/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "large-dep", "version": "1.0.0",
					"dist": map[string]any{"tarball": base + "/t/large.tgz", "integrity": integrityOf(largeTarball)},
				})
			case "/t/root.tgz":
				_, _ = w.Write(rootTarball)
			case "/t/large.tgz":
				_, _ = w.Write(largeTarball)
			default:
				http.NotFound(w, r)
			}
		})
		writeErr := errors.New("disk full")
		b := &NPMBuilder{Registry: srvURL}
		_, err := b.Build(context.Background(), BuildRequest{
			Agent: "spill", Version: "1.0.0", Platform: "linux-x64", Package: "root", Executable: "root",
		}, &failingWriter{limit: 1024, err: writeErr})
		if !errors.Is(err, writeErr) {
			t.Fatalf("want writeErr, got %v", err)
		}
		assertZeroTempFiles(t, spillDir)
	})

	t.Run("prefetched spilled sibling cleaned up when earlier package fails", func(t *testing.T) {
		spillDir := t.TempDir()
		t.Setenv("TMPDIR", spillDir)
		siblingServed := make(chan struct{}, 1)
		srvURL := makeServer(t, func(w http.ResponseWriter, r *http.Request, base string) {
			switch r.URL.Path {
			case "/root/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "root", "version": "1.0.0", "bin": "cli.js",
					"dependencies": map[string]string{"a-bad": "1.0.0", "z-large": "1.0.0"},
					"dist":         map[string]any{"tarball": base + "/t/root.tgz", "integrity": integrityOf(rootTarball)},
				})
			case "/a-bad/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "a-bad", "version": "1.0.0",
					"dist": map[string]any{"tarball": base + "/t/a-bad.tgz", "integrity": integrityOf([]byte("not-gzip"))},
				})
			case "/z-large/1.0.0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "z-large", "version": "1.0.0",
					"dist": map[string]any{"tarball": base + "/t/z-large.tgz", "integrity": integrityOf(largeTarball)},
				})
			case "/t/root.tgz":
				_, _ = w.Write(rootTarball)
			case "/t/z-large.tgz":
				_, _ = w.Write(largeTarball)
				select {
				case siblingServed <- struct{}{}:
				default:
				}
			case "/t/a-bad.tgz":
				select {
				case <-siblingServed:
				case <-time.After(time.Second):
				}
				time.Sleep(25 * time.Millisecond)
				_, _ = w.Write([]byte("not-gzip"))
			default:
				http.NotFound(w, r)
			}
		})
		b := &NPMBuilder{Registry: srvURL}
		_, err := b.Build(context.Background(), BuildRequest{
			Agent: "spill", Version: "1.0.0", Platform: "linux-x64", Package: "root", Executable: "root",
		}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "read gzip") {
			t.Fatalf("want read gzip error from a-bad, got %v", err)
		}
		assertZeroTempFiles(t, spillDir)
	})
}
