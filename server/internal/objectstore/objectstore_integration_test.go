//go:build integration

package objectstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const localS3Image = "docker.io/pgsty/silo:RELEASE.2026-10-15T00-00-00Z@sha256:aaac6bce13eb99316b3c88bd20143fc3c38ab607585256a411a095c44ee57f62"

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
	t.Run("delete batch removes multiple objects, stays idempotent, and fails closed across tenants", func(t *testing.T) {
		batchKeys := make([]string, 5)
		for i := range batchKeys {
			k, kerr := scope.Key("instances", "ins_test", "packs", fmt.Sprintf("batch_%02d.pack", i))
			if kerr != nil {
				t.Fatal(kerr)
			}
			batchKeys[i] = k
			if _, perr := s.Put(ctx, scope, k, strings.NewReader("pack-data"), int64(len("pack-data")), "application/octet-stream"); perr != nil {
				t.Fatal(perr)
			}
			uploadedKey := k
			t.Cleanup(func() {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if cerr := s.Delete(cleanupCtx, scope, uploadedKey); cerr != nil && !errors.Is(cerr, ErrNotFound) {
					t.Errorf("cleanup delete %s: %v", uploadedKey, cerr)
				}
			})
		}
		otherKey, _ := other.Key("instances", "ins_other", "packs", "secret.pack")
		if err := s.DeleteBatch(ctx, scope, append(append([]string(nil), batchKeys...), otherKey)); !errors.Is(err, ErrOutOfScope) {
			t.Fatalf("cross-tenant DeleteBatch = %v, want ErrOutOfScope", err)
		}
		if _, err := s.Stat(ctx, scope, batchKeys[0]); err != nil {
			t.Fatalf("cross-tenant DeleteBatch must not delete any own object: %v", err)
		}
		missingKey, _ := scope.Key("instances", "ins_test", "packs", "already_missing.pack")
		if err := s.DeleteBatch(ctx, scope, append(append([]string(nil), batchKeys...), missingKey)); err != nil {
			t.Fatalf("DeleteBatch: %v", err)
		}
		if err := s.DeleteBatch(ctx, scope, batchKeys); err != nil {
			t.Fatalf("idempotent second DeleteBatch: %v", err)
		}
		for _, k := range batchKeys {
			if _, err := s.Stat(ctx, scope, k); !errors.Is(err, ErrNotFound) {
				t.Fatalf("stat %s after DeleteBatch: %v, want ErrNotFound", k, err)
			}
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
