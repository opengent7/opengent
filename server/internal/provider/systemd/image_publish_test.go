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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// 两个实例均通过缓存检查后，按顺序完成下载：第二个不得替换第一个已挂载的目录。
func TestConcurrentPullPreservesPublishedRootfs(t *testing.T) {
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

// runtimeRegistry supplies a local OCI image; beforeRequest can coordinate concurrent layer reads.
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

// 控制面签发的仓库令牌直接作为 Bearer 发送（不经 token 接口换取，也不使用节点的默认凭据）；没有令牌时不带认证头。
func TestPullRootfsUsesRegistryToken(t *testing.T) {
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
