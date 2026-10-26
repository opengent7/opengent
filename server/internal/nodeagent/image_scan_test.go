package nodeagent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/opengent7/opengent/server/internal/imagebuild"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type dialTimeout struct{}

func (dialTimeout) Error() string { return "i/o timeout" }
func (dialTimeout) Timeout() bool { return true }

// unreachableTransport 让 unreachable 主机的连接超时，其余请求照常转发。
type unreachableTransport struct{ host string }

func (u unreachableTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() == u.host {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: dialTimeout{}}
	}
	return http.DefaultTransport.RoundTrip(r)
}

func pushTestScanDB(t *testing.T, host string) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	meta, _ := json.Marshal(imagebuild.ScanDBMeta{UpdatedAt: time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC), NextUpdate: time.Now().Add(time.Hour)})
	for n, c := range map[string][]byte{"trivy.db": []byte("db"), "metadata.json": meta} {
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(c)
	}
	_ = tw.Close()
	_ = gz.Close()
	b := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil })
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, l)
	if err != nil {
		t.Fatal(err)
	}
	repo := host + "/opengent/platform/trivy-db:2"
	tag, _ := name.NewTag(repo)
	if err := remote.Write(tag, img); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestEnsureScanDBRecordsFallbackReason(t *testing.T) {
	srv := httptest.NewServer(ggcrregistry.New(ggcrregistry.Logger(stdlog.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	good := pushTestScanDB(t, strings.TrimPrefix(srv.URL, "http://"))
	const mirror = "mirror.example.invalid/aquasec/trivy-db:2"
	const token = "db-token-0123456789abcdef"

	var logs bytes.Buffer
	r := &buildRunner{
		opts:   BuildOptions{WorkDir: t.TempDir(), Transport: unreachableTransport{host: "mirror.example.invalid"}},
		logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	var buildLog bytes.Buffer
	auth := &tunnelv1.RegistryAuth{Server: "mirror.example.invalid", Token: token}
	dir, meta, err := r.ensureScanDB(context.Background(), "cib_fb", vulnDB, []string{mirror, good}, auth, &buildLog)
	if err != nil || dir != filepath.Join(r.opts.WorkDir, "trivy", "db") || meta.UpdatedAt.IsZero() {
		t.Fatalf("ensureScanDB: dir=%q meta=%+v err=%v", dir, meta, err)
	}
	// 构建日志说明第一个来源为什么失败、接着用哪个来源。
	want := "[scan] could not download the db vulnerability database from " + mirror + " (timeout): "
	if out := buildLog.String(); !strings.Contains(out, want) || !strings.Contains(out, "; trying "+good+"\n") {
		t.Fatalf("build log lacks the fallback reason:\n%s", out)
	}
	// Node Agent 记录结构化 Warn；令牌不出现在任何日志中。
	got := logs.String()
	for _, w := range []string{"level=WARN", `msg="vulnerability database source unavailable"`, "build_id=cib_fb", "kind=db", "repo=" + mirror, "reason=timeout", "next=" + good} {
		if !strings.Contains(got, w) {
			t.Errorf("server log lacks %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, token) || strings.Contains(buildLog.String(), token) {
		t.Fatal("token leaked")
	}
}
