//go:build integration

package test

import (
	"archive/tar"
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
// （拉取 BuildKit 与基础镜像），设置 OPENGENT_TEST_BUILDKIT=1 时运行；构建容器以 runc 运行（本机通常没有 gVisor）。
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
	baseImg, err := tarball.ImageFromPath(baseTar, nil)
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
	agent.SetBuilder(nodeagent.BuildOptions{Builder: prov, WorkDir: t.TempDir()})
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
	for _, want := range []string{"load build definition from Dockerfile", "exporting to oci image format", "[publish] pushed"} {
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
}
