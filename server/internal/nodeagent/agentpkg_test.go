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
	"sync"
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
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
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
	defer closeRelease()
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
	mounts := c.Prepare(context.Background(), pkgs, PrepareOptions{})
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

	closeRelease()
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
	mounts = c.Prepare(context.Background(), pkgs[:1], PrepareOptions{})
	mounts = append(mounts, c.Prepare(context.Background(), pkgs[2:3], PrepareOptions{})...)
	if len(mounts) != 2 || downloads.Load() != before {
		t.Fatalf("cached mounts: %+v, downloads %d → %d", mounts, before, downloads.Load())
	}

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

func TestPackageCacheDownloadTimeouts(t *testing.T) {
	t.Parallel()
	tr := (&PackageCache{}).transport()
	if tr.TLSHandshakeTimeout != defaultPackageConnectTimeout || tr.ResponseHeaderTimeout != defaultPackageHeaderTimeout || tr.Proxy == nil {
		t.Fatalf("default transport: tls=%s header=%s", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
	}
	tr = (&PackageCache{ConnectTimeout: time.Second, HeaderTimeout: 2 * time.Second}).transport()
	if tr.TLSHandshakeTimeout != time.Second || tr.ResponseHeaderTimeout != 2*time.Second {
		t.Fatalf("configured transport: tls=%s header=%s", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
	}

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	_, sha := packageTarball(t, "claude-code", "2.1.300", nodePlatform())
	c := &PackageCache{
		Dir: t.TempDir(), Logger: slog.New(slog.DiscardHandler), Wait: time.Minute,
		ConnectTimeout: 60 * time.Millisecond, HeaderTimeout: 80 * time.Millisecond,
	}
	start := time.Now()
	mounts := c.Prepare(context.Background(), []*tunnelv1.AgentPackage{{Agent: "claude-code", Version: "2.1.300", Files: []*tunnelv1.AgentPackageFile{
		{Platform: nodePlatform(), Sha256: sha, Url: srv.URL + "/stalled"},
	}}}, PrepareOptions{})
	if len(mounts) != 0 {
		t.Fatalf("stalled download mounted: %+v", mounts)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("stalled download took %s", d)
	}

	start = time.Now()
	err := c.download(context.Background(), "http://192.0.2.1:9/pkg", filepath.Join(t.TempDir(), "p"), sha, 0)
	if err == nil {
		t.Fatal("download from an unroutable address succeeded")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("connect to an unroutable address took %s: %v", d, err)
	}
}

func TestPackageCachePrepareWaitModes(t *testing.T) {
	t.Parallel()
	tarball, sha := packageTarball(t, "claude-code", "2.1.300", nodePlatform())
	delay := make(chan struct{})
	var delayOnce sync.Once
	closeDelay := func() { delayOnce.Do(func() { close(delay) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-delay
		_, _ = w.Write(tarball)
	}))
	defer srv.Close()
	defer closeDelay()
	pkgs := []*tunnelv1.AgentPackage{{Agent: "claude-code", Version: "2.1.300", Files: []*tunnelv1.AgentPackageFile{
		{Platform: nodePlatform(), Sha256: sha, SizeBytes: int64(len(tarball)), Url: srv.URL + "/p"},
	}}}

	c := &PackageCache{Dir: t.TempDir(), Logger: slog.New(slog.DiscardHandler), Wait: time.Minute}
	start := time.Now()
	if m := c.Prepare(context.Background(), pkgs, PrepareOptions{Wait: PackageWaitNever}); len(m) != 0 || time.Since(start) > 2*time.Second {
		t.Fatalf("never: %+v after %s", m, time.Since(start))
	}
	closeDelay()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if m := c.Prepare(context.Background(), pkgs, PrepareOptions{Wait: PackageWaitNever}); len(m) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never: cached package not mounted on the next start")
		}
		time.Sleep(20 * time.Millisecond)
	}

	slow := make(chan struct{})
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-slow:
		case <-time.After(150 * time.Millisecond):
		}
		_, _ = w.Write(tarball)
	}))
	defer srv2.Close()
	defer close(slow)
	pkgs[0].Files[0].Url = srv2.URL + "/p"
	c = &PackageCache{Dir: t.TempDir(), Logger: slog.New(slog.DiscardHandler), Wait: 10 * time.Millisecond}
	if m := c.Prepare(context.Background(), pkgs, PrepareOptions{Wait: PackageWaitBounded, WaitSeconds: 5}); len(m) != 1 {
		t.Fatalf("bounded 5s: %+v", m)
	}
	c = &PackageCache{Dir: t.TempDir(), Logger: slog.New(slog.DiscardHandler), Wait: 10 * time.Millisecond}
	if m := c.Prepare(context.Background(), pkgs, PrepareOptions{Wait: PackageWaitAlways}); len(m) != 1 {
		t.Fatalf("always: %+v", m)
	}
	c = &PackageCache{Dir: t.TempDir(), Logger: slog.New(slog.DiscardHandler), Wait: 10 * time.Millisecond}
	if m := c.Prepare(context.Background(), pkgs, PrepareOptions{}); len(m) != 0 {
		t.Fatalf("default wait: %+v", m)
	}
	waitCached(t, c, pkgs)
}

func waitCached(t *testing.T, c *PackageCache, pkgs []*tunnelv1.AgentPackage) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(c.Prepare(context.Background(), pkgs, PrepareOptions{Wait: PackageWaitNever})) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("background download did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPackageCacheReverify(t *testing.T) {
	tarball, sha := packageTarball(t, "claude-code", "2.1.300", nodePlatform())
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		_, _ = w.Write(tarball)
	}))
	defer srv.Close()
	pkgs := []*tunnelv1.AgentPackage{{Agent: "claude-code", Version: "2.1.300", Files: []*tunnelv1.AgentPackageFile{
		{Platform: nodePlatform(), Sha256: sha, SizeBytes: int64(len(tarball)), Url: srv.URL + "/p"},
	}}}
	dir := t.TempDir()
	c := &PackageCache{Dir: dir, Logger: slog.New(slog.DiscardHandler), Wait: 5 * time.Second}
	if m := c.Prepare(context.Background(), pkgs, PrepareOptions{}); len(m) != 1 {
		t.Fatalf("first prepare: %+v", m)
	}
	if _, err := os.Stat(filepath.Join(dir, sha+treeSuffix)); err != nil {
		t.Fatalf("digest not recorded: %v", err)
	}
	entry := filepath.Join(dir, sha, "bin", "cli")
	if err := os.WriteFile(entry, []byte("#!/bin/sh\necho tampered\n"), 0o755); err != nil { //nolint:gosec // 测试临时目录
		t.Fatal(err)
	}
	if m := c.Prepare(context.Background(), pkgs, PrepareOptions{}); len(m) != 1 || downloads.Load() != 1 {
		t.Fatalf("default reuse: %+v downloads=%d", m, downloads.Load())
	}
	c.Reverify = true
	if m := c.Prepare(context.Background(), pkgs, PrepareOptions{}); len(m) != 1 || downloads.Load() != 2 {
		t.Fatalf("reverify: %+v downloads=%d", m, downloads.Load())
	}
	b, err := os.ReadFile(entry) //nolint:gosec // 测试临时目录
	if err != nil || !strings.Contains(string(b), "2.1.300") {
		t.Fatalf("restored entry: %q %v", b, err)
	}
	if m := c.Prepare(context.Background(), pkgs, PrepareOptions{}); len(m) != 1 || downloads.Load() != 2 {
		t.Fatalf("verified reuse: %+v downloads=%d", m, downloads.Load())
	}
	if err := os.Remove(filepath.Join(dir, sha+treeSuffix)); err != nil {
		t.Fatal(err)
	}
	if m := c.Prepare(context.Background(), pkgs, PrepareOptions{}); len(m) != 1 || downloads.Load() != 3 {
		t.Fatalf("missing digest: %+v downloads=%d", m, downloads.Load())
	}
}
