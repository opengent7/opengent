//go:build integration

package objectstore

import (
	"context"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestFailedSnapshotV2SharedPacksSweepOnRealS3(t *testing.T) {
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
		Endpoint: endpoint, Bucket: "opengent-phase1a", AccessKey: "opengent", SecretKey: "opengent-secret",
		Region: "us-east-1", AddressingStyle: AddressingPath, PresignTTL: 5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}

	sc, err := TenantScope(ids.New(ids.Tenant))
	if err != nil {
		t.Fatal(err)
	}
	put := func(segs ...string) string {
		t.Helper()
		k, err := sc.Key(segs...)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, sc, k, strings.NewReader("encrypted-chunk"), 15, "application/octet-stream"); err != nil {
			t.Fatalf("put %s: %v", k, err)
		}
		return k
	}

	indexKey := put("snapshots", "ins_1", "snp_fail", "index")
	regPackKey := put("instances", "ins_1", "packs", "snp_fail-00001.pack")
	unregPackKey := put("instances", "ins_1", "packs", "snp_fail-00002.pack")
	otherPackKey := put("instances", "ins_1", "packs", "snp_other-00001.pack")

	packsPrefix, err := sc.Key("instances", "ins_1", "packs")
	if err != nil {
		t.Fatal(err)
	}
	snapPrefix, err := sc.Key("snapshots", "ins_1", "snp_fail")
	if err != nil {
		t.Fatal(err)
	}

	naivePrefix, _ := sc.Key("instances", "ins_1", "packs", "snp_fail-")
	naiveObjs, err := s.List(ctx, sc, naivePrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(naiveObjs) != 0 {
		t.Fatalf("expected naive slash-appended prefix to return 0 objects, got %d", len(naiveObjs))
	}

	registered := map[string]bool{"snp_fail-00001": true}
	objs, err := s.List(ctx, sc, packsPrefix)
	if err != nil {
		t.Fatal(err)
	}
	var allPackKeys []string
	for _, o := range objs {
		allPackKeys = append(allPackKeys, o.Key)
	}
	if domain.IsFailedSnapshotObjectsAbsent(true, "snp_fail", nil, true, allPackKeys, registered) {
		t.Fatal("must NOT report absent before deletion")
	}

	if err := s.Delete(ctx, sc, indexKey); err != nil {
		t.Fatal(err)
	}
	for _, k := range allPackKeys {
		base := path.Base(k)
		if !strings.HasPrefix(base, "snp_fail-") {
			continue
		}
		packID := strings.TrimSuffix(base, ".pack")
		if registered[packID] {
			continue
		}
		if err := s.Delete(ctx, sc, k); err != nil {
			t.Fatal(err)
		}
	}

	afterSnap, err := s.List(ctx, sc, snapPrefix)
	if err != nil {
		t.Fatal(err)
	}
	afterPacks, err := s.List(ctx, sc, packsPrefix)
	if err != nil {
		t.Fatal(err)
	}
	var afterPackKeys []string
	for _, o := range afterPacks {
		afterPackKeys = append(afterPackKeys, o.Key)
	}
	if !domain.IsFailedSnapshotObjectsAbsent(true, "snp_fail", nil, len(afterSnap) > 0, afterPackKeys, registered) {
		t.Fatalf("expected absent after sweep, afterSnap=%v afterPacks=%v", afterSnap, afterPackKeys)
	}
	if _, err := s.Stat(ctx, sc, regPackKey); err != nil {
		t.Fatalf("registered pack was mistakenly deleted: %v", err)
	}
	if _, err := s.Stat(ctx, sc, otherPackKey); err != nil {
		t.Fatalf("other snapshot pack was mistakenly deleted: %v", err)
	}
	if _, err := s.Stat(ctx, sc, unregPackKey); err == nil {
		t.Fatal("unregistered failed pack still exists on S3")
	}
}
