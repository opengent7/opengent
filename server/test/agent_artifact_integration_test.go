//go:build integration

// Agent 制品（Agent Package，需求文档 §9.3，plan-execution-runtime.md 6.1）：拉取制品、拉取任务、手动上传与权限。
package test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/service"
)

// startArtifactStore 启动 S3 兼容的对象存储（测试进程经映射端口访问）。
func startArtifactStore(t *testing.T) (config.ObjectStore, *objectstore.Store) {
	t.Helper()
	ctx := context.Background()
	const bucket = "opengent-artifacts"
	s3, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: snapshotS3Image, Cmd: []string{"server", "/data"},
			Env:          map[string]string{"MINIO_ROOT_USER": "opengent", "MINIO_ROOT_PASSWORD": "opengent-secret"},
			ExposedPorts: []string{"9000/tcp"},
			WaitingFor:   wait.ForHTTP("/minio/health/live").WithPort("9000/tcp").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s3.Terminate(context.Background()) })
	endpoint, err := s3.PortEndpoint(ctx, "9000/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.ObjectStore{
		Endpoint: endpoint, Bucket: bucket, AccessKey: "opengent", SecretKey: "opengent-secret", Region: "us-east-1",
		AddressingStyle: config.AddressingPath, PresignTTL: 10 * time.Minute,
	}
	objects, err := objectstore.New(objectstore.Config{
		Endpoint: endpoint, Bucket: bucket, AccessKey: "opengent", SecretKey: "opengent-secret",
		Region: "us-east-1", AddressingStyle: objectstore.AddressingPath, PresignTTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := objects.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}
	return cfg, objects
}

// artifactTarball 是一个最小的合法制品。
func artifactTarball(t *testing.T, agent, version, platform string) []byte {
	t.Helper()
	b, err := makeArtifact(agent, version, platform)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func makeArtifact(agent, version, platform string) ([]byte, error) {
	m, err := json.Marshal(agentartifact.Manifest{Format: agentartifact.Format, Agent: agent, Version: version, Platform: platform, Entry: "bin/agent"})
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct {
		name string
		mode int64
		body []byte
	}{{agentartifact.ManifestName, 0o644, m}, {"bin/agent", 0o755, []byte("#!/bin/sh\necho " + version + "\n")}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.body); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// putGzip 以 application/gzip 上传制品。
func (c *client) putGzip(path string, data []byte, opts ...opt) response {
	c.t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/v1"+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/gzip")
	for _, o := range opts {
		o(req)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	out := response{status: rec.Code, header: rec.Header()}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.body); err != nil {
			c.t.Fatalf("PUT %s: decode body %q: %v", path, rec.Body.String(), err)
		}
	}
	return out
}

// fakeArtifactBuilder 代替 npm 源：按请求生成合法制品；fail 中的 "<版本>/<平台>" 返回错误。
type fakeArtifactBuilder struct{ fail map[string]bool }

func (b fakeArtifactBuilder) Build(_ context.Context, req agentartifact.BuildRequest, out io.Writer) (agentartifact.BuildResult, error) {
	if b.fail[req.Version+"/"+req.Platform] {
		return agentartifact.BuildResult{}, errors.New("npm registry: HTTP 404 for /@anthropic-ai%2fclaude-code/" + req.Version)
	}
	return buildFixture(req, out)
}

func buildFixture(req agentartifact.BuildRequest, out io.Writer) (agentartifact.BuildResult, error) {
	data, err := makeArtifact(req.Agent, req.Version, req.Platform)
	if err != nil {
		return agentartifact.BuildResult{}, err
	}
	if _, err := out.Write(data); err != nil {
		return agentartifact.BuildResult{}, err
	}
	m, err := agentartifact.Inspect(bytes.NewReader(data))
	if err != nil {
		return agentartifact.BuildResult{}, err
	}
	return agentartifact.BuildResult{SHA256: sha256Hex(data), Size: int64(len(data)), Manifest: m}, nil
}

func artifactsOf(t *testing.T, c *client, token, agent, version string) map[string]map[string]any {
	t.Helper()
	r := c.do(http.MethodGet, "/agents/"+agent+"/versions", nil, bearer(token))
	expect(t, r, http.StatusOK, "")
	for _, it := range r.body["items"].([]any) {
		v := it.(map[string]any)
		if v["version"] != version {
			continue
		}
		out := map[string]map[string]any{}
		list, _ := v["artifacts"].([]any)
		for _, a := range list {
			am := a.(map[string]any)
			out[am["platform"].(string)] = am
		}
		return out
	}
	t.Fatalf("version %s of %s not listed", version, agent)
	return nil
}

func TestAgentArtifacts(t *testing.T) {
	storeCfg, objects := startArtifactStore(t)
	c := newClient(t, func(cfg *config.Server) { cfg.ObjectStore = storeCfg })
	w := setupWorld(t, c)
	newVersion := func(agent string, extra map[string]any) string {
		v := strings.ReplaceAll(uniqueSlug("9"), "-", ".")
		body := map[string]any{"version": v}
		for k, x := range extra {
			body[k] = x
		}
		expect(t, c.do(http.MethodPost, "/agents/"+agent+"/versions", body, bearer(w.super)), http.StatusCreated, "")
		return v
	}
	ver := newVersion("claude-code", nil)
	fetch := func(token, agent, version string, body any) response {
		return c.do(http.MethodPost, "/agents/"+agent+"/versions/"+version+":fetch", body, bearer(token))
	}

	// 权限与参数。
	expect(t, fetch(w.adminA, "claude-code", ver, nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, fetch(w.memberA, "claude-code", ver, nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, fetch(w.super, "claude-code", "0.0.0-none", nil), http.StatusNotFound, "NOT_FOUND")
	expect(t, fetch(w.super, "claude-code", ver, map[string]any{"platforms": []string{"darwin-arm64"}}), http.StatusBadRequest, "INVALID_ARGUMENT")

	r := fetch(w.super, "claude-code", ver, nil)
	expect(t, r, http.StatusAccepted, "")
	versionID := r.str("id")
	arts := artifactsOf(t, c, w.memberA, "claude-code", ver)
	if len(arts) != 2 || arts["linux-x64"]["status"] != "pending" || arts["linux-arm64"]["source"] != "fetch" {
		t.Fatalf("pending artifacts: %v", arts)
	}
	expect(t, fetch(w.super, "claude-code", ver, map[string]any{"platforms": []string{"linux-x64"}}), http.StatusAccepted, "")
	if n := auditCount(t, "fetchAgentArtifacts", versionID, "success"); n != 2 {
		t.Fatalf("fetch audits: %d", n)
	}

	// 拉取任务：一个平台成功，一个平台连续失败 3 次后置为 failed。
	clk := clocktest.New(time.Now())
	fetcher := service.NewAgentArtifactFetcher(db, audit.NewRecorder(clk), clk, objects,
		fakeArtifactBuilder{fail: map[string]bool{ver + "/linux-arm64": true}}, slog.New(slog.DiscardHandler))
	ctx := context.Background()
	if err := fetcher.SweepAgentArtifacts(ctx); err != nil {
		t.Fatal(err)
	}
	arts = artifactsOf(t, c, w.memberA, "claude-code", ver)
	x64 := arts["linux-x64"]
	if x64["status"] != "ready" || len(x64["sha256"].(string)) != 64 || x64["size_bytes"].(float64) <= 0 || x64["ready_at"] == nil {
		t.Fatalf("ready artifact: %v", x64)
	}
	if arts["linux-arm64"]["status"] != "pending" || !strings.Contains(arts["linux-arm64"]["error"].(string), "HTTP 404") {
		t.Fatalf("retrying artifact: %v", arts["linux-arm64"])
	}
	key, _ := agentartifact.ObjectKey(x64["sha256"].(string))
	if info, err := objects.Stat(ctx, objectstore.PlatformScope(), key); err != nil || info.Size != int64(x64["size_bytes"].(float64)) {
		t.Fatalf("stored object: %+v %v", info, err)
	}
	for range 2 {
		clk.Advance(3 * time.Minute)
		if err := fetcher.SweepAgentArtifacts(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if arm := artifactsOf(t, c, w.memberA, "claude-code", ver)["linux-arm64"]; arm["status"] != "failed" {
		t.Fatalf("failed artifact: %v", arm)
	}
	if n := auditCount(t, "agentArtifactReady", versionID, "success"); n != 1 {
		t.Fatalf("ready audits: %d", n)
	}
	if n := auditCount(t, "agentArtifactFailed", versionID, "failure"); n != 1 {
		t.Fatalf("failed audits: %d", n)
	}
	// 失败的平台可以再次请求；已就绪的平台只有 force 时重新拉取。
	expect(t, fetch(w.super, "claude-code", ver, nil), http.StatusAccepted, "")
	arts = artifactsOf(t, c, w.memberA, "claude-code", ver)
	if arts["linux-arm64"]["status"] != "pending" || arts["linux-x64"]["status"] != "ready" {
		t.Fatalf("refetch without force: %v", arts)
	}
	expect(t, fetch(w.super, "claude-code", ver, map[string]any{"force": true, "platforms": []string{"linux-x64"}}), http.StatusAccepted, "")
	if arts = artifactsOf(t, c, w.memberA, "claude-code", ver); arts["linux-x64"]["status"] != "pending" {
		t.Fatalf("refetch with force: %v", arts)
	}

	// 手动上传（Cursor 没有 npm 来源，只能上传）。
	cursorVer := newVersion("cursor", nil)
	expect(t, fetch(w.super, "cursor", cursorVer, nil), http.StatusConflict, "INVALID_STATE")
	path := "/agents/cursor/versions/" + cursorVer + "/artifacts/linux-x64"
	good := artifactTarball(t, "cursor", cursorVer, "linux-x64")
	expect(t, c.putGzip(path, good, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.putGzip(path, artifactTarball(t, "cursor", "1.0.0", "linux-x64"), bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.putGzip(path, artifactTarball(t, "cursor", cursorVer, "linux-arm64"), bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.putGzip(path, []byte("not a tarball"), bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.putGzip("/agents/cursor/versions/0.0.0-none/artifacts/linux-x64", good, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.putGzip("/agents/cursor/versions/"+cursorVer+"/artifacts/linux-x86", good, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = c.putGzip(path, good, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "ready" || r.str("source") != "upload" || r.str("sha256") != sha256Hex(good) {
		t.Fatalf("upload: %v", r.body)
	}
	cursorID := ""
	for _, it := range c.do(http.MethodGet, "/agents/cursor/versions", nil, bearer(w.super)).body["items"].([]any) {
		if v := it.(map[string]any); v["version"] == cursorVer {
			cursorID = v["id"].(string)
		}
	}
	if n := auditCount(t, "uploadAgentArtifact", cursorID, "success"); n != 1 {
		t.Fatalf("upload audits: %d", n)
	}

	// 拉黑的版本不能拉取或上传；ACP Agent 没有制品。
	expect(t, c.do(http.MethodPost, "/agents/cursor/versions/"+cursorVer+":block", map[string]any{"reason": "CVE"}, bearer(w.super)), http.StatusOK, "")
	expect(t, c.putGzip(path, good, bearer(w.super)), http.StatusConflict, "INVALID_STATE")
	expect(t, fetch(w.super, "cursor", cursorVer, nil), http.StatusConflict, "INVALID_STATE")
	qwen := strings.ReplaceAll(uniqueSlug("7"), "-", ".")
	expect(t, c.do(http.MethodPost, "/agents/qwen-code/versions", map[string]any{"version": qwen, "packages": map[string]any{
		"npm": "@qwen-code/qwen-code@" + qwen, "integrity": "sha512-" + strings.Repeat("A", 86) + "==",
	}}, bearer(w.super)), http.StatusCreated, "")
	expect(t, fetch(w.super, "qwen-code", qwen, nil), http.StatusConflict, "INVALID_STATE")
	expect(t, c.putGzip("/agents/qwen-code/versions/"+qwen+"/artifacts/linux-x64", artifactTarball(t, "qwen-code", qwen, "linux-x64"), bearer(w.super)),
		http.StatusConflict, "INVALID_STATE")
}

func TestAgentArtifactsNeedObjectStorage(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	v := strings.ReplaceAll(uniqueSlug("8"), "-", ".")
	expect(t, c.do(http.MethodPost, "/agents/codex/versions", map[string]any{"version": v}, bearer(w.super)), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/agents/codex/versions/"+v+":fetch", nil, bearer(w.super)), http.StatusServiceUnavailable, "UNAVAILABLE")
	expect(t, c.putGzip("/agents/codex/versions/"+v+"/artifacts/linux-x64", artifactTarball(t, "codex", v, "linux-x64"), bearer(w.super)),
		http.StatusServiceUnavailable, "UNAVAILABLE")
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
