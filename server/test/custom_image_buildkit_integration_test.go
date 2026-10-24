//go:build integration

package test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	stdlog "log"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	dockerclient "github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// buildkitBase 是真实 BuildKit 测试的基础镜像（需要 bash 运行规范中的 run 命令）。
const buildkitBase = "debian:trixie-slim"

type msgRecorder struct {
	mu   sync.Mutex
	msgs []*tunnelv1.AgentMessage
}

func (r *msgRecorder) Send(_ context.Context, m *tunnelv1.AgentMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
	return nil
}

func (r *msgRecorder) snapshot() []*tunnelv1.AgentMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*tunnelv1.AgentMessage(nil), r.msgs...)
}

// TestCustomImageBuildRealBuildKit 在本机 Docker 上用真实的 rootless BuildKit 容器构建一个规范（文件、环境变量与 run 命令），
// 经 Node Agent 的 publish 推送到仓库，检查产物以基础镜像的层开头、新增层包含 run 的结果。需要 Docker 与外网
// （拉取 BuildKit 与基础镜像），设置 OPENGENT_TEST_BUILDKIT=1 时运行；构建、冒烟与扫描容器默认以 runc 运行，
// OPENGENT_TEST_BUILDKIT_RUNTIME=runsc 时以该 Docker 运行时运行（主机上 runsc 已注册为 Docker 运行时）。结束后检查
// 构建没有在主机上留下容器与匿名卷（产物卷、扫描卷与 BuildKit 的缓存卷随容器删除）。
func TestCustomImageBuildRealBuildKit(t *testing.T) {
	if os.Getenv("OPENGENT_TEST_BUILDKIT") != "1" {
		t.Skip("set OPENGENT_TEST_BUILDKIT=1 to run a real rootless BuildKit build")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	pull, err := cli.ImagePull(ctx, buildkitBase, dockerclient.ImagePullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pull.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	saved, err := cli.ImageSave(ctx, []string{buildkitBase})
	if err != nil {
		t.Fatal(err)
	}
	baseTar := filepath.Join(t.TempDir(), "base.tar")
	f, _ := os.Create(baseTar)
	_, err = io.Copy(f, saved)
	_ = saved.Close()
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	debian, err := tarball.ImageFromPath(baseTar, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟 Runtime 镜像：Debian 加上平台组件的替身（冒烟检查实际执行它们）与平台入口（CI4 的配置检查要求与基础镜像一致）。
	baseImg, err := withRuntimeStubs(debian)
	if err != nil {
		t.Fatal(err)
	}
	reg := httptest.NewServer(ggcrregistry.New(ggcrregistry.Logger(stdlog.New(io.Discard, "", 0))))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")
	baseTag, _ := name.NewTag(host + "/opengent/platform/runtime:base")
	if err := remote.Write(baseTag, baseImg); err != nil {
		t.Fatal(err)
	}
	pushed, err := remote.Image(baseTag)
	if err != nil {
		t.Fatal(err)
	}
	baseDigest, _ := pushed.Digest()
	baseManifest, _ := pushed.Manifest()

	sandboxRuntime := os.Getenv("OPENGENT_TEST_BUILDKIT_RUNTIME")
	danglingBefore := danglingVolumes(ctx, t, cli)
	prov, err := docker.New(docker.Options{}) // 开放模式：本机没有出站代理镜像
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prov.Close() }()
	const tenantID = "tnt_buildkittest"
	defer func() {
		_, _ = cli.NetworkRemove(context.Background(), "og-"+tenantID, dockerclient.NetworkRemoveOptions{})
	}()
	agent := nodeagent.New(stubProvider{}, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	work := t.TempDir()
	trivyCache := os.Getenv("OPENGENT_TEST_TRIVY_CACHE")
	if trivyCache != "" {
		copyTrivyCache(t, trivyCache, filepath.Join(work, "trivy"))
	}
	agent.SetBuilder(nodeagent.BuildOptions{Builder: prov, Scanner: prov, WorkDir: work})
	rec := &msgRecorder{}
	agent.SetSender(rec)

	spec := domain.CustomImageSpec{
		Version: 1, Env: map[string]string{"JAVA_OPTS": "-Xmx1g"}, Files: []domain.CustomImageFile{{Path: "/etc/og-test/config", Content: "x=1\n"}},
		Run: []string{"echo built-by-buildkit > /etc/og-test/run && test -f /etc/og-test/config"},
	}
	rendered, _, err := domain.RenderCustomImage(spec)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(rendered.Dockerfile))
	raw, _ := json.Marshal(spec)
	repo := host + "/opengent/t-buildkittest/real"
	agent.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: &tunnelv1.RunImageBuild{
		BuildId: "cib_buildkittest", TenantId: tenantID, Spec: raw, DockerfileSha256: hex.EncodeToString(sum[:]),
		BaseImage: host + "/opengent/platform/runtime@" + baseDigest.String(), Platform: "linux/" + runtime.GOARCH,
		Limits: &tunnelv1.Resources{CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 8 << 30}, TimeoutSeconds: 600, LogLimitBytes: 10 << 20,
		PushRepository: repo, PushTag: "staging-cib_buildkittest", PushToken: "unused-token-for-in-memory-registry", MaxAddedBytes: 1 << 30,
		SandboxRuntime: sandboxRuntime,
	}}})
	var final *tunnelv1.ImageBuildStatus
	deadline := time.Now().Add(12 * time.Minute)
	for final == nil && time.Now().Before(deadline) {
		for _, m := range rec.snapshot() {
			if s := m.GetImageBuildStatus(); s != nil && domain.BuildFinished(s.GetPhase()) {
				final = s
			}
		}
		time.Sleep(time.Second)
	}
	agent.Wait()
	var logs strings.Builder
	for _, m := range rec.snapshot() {
		logs.Write(m.GetImageBuildLog().GetData())
	}
	if final == nil || final.GetPhase() != domain.BuildBuilt {
		t.Fatalf("build result %+v\n%s", final, logs.String())
	}
	t.Logf("build log:\n%s", logs.String())
	// 冒烟在真实容器中执行（og-init selfcheck、登录 shell 中的 t3 与环境变量）；没有本机漏洞库时扫描结果为失败。
	if final.GetScan().GetOk() != (trivyCache != "") {
		t.Fatalf("scan result %+v (trivy cache %q)", final.GetScan(), trivyCache)
	}
	for _, want := range []string{
		"load build definition from Dockerfile", "exporting to oci image format", "[smoke] ok   og-init-selfcheck",
		"[smoke] ok   env.JAVA_OPTS", "[smoke] ok   login-shell-path", "[publish] pushed",
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q", want)
		}
	}
	// 产物：基础层原样保留，新增层包含 run 写入的文件与环境变量脚本。
	ref, _ := name.NewDigest(repo + "@" + final.GetImageDigest())
	img, err := remote.Image(ref)
	if err != nil {
		t.Fatal(err)
	}
	mf, _ := img.Manifest()
	if len(mf.Layers) <= len(baseManifest.Layers) {
		t.Fatalf("no new layers: %d", len(mf.Layers))
	}
	for i, l := range baseManifest.Layers {
		if mf.Layers[i].Digest != l.Digest {
			t.Fatalf("base layer %d changed", i)
		}
	}
	found := map[string]string{}
	layers, _ := img.Layers()
	for _, l := range layers[len(baseManifest.Layers):] {
		rc, err := l.Uncompressed()
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(rc)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(h.Name, "etc/og-test/") || h.Name == "etc/profile.d/50-opengent-image.sh" {
				b, _ := io.ReadAll(tr)
				found[h.Name] = string(b)
			}
		}
		_ = rc.Close()
	}
	if found["etc/og-test/run"] != "built-by-buildkit\n" || found["etc/og-test/config"] != "x=1\n" ||
		!strings.Contains(found["etc/profile.d/50-opengent-image.sh"], "JAVA_OPTS") {
		t.Fatalf("new layers: %v", found)
	}
	cfg, _ := img.ConfigFile()
	if strings.Join(cfg.Config.Entrypoint, " ") != "tini -- /opt/opengent/runtime/og-init" {
		t.Fatalf("entrypoint: %v", cfg.Config.Entrypoint)
	}
	if ids, _ := prov.ListBuilds(ctx); len(ids) != 0 {
		t.Fatalf("build containers left behind: %v", ids)
	}
	if sandboxRuntime != "" && !strings.Contains(logs.String(), "(runtime "+sandboxRuntime+")") {
		t.Errorf("the builder did not run with runtime %s", sandboxRuntime)
	}
	for v := range danglingVolumes(ctx, t, cli) {
		if !danglingBefore[v] {
			t.Errorf("anonymous volume %s left behind by the build", v)
		}
	}
}

// danglingVolumes 返回主机上没有任何容器使用的卷。
func danglingVolumes(ctx context.Context, t *testing.T, cli *dockerclient.Client) map[string]bool {
	t.Helper()
	res, err := cli.VolumeList(ctx, dockerclient.VolumeListOptions{Filters: dockerclient.Filters{}.Add("dangling", "true")})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, v := range res.Items {
		out[v.Name] = true
	}
	return out
}

// withRuntimeStubs 在基础镜像上加一层平台组件的替身并设置平台入口。
func withRuntimeStubs(img v1.Image) (v1.Image, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	script := func(name, body string) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write([]byte(body))
		return err
	}
	version := "#!/bin/sh\necho 1.0.0\n"
	for _, d := range []string{"opt/", "opt/opengent/", "opt/opengent/runtime/"} {
		if err := tw.WriteHeader(&tar.Header{Name: d, Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
			return nil, err
		}
	}
	files := map[string]string{
		"opt/opengent/runtime/og-init":       "#!/bin/sh\necho '[{\"name\":\"t3\",\"status\":\"pass\",\"detail\":\"1.0.0\"}]'\n",
		"opt/opengent/runtime/runtime-agent": "#!/bin/sh\nexit 2\n",
		"usr/local/bin/t3":                   version, "usr/local/bin/codex": version, "usr/local/bin/claude": version, "usr/local/bin/node": version,
	}
	for _, n := range []string{"opt/opengent/runtime/og-init", "opt/opengent/runtime/runtime-agent", "usr/local/bin/t3", "usr/local/bin/codex", "usr/local/bin/claude", "usr/local/bin/node"} {
		if err := script(n, files[n]); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	raw := buf.Bytes()
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil })
	if err != nil {
		return nil, err
	}
	if img, err = mutate.AppendLayers(img, layer); err != nil {
		return nil, err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	cfg = cfg.DeepCopy()
	cfg.Config.Entrypoint, cfg.Config.Cmd = []string{"tini", "--", "/opt/opengent/runtime/og-init"}, nil
	return mutate.ConfigFile(img, cfg)
}

// copyTrivyCache 把本机的 Trivy 缓存（db/、java-db/，例如 trivy image --download-db-only 的结果）复制到构建机的漏洞库目录。
func copyTrivyCache(t *testing.T, src, dst string) {
	t.Helper()
	for _, kind := range []string{"db", "java-db"} {
		entries, err := os.ReadDir(filepath.Join(src, kind))
		if err != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Join(dst, kind), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			in, err := os.Open(filepath.Join(src, kind, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			out, err := os.Create(filepath.Join(dst, kind, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(out, in)
			_ = in.Close()
			_ = out.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	// 缓存中的 NextUpdate 可能已过期：测试不下载（来源为空），直接使用。
}

// TestCustomImageScanRealTrivy 用真实的 Trivy 容器重新扫描一个含已知 CRITICAL 漏洞（lodash 4.17.11，CVE-2019-10744）的
// 产物：经 Node Agent 的重新扫描路径拉取产物、准备漏洞库卷、无网络扫描并解析报告。需要 Docker 与本机漏洞库
// （OPENGENT_TEST_TRIVY_CACHE 指向 Trivy 缓存目录，含 db/ 与可选的 java-db/），设置 OPENGENT_TEST_TRIVY=1 时运行。
func TestCustomImageScanRealTrivy(t *testing.T) {
	cache := os.Getenv("OPENGENT_TEST_TRIVY_CACHE")
	if os.Getenv("OPENGENT_TEST_TRIVY") != "1" || cache == "" {
		t.Skip("set OPENGENT_TEST_TRIVY=1 and OPENGENT_TEST_TRIVY_CACHE to run a real Trivy scan")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	pull, err := cli.ImagePull(ctx, buildkitBase, dockerclient.ImagePullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pull.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	saved, err := cli.ImageSave(ctx, []string{buildkitBase})
	if err != nil {
		t.Fatal(err)
	}
	baseTar := filepath.Join(t.TempDir(), "base.tar")
	f, _ := os.Create(baseTar)
	_, err = io.Copy(f, saved)
	_ = saved.Close()
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	base, err := tarball.ImageFromPath(baseTar, nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	pkg := `{"name":"lodash","version":"4.17.11"}`
	for _, d := range []string{"usr/", "usr/local/", "usr/local/lib/", "usr/local/lib/node_modules/", "usr/local/lib/node_modules/lodash/"} {
		_ = tw.WriteHeader(&tar.Header{Name: d, Mode: 0o755, Typeflag: tar.TypeDir})
	}
	_ = tw.WriteHeader(&tar.Header{Name: "usr/local/lib/node_modules/lodash/package.json", Mode: 0o644, Size: int64(len(pkg)), Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte(pkg))
	_ = tw.Close()
	raw := buf.Bytes()
	added, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil })
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(base, added)
	if err != nil {
		t.Fatal(err)
	}
	reg := httptest.NewServer(ggcrregistry.New(ggcrregistry.Logger(stdlog.New(io.Discard, "", 0))))
	defer reg.Close()
	host := strings.TrimPrefix(reg.URL, "http://")
	baseTag, _ := name.NewTag(host + "/opengent/platform/runtime:base")
	imgTag, _ := name.NewTag(host + "/opengent/t-trivytest/vuln:staging")
	if err := remote.Write(baseTag, base); err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(imgTag, img); err != nil {
		t.Fatal(err)
	}
	baseDigest, _ := base.Digest()
	imgDigest, _ := img.Digest()
	prov, err := docker.New(docker.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prov.Close() }()
	work := t.TempDir()
	copyTrivyCache(t, cache, filepath.Join(work, "trivy"))
	agent := nodeagent.New(stubProvider{}, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	agent.SetBuilder(nodeagent.BuildOptions{Builder: prov, Scanner: prov, WorkDir: work})
	rec := &msgRecorder{}
	agent.SetSender(rec)
	spec, _ := json.Marshal(domain.CustomImageSpec{Version: 1})
	agent.HandleControl(ctx, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: &tunnelv1.RunImageBuild{
		BuildId: "cib_trivytest", TenantId: "tnt_trivytest", Spec: spec, BaseImage: host + "/opengent/platform/runtime@" + baseDigest.String(),
		Platform: "linux/" + runtime.GOARCH, LogLimitBytes: 10 << 20, RescanImage: host + "/opengent/t-trivytest/vuln@" + imgDigest.String(),
	}}})
	var final *tunnelv1.ImageBuildStatus
	deadline := time.Now().Add(15 * time.Minute)
	for final == nil && time.Now().Before(deadline) {
		for _, m := range rec.snapshot() {
			if s := m.GetImageBuildStatus(); s != nil && domain.BuildFinished(s.GetPhase()) {
				final = s
			}
		}
		time.Sleep(time.Second)
	}
	agent.Wait()
	var logs strings.Builder
	for _, m := range rec.snapshot() {
		logs.Write(m.GetImageBuildLog().GetData())
	}
	if final == nil || final.GetPhase() != domain.BuildBuilt || !final.GetScan().GetOk() {
		t.Fatalf("rescan result %+v\n%s", final, logs.String())
	}
	t.Logf("scan log:\n%s", logs.String())
	var lodash *tunnelv1.ImageVulnerability
	baseVulns := 0
	for _, v := range final.GetScan().GetVulnerabilities() {
		if v.GetId() == "CVE-2019-10744" {
			lodash = v
		}
		if v.GetBase() {
			baseVulns++
		}
	}
	if lodash == nil || lodash.GetBase() || lodash.GetSeverity() != domain.SeverityCritical || lodash.GetFixed() == "" {
		t.Fatalf("lodash vulnerability: %+v", lodash)
	}
	if baseVulns == 0 {
		t.Fatal("Debian vulnerabilities must be attributed to the base layer")
	}
	// 按默认策略（有修复版本的 CRITICAL 阻断）判定为 blocked。
	var vulns []domain.Vulnerability
	for _, v := range final.GetScan().GetVulnerabilities() {
		vulns = append(vulns, domain.Vulnerability{ID: v.GetId(), Severity: v.GetSeverity(), Fixed: v.GetFixed(), Base: v.GetBase()})
	}
	if status, n := domain.EvaluateScan(domain.ScanResult{OK: true, Vulns: vulns}, domain.EffectiveScanPolicy(domain.DefaultImageBuildSettings(), domain.DefaultImagePolicy())); status != domain.ScanBlocked || n == 0 {
		t.Fatalf("policy: %s %d", status, n)
	}
	if ids, _ := prov.ListBuilds(ctx); len(ids) != 0 {
		t.Fatalf("scan containers left behind: %v", ids)
	}
}
