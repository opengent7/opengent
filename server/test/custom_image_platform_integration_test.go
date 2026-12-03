//go:build integration

// 跨租户构建队列（CI6c，listPlatformImageBuilds）：超级管理员看到所有租户的构建，按状态（可重复）、租户与构建机筛选，
// 新的在前、游标分页；只含元数据；租户管理员 403；每次查询写审计。构建记录用 SQL 写入（流水线见 CI3 / CI4 的测试）。
package test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestCustomImagePlatformBuildQueue(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA, hB, ph := tenantHeader(w.slugA), tenantHeader(w.slugB), tenantHeader("platform-pool")
	exec := func(sql string, args ...any) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), sql, args...)
			return err
		}))
	}

	// Runtime 版本（只发布，不设为默认）与资源池中的构建机。
	version := "test-" + ids.New(ids.RuntimeVersion)[4:]
	r := c.do(http.MethodPost, "/runtimes", map[string]any{"version": version, "image": fakeDigestImage(), "t3_version": "test"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	runtimeID := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+runtimeID+":publish", nil, bearer(w.super)), http.StatusOK, "")
	builder := c.do(http.MethodPost, "/targets", map[string]any{"name": "builder-" + w.slugA, "type": "docker"}, bearer(w.super), ph).str("id")
	require.NotEmpty(t, builder)

	spec := map[string]any{"version": 1, "apt": []string{"jq"}}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "queue-a", "name": "Queue A", "spec": spec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	imgA := r.str("id")
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "queue-b", "name": "Queue B", "spec": spec}, bearer(w.super), hB)
	expect(t, r, http.StatusCreated, "")
	imgB := r.str("id")

	// A：一个排队、一个构建中（派发到构建机，arm64：进行中的构建按"修订 × Runtime × 架构"唯一）、一个失败；B：一个成功。
	// 创建时间依次递增。
	base := time.Now().UTC().Add(-time.Hour)
	seed := func(tenant, image, status, errorCode, target string, offset time.Duration) string {
		platform := "linux/amd64"
		if status == "building" {
			platform = "linux/arm64"
		}
		t.Helper()
		id := ids.New(ids.CustomImageBuild)
		var tgt any
		if target != "" {
			tgt = target
		}
		imageRef := ""
		if status == "succeeded" {
			imageRef = "registry.test/opengent/t/img@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		}
		exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status,
		        error_code, error, image_ref, builder_target_id, created_at, updated_at)
		      SELECT $1, $2, $3, 1, rv.id, rv.image_ref, $10, 'manual', $4, $5, CASE WHEN $5 = '' THEN '' ELSE 'secret build output' END, $6, $7, $8, $8
		      FROM runtime_versions rv WHERE rv.id = $9`, id, tenant, image, status, errorCode, imageRef, tgt, base.Add(offset), runtimeID, platform)
		return id
	}
	queued := seed(w.tenantA, imgA, "queued", "", "", time.Minute)
	building := seed(w.tenantA, imgA, "building", "", builder, 2*time.Minute)
	failed := seed(w.tenantA, imgA, "failed", "BUILD_FAILED", builder, 3*time.Minute)
	succeeded := seed(w.tenantB, imgB, "succeeded", "", "", 4*time.Minute)

	list := func(query string) ([]map[string]any, string) {
		t.Helper()
		r := c.do(http.MethodGet, "/platform/image-builds"+query, nil, bearer(w.super))
		expect(t, r, http.StatusOK, "")
		var out []map[string]any
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any))
		}
		next, _ := r.body["next_page_token"].(string)
		return out, next
	}
	idsOf := func(items []map[string]any) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it["id"].(string))
		}
		return out
	}

	// 两个租户、新的在前；元数据带租户、镜像、Runtime 版本与构建机名称，不含失败说明正文与产物。
	items, _ := list("?page_size=200&tenant_id=" + w.tenantA)
	require.Equal(t, []string{failed, building, queued}, idsOf(items))
	f := items[0]
	require.Equal(t, w.slugA, f["tenant_slug"])
	require.Equal(t, "queue-a", f["custom_image_key"])
	require.Equal(t, "Queue A", f["custom_image_name"])
	require.Equal(t, version, f["runtime_version"])
	require.Equal(t, builder, f["builder_target_id"])
	require.Equal(t, "builder-"+w.slugA, f["builder_target_name"])
	require.Equal(t, "BUILD_FAILED", f["error_code"])
	require.NotContains(t, f, "error")
	require.NotContains(t, f, "image_ref")
	require.NotContains(t, items[2], "builder_target_id")
	items, _ = list("?page_size=200&tenant_id=" + w.tenantB)
	require.Equal(t, []string{succeeded}, idsOf(items))

	// 状态可重复；构建机筛选；状态与租户组合。
	items, _ = list("?page_size=200&status=queued&status=building&tenant_id=" + w.tenantA)
	require.Equal(t, []string{building, queued}, idsOf(items))
	items, _ = list("?page_size=200&builder_target_id=" + builder)
	require.Equal(t, []string{failed, building}, idsOf(items))
	items, _ = list("?page_size=200&status=succeeded&tenant_id=" + w.tenantA)
	require.Empty(t, items)

	// 游标分页。
	page1, next := list("?page_size=2&tenant_id=" + w.tenantA)
	require.Equal(t, []string{failed, building}, idsOf(page1))
	require.NotEmpty(t, next)
	page2, next := list("?page_size=2&tenant_id=" + w.tenantA + "&page_token=" + next)
	require.Equal(t, []string{queued}, idsOf(page2))
	require.Empty(t, next)

	// 参数错误与权限：未知状态 400；租户管理员、成员 403（平台接口不带租户，不存在跨租户 404）。
	expect(t, c.do(http.MethodGet, "/platform/image-builds?status=running", nil, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/platform/image-builds?page_token=bogus", nil, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/platform/image-builds", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/platform/image-builds", nil, bearer(w.memberB), hB), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/platform/image-builds", nil), http.StatusUnauthorized, "UNAUTHENTICATED")

	if auditCount(t, "listPlatformImageBuilds", "", "success") < 7 {
		t.Fatal("platform build queue reads must be audited")
	}
}

func TestCustomImageTagSucceededCursorAvoidsStarvation(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	ctx := context.Background()

	exec := func(sql string, args ...any) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}))
	}
	readTag := func(buildID string) string {
		t.Helper()
		var tag string
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT image_tag FROM custom_image_builds WHERE id = $1`, buildID).Scan(&tag)
		}))
		return tag
	}

	version := "1.0.0-" + strings.ToLower(ids.New(ids.RuntimeVersion)[4:])
	r := c.do(http.MethodPost, "/runtimes", map[string]any{"version": version, "image": fakeDigestImage(), "t3_version": "test"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	runtimeID := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+runtimeID+":publish", nil, bearer(w.super)), http.StatusOK, "")

	spec := map[string]any{"version": 1, "apt": []string{"jq"}}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "tag-cursor", "name": "Tag Cursor", "spec": spec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	imageID := r.str("id")
	r = c.do(http.MethodPost, "/custom-images/"+imageID+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"curl"}}}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")

	validOlderDigest := "sha256:" + strings.Repeat("a", 64)
	validNewestDigest := "sha256:" + strings.Repeat("b", 64)
	var missingGets, putCount atomic.Int32
	regSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodGet:
			if strings.HasSuffix(req.URL.Path, "/"+validOlderDigest) || strings.HasSuffix(req.URL.Path, "/"+validNewestDigest) {
				rw.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				_, _ = rw.Write([]byte(`{"schemaVersion":2}`))
				return
			}
			missingGets.Add(1)
			http.NotFound(rw, req)
		case http.MethodPut:
			putCount.Add(1)
			rw.WriteHeader(http.StatusCreated)
		default:
			http.Error(rw, "unexpected method", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(regSrv.Close)
	regURL, err := url.Parse(regSrv.URL)
	require.NoError(t, err)

	keyDir := t.TempDir()
	key, cert, err := registry.LoadKeyPair(filepath.Join(keyDir, "token.key"), filepath.Join(keyDir, "token.crt"), true, time.Now())
	require.NoError(t, err)
	signer, err := registry.NewSigner(key, cert, "opengent", "opengent-registry", clock.Real{})
	require.NoError(t, err)
	regSvc := service.NewRegistryService(db, nil, audit.NewRecorder(nil), clock.Real{}, service.RegistryConfig{
		Enabled:   true,
		Host:      regURL.Host,
		Namespace: "opengent",
	}, signer, registry.NewClient(regURL, regSrv.Client()), nil)
	buildSvc := service.NewImageBuildService(db, audit.NewRecorder(nil), clock.Real{}, service.ImageBuildConfig{}, nil, regSvc, nil, nil)

	repo, err := domain.RegistryTenantPrefix("opengent", w.tenantA)
	require.NoError(t, err)
	repo += "tag-cursor"

	var seeded []string
	t.Cleanup(func() {
		if len(seeded) > 0 {
			exec(`DELETE FROM custom_image_builds WHERE id = ANY($1)`, seeded)
		}
	})
	seedBuild := func(rev int, digest string, updatedAt time.Time) string {
		id := ids.New(ids.CustomImageBuild)
		seeded = append(seeded, id)
		imageRef := fmt.Sprintf("%s/%s@%s", regURL.Host, repo, digest)
		exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref, created_at, updated_at)
		      SELECT $1, $2, $3, $4, rv.id, rv.image_ref, 'linux/amd64', 'manual', 'succeeded', $5, $6, $6
		      FROM runtime_versions rv WHERE rv.id = $7`, id, w.tenantA, imageID, rev, imageRef, updatedAt, runtimeID)
		return id
	}

	base := time.Now().UTC().Add(10 * time.Minute)
	olderValidID := seedBuild(1, validOlderDigest, base)
	for i := 1; i <= 200; i++ {
		missingDigest := fmt.Sprintf("sha256:%064x", i)
		seedBuild(1, missingDigest, base.Add(time.Duration(i)*time.Second))
	}

	require.NoError(t, buildSvc.SweepImageBuilds(ctx, time.Now().UTC()))
	require.Equal(t, int32(200), missingGets.Load())
	require.Empty(t, readTag(olderValidID))

	require.NoError(t, buildSvc.SweepImageBuilds(ctx, time.Now().UTC()))
	require.Equal(t, domain.ImageTag(1, version, "linux/amd64"), readTag(olderValidID))
	require.Equal(t, int32(1), putCount.Load())

	newestValidID := seedBuild(2, validNewestDigest, base.Add(500*time.Second))
	require.NoError(t, buildSvc.SweepImageBuilds(ctx, time.Now().UTC()))
	require.Equal(t, domain.ImageTag(2, version, "linux/amd64"), readTag(newestValidID))
	require.Equal(t, int32(2), putCount.Load())
}

func TestCustomImageSweepPurgesLogsUnderSlowTaggingAndKeepsLatestRevisionDigest(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	ctx := context.Background()

	exec := func(sql string, args ...any) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}))
	}
	readTag := func(buildID string) string {
		t.Helper()
		var tag string
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT image_tag FROM custom_image_builds WHERE id = $1`, buildID).Scan(&tag)
		}))
		return tag
	}
	countLogs := func(buildID string) int {
		t.Helper()
		var n int
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM custom_image_build_logs WHERE build_id = $1`, buildID).Scan(&n)
		}))
		return n
	}

	version := "1.0.0-" + strings.ToLower(ids.New(ids.RuntimeVersion)[4:])
	r := c.do(http.MethodPost, "/runtimes", map[string]any{"version": version, "image": fakeDigestImage(), "t3_version": "test"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	runtimeID := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+runtimeID+":publish", nil, bearer(w.super)), http.StatusOK, "")

	spec := map[string]any{"version": 1, "apt": []string{"jq"}}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "tag-order-budget", "name": "Tag Order Budget", "spec": spec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	imageID := r.str("id")
	r = c.do(http.MethodPost, "/custom-images/"+imageID+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{"curl"}}}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")

	olderDigest := "sha256:" + strings.Repeat("c", 64)
	newerDigest := "sha256:" + strings.Repeat("d", 64)
	var slowDelay atomic.Int64
	var tagMu sync.Mutex
	putBodies := make(map[string]string)

	regSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if d := time.Duration(slowDelay.Load()); d > 0 {
			select {
			case <-time.After(d):
			case <-req.Context().Done():
				return
			}
		}
		switch req.Method {
		case http.MethodGet:
			switch {
			case strings.HasSuffix(req.URL.Path, "/"+olderDigest):
				rw.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				_, _ = rw.Write([]byte(`{"digest":"older"}`))
			case strings.HasSuffix(req.URL.Path, "/"+newerDigest):
				rw.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				_, _ = rw.Write([]byte(`{"digest":"newer"}`))
			default:
				http.NotFound(rw, req)
			}
		case http.MethodPut:
			body, _ := io.ReadAll(req.Body)
			tagMu.Lock()
			putBodies[req.URL.Path] = string(body)
			tagMu.Unlock()
			rw.WriteHeader(http.StatusCreated)
		default:
			http.Error(rw, "unexpected method", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(regSrv.Close)
	regURL, err := url.Parse(regSrv.URL)
	require.NoError(t, err)

	keyDir := t.TempDir()
	key, cert, err := registry.LoadKeyPair(filepath.Join(keyDir, "token.key"), filepath.Join(keyDir, "token.crt"), true, time.Now())
	require.NoError(t, err)
	signer, err := registry.NewSigner(key, cert, "opengent", "opengent-registry", clock.Real{})
	require.NoError(t, err)
	regSvc := service.NewRegistryService(db, nil, audit.NewRecorder(nil), clock.Real{}, service.RegistryConfig{
		Enabled:   true,
		Host:      regURL.Host,
		Namespace: "opengent",
	}, signer, registry.NewClient(regURL, regSrv.Client()), nil)
	buildSvc := service.NewImageBuildService(db, audit.NewRecorder(nil), clock.Real{}, service.ImageBuildConfig{}, nil, regSvc, nil, nil)

	repo, err := domain.RegistryTenantPrefix("opengent", w.tenantA)
	require.NoError(t, err)
	repo += "tag-order-budget"

	var seeded []string
	t.Cleanup(func() {
		if len(seeded) > 0 {
			exec(`DELETE FROM custom_image_build_logs WHERE build_id = ANY($1)`, seeded)
			exec(`DELETE FROM custom_image_builds WHERE id = ANY($1)`, seeded)
		}
	})
	seedFinished := func(rev int, digest string, finishedAt time.Time) string {
		id := ids.New(ids.CustomImageBuild)
		seeded = append(seeded, id)
		imageRef := fmt.Sprintf("%s/%s@%s", regURL.Host, repo, digest)
		exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref, finished_at, created_at, updated_at)
		      SELECT $1, $2, $3, $4, rv.id, rv.image_ref, 'linux/amd64', 'manual', 'succeeded', $5, $6, $6, $6
		      FROM runtime_versions rv WHERE rv.id = $7`, id, w.tenantA, imageID, rev, imageRef, finishedAt, runtimeID)
		return id
	}

	// 1a) Two untagged succeeded builds of revision 1 in the same sweep: newer digest wins, older stays untagged.
	now := time.Now().UTC()
	olderBuildID := seedFinished(1, olderDigest, now.Add(20*time.Minute))
	newerBuildID := seedFinished(1, newerDigest, now.Add(21*time.Minute))
	require.NoError(t, buildSvc.SweepImageBuilds(ctx, now))

	wantTagR1 := domain.ImageTag(1, version, "linux/amd64")
	require.Equal(t, wantTagR1, readTag(newerBuildID))
	require.Empty(t, readTag(olderBuildID))
	tagMu.Lock()
	gotManifestR1 := putBodies["/v2/"+repo+"/manifests/"+wantTagR1]
	tagMu.Unlock()
	require.Equal(t, `{"digest":"newer"}`, gotManifestR1)

	// 1b) Sequential rebuild of revision 2: older build tags first, then newer build supersedes it and clears older image_tag.
	wantTagR2 := domain.ImageTag(2, version, "linux/amd64")
	olderR2 := seedFinished(2, olderDigest, now.Add(22*time.Minute))
	require.NoError(t, buildSvc.SweepImageBuilds(ctx, now))
	require.Equal(t, wantTagR2, readTag(olderR2))

	newerR2 := seedFinished(2, newerDigest, now.Add(23*time.Minute))
	require.NoError(t, buildSvc.SweepImageBuilds(ctx, now))
	require.Equal(t, wantTagR2, readTag(newerR2))
	require.Empty(t, readTag(olderR2))
	tagMu.Lock()
	gotManifestR2 := putBodies["/v2/"+repo+"/manifests/"+wantTagR2]
	tagMu.Unlock()
	require.Equal(t, `{"digest":"newer"}`, gotManifestR2)

	// 2) 90-day-old build log + 200 slow (25ms) failing builds under a 3s sweep deadline:
	//    expired logs must be purged on the very first sweep without context deadline exceeded.
	expiredBuildID := seedFinished(1, fmt.Sprintf("sha256:%064x", 999), now.Add(-90*24*time.Hour))
	exec(`INSERT INTO custom_image_build_logs (tenant_id, build_id, seq, chunk, created_at) VALUES ($1, $2, 1, $3, $4)`,
		w.tenantA, expiredBuildID, []byte("expired log line\n"), now.Add(-90*24*time.Hour))
	for i := 1; i <= 200; i++ {
		seedFinished(1, fmt.Sprintf("sha256:%064x", 1000+i), now.Add(30*time.Minute+time.Duration(i)*time.Second))
	}
	slowDelay.Store(int64(25 * time.Millisecond))
	sweepCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	err = buildSvc.SweepImageBuilds(sweepCtx, now)
	cancel()
	require.NoError(t, err)
	require.Zero(t, countLogs(expiredBuildID))
}

func TestCustomImageTagReconcileCoversLegacyDuplicatesSanitizedVersionsLockAndNewSlowArrivals(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	ctx := context.Background()

	exec := func(sql string, args ...any) {
		t.Helper()
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}))
	}
	readTag := func(buildID string) string {
		t.Helper()
		var tag string
		require.NoError(t, db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT image_tag FROM custom_image_builds WHERE id = $1`, buildID).Scan(&tag)
		}))
		return tag
	}

	prefix := "1.0.0-" + strings.ToLower(ids.New(ids.RuntimeVersion)[4:])
	verPlus := prefix + "+build"
	verMinus := prefix + "-build"
	r := c.do(http.MethodPost, "/runtimes", map[string]any{"version": verPlus, "image": fakeDigestImage(), "t3_version": "test"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	rtPlus := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rtPlus+":publish", nil, bearer(w.super)), http.StatusOK, "")

	r = c.do(http.MethodPost, "/runtimes", map[string]any{"version": verMinus, "image": fakeDigestImage(), "t3_version": "test"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	rtMinus := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rtMinus+":publish", nil, bearer(w.super)), http.StatusOK, "")

	spec := map[string]any{"version": 1, "apt": []string{"jq"}}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "tag-reconcile-r29", "name": "Tag Reconcile R29", "spec": spec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	imageID := r.str("id")
	for _, pkg := range []string{"curl", "git", "unzip", "less", "tar", "gzip", "xz", "zstd", "bzip2"} {
		r = c.do(http.MethodPost, "/custom-images/"+imageID+"/revisions", map[string]any{"spec": map[string]any{"version": 1, "apt": []string{pkg}}}, bearer(w.adminA), hA)
		expect(t, r, http.StatusCreated, "")
	}

	olderDigest := "sha256:" + strings.Repeat("1", 64)
	newerDigest := "sha256:" + strings.Repeat("2", 64)
	fastValidDigest := "sha256:" + strings.Repeat("3", 64)
	slowBetweenDigest := "sha256:9999" + strings.Repeat("f", 60)
	slowDigestPrefix := "sha256:9999"

	var slowBetweenGets atomic.Int32
	var tagMu sync.Mutex
	putBodies := make(map[string]string)
	regSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodGet:
			if strings.HasSuffix(req.URL.Path, "/"+slowBetweenDigest) {
				slowBetweenGets.Add(1)
			}
			if strings.Contains(req.URL.Path, "/"+slowDigestPrefix) {
				select {
				case <-time.After(250 * time.Millisecond):
				case <-req.Context().Done():
					return
				}
				http.NotFound(rw, req)
				return
			}
			switch {
			case strings.HasSuffix(req.URL.Path, "/"+olderDigest):
				rw.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				_, _ = rw.Write([]byte(`{"digest":"older"}`))
			case strings.HasSuffix(req.URL.Path, "/"+newerDigest):
				rw.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				_, _ = rw.Write([]byte(`{"digest":"newer"}`))
			case strings.HasSuffix(req.URL.Path, "/"+fastValidDigest):
				rw.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				_, _ = rw.Write([]byte(`{"digest":"fast-valid"}`))
			default:
				http.NotFound(rw, req)
			}
		case http.MethodPut:
			body, _ := io.ReadAll(req.Body)
			tagMu.Lock()
			putBodies[req.URL.Path] = string(body)
			tagMu.Unlock()
			rw.WriteHeader(http.StatusCreated)
		default:
			http.Error(rw, "unexpected method", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(regSrv.Close)
	regURL, err := url.Parse(regSrv.URL)
	require.NoError(t, err)

	keyDir := t.TempDir()
	key, cert, err := registry.LoadKeyPair(filepath.Join(keyDir, "token.key"), filepath.Join(keyDir, "token.crt"), true, time.Now())
	require.NoError(t, err)
	signer, err := registry.NewSigner(key, cert, "opengent", "opengent-registry", clock.Real{})
	require.NoError(t, err)
	regSvc := service.NewRegistryService(db, nil, audit.NewRecorder(nil), clock.Real{}, service.RegistryConfig{
		Enabled:   true,
		Host:      regURL.Host,
		Namespace: "opengent",
	}, signer, registry.NewClient(regURL, regSrv.Client()), nil)
	buildSvc := service.NewImageBuildService(db, audit.NewRecorder(nil), clock.Real{}, service.ImageBuildConfig{}, nil, regSvc, nil, nil)

	repo, err := domain.RegistryTenantPrefix("opengent", w.tenantA)
	require.NoError(t, err)
	repo += "tag-reconcile-r29"

	var seeded []string
	t.Cleanup(func() {
		if len(seeded) > 0 {
			exec(`DELETE FROM custom_image_builds WHERE id = ANY($1)`, seeded)
		}
	})
	seedRow := func(rev int, rtID, digest, initialTag string, finishedAt time.Time) string {
		id := ids.New(ids.CustomImageBuild)
		seeded = append(seeded, id)
		imageRef := fmt.Sprintf("%s/%s@%s", regURL.Host, repo, digest)
		exec(`INSERT INTO custom_image_builds (id, tenant_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, status, image_ref, image_tag, finished_at, created_at, updated_at)
		      SELECT $1, $2, $3, $4, rv.id, rv.image_ref, 'linux/amd64', 'manual', 'succeeded', $5, $6, $7, $7, $7
		      FROM runtime_versions rv WHERE rv.id = $8`, id, w.tenantA, imageID, rev, imageRef, initialTag, finishedAt, rtID)
		return id
	}

	now := time.Now().UTC()

	// 1) Pre-upgrade duplicate image_tag on rev 1 with distinct digests:
	//    first run a sweep with CanTag() == false (registry client nil) to ensure DB duplicate marker is NOT cleared early,
	//    then run with CanTag() == true and verify registry tag repairs to newer and older DB claim is cleared.
	sharedTagR1 := domain.ImageTag(1, verPlus, "linux/amd64")
	tagMu.Lock()
	putBodies["/v2/"+repo+"/manifests/"+sharedTagR1] = `{"digest":"older"}`
	tagMu.Unlock()
	preDupOld := seedRow(1, rtPlus, olderDigest, sharedTagR1, now.Add(40*time.Minute))
	preDupNew := seedRow(1, rtPlus, newerDigest, sharedTagR1, now.Add(41*time.Minute))

	noClientRegSvc := service.NewRegistryService(db, nil, audit.NewRecorder(nil), clock.Real{}, service.RegistryConfig{
		Enabled:   true,
		Host:      regURL.Host,
		Namespace: "opengent",
	}, signer, nil, nil)
	noClientBuildSvc := service.NewImageBuildService(db, audit.NewRecorder(nil), clock.Real{}, service.ImageBuildConfig{}, nil, noClientRegSvc, nil, nil)
	require.NoError(t, noClientBuildSvc.SweepImageBuilds(ctx, now))
	require.Equal(t, sharedTagR1, readTag(preDupOld))
	require.Equal(t, sharedTagR1, readTag(preDupNew))

	require.NoError(t, buildSvc.SweepImageBuilds(ctx, now))
	require.Empty(t, readTag(preDupOld))
	require.Equal(t, sharedTagR1, readTag(preDupNew))
	tagMu.Lock()
	require.Equal(t, `{"digest":"newer"}`, putBodies["/v2/"+repo+"/manifests/"+sharedTagR1])
	tagMu.Unlock()

	// 2) Two distinct Runtime versions (1.0.0-...+build and 1.0.0-...-build) rendering to the same OCI tag on rev 2:
	//    only the newer build gets image_tag, and the registry tag points to the newer digest.
	sharedTagR2 := domain.ImageTag(2, verPlus, "linux/amd64")
	require.Equal(t, sharedTagR2, domain.ImageTag(2, verMinus, "linux/amd64"))
	plusBuild := seedRow(2, rtPlus, olderDigest, "", now.Add(42*time.Minute))
	minusBuild := seedRow(2, rtMinus, newerDigest, "", now.Add(43*time.Minute))
	require.NoError(t, buildSvc.SweepImageBuilds(ctx, now))
	require.Empty(t, readTag(plusBuild))
	require.Equal(t, sharedTagR2, readTag(minusBuild))
	tagMu.Lock()
	require.Equal(t, `{"digest":"newer"}`, putBodies["/v2/"+repo+"/manifests/"+sharedTagR2])
	tagMu.Unlock()

	// 3) Row locked FOR UPDATE in PostgreSQL when outer sweep deadline is 1s:
	//    DB write-back uses tagCtx budget so outerCtx does NOT hit deadline exceeded.
	lockedBuild := seedRow(3, rtPlus, fastValidDigest, "", now.Add(44*time.Minute))
	lockDone := make(chan struct{})
	lockReady := make(chan error, 1)
	lockRelease := make(chan struct{})
	var releaseLockOnce sync.Once
	releaseLock := func() {
		releaseLockOnce.Do(func() {
			close(lockRelease)
			<-lockDone
		})
	}
	go func() {
		defer close(lockDone)
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			var id string
			if err := tx.QueryRow(ctx, `SELECT id FROM custom_image_builds WHERE id = $1 FOR UPDATE`, lockedBuild).Scan(&id); err != nil {
				return err
			}
			lockReady <- nil
			<-lockRelease
			return nil
		})
		if err != nil {
			select {
			case lockReady <- err:
			default:
			}
		}
	}()
	t.Cleanup(releaseLock)
	require.NoError(t, <-lockReady)
	lockSweepCtx, lockSweepCancel := context.WithTimeout(ctx, 1*time.Second)
	require.NoError(t, buildSvc.SweepImageBuilds(lockSweepCtx, now))
	require.NoError(t, lockSweepCtx.Err())
	lockSweepCancel()
	releaseLock()
	// Subsequent sweep after lock release tags lockedBuild cleanly.
	require.NoError(t, buildSvc.SweepImageBuilds(ctx, now))
	require.Equal(t, domain.ImageTag(3, verPlus, "linux/amd64"), readTag(lockedBuild))

	// 4) Continuous new slow arrivals (one new slow build before EVERY 200ms sweep for 8 sweeps):
	//    fair head/tail alternation ensures the older fast build for a different tag is tagged without starvation.
	olderFastR4 := seedRow(4, rtPlus, fastValidDigest, "", now.Add(50*time.Minute))
	for i := 1; i <= 8; i++ {
		_ = seedRow(5, rtPlus, fmt.Sprintf("%s%060x", slowDigestPrefix, i), "", now.Add(time.Duration(50+i)*time.Minute))
		snCtx, snCancel := context.WithTimeout(ctx, 200*time.Millisecond)
		require.NoError(t, buildSvc.SweepImageBuilds(snCtx, now))
		require.NoError(t, snCtx.Err())
		snCancel()
	}
	require.Equal(t, domain.ImageTag(4, verPlus, "linux/amd64"), readTag(olderFastR4))

	// 5) Locking a superseded duplicate row FOR UPDATE must only consume dupCtx (half budget),
	//    leaving tagCtx budget for an independent untagged build in 200ms sweeps.
	sharedTagR6 := domain.ImageTag(6, verPlus, "linux/amd64")
	dupLockOld := seedRow(6, rtPlus, olderDigest, sharedTagR6, now.Add(60*time.Minute))
	dupLockNew := seedRow(6, rtPlus, newerDigest, sharedTagR6, now.Add(61*time.Minute))
	indepBuildR7 := seedRow(7, rtPlus, fastValidDigest, "", now.Add(62*time.Minute))

	dupLockDone := make(chan struct{})
	dupLockReady := make(chan error, 1)
	dupLockRelease := make(chan struct{})
	var releaseDupLockOnce sync.Once
	releaseDupLock := func() {
		releaseDupLockOnce.Do(func() {
			close(dupLockRelease)
			<-dupLockDone
		})
	}
	go func() {
		defer close(dupLockDone)
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			var id string
			if err := tx.QueryRow(ctx, `SELECT id FROM custom_image_builds WHERE id = $1 FOR UPDATE`, dupLockOld).Scan(&id); err != nil {
				return err
			}
			dupLockReady <- nil
			<-dupLockRelease
			return nil
		})
		if err != nil {
			select {
			case dupLockReady <- err:
			default:
			}
		}
	}()
	t.Cleanup(releaseDupLock)
	require.NoError(t, <-dupLockReady)
	dupBoundSvc := service.NewImageBuildService(db, audit.NewRecorder(nil), clock.Real{}, service.ImageBuildConfig{}, nil, regSvc, nil, nil)
	for range 2 {
		snCtx, snCancel := context.WithTimeout(ctx, 200*time.Millisecond)
		require.NoError(t, dupBoundSvc.SweepImageBuilds(snCtx, now))
		require.NoError(t, snCtx.Err())
		snCancel()
	}
	require.Equal(t, domain.ImageTag(7, verPlus, "linux/amd64"), readTag(indepBuildR7))
	releaseDupLock()
	require.NoError(t, dupBoundSvc.SweepImageBuilds(ctx, now))
	require.Empty(t, readTag(dupLockOld))
	require.Equal(t, sharedTagR6, readTag(dupLockNew))

	// 6) Inserting a slow build strictly between the LIMIT 1 head probe and the before==nil batch read:
	//    the batch read elevates cycleTop so that slow build is attempted ONLY ONCE before older builds are tagged.
	hs := &probeHookStore{Store: db}
	probeSvc := service.NewImageBuildService(hs, audit.NewRecorder(nil), clock.Real{}, service.ImageBuildConfig{}, nil, regSvc, nil, nil)
	olderFastR8 := seedRow(8, rtPlus, fastValidDigest, "", now.Add(70*time.Minute))
	_ = seedRow(9, rtPlus, fmt.Sprintf("%s%060x", slowDigestPrefix, 101), "", now.Add(71*time.Minute))
	_ = seedRow(9, rtPlus, fmt.Sprintf("%s%060x", slowDigestPrefix, 102), "", now.Add(72*time.Minute))

	// Sweep A: attempts 72m slow build -> spans=[{72m..nil}], cycleTop=72m, preferTail=true.
	saCtx, saCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	require.NoError(t, probeSvc.SweepImageBuilds(saCtx, now))
	saCancel()

	// Seed fastHeadR10 (73m) so Sweep B splits into [{nil..72m}, {72m..nil}] and services tail (71m slow), flipping preferTail=false.
	fastHeadR10 := seedRow(10, rtPlus, fastValidDigest, "", now.Add(73*time.Minute))
	sbCtx, sbCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	require.NoError(t, probeSvc.SweepImageBuilds(sbCtx, now))
	sbCancel()

	// Sweep C: preferTail==false will run head probe (LIMIT 1 -> sees 73m) and then before==nil batch read.
	// Inject slowBetween (74m) right after the LIMIT 1 head probe returns!
	probeInserted := false
	scCtx, scCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	hs.arm(scCtx, func() {
		_ = seedRow(9, rtPlus, slowBetweenDigest, "", now.Add(74*time.Minute))
		probeInserted = true
	})
	require.NoError(t, probeSvc.SweepImageBuilds(scCtx, now))
	require.NoError(t, scCtx.Err())
	scCancel()
	require.True(t, probeInserted)
	require.Equal(t, int32(1), slowBetweenGets.Load())

	// Sweeps D & E: cycleTop was elevated to 74m, so slowBetween is NOT re-probed as a new arrival;
	// Sweep D services the tail span (tagging olderFastR8) and Sweep E services the head span
	// (tagging fastHeadR10) while slowBetweenGets remains 1.
	for range 2 {
		sdCtx, sdCancel := context.WithTimeout(ctx, 200*time.Millisecond)
		require.NoError(t, probeSvc.SweepImageBuilds(sdCtx, now))
		require.NoError(t, sdCtx.Err())
		sdCancel()
	}
	require.Equal(t, int32(1), slowBetweenGets.Load())
	require.Equal(t, domain.ImageTag(8, verPlus, "linux/amd64"), readTag(olderFastR8))
	require.Equal(t, domain.ImageTag(10, verPlus, "linux/amd64"), readTag(fastHeadR10))
}

type probeHookStore struct {
	*store.Store
	mu               sync.Mutex
	sweepCtx         context.Context
	subScopeCalls    int
	onAfterHeadProbe func()
}

func (h *probeHookStore) arm(sweepCtx context.Context, fn func()) {
	h.mu.Lock()
	h.sweepCtx = sweepCtx
	h.subScopeCalls = 0
	h.onAfterHeadProbe = fn
	h.mu.Unlock()
}

func (h *probeHookStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	err := h.Store.WithScope(ctx, scope, fn)
	var cb func()
	h.mu.Lock()
	if h.onAfterHeadProbe != nil && scope.Platform && ctx != h.sweepCtx {
		h.subScopeCalls++
		// Call 1 is repairDuplicateTags (dupCtx); Call 2 is the LIMIT 1 head probe (tagCtx).
		if h.subScopeCalls == 2 {
			cb = h.onAfterHeadProbe
			h.onAfterHeadProbe = nil
		}
	}
	h.mu.Unlock()
	if cb != nil {
		cb()
	}
	return err
}
