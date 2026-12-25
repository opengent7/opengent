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
		canceledSlow := make(chan struct{}, 4)
		r := &fakeRegistry{versions: map[string]map[string]map[string]any{}, tarballs: map[string][]byte{}, corrupt: map[string]bool{}}
		r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p := req.URL.EscapedPath()
			switch {
			case strings.HasPrefix(p, "/slow-dep"):
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				select {
				case <-req.Context().Done():
					canceledSlow <- struct{}{}
					return
				case <-timer.C:
				}
			case strings.HasPrefix(p, "/broken-dep"):
				time.Sleep(15 * time.Millisecond)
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
		if elapsed > time.Second {
			t.Fatalf("slow sibling resolve was not canceled promptly: elapsed=%v", elapsed)
		}
		select {
		case <-canceledSlow:
		case <-time.After(time.Second):
			t.Fatal("expected slow sibling HTTP request to observe context cancellation")
		}
	})

	t.Run("tarball integrity failure cancels slow sibling downloads", func(t *testing.T) {
		canceledSlow := make(chan struct{}, 4)
		r := &fakeRegistry{versions: map[string]map[string]map[string]any{}, tarballs: map[string][]byte{}, corrupt: map[string]bool{}}
		r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p := req.URL.EscapedPath()
			if strings.Contains(p, "/-/tarball/slow-pkg") {
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				select {
				case <-req.Context().Done():
					canceledSlow <- struct{}{}
					return
				case <-timer.C:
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
		if elapsed > time.Second {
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
