package systemd

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestConcurrentPullPreservesPublishedRootfs(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var enabled atomic.Bool
	var downloads atomic.Int32
	arrived := make(chan struct{}, 2)
	gates := []chan struct{}{make(chan struct{}), make(chan struct{})}
	ref, _ := runtimeRegistry(t, func(r *http.Request) {
		if !enabled.Load() || r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/blobs/") {
			return
		}
		i := int(downloads.Add(1)) - 1
		if i >= len(gates) {
			return
		}
		arrived <- struct{}{}
		select {
		case <-gates[i]:
		case <-ctx.Done():
		}
	})
	enabled.Store(true)
	dir := t.TempDir()
	type result struct {
		root string
		err  error
	}
	done := make(chan result, 2)
	for range 2 {
		go func() { root, err := pullRootfs(ctx, dir, ref, "", nil); done <- result{root, err} }()
	}
	for range 2 {
		select {
		case <-arrived:
		case <-ctx.Done():
			t.Fatal("concurrent layer downloads did not arrive")
		}
	}
	close(gates[0])
	first := <-done
	if first.err != nil {
		t.Fatal(first.err)
	}
	before, err := os.Stat(first.root)
	if err != nil {
		t.Fatal(err)
	}
	close(gates[1])
	second := <-done
	if second.err != nil {
		t.Fatal(second.err)
	}
	after, err := os.Stat(second.root)
	if err != nil {
		t.Fatal(err)
	}
	if first.root != second.root || !os.SameFile(before, after) {
		t.Fatal("concurrent pull replaced the published rootfs")
	}
	contents, err := os.ReadFile(filepath.Join(first.root, "marker"))
	if err != nil || string(contents) != "runtime" {
		t.Fatalf("published image content: %q, %v", contents, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temporary extraction directories remain: %v", entries)
	}
}

func TestPullDoesNotRemoveAnIncompleteExistingDirectory(t *testing.T) {
	t.Parallel()
	ref, digest := runtimeRegistry(t, nil)
	dir := t.TempDir()
	final := filepath.Join(dir, rootfsName(digest))
	if err := os.MkdirAll(final, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(final, "unrecognized-data")
	if err := os.WriteFile(sentinel, []byte("retain"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pullRootfs(t.Context(), dir, ref, "", nil); err == nil {
		t.Fatal("incomplete destination must not be overwritten")
	}
	contents, err := os.ReadFile(sentinel) //nolint:gosec // 测试临时目录内的固定文件
	if err != nil || string(contents) != "retain" {
		t.Fatalf("existing data changed: %q, %v", contents, err)
	}
}

func runtimeRegistry(t *testing.T, beforeRequest func(*http.Request)) (ref, digest string) {
	t.Helper()
	tarBytes := tarOf(t, []tar.Header{{Name: "marker", Mode: 0o644}}, map[string]string{"marker": "runtime"}).Bytes()
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(tarBytes)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if beforeRequest != nil {
			beforeRequest(r)
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	r, err := name.ParseReference(strings.TrimPrefix(srv.URL, "http://")+"/runtime:test", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r, img, remote.WithContext(t.Context())); err != nil {
		t.Fatal(err)
	}
	return r.Name(), hash.String()
}

func TestPullRootfsUsesRegistryToken(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	auths := map[string]bool{}
	ref, _ := runtimeRegistry(t, func(r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v2/runtime/") {
			mu.Lock()
			auths[r.Header.Get("Authorization")] = true
			mu.Unlock()
		}
	})
	if _, err := pullRootfs(t.Context(), t.TempDir(), ref, "tok-123", nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(auths) != 1 || !auths["Bearer tok-123"] {
		t.Fatalf("authorization headers with token: %v", auths)
	}
	auths = map[string]bool{}
	mu.Unlock()
	if _, err := pullRootfs(t.Context(), t.TempDir(), ref, "", nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(auths) != 1 || !auths[""] {
		t.Fatalf("authorization headers without token: %v", auths)
	}
}

func TestPullRootfsPinnedDigestReusesLocalRootfsWithoutNetwork(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	ref, digest := runtimeRegistry(t, func(*http.Request) {
		requests.Add(1)
	})
	dir := t.TempDir()
	root1, err := pullRootfs(t.Context(), dir, ref, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	afterInitial := requests.Load()
	if afterInitial == 0 {
		t.Fatal("initial pull did not hit registry")
	}

	pinnedRef := strings.TrimSuffix(ref, ":test") + "@" + digest
	root2, err := pullRootfs(t.Context(), dir, pinnedRef, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if root2 != root1 {
		t.Fatalf("cached rootfs = %q, want %q", root2, root1)
	}
	if got := requests.Load(); got != afterInitial {
		t.Fatalf("pinned digest cache hit made %d extra registry requests", got-afterInitial)
	}

	incompleteDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(incompleteDir, rootfsName(digest)), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := pullRootfs(t.Context(), incompleteDir, pinnedRef, "", nil); err == nil {
		t.Fatal("unverified directory must not satisfy pinned digest fast path")
	}

	beforeAuthPull := requests.Load()
	if _, err := pullRootfs(t.Context(), dir, pinnedRef, "tenant-token", nil); err != nil {
		t.Fatal(err)
	}
	if requests.Load() == beforeAuthPull {
		t.Fatal("authenticated custom image pull skipped remote authorization check")
	}
}

func TestPullRootfsMultiArchIndexUsesLocalCacheWithoutNetwork(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	tarBytes := tarOf(t, []tar.Header{{Name: "marker", Mode: 0o644}}, map[string]string{"marker": "multiarch"}).Bytes()
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(tarBytes)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	hostImg, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	otherArch := "arm64"
	if runtime.GOARCH == "arm64" {
		otherArch = "amd64"
	}
	idx := mutate.IndexMediaType(mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: hostImg, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: runtime.GOARCH}}},
		mutate.IndexAddendum{Add: empty.Image, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: otherArch}}},
	), types.OCIImageIndex)
	idxDigest, err := idx.Digest()
	if err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	tagRef, err := name.ParseReference(host+"/runtime:multi", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(tagRef, idx, remote.WithContext(t.Context())); err != nil {
		t.Fatal(err)
	}

	pinnedIndexRef := host + "/runtime@" + idxDigest.String()
	dir := t.TempDir()
	root1, err := pullRootfs(t.Context(), dir, pinnedIndexRef, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	afterFirst := requests.Load()
	root2, err := pullRootfs(t.Context(), dir, pinnedIndexRef, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if root2 != root1 {
		t.Fatalf("cached multi-arch rootfs = %q, want %q", root2, root1)
	}
	if got := requests.Load(); got != afterFirst {
		t.Fatalf("second multi-arch index pull made %d extra registry requests", got-afterFirst)
	}
}
