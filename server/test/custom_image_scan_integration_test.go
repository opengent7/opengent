//go:build integration

package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider/docker"
)

func seedTrivyDB(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"Version":2,"NextUpdate":"%s","UpdatedAt":"%s"}`,
		time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339), time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	for name, content := range map[string]string{"metadata.json": meta, "trivy.db": "db"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

type fakeScanner struct {
	critical, fail atomic.Bool
	mu             sync.Mutex
	scans          int
}

func (f *fakeScanner) RunSmoke(_ context.Context, _ docker.SmokeSpec, log io.Writer) error {
	_, _ = fmt.Fprintf(log, "[smoke] ok   t3: 1.0.0\n")
	return nil
}

func (f *fakeScanner) EnsureScanDB(context.Context, docker.ScanDBSpec) error { return nil }

func (f *fakeScanner) RunScan(_ context.Context, spec docker.ScanSpec, _ io.Writer) ([]byte, error) {
	f.mu.Lock()
	f.scans++
	f.mu.Unlock()
	if f.fail.Load() {
		return nil, errors.New("trivy failed")
	}
	img, err := tarball.ImageFromPath(spec.ImageTar, nil)
	if err != nil {
		return nil, err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	diffs := cfg.RootFS.DiffIDs
	var vulns []any
	vulns = append(vulns, map[string]any{
		"VulnerabilityID": "CVE-2011-3374", "PkgName": "apt", "InstalledVersion": "3.0.3",
		"Severity": "CRITICAL", "FixedVersion": "3.1", "Layer": map[string]any{"DiffID": diffs[0].String()},
	})
	if f.critical.Load() {
		vulns = append(vulns, map[string]any{
			"VulnerabilityID": "CVE-2019-10744", "PkgName": "lodash", "InstalledVersion": "4.17.11",
			"FixedVersion": "4.17.12", "Severity": "CRITICAL", "Status": "fixed", "Layer": map[string]any{"DiffID": diffs[len(diffs)-1].String()},
		})
	}
	return json.Marshal(map[string]any{"Results": []any{map[string]any{"Target": "Node.js", "Type": "node-pkg", "Vulnerabilities": vulns}}})
}

func TestCustomImageScanVerifyPublish(t *testing.T) {
	useIsolatedTestDatabase(t)
	ctx := context.Background()
	reg := startTokenRegistry(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ImageBuild.Enabled = true
		cfg.ImageBuild.RequireSandboxedBuilders = true
		cfg.ImageBuild.TrivyDBRepository, cfg.ImageBuild.TrivyJavaDBRepository = "", ""
		cfg.Registry = config.Registry{
			Enabled: true, Host: reg.host, URL: "http://" + reg.host, Namespace: "opengent", Service: "opengent-registry", Issuer: "opengent",
			TokenKeyFile: reg.keyFile, TokenCertFile: reg.certFile, PullTokenTTL: 10 * time.Minute, RobotTokenTTL: 5 * time.Minute,
			RobotTTL: 60 * 24 * time.Hour, RobotRotateBefore: 30 * 24 * time.Hour,
		}
	})
	c, w := lp.c, lp.w
	hA, hB, ph := tenantHeader(w.slugA), tenantHeader(w.slugB), tenantHeader("platform-pool")
	baseImg, err := random.Image(2048, 2)
	if err != nil {
		t.Fatal(err)
	}
	baseTag, _ := name.NewTag(reg.host + "/opengent/platform/runtime:test")
	if err := remote.Write(baseTag, baseImg, reg.auth(t, "opengent/platform/runtime", "push", "pull")); err != nil {
		t.Fatal(err)
	}
	baseDigest, _ := baseImg.Digest()
	useDefaultRuntime(t, c, w.super, reg.host+"/opengent/platform/runtime@"+baseDigest.String())
	builder := c.do(http.MethodPost, "/targets", map[string]any{"name": "builder-" + w.slugA, "type": "docker"}, bearer(w.super), ph).str("id")
	expect(t, c.do(http.MethodPatch, "/targets/"+builder, map[string]any{"role": "builder"}, bearer(w.super), ph), http.StatusOK, "")
	scanner := &fakeScanner{}
	runBuilderNode(t, lp.nodePlatform, c.do(http.MethodPost, "/targets/"+builder+"/registration-tokens", nil, bearer(w.super), ph).str("token"), &fakeBuildKit{}, scanner)

	waitBuild := func(id string, want ...string) response {
		t.Helper()
		var last response
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			last = c.do(http.MethodGet, "/custom-image-builds/"+id, nil, bearer(w.adminA), hA)
			for _, s := range want {
				if last.str("status") == s {
					return last
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("build %s did not reach %v: %v", id, want, last.body)
		return last
	}
	head := func(ref string) error {
		r, err := name.ParseReference(ref)
		if err != nil {
			return err
		}
		repo := r.Context().RepositoryStr()
		_, err = remote.Head(r, reg.auth(t, repo, "pull"))
		return err
	}

	r := c.do(http.MethodGet, "/tenants/"+w.slugA+"/image-policy", nil, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.str("scan_block_severity") != "CRITICAL" || r.body["effective"].(map[string]any)["block_severity"] != "CRITICAL" ||
		r.body["platform_floor"].(map[string]any)["allow_waiver"] != true {
		t.Fatalf("default policy: %v", r.body)
	}
	policy := func(sev string, waiver bool) map[string]any {
		return map[string]any{"require_project_approval": true, "scan_block_severity": sev, "scan_block_unfixed": false, "allow_scan_waiver": waiver}
	}
	r = c.do(http.MethodPut, "/tenants/"+w.slugA+"/image-policy", policy("NONE", true), bearer(w.adminA))
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	if r.body["error"].(map[string]any)["details"].(map[string]any)["field"] != "scan_block_severity" {
		t.Fatalf("floor violation details: %v", r.body)
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/image-policy", policy("HIGH", true), bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/image-policy", policy("HIGH", true), bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/image-policy", policy("CRITICAL", true), bearer(w.adminA)), http.StatusOK, "")
	settings := c.do(http.MethodGet, "/platform/image-build-settings", nil, bearer(w.super))
	expect(t, settings, http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/platform/image-build-settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	setWaiverFloor := func(allow bool) {
		t.Helper()
		body := settings.body
		body["allow_scan_waiver"] = allow
		expect(t, c.do(http.MethodPut, "/platform/image-build-settings", body, bearer(w.super)), http.StatusOK, "")
	}
	bad := map[string]any{}
	for k, v := range settings.body {
		bad[k] = v
	}
	bad["total_timeout_minutes"] = 1
	expect(t, c.do(http.MethodPut, "/platform/image-build-settings", bad, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")

	spec := map[string]any{"version": 1, "npm": []string{"lodash@4.17.11"}}
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "vuln", "name": "Vuln", "spec": spec}, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	image := r.str("id")
	scanner.critical.Store(true)
	blocked := c.do(http.MethodPost, "/custom-images/"+image+":build", nil, bearer(w.adminA), hA).str("id")
	r = waitBuild(blocked, domain.BuildRejected, domain.BuildSucceeded, domain.BuildFailed)
	if r.str("status") != domain.BuildRejected || r.str("error_code") != domain.BuildErrScanBlocked || r.str("scan_status") != domain.ScanBlocked ||
		r.str("image_ref") == "" || r.str("scan_db_version") == "" {
		t.Fatalf("blocked build: %v", r.body)
	}
	if err := head(r.str("image_ref")); err != nil {
		t.Fatalf("blocked build was pushed for waiver / rescan: %v", err)
	}
	r = c.do(http.MethodGet, "/custom-image-builds/"+blocked+"/scan", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	vulns := r.body["vulnerabilities"].([]any)
	if r.str("scan_status") != "blocked" || len(vulns) != 2 || vulns[0].(map[string]any)["id"] != "CVE-2019-10744" ||
		vulns[0].(map[string]any)["layer"] != "added" || vulns[1].(map[string]any)["layer"] != "base" ||
		r.body["summary"].(map[string]any)["blocking"].(float64) != 1 {
		t.Fatalf("scan report: %v", r.body)
	}
	if r = c.do(http.MethodGet, "/custom-image-builds/"+blocked+"/scan?layer=base", nil, bearer(w.adminA), hA); len(r.body["vulnerabilities"].([]any)) != 1 {
		t.Fatalf("layer filter: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/custom-image-builds/"+blocked+"/scan", nil, bearer(w.memberB), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/custom-image-builds/"+blocked+"/scan", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/custom-images/"+image+":publish", map[string]any{"revision": 1}, bearer(w.adminA), hA)
	expect(t, r, http.StatusConflict, "IMAGE_SCAN_BLOCKED")
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+blocked+":waive-scan", map[string]any{"reason": "ok"}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+blocked+":waive-scan", map[string]any{"reason": "ok"}, bearer(w.memberB), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+blocked+":waive-scan", map[string]any{"reason": ""}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	setWaiverFloor(false)
	r = c.do(http.MethodPost, "/custom-image-builds/"+blocked+":waive-scan", map[string]any{"reason": "assessed"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	setWaiverFloor(true)
	r = c.do(http.MethodPost, "/custom-image-builds/"+blocked+":waive-scan", map[string]any{"reason": "lodash is only used at build time"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if r.str("status") != domain.BuildSucceeded || r.str("scan_status") != domain.ScanWaived || r.str("verification_status") != domain.VerificationSkipped ||
		r.body["scan_waiver"].(map[string]any)["reason"] != "lodash is only used at build time" {
		t.Fatalf("waived build: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+blocked+":waive-scan", map[string]any{"reason": "again"}, bearer(w.adminA), hA), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, "/custom-images/"+image+":publish", map[string]any{"revision": 1}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/custom-images/"+image+":publish", map[string]any{"revision": 1}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if r.body["published_revision"].(float64) != 1 || r.str("status") != "active" {
		t.Fatalf("published: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/custom-images/"+image+":publish", map[string]any{"revision": 9}, bearer(w.adminA), hA), http.StatusNotFound, "NOT_FOUND")
	if auditCount(t, "waiveCustomImageBuildScan", blocked, "success") != 1 || auditCount(t, "publishCustomImage", image, "success") != 1 {
		t.Fatal("waiver and publish must be audited")
	}
	eventually(t, "image tag", func() bool {
		return c.do(http.MethodGet, "/custom-image-builds/"+blocked, nil, bearer(w.adminA), hA).str("image_tag") != ""
	})
	tag := c.do(http.MethodGet, "/custom-image-builds/"+blocked, nil, bearer(w.adminA), hA).str("image_tag")
	repo := "opengent/t-" + strings.ToLower(strings.TrimPrefix(w.tenantA, "tnt_")) + "/vuln"
	if !strings.HasPrefix(tag, "r1-") || head(reg.host+"/"+repo+":"+tag) != nil {
		t.Fatalf("tag %q not in the registry", tag)
	}
	expect(t, c.do(http.MethodPost, "/custom-images/"+image+":deprecate", nil, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/custom-images/"+image+":deprecate", nil, bearer(w.adminA), hA), http.StatusConflict, "INVALID_STATE")
	if r = c.do(http.MethodPost, "/custom-images/"+image+":publish", map[string]any{"revision": 1}, bearer(w.adminA), hA); r.str("status") != "active" {
		t.Fatalf("republish: %v", r.body)
	}

	scanner.critical.Store(false)
	scanner.fail.Store(true)
	img2 := c.do(http.MethodPost, "/custom-images", map[string]any{"key": "tools", "name": "Tools", "spec": map[string]any{"version": 1, "apt": []string{"jq"}}}, bearer(w.adminA), hA).str("id")
	failed := c.do(http.MethodPost, "/custom-images/"+img2+":build", nil, bearer(w.adminA), hA).str("id")
	r = waitBuild(failed, domain.BuildRejected, domain.BuildSucceeded, domain.BuildFailed)
	if r.str("error_code") != domain.BuildErrScanFailed || r.str("scan_status") != domain.ScanFailed {
		t.Fatalf("scan failure: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+failed+":waive-scan", map[string]any{"reason": "x"}, bearer(w.adminA), hA), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, "/custom-images/"+img2+":publish", map[string]any{"revision": 1}, bearer(w.adminA), hA), http.StatusConflict, "IMAGE_NOT_READY")
	scanner.fail.Store(false)
	expect(t, c.do(http.MethodPost, "/custom-image-builds/"+failed+":rescan", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/custom-image-builds/"+failed+":rescan", nil, bearer(w.adminA), hA)
	expect(t, r, http.StatusAccepted, "")
	rescan := r.str("id")
	if r.str("trigger") != domain.BuildTriggerRescan || r.str("source_build_id") != failed {
		t.Fatalf("rescan build: %v", r.body)
	}
	r = waitBuild(rescan, domain.BuildSucceeded, domain.BuildRejected, domain.BuildFailed)
	if r.str("status") != domain.BuildSucceeded || r.str("scan_status") != domain.ScanPassed ||
		r.str("image_ref") != c.do(http.MethodGet, "/custom-image-builds/"+failed, nil, bearer(w.adminA), hA).str("image_ref") {
		t.Fatalf("rescanned: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/custom-images/"+img2+":publish", map[string]any{"revision": 1}, bearer(w.adminA), hA), http.StatusOK, "")

	node, _, _ := lp.setupFakeNode(t)
	r = c.do(http.MethodPost, "/custom-images", map[string]any{"key": "proj", "name": "Proj", "project_id": w.p2, "spec": map[string]any{"version": 1, "apt": []string{"git"}}}, bearer(w.memberA), hA)
	expect(t, r, http.StatusCreated, "")
	projImage := r.str("id")
	expect(t, c.do(http.MethodPost, "/custom-images/"+projImage+":publish", map[string]any{"revision": 1}, bearer(w.memberA), hA), http.StatusConflict, "IMAGE_APPROVAL_REQUIRED")
	expect(t, c.do(http.MethodPost, "/custom-images/"+projImage+"/revisions/1:approve", nil, bearer(w.adminA), hA), http.StatusOK, "")
	verifyBuild := func(fail bool, change string) response {
		t.Helper()
		node.rt.selfcheckFails.Store(fail)
		id := c.do(http.MethodPost, "/custom-images/"+projImage+":build", nil, bearer(w.memberA), hA).str("id")
		r := waitBuild(id, domain.BuildVerifying, domain.BuildSucceeded, domain.BuildRejected, domain.BuildFailed)
		if r.str("status") != domain.BuildVerifying || r.str("verification_status") != domain.VerificationRunning || r.str("verification_id") == "" {
			t.Fatalf("verifying: %v", r.body)
		}
		vid := r.str("verification_id")
		require := func(ok bool, msg string, args ...any) {
			if !ok {
				t.Fatalf(msg, args...)
			}
		}
		if err := lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		var instanceID string
		if err := platformRow(`SELECT coalesce(instance_id, '') FROM runtime_verifications WHERE id = $1`, vid).Scan(&instanceID); err != nil || instanceID == "" {
			t.Fatalf("verification instance: %q %v", instanceID, err)
		}
		eventually(t, "verification instance ensured", func() bool {
			node.mu.Lock()
			defer node.mu.Unlock()
			return node.lastEnsure.GetInstanceId() == instanceID
		})
		node.mu.Lock()
		ensured := node.lastEnsure.GetImage()
		auth := node.lastEnsure.GetRegistryAuth()
		node.mu.Unlock()
		require(ensured == r.str("image_ref") && auth.GetToken() != "", "verification instance image %s (auth %v), build %s", ensured, auth, r.str("image_ref"))
		var owner string
		_ = platformRow(`SELECT owner_id FROM agent_instances WHERE id = $1`, instanceID).Scan(&owner)
		require(owner == mustUserID(t, c, w.memberA), "verification owner: %s", owner)
		eventually(t, "verification instance running", func() bool {
			var state string
			return platformRow(`SELECT state FROM agent_instances WHERE id = $1`, instanceID).Scan(&state) == nil &&
				(state == "running" || state == "deleting" || state == "purged")
		})
		if change == "blocked" {
			tag, err := platformExec(`UPDATE runtime_versions SET is_default=false, status='blocked'
				WHERE id = (SELECT runtime_version_id FROM runtime_verifications WHERE id = $1)`, vid)
			require(err == nil && tag.RowsAffected() == 1, "block verification runtime: %v", err)
			defer func() {
				tag, err := platformExec(`UPDATE runtime_versions SET is_default=true, status='published'
					WHERE id = (SELECT runtime_version_id FROM runtime_verifications WHERE id = $1)`, vid)
				require(err == nil && tag.RowsAffected() == 1, "restore verification runtime: %v", err)
			}()
		}
		if change == "metadata" {
			tag, err := platformExec(`UPDATE runtime_versions SET metadata_revision = metadata_revision + 1
				WHERE id = (SELECT runtime_version_id FROM runtime_verifications WHERE id = $1)`, vid)
			require(err == nil && tag.RowsAffected() == 1, "change verification metadata: %v", err)
		}
		if err := lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		eventually(t, "verification instance purged", func() bool {
			var state string
			return platformRow(`SELECT state FROM agent_instances WHERE id = $1`, instanceID).Scan(&state) == nil && state == "purged"
		})
		want, outcome := domain.VerificationPassed, domain.BuildSucceeded
		if fail || change != "" {
			want, outcome = domain.VerificationFailed, domain.BuildRejected
		}
		var result, reason, finished, gate, buildStatus string
		err := platformRow(`SELECT v.status, v.error, a.params_digest->>'status', g.params_digest->>'verification_status', g.params_digest->>'status'
			FROM runtime_verifications v
			JOIN audit_logs a ON a.resource_id=v.custom_image_build_id AND a.action='imageVerificationFinished' AND a.params_digest->>'verification_id'=v.id
			JOIN audit_logs g ON g.resource_id=v.custom_image_build_id AND g.action='gateCustomImageBuild' AND g.params_digest->>'verification_id'=v.id AND g.params_digest->>'status'<>'verifying'
			WHERE v.id=$1`, vid).Scan(&result, &reason, &finished, &gate, &buildStatus)
		if err != nil || result != want || (reason != "") != (want == domain.VerificationFailed) || finished != want || gate != want || buildStatus != outcome {
			t.Errorf("verification=%s errorPresent=%t finished=%s gate=%s/%s want=%s/%s err=%v", result, reason != "", finished, buildStatus, gate, want, outcome, err)
		}
		return c.do(http.MethodGet, "/custom-image-builds/"+id, nil, bearer(w.adminA), hA)
	}
	r = verifyBuild(true, "")
	if r.str("status") != domain.BuildRejected || r.str("error_code") != domain.BuildErrVerificationFailed || r.str("verification_status") != domain.VerificationFailed {
		t.Fatalf("failed verification: %v", r.body)
	}
	r = verifyBuild(false, "metadata")
	if r.str("status") != domain.BuildRejected || r.str("error_code") != domain.BuildErrVerificationFailed {
		t.Fatalf("accepted late verification after metadata changed: %v", r.body)
	}
	r = verifyBuild(false, "blocked")
	if r.str("status") != domain.BuildRejected || r.str("error_code") != domain.BuildErrVerificationFailed {
		t.Fatal("accepted late verification after the Runtime was blocked")
	}
	r = verifyBuild(false, "")
	if r.str("status") != domain.BuildSucceeded || r.str("verification_status") != domain.VerificationPassed {
		t.Fatalf("passed verification: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/custom-images/"+projImage+":publish", map[string]any{"revision": 1}, bearer(w.memberA), hA), http.StatusOK, "")
	passedID := r.str("verification_id")
	again := c.do(http.MethodPost, "/custom-images/"+projImage+":build", nil, bearer(w.memberA), hA).str("id")
	if r = waitBuild(again, domain.BuildSucceeded, domain.BuildVerifying, domain.BuildRejected); r.str("verification_status") != domain.VerificationSkipped {
		t.Fatalf("second build of a verified revision: %v", r.body)
	}

	if passedID == "" || r.str("verification_id") != passedID {
		t.Fatal("the second build lost the verification it reused")
	}

	superImgRes := c.do(http.MethodPost, "/custom-images", map[string]any{
		"key": "proj-super", "name": "Proj Super", "project_id": w.p2,
		"spec": map[string]any{"version": 1, "apt": []string{"git"}},
	}, bearer(w.super), hA)
	expect(t, superImgRes, http.StatusCreated, "")
	superImg := superImgRes.str("id")
	superRev := c.do(http.MethodGet, "/custom-images/"+superImg+"/revisions/1", nil, bearer(w.adminA), hA)
	expect(t, superRev, http.StatusOK, "")
	if superRev.str("approval_status") != domain.ApprovalApproved {
		expect(t, c.do(http.MethodPost, "/custom-images/"+superImg+"/revisions/1:approve", nil, bearer(w.adminA), hA), http.StatusOK, "")
	}
	node.rt.selfcheckFails.Store(false)
	superBuildID := c.do(http.MethodPost, "/custom-images/"+superImg+":build", nil, bearer(w.super), hA).str("id")
	superBuild := waitBuild(superBuildID, domain.BuildVerifying, domain.BuildSucceeded, domain.BuildRejected, domain.BuildFailed)
	if superBuild.str("status") != domain.BuildVerifying || superBuild.str("verification_id") == "" {
		t.Fatalf("super-triggered build verifying: %v", superBuild.body)
	}
	if err := lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var superVerifInst string
	if err := platformRow(`SELECT coalesce(instance_id, '') FROM runtime_verifications WHERE id = $1`, superBuild.str("verification_id")).Scan(&superVerifInst); err != nil || superVerifInst == "" {
		t.Fatalf("super-triggered verification instance: %q %v", superVerifInst, err)
	}
	eventually(t, "super verification instance running", func() bool {
		var state string
		return platformRow(`SELECT state FROM agent_instances WHERE id = $1`, superVerifInst).Scan(&state) == nil &&
			(state == "running" || state == "deleting" || state == "purged")
	})
	if err := lp.built.RuntimeVerifications.SweepVerifications(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "super verification instance purged", func() bool {
		var state string
		return platformRow(`SELECT state FROM agent_instances WHERE id = $1`, superVerifInst).Scan(&state) == nil && state == "purged"
	})
	superDone := c.do(http.MethodGet, "/custom-image-builds/"+superBuildID, nil, bearer(w.adminA), hA)
	if superDone.str("status") != domain.BuildSucceeded || superDone.str("verification_status") != domain.VerificationPassed {
		t.Fatalf("super-triggered build passed: %v", superDone.body)
	}
	expect(t, c.do(http.MethodPost, "/custom-images/"+superImg+":publish", map[string]any{"revision": 1}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodDelete, "/custom-images/"+superImg, nil, bearer(w.adminA), hA), http.StatusNoContent, "")

	if _, err := platformExec(`UPDATE tenants SET quota_overrides = quota_overrides || '{"image_storage_gib": 0}'::jsonb WHERE id = $1`, w.tenantA); err != nil {
		t.Fatal(err)
	}
	over := c.do(http.MethodPost, "/custom-images/"+img2+":build", nil, bearer(w.adminA), hA).str("id")
	r = waitBuild(over, domain.BuildRejected, domain.BuildSucceeded, domain.BuildFailed)
	if r.str("error_code") != domain.BuildErrQuotaExceeded || r.str("image_ref") != "" {
		t.Fatalf("over quota: %v", r.body)
	}
	tagRef, _ := name.NewTag(reg.host + "/opengent/t-" + strings.ToLower(strings.TrimPrefix(w.tenantA, "tnt_")) + "/tools:" + domain.StagingTag(over))
	if _, err := remote.Head(tagRef, reg.auth(t, tagRef.Context().RepositoryStr(), "pull")); err == nil {
		t.Fatal("an over-quota image must not be pushed")
	}
	if _, err := platformExec(`UPDATE tenants SET quota_overrides = quota_overrides - 'image_storage_gib' WHERE id = $1`, w.tenantA); err != nil {
		t.Fatal(err)
	}

	blockedRef := c.do(http.MethodGet, "/custom-image-builds/"+failed, nil, bearer(w.adminA), hA).str("image_ref")
	now := time.Now().UTC()
	if err := lp.built.Registry.SweepImageGC(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := lp.built.Registry.SweepImageGC(ctx, now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	statusOf := func(id string) string {
		return c.do(http.MethodGet, "/custom-image-builds/"+id, nil, bearer(w.adminA), hA).str("status")
	}
	if statusOf(failed) != domain.BuildPruned || statusOf(rescan) != domain.BuildSucceeded || head(blockedRef) != nil {
		t.Fatalf("shared manifest: failed=%s rescan=%s head=%v", statusOf(failed), statusOf(rescan), head(blockedRef))
	}
	if statusOf(blocked) != domain.BuildSucceeded {
		t.Fatalf("published build must be retained: %s", statusOf(blocked))
	}
	var rejectedID, rejectedRef string
	if err := platformRow(`SELECT id, image_ref FROM custom_image_builds WHERE custom_image_id = $1 AND error_code = $2`, projImage, domain.BuildErrVerificationFailed).Scan(&rejectedID, &rejectedRef); err != nil {
		t.Fatal(err)
	}
	if statusOf(rejectedID) != domain.BuildPruned || head(rejectedRef) == nil {
		t.Fatalf("unreferenced build must be reclaimed: %s head=%v", statusOf(rejectedID), head(rejectedRef))
	}
}
