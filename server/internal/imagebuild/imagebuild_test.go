package imagebuild

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	pullToken = "pull-token-0123456789abcdef"
	pushToken = "push-token-0123456789abcdef"
)

// testRegistry 是记录 Authorization 头的内存仓库。
type testRegistry struct {
	host string
	auth sync.Map
}

func newTestRegistry(t *testing.T) *testRegistry {
	t.Helper()
	r := &testRegistry{}
	reg := ggcrregistry.New(ggcrregistry.Logger(stdlog.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if h := req.Header.Get("Authorization"); h != "" {
			r.auth.Store(h, true)
		}
		reg.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.host = strings.TrimPrefix(srv.URL, "http://")
	return r
}

// pushBase 推送一个两层的基础镜像（linux/amd64），返回按 digest 的引用。
func (r *testRegistry) pushBase(t *testing.T) (string, v1.Image) {
	t.Helper()
	img, err := random.Image(1024, 2)
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := name.NewTag(r.host + "/opengent/platform/runtime:v1")
	if err := remote.Write(tag, img); err != nil {
		t.Fatal(err)
	}
	d, _ := img.Digest()
	return r.host + "/opengent/platform/runtime@" + d.String(), img
}

var testSpec = domain.CustomImageSpec{
	Version: 1, Apt: []string{"postgresql-client"}, Env: map[string]string{"JAVA_HOME": "/usr/lib/jvm/java"},
	Files: []domain.CustomImageFile{{Path: "/etc/pip.conf", Mode: "0640", Content: "[global]\n"}},
}

func specInput(t *testing.T) ([]byte, string) {
	t.Helper()
	r, _, err := domain.RenderCustomImage(testSpec)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(r.Dockerfile))
	raw, _ := json.Marshal(testSpec)
	return raw, hex.EncodeToString(sum[:])
}

func TestRenderContext(t *testing.T) {
	raw, sum := specInput(t)
	dir := t.TempDir()
	if err := RenderContext(raw, sum, dir); err != nil {
		t.Fatal(err)
	}
	df, _ := os.ReadFile(filepath.Join(dir, "Dockerfile")) //nolint:gosec // 测试临时目录
	if !strings.Contains(string(df), "FROM base") || !strings.Contains(string(df), "'postgresql-client'") {
		t.Fatalf("Dockerfile: %s", df)
	}
	if st, err := os.Stat(filepath.Join(dir, "files", "etc", "pip.conf")); err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("spec file: %v %v", st, err)
	}
	var f *Failure
	if err := RenderContext(raw, strings.Repeat("0", 64), t.TempDir()); !errors.As(err, &f) || f.Code != domain.BuildErrPrepareFailed {
		t.Fatalf("digest mismatch: %v", err)
	}
	if err := RenderContext([]byte(`{"version":1,"bogus":1}`), sum, t.TempDir()); !errors.As(err, &f) || f.Code != domain.BuildErrPrepareFailed {
		t.Fatalf("invalid spec: %v", err)
	}
}

func TestExtractOCILayoutRejectsUnexpectedEntries(t *testing.T) {
	for name, h := range map[string]tar.Header{
		"path traversal": {Name: "../evil", Typeflag: tar.TypeReg},
		"symlink":        {Name: "index.json", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		"other file":     {Name: "blobs/sha256/short", Typeflag: tar.TypeReg},
		"device":         {Name: "oci-layout", Typeflag: tar.TypeChar},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			tw := tar.NewWriter(&buf)
			_ = tw.WriteHeader(&h)
			_ = tw.Close()
			if err := ExtractOCILayout(&buf, t.TempDir(), 0); err == nil {
				t.Fatal("must reject")
			}
		})
	}
}

// connectProxy 是只支持 CONNECT 的测试代理（与出站代理相同），记录请求的目标。
func connectProxy(t *testing.T, deny string) (string, *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var n atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				if req.Method != http.MethodConnect {
					_, _ = io.WriteString(c, "HTTP/1.1 405 Method Not Allowed\r\n\r\n")
					return
				}
				n.Add(1)
				if req.Host == deny {
					_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\n\r\n")
					return
				}
				up, err := net.Dial("tcp", req.Host)
				if err != nil {
					return
				}
				defer func() { _ = up.Close() }()
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
				go func() { _, _ = io.Copy(up, br) }()
				_, _ = io.Copy(c, up)
			}()
		}
	}()
	return l.Addr().String(), &n
}

func TestRegistryThroughConnectProxy(t *testing.T) {
	reg := newTestRegistry(t)
	base, _ := reg.pushBase(t)
	proxy, n := connectProxy(t, "")
	b, err := BaseLayers(context.Background(), base, "linux/amd64", Registry{Token: pullToken, Proxy: proxy})
	if err != nil || len(b.Layers) != 2 || n.Load() == 0 {
		t.Fatalf("base via proxy: %+v %v (connects %d)", b, err, n.Load())
	}
	denied, _ := connectProxy(t, reg.host)
	if _, err := BaseLayers(context.Background(), base, "linux/amd64", Registry{Proxy: denied}); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a refused CONNECT must fail: %v", err)
	}
}

func TestLogChunker(t *testing.T) {
	var (
		mu     sync.Mutex
		chunks []*tunnelv1.ImageBuildLog
	)
	l := NewLogChunker("cib_l", "tnt_a", 100<<10, []string{"secret-value-123", "short"}, func(m *tunnelv1.ImageBuildLog) {
		mu.Lock()
		chunks = append(chunks, m)
		mu.Unlock()
	})
	line := strings.Repeat("é", 1000) + " secret-value-123 short\n"
	for range 80 {
		_, _ = l.Write([]byte(line))
	}
	l.Close()
	var all strings.Builder
	trunc := false
	for i, c := range chunks {
		if c.GetSeq() != int32(i) || len(c.GetData()) > domain.MaxBuildLogChunk || !bytes.Equal([]byte(strings.ToValidUTF8(string(c.GetData()), "")), c.GetData()) {
			t.Fatalf("chunk %d: seq %d len %d", i, c.GetSeq(), len(c.GetData()))
		}
		all.Write(c.GetData())
		trunc = trunc || c.GetTruncated()
	}
	s := all.String()
	if !trunc || int64(len(s)) > 100<<10 || strings.Contains(s, "secret-value-123") || !strings.Contains(s, "[redacted] short") {
		t.Fatalf("truncated=%v len=%d", trunc, len(s))
	}
}

func TestOutcomeParsing(t *testing.T) {
	if o, ok := ParseStepOutcome(`{"phase":"rejected","code":"IMAGE_BASE_MODIFIED","message":"m"}`); !ok || o.Code != domain.BuildErrBaseModified {
		t.Fatalf("outcome: %+v", o)
	}
	if _, ok := ParseStepOutcome("killed"); ok {
		t.Fatal("plain text is not an outcome")
	}
}

func TestRenderContextClearsInheritedSetgid(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o2775); err != nil { //nolint:gosec // 模拟 fsGroup 的 emptyDir
		t.Fatal(err)
	}
	raw, sum := specInput(t)
	dir := filepath.Join(parent, "context")
	if err := RenderContext(raw, sum, dir); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{dir, filepath.Join(dir, "files"), filepath.Join(dir, "files", "etc")} {
		st, err := os.Stat(d)
		if err != nil || st.Mode()&os.ModeSetgid != 0 || st.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %v %v", d, st.Mode(), err)
		}
	}
}
