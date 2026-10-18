//go:build integration

package objectstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// localS3Image 是本地测试用的 S3 兼容服务：PGSTY Silo（MinIO 社区分支，上游已停止发布社区镜像）。可用
// OPENGENT_TEST_OBJECTSTORE_IMAGE 换成其他接受 MINIO_ROOT_USER / MINIO_ROOT_PASSWORD 的兼容镜像。
const localS3Image = "docker.io/pgsty/silo:RELEASE.2026-10-15T00-00-00Z@sha256:aaac6bce13eb99316b3c88bd20143fc3c38ab607585256a411a095c44ee57f62"

// TestLocalS3Server 对本地 S3 兼容服务运行兼容用例。
func TestLocalS3Server(t *testing.T) {
	ctx := context.Background()
	image := os.Getenv("OPENGENT_TEST_OBJECTSTORE_IMAGE")
	if image == "" {
		image = localS3Image
	}
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        image,
			Cmd:          []string{"server", "/data"},
			Env:          map[string]string{"MINIO_ROOT_USER": "opengent", "MINIO_ROOT_PASSWORD": "opengent-secret"},
			ExposedPorts: []string{"9000/tcp"},
			WaitingFor:   wait.ForHTTP("/minio/health/live").WithPort("9000/tcp").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })
	endpoint, err := ctr.PortEndpoint(ctx, "9000/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{
		Endpoint: endpoint, Bucket: "opengent-test", AccessKey: "opengent", SecretKey: "opengent-secret",
		Region: "us-east-1", AddressingStyle: AddressingPath, PresignTTL: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	compatibility(t, s)

	// Gateway 以 http.ServeContent 提供桌面端更新源（M2 S5），依赖读取结果可以 Seek 以支持 Range。
	key, _ := PlatformScope().Key("downloads", "desktop", "stable", "OpenGent-1.2.3.dmg")
	if _, err := s.Put(ctx, PlatformScope(), key, strings.NewReader("0123456789"), 10, "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Delete(context.Background(), PlatformScope(), key) })
	body, _, err := s.Get(ctx, PlatformScope(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = body.Close() }()
	rs, ok := body.(io.ReadSeeker)
	if !ok {
		t.Fatal("objects must be seekable for range requests")
	}
	if _, err := rs.Seek(5, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(rs); err != nil || string(rest) != "56789" {
		t.Fatalf("read after seek: %q %v", rest, err)
	}
}

// TestS3CompatibleService 对真实的 S3 兼容服务（例如阿里云 OSS 的 S3 兼容模式）运行同一套用例：设置
// OPENGENT_TEST_S3_ENDPOINT / _BUCKET / _ACCESS_KEY / _SECRET_KEY（可选 _REGION、_ADDRESSING）时运行。桶须预先存在；
// 用例只在一个随机租户前缀下读写并清理。
func TestS3CompatibleService(t *testing.T) {
	endpoint := os.Getenv("OPENGENT_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set OPENGENT_TEST_S3_ENDPOINT, _BUCKET, _ACCESS_KEY and _SECRET_KEY to test a real S3-compatible service")
	}
	style := os.Getenv("OPENGENT_TEST_S3_ADDRESSING")
	if style == "" {
		style = AddressingVirtual
	}
	s, err := New(Config{
		Endpoint: endpoint, Secure: true, Bucket: os.Getenv("OPENGENT_TEST_S3_BUCKET"),
		AccessKey: os.Getenv("OPENGENT_TEST_S3_ACCESS_KEY"), SecretKey: os.Getenv("OPENGENT_TEST_S3_SECRET_KEY"),
		Region: os.Getenv("OPENGENT_TEST_S3_REGION"), AddressingStyle: style, PresignTTL: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	compatibility(t, s)
}

func compatibility(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	tenant := "tnt_01m53qq6ecc85a2rp" + strings.ToLower(randomSuffix(t, 9))
	scope, err := TenantScope(tenant)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := TenantScope("tnt_01m53qq6ecc85a2rp0000000zz")
	key, _ := scope.Key("instances", "ins_test", "snapshots", "small.bin")
	big, _ := scope.Key("instances", "ins_test", "snapshots", "big.bin")
	signed, _ := scope.Key("instances", "ins_test", "snapshots", "presigned.bin")
	t.Cleanup(func() {
		for _, k := range []string{key, big, signed} {
			_ = s.Delete(context.Background(), scope, k)
		}
	})

	t.Run("put, stat, get", func(t *testing.T) {
		if _, err := s.Put(ctx, scope, key, strings.NewReader("ciphertext"), int64(len("ciphertext")), "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
		info, err := s.Stat(ctx, scope, key)
		if err != nil || info.Size != int64(len("ciphertext")) {
			t.Fatalf("stat = %+v, %v", info, err)
		}
		r, _, err := s.Get(ctx, scope, key)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		got, _ := io.ReadAll(r)
		if string(got) != "ciphertext" {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("streaming multipart upload of unknown size", func(t *testing.T) {
		data := make([]byte, 20<<20)
		_, _ = rand.Read(data)
		if _, err := s.Put(ctx, scope, big, bytes.NewReader(data), -1, "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
		info, err := s.Stat(ctx, scope, big)
		if err != nil || info.Size != int64(len(data)) {
			t.Fatalf("stat = %+v, %v", info, err)
		}
	})
	t.Run("list under an instance prefix", func(t *testing.T) {
		prefix, _ := scope.Key("instances", "ins_test")
		items, err := s.List(ctx, scope, prefix)
		if err != nil || len(items) < 2 {
			t.Fatalf("list = %d items, %v", len(items), err)
		}
	})
	t.Run("presigned put and get, without platform credentials", func(t *testing.T) {
		up, err := s.PresignPut(ctx, scope, signed)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, up.String(), strings.NewReader("from the instance"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("presigned put: %d", resp.StatusCode)
		}
		down, err := s.PresignGet(ctx, scope, signed)
		if err != nil {
			t.Fatal(err)
		}
		resp, err = http.Get(down.String()) //nolint:gosec,noctx // presigned URL from the store under test
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "from the instance" {
			t.Fatalf("presigned get: %d %q", resp.StatusCode, body)
		}
	})
	t.Run("another tenant's scope cannot reach the objects", func(t *testing.T) {
		if _, err := s.Stat(ctx, other, key); !errors.Is(err, ErrOutOfScope) {
			t.Fatalf("stat from another tenant: %v", err)
		}
		if _, err := s.PresignGet(ctx, other, key); !errors.Is(err, ErrOutOfScope) {
			t.Fatalf("presign from another tenant: %v", err)
		}
	})
	t.Run("delete is idempotent and stat reports not found", func(t *testing.T) {
		if err := s.Delete(ctx, scope, key); err != nil {
			t.Fatal(err)
		}
		if err := s.Delete(ctx, scope, key); err != nil {
			t.Fatalf("second delete: %v", err)
		}
		if _, err := s.Stat(ctx, scope, key); !errors.Is(err, ErrNotFound) {
			t.Fatalf("stat after delete: %v", err)
		}
	})
}

func randomSuffix(t *testing.T, n int) string {
	t.Helper()
	const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}
