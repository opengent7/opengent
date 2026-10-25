package nodeagent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func packageTarball(t *testing.T, agent, version, platform string) ([]byte, string) {
	t.Helper()
	m, _ := json.Marshal(agentartifact.Manifest{Format: agentartifact.Format, Agent: agent, Version: version, Platform: platform, Entry: "bin/cli"})
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct {
		name string
		mode int64
		body string
	}{{agentartifact.ManifestName, 0o644, string(m)}, {"bin/cli", 0o755, "#!/bin/sh\necho " + version + "\n"}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestPackageCachePrepare(t *testing.T) {
	good, goodSHA := packageTarball(t, "claude-code", "2.1.300", nodePlatform())
	other, otherSHA := packageTarball(t, "codex", "0.162.1", nodePlatform())
	slow, slowSHA := packageTarball(t, "opencode", "1.0.0", nodePlatform())
	release := make(chan struct{})
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		switch r.URL.Path {
		case "/good":
			_, _ = w.Write(good)
		case "/tampered":
			_, _ = w.Write(append(append([]byte{}, other...), 0))
		case "/slow":
			<-release
			_, _ = w.Write(slow)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	c := &PackageCache{Dir: dir, Logger: slog.New(slog.DiscardHandler), Wait: 300 * time.Millisecond}
	file := func(path, sha string, size int) []*tunnelv1.AgentPackageFile {
		return []*tunnelv1.AgentPackageFile{
			{Platform: nodePlatform(), Sha256: sha, SizeBytes: int64(size), Url: srv.URL + path},
			{Platform: "linux-other", Sha256: strings.Repeat("0", 64), Url: srv.URL + "/missing"},
		}
	}
	pkgs := []*tunnelv1.AgentPackage{
		{Agent: "claude-code", Version: "2.1.300", Files: file("/good", goodSHA, len(good))},
		{Agent: "codex", Version: "0.162.1", Files: file("/tampered", otherSHA, 0)},
		{Agent: "opencode", Version: "1.0.0", Files: file("/slow", slowSHA, len(slow))},
		{Agent: "cursor", Version: "1.0.0", Files: []*tunnelv1.AgentPackageFile{{Platform: "linux-other", Sha256: goodSHA, Url: srv.URL + "/good"}}},
		{Agent: "bad", Version: "1.0.0", Files: []*tunnelv1.AgentPackageFile{{Platform: nodePlatform(), Sha256: "nothex", Url: srv.URL + "/good"}}},
	}
	mounts := c.Prepare(context.Background(), pkgs)
	if len(mounts) != 1 || mounts[0].Agent != "claude-code" || mounts[0].SHA256 != goodSHA {
		t.Fatalf("mounts: %+v", mounts)
	}
	b, err := os.ReadFile(filepath.Join(dir, goodSHA, agentartifact.EntryLink)) //nolint:gosec // 测试临时目录
	if err != nil || !strings.Contains(string(b), "2.1.300") {
		t.Fatalf("cached entry: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, otherSHA)); !os.IsNotExist(err) {
		t.Fatalf("tampered package cached: %v", err)
	}

	// 超时的下载在后台继续，下次 Prepare 直接使用缓存。
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, slowSHA)); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("slow package was not cached in the background")
		}
		time.Sleep(20 * time.Millisecond)
	}
	before := downloads.Load()
	mounts = c.Prepare(context.Background(), pkgs[:1])
	mounts = append(mounts, c.Prepare(context.Background(), pkgs[2:3])...)
	if len(mounts) != 2 || downloads.Load() != before {
		t.Fatalf("cached mounts: %+v, downloads %d → %d", mounts, before, downloads.Load())
	}

	// 回收：被容器引用的保留，未使用超过期限的删除，没有过期的保留。
	if removed := c.Sweep(nil, time.Hour, time.Now().Add(48*time.Hour)); removed != nil {
		t.Fatalf("sweep without container list removed %v", removed)
	}
	removed := c.Sweep(map[string]bool{goodSHA: true}, time.Hour, time.Now().Add(48*time.Hour))
	if len(removed) != 1 || removed[0] != slowSHA {
		t.Fatalf("removed: %v", removed)
	}
	if removed := c.Sweep(map[string]bool{}, 72*time.Hour, time.Now().Add(48*time.Hour)); len(removed) != 0 {
		t.Fatalf("recent package removed: %v", removed)
	}
}

// 第 272 项：下载有连接与响应头上限，对象存储丢包或不响应时尽快失败（本次使用镜像中的 CLI），而不是等 TCP 连接超时。
func TestPackageCacheDownloadTimeouts(t *testing.T) {
	tr := (&PackageCache{}).transport()
	if tr.TLSHandshakeTimeout != defaultPackageConnectTimeout || tr.ResponseHeaderTimeout != defaultPackageHeaderTimeout || tr.Proxy == nil {
		t.Fatalf("default transport: tls=%s header=%s", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
	}
	tr = (&PackageCache{ConnectTimeout: time.Second, HeaderTimeout: 2 * time.Second}).transport()
	if tr.TLSHandshakeTimeout != time.Second || tr.ResponseHeaderTimeout != 2*time.Second {
		t.Fatalf("configured transport: tls=%s header=%s", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
	}

	// 服务端接受连接但不返回响应头：在 HeaderTimeout 后失败，Prepare 不挂载（远早于 Wait）。
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	_, sha := packageTarball(t, "claude-code", "2.1.300", nodePlatform())
	c := &PackageCache{
		Dir: t.TempDir(), Logger: slog.New(slog.DiscardHandler), Wait: time.Minute,
		ConnectTimeout: 200 * time.Millisecond, HeaderTimeout: 300 * time.Millisecond,
	}
	start := time.Now()
	mounts := c.Prepare(context.Background(), []*tunnelv1.AgentPackage{{Agent: "claude-code", Version: "2.1.300", Files: []*tunnelv1.AgentPackageFile{
		{Platform: nodePlatform(), Sha256: sha, Url: srv.URL + "/stalled"},
	}}})
	if len(mounts) != 0 {
		t.Fatalf("stalled download mounted: %+v", mounts)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("stalled download took %s", d)
	}

	// 连接不上（TEST-NET 地址，通常被丢弃）：在 ConnectTimeout 左右失败。没有网络时立即失败，同样满足上限。
	start = time.Now()
	err := c.download(context.Background(), "http://192.0.2.1:9/pkg", filepath.Join(t.TempDir(), "p"), sha, 0)
	if err == nil {
		t.Fatal("download from an unroutable address succeeded")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("connect to an unroutable address took %s: %v", d, err)
	}
}
