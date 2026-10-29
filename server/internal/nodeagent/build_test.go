package nodeagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const testPushToken = "push-token-0123456789abcdef"

// fakeBuildKit 模拟不可信的 build 步骤：读取基础镜像的 OCI layout，追加一层后写出产物（不运行容器）。
type fakeBuildKit struct {
	mode string // ok / fail / block / modify / leak / entrypoint
	// entries 非空时追加的层由这些 tar 条目组成（结构检查用例），否则是随机内容。
	entries []tarEntry

	mu       sync.Mutex
	specs    []docker.BuildSpec
	cleaned  []string
	dockerfi string
	policy   []byte
	// policyPath 是出站策略文件，构建期间读取以核对构建的规则。
	policyPath string
}

func (f *fakeBuildKit) RunBuild(ctx context.Context, spec docker.BuildSpec, log io.Writer) error {
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.mu.Unlock()
	df, err := os.ReadFile(filepath.Join(spec.ContextDir, "Dockerfile"))
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.dockerfi = string(df)
	f.mu.Unlock()
	if err := spec.BeforeStart(ctx, netip.MustParseAddr("10.213.9.2")); err != nil {
		return err
	}
	if p, err := os.ReadFile(f.policyPath); err == nil {
		f.mu.Lock()
		f.policy = p
		f.mu.Unlock()
	}
	_, _ = fmt.Fprintf(log, "#1 [internal] load build definition from Dockerfile\n#2 RUN apt-get install\n")
	switch f.mode {
	case "fail":
		return fmt.Errorf("%w: builder exited with status 1", docker.ErrBuildFailed)
	case "fail-network":
		_, _ = fmt.Fprintf(log, "#2 0.2 Err:1 http://deb.debian.org/debian trixie InRelease\n#2 0.2   Could not resolve 'deb.debian.org'\n")
		return fmt.Errorf("%w: builder exited with status 100", docker.ErrBuildFailed)
	case "runner-error":
		return errors.New("pull registry.example.com/opengent/egress:latest: Error response from daemon: i/o timeout")
	case "block":
		<-ctx.Done()
		return context.Cause(ctx)
	case "leak":
		_, _ = fmt.Fprintf(log, "token=%s\n", testPushToken)
	}
	idx, err := layout.ImageIndexFromPath(spec.BaseDir)
	if err != nil {
		return err
	}
	h, err := v1.NewHash(spec.BaseDigest)
	if err != nil {
		return err
	}
	base, err := idx.Image(h)
	if err != nil {
		return err
	}
	if f.mode == "modify" {
		base = empty.Image // 丢掉基础层
	}
	if f.mode == "entrypoint" {
		cfg, _ := base.ConfigFile()
		cfg = cfg.DeepCopy()
		cfg.Config.Entrypoint = []string{"/bin/sh"}
		if base, err = mutate.ConfigFile(base, cfg); err != nil {
			return err
		}
	}
	var extra v1.Layer
	if len(f.entries) > 0 {
		extra, err = tarLayer(f.entries)
	} else {
		extra, err = random.Layer(2048, "application/vnd.oci.image.layer.v1.tar+gzip")
	}
	if err != nil {
		return err
	}
	out, err := mutate.AppendLayers(base, extra)
	if err != nil {
		return err
	}
	lp, err := layout.Write(spec.OutputDir, empty.Index)
	if err != nil {
		return err
	}
	return lp.AppendImage(out)
}

func (f *fakeBuildKit) CleanupBuild(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleaned = append(f.cleaned, id)
	return nil
}

func (f *fakeBuildKit) ListBuilds(context.Context) ([]string, error) {
	return []string{"cib_leftover"}, nil
}

// recorder 收集节点发出的消息。
type recorder struct {
	mu   sync.Mutex
	msgs []*tunnelv1.AgentMessage
}

func (r *recorder) Send(_ context.Context, m *tunnelv1.AgentMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
	return nil
}

func (r *recorder) statuses() []*tunnelv1.ImageBuildStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*tunnelv1.ImageBuildStatus
	for _, m := range r.msgs {
		if s := m.GetImageBuildStatus(); s != nil {
			out = append(out, s)
		}
	}
	return out
}

func (r *recorder) logs() (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	trunc := false
	next := int32(0)
	for _, m := range r.msgs {
		if l := m.GetImageBuildLog(); l != nil {
			if l.GetSeq() != next {
				panic(fmt.Sprintf("log seq %d, want %d", l.GetSeq(), next))
			}
			next++
			b.Write(l.GetData())
			trunc = trunc || l.GetTruncated()
		}
	}
	return b.String(), trunc
}

func (r *recorder) final(t *testing.T) *tunnelv1.ImageBuildStatus {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range r.statuses() {
			if domain.BuildFinished(s.GetPhase()) {
				return s
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("build did not finish")
	return nil
}

type buildEnv struct {
	agent    *Agent
	rec      *recorder
	kit      *fakeBuildKit
	scanner  *fakeScanner
	base     string
	repo     string
	auth     *sync.Map
	stateDir string
}

func newBuildEnv(t *testing.T, mode string) *buildEnv {
	t.Helper()
	auth := &sync.Map{}
	reg := ggcrregistry.New(ggcrregistry.Logger(stdlog.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "" {
			auth.Store(h, true)
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	img, err := testRuntimeImage()
	if err != nil {
		t.Fatal(err)
	}
	baseRef, _ := name.NewTag(host + "/opengent/platform/runtime:v1")
	if err := remote.Write(baseRef, img, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: "amd64"})); err != nil {
		t.Fatal(err)
	}
	d, _ := img.Digest()
	state := t.TempDir()
	a := New(nil, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := &recorder{}
	a.SetSender(rec)
	a.SetEgress(&EgressWriter{Dir: filepath.Join(state, "egress"), Addr: fakeAddrs{}})
	kit := &fakeBuildKit{mode: mode, policyPath: filepath.Join(state, "egress", "policy.json")}
	scanner := &fakeScanner{}
	work := filepath.Join(state, "work", "image-builds")
	seedScanDB(t, filepath.Join(work, "trivy", "db"), "trivy.db")
	a.SetBuilder(BuildOptions{Builder: kit, Scanner: scanner, WorkDir: work, EgressSettle: time.Millisecond})
	return &buildEnv{agent: a, rec: rec, kit: kit, scanner: scanner, base: host + "/opengent/platform/runtime@" + d.String(), repo: host + "/opengent/t-tnt/java", auth: auth, stateDir: state}
}

func buildMsg(t *testing.T, env *buildEnv, id string, spec domain.CustomImageSpec) *tunnelv1.RunImageBuild {
	t.Helper()
	r, _, err := domain.RenderCustomImage(spec)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(r.Dockerfile))
	raw, _ := json.Marshal(spec)
	return &tunnelv1.RunImageBuild{
		BuildId: id, TenantId: "tnt_a", Spec: raw, DockerfileSha256: hex.EncodeToString(sum[:]), BaseImage: env.base,
		Platform: domain.PlatformAMD64, Limits: &tunnelv1.Resources{CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 1 << 30},
		TimeoutSeconds: 60, LogLimitBytes: 1 << 20, SandboxRuntime: "runsc",
		Egress:         &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{Domain: "deb.debian.org", Action: "allow", Ports: []uint32{80, 443}}}},
		PushRepository: env.repo, PushTag: domain.StagingTag(id), PushToken: testPushToken, MaxAddedBytes: 1 << 30,
	}
}

var testSpec = domain.CustomImageSpec{
	Version: 1, Apt: []string{"postgresql-client"}, Npm: []string{"pnpm@9.15.0"},
	Env:   map[string]string{"JAVA_HOME": "/usr/lib/jvm/java"},
	Files: []domain.CustomImageFile{{Path: "/etc/pip.conf", Mode: "0640", Content: "[global]\n"}},
}

func TestBuildRunnerBuildsAndPublishes(t *testing.T) {
	env := newBuildEnv(t, "leak")
	m := buildMsg(t, env, "cib_ok", testSpec)
	env.agent.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: m}})
	// 重复下发被忽略。
	env.agent.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: m}})
	st := env.rec.final(t)
	env.agent.Wait()
	if st.GetPhase() != domain.BuildBuilt || st.GetBuildId() != "cib_ok" || st.GetTenantId() != "tnt_a" {
		t.Fatalf("final status: %+v", st)
	}
	var phases []string
	for _, s := range env.rec.statuses() {
		phases = append(phases, s.GetPhase())
	}
	if strings.Join(phases, ",") != "building,scanning,publishing,built" {
		t.Fatalf("phases: %v", phases)
	}
	// 产物在 staging 标签上，digest 与回报一致；只追加了一层。
	tag, _ := name.NewTag(env.repo + ":" + domain.StagingTag("cib_ok"))
	desc, err := remote.Head(tag)
	if err != nil || desc.Digest.String() != st.GetImageDigest() {
		t.Fatalf("pushed image: %v %v", desc, err)
	}
	if len(st.GetLayers()) != 3 || !st.GetLayers()[0].GetBase() || !st.GetLayers()[1].GetBase() || st.GetLayers()[2].GetBase() ||
		st.GetAddedBytes() != st.GetLayers()[2].GetSize() || st.GetAddedBytes() <= 0 {
		t.Fatalf("layers: %+v added %d", st.GetLayers(), st.GetAddedBytes())
	}
	if _, ok := env.auth.Load("Bearer " + testPushToken); !ok {
		t.Fatal("publish must push with the build's push token")
	}
	// 构建上下文由同一个渲染函数生成；构建容器参数。
	if len(env.kit.specs) != 1 {
		t.Fatalf("builder runs: %d", len(env.kit.specs))
	}
	spec := env.kit.specs[0]
	if spec.SandboxRuntime != "runsc" || spec.CPUMillis != 2000 || spec.MemoryBytes != 4<<30 || spec.Image != DefaultBuildKitImage ||
		!strings.HasPrefix(spec.BaseDigest, "sha256:") || spec.Platform != domain.PlatformAMD64 {
		t.Fatalf("build spec: %+v", spec)
	}
	if !strings.Contains(env.kit.dockerfi, "FROM base") || !strings.Contains(env.kit.dockerfi, "'postgresql-client'") {
		t.Fatalf("dockerfile: %s", env.kit.dockerfi)
	}
	// 出站：构建期间策略文件中有构建的固定地址与租户规则，结束后移除。
	var pf egress.PolicyFile
	if err := json.Unmarshal(env.kit.policy, &pf); err != nil || len(pf.Instances) != 1 || pf.Instances[0].InstanceID != "cib_ok" ||
		pf.Instances[0].IP != netip.MustParseAddr("10.213.9.2") || len(pf.Policies["build:cib_ok"].Rules) == 0 {
		t.Fatalf("policy during the build: %s (%v)", env.kit.policy, err)
	}
	after, _ := os.ReadFile(filepath.Join(env.stateDir, "egress", "policy.json"))
	if strings.Contains(string(after), "cib_ok") {
		t.Fatalf("build egress entry must be removed: %s", after)
	}
	// 日志：各步骤都有输出，令牌被掩码。
	logs, trunc := env.rec.logs()
	for _, want := range []string{"[prepare] rendering", "[prepare] pulling base image", "RUN apt-get install", "[check] checking", "[smoke] running", "[scan] scanning", "[publish] pushed", "token=[redacted]"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, testPushToken) || trunc {
		t.Fatalf("token leaked or truncated:\n%s", logs)
	}
	// 清理：构建容器与工作目录。
	if len(env.kit.cleaned) != 1 || env.kit.cleaned[0] != "cib_ok" {
		t.Fatalf("cleanup: %v", env.kit.cleaned)
	}
	if _, err := os.Stat(filepath.Join(env.stateDir, "work", "image-builds", "builds", "cib_ok")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("work dir must be removed")
	}
	if len(env.agent.activeBuilds()) != 0 {
		t.Fatal("no active builds")
	}
	// 第二次构建复用基础镜像缓存。
	env.rec.msgs = nil
	m2 := buildMsg(t, env, "cib_ok2", testSpec)
	env.agent.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: m2}})
	if st := env.rec.final(t); st.GetPhase() != domain.BuildBuilt {
		t.Fatalf("second build: %+v", st)
	}
	env.agent.Wait()
}

func TestBuildRunnerFailures(t *testing.T) {
	cases := []struct {
		name, mode   string
		mutate       func(*tunnelv1.RunImageBuild)
		phase, code  string
		builderCalls int
	}{
		{"build command fails", "fail", nil, domain.BuildFailed, domain.BuildErrFailed, 1},
		{"base layers modified", "modify", nil, domain.BuildRejected, domain.BuildErrBaseModified, 1},
		{"added layers too large", "ok", func(m *tunnelv1.RunImageBuild) { m.MaxAddedBytes = 10 }, domain.BuildRejected, domain.BuildErrImageTooLarge, 1},
		{"dockerfile mismatch", "ok", func(m *tunnelv1.RunImageBuild) { m.DockerfileSha256 = strings.Repeat("0", 64) }, domain.BuildFailed, domain.BuildErrPrepareFailed, 0},
		{"base not pinned", "ok", func(m *tunnelv1.RunImageBuild) { m.BaseImage = strings.Split(m.BaseImage, "@")[0] + ":v1" }, domain.BuildFailed, domain.BuildErrPrepareFailed, 0},
		{"step timeout", "block", func(m *tunnelv1.RunImageBuild) { m.TimeoutSeconds = 1 }, domain.BuildFailed, domain.BuildErrTimeout, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newBuildEnv(t, c.mode)
			m := buildMsg(t, env, "cib_x", testSpec)
			if c.mutate != nil {
				c.mutate(m)
			}
			env.agent.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: m}})
			st := env.rec.final(t)
			env.agent.Wait()
			if st.GetPhase() != c.phase || st.GetErrorCode() != c.code || st.GetImageDigest() != "" {
				t.Fatalf("status: %+v", st)
			}
			if len(env.kit.specs) != c.builderCalls || len(env.kit.cleaned) != 1 {
				t.Fatalf("builder calls %d, cleanups %v", len(env.kit.specs), env.kit.cleaned)
			}
			if logs, _ := env.rec.logs(); !strings.Contains(logs, c.code) {
				t.Fatalf("log should name the failure:\n%s", logs)
			}
		})
	}
}

// 构建命令因出站被拒失败时，状态消息提示检查出站规则；构建器自己没跑起来（拉取镜像失败等）是准备失败并带上原因，
// 而不是笼统的内部错误。
func TestBuildRunnerFailureMessages(t *testing.T) {
	cases := []struct {
		name, mode, code, want, notWant string
	}{
		{"plain build failure", "fail", domain.BuildErrFailed, "see the build log", "egress"},
		{"network errors in the build log", "fail-network", domain.BuildErrFailed, "egress rules and presets", "see the build log"},
		{"the builder could not run", "runner-error", domain.BuildErrPrepareFailed, "pull registry.example.com/opengent/egress:latest", "internal error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newBuildEnv(t, c.mode)
			m := buildMsg(t, env, "cib_x", testSpec)
			env.agent.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: m}})
			st := env.rec.final(t)
			env.agent.Wait()
			if st.GetPhase() != domain.BuildFailed || st.GetErrorCode() != c.code {
				t.Fatalf("status: %+v", st)
			}
			if !strings.Contains(st.GetMessage(), c.want) || strings.Contains(st.GetMessage(), c.notWant) {
				t.Fatalf("message %q should contain %q and not %q", st.GetMessage(), c.want, c.notWant)
			}
		})
	}
}

func TestBuildRunnerCancel(t *testing.T) {
	for reason, want := range map[string][2]string{
		"cancelled": {domain.BuildCancelled, ""},
		"timeout":   {domain.BuildFailed, domain.BuildErrTimeout},
	} {
		t.Run(reason, func(t *testing.T) {
			env := newBuildEnv(t, "block")
			m := buildMsg(t, env, "cib_c", testSpec)
			env.agent.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: m}})
			deadline := time.Now().Add(10 * time.Second)
			for len(env.agent.Heartbeat0()) == 0 || len(env.kit.specsLen()) == 0 {
				if time.Now().After(deadline) {
					t.Fatal("build did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if got := env.agent.Heartbeat0(); len(got) != 1 || got[0] != "cib_c" {
				t.Fatalf("heartbeat active builds: %v", got)
			}
			env.agent.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_CancelImageBuild{
				CancelImageBuild: &tunnelv1.CancelImageBuild{BuildId: "cib_c", Reason: reason},
			}})
			st := env.rec.final(t)
			env.agent.Wait()
			if st.GetPhase() != want[0] || st.GetErrorCode() != want[1] {
				t.Fatalf("status: %+v", st)
			}
			if len(env.kit.cleaned) != 1 || len(env.agent.activeBuilds()) != 0 {
				t.Fatal("cancelled build must be cleaned up")
			}
		})
	}
}

func (f *fakeBuildKit) specsLen() []docker.BuildSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]docker.BuildSpec(nil), f.specs...)
}

// Heartbeat0 返回心跳中的进行中构建（测试中 Provider 为空，不读取用量）。
func (a *Agent) Heartbeat0() []string { return a.activeBuilds() }

func TestBuildRunnerNotABuilder(t *testing.T) {
	a := New(nil, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := &recorder{}
	a.SetSender(rec)
	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{
		RunImageBuild: &tunnelv1.RunImageBuild{BuildId: "cib_n", TenantId: "tnt_a"},
	}})
	st := rec.final(t)
	if st.GetPhase() != domain.BuildFailed || st.GetErrorCode() != domain.BuildErrPrepareFailed {
		t.Fatalf("status: %+v", st)
	}
}

func TestBuildLogChunksAndTruncation(t *testing.T) {
	a := New(nil, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := &recorder{}
	a.SetSender(rec)
	l := newBuildLog(a, "cib_l", "tnt_a", 100<<10, []string{"secret-value-123"})
	line := strings.Repeat("é", 1000) + " secret-value-123\n" // 多字节字符，分块不能截断字符
	for range 80 {
		_, _ = l.Write([]byte(line))
	}
	l.Close()
	logs, trunc := rec.logs()
	if !trunc || int64(len(logs)) > 100<<10 || strings.Contains(logs, "secret-value-123") || !strings.Contains(logs, "[redacted]") {
		t.Fatalf("truncated=%v len=%d", trunc, len(logs))
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, m := range rec.msgs {
		d := m.GetImageBuildLog().GetData()
		if len(d) > domain.MaxBuildLogChunk || !utf8Valid(d) {
			t.Fatalf("chunk of %d bytes, valid utf-8 %v", len(d), utf8Valid(d))
		}
	}
}

func utf8Valid(b []byte) bool { return strings.ToValidUTF8(string(b), "\uFFFD") == string(b) }

func TestMergeBuildEgress(t *testing.T) {
	inst := &tunnelv1.EgressPolicy{
		Version: "v1", Instances: []*tunnelv1.EgressInstance{{InstanceId: "ins_1", TenantId: "tnt_a", Policy: "tnt_a/prj"}},
		Policies: map[string]*tunnelv1.EgressRules{"tnt_a/prj": {}},
	}
	merged, static := mergeBuildEgress(inst, map[string]buildEgressEntry{
		"cib_2": {tenantID: "tnt_b", rules: &tunnelv1.EgressRules{}, addr: netip.MustParseAddr("10.213.0.2")},
		"cib_1": {tenantID: "tnt_a", rules: &tunnelv1.EgressRules{}, addr: netip.MustParseAddr("10.213.0.18")},
	})
	if len(merged.Instances) != 3 || merged.Instances[1].InstanceId != "cib_1" || merged.Instances[2].GetPolicy() != "build:cib_2" ||
		len(merged.Policies) != 3 || static["cib_2"] != netip.MustParseAddr("10.213.0.2") || merged.Version != "v1+builds:cib_1,cib_2" {
		t.Fatalf("merged: %+v %v", merged, static)
	}
	if len(inst.Instances) != 1 || len(inst.Policies) != 1 {
		t.Fatal("the stored instance policy must not be modified")
	}
}

func TestCleanupOrphanBuilds(t *testing.T) {
	env := newBuildEnv(t, "ok")
	dir := filepath.Join(env.stateDir, "work", "image-builds", "builds", "cib_old")
	_ = os.MkdirAll(dir, 0o700)
	env.agent.CleanupOrphanBuilds(context.Background())
	if len(env.kit.cleaned) != 1 || env.kit.cleaned[0] != "cib_leftover" {
		t.Fatalf("cleaned: %v", env.kit.cleaned)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("leftover work dir must be removed")
	}
}
