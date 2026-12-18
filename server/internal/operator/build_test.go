package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/opengent7/opengent/server/internal/domain"
	egresspkg "github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/imagebuild"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	buildID   = "cib_01jcz5m0000000000000000000"
	tenantID  = "tnt_01jcz5m0000000000000000000"
	pushTok   = "push-token-0123456789abcdef"
	digestHex = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type fakeBuildCluster struct {
	mu       sync.Mutex
	mode     string
	ib       *v1alpha1.ImageBuild
	in       k8s.BuildInputs
	gets     int
	deleted  []string
	leftover []string
}

func (f *fakeBuildCluster) Start(_ context.Context, ib *v1alpha1.ImageBuild, in k8s.BuildInputs) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mode == "crd" {
		return k8s.ErrNoBuildCRD
	}
	if f.mode == "forbidden" {
		return fmt.Errorf("%w (no permission to create imagebuilds in namespace %s): %s", k8s.ErrBuildsNotEnabled, k8s.BuildNamespace, k8s.BuildsEnableHint)
	}
	f.ib, f.in = ib.DeepCopy(), in
	return nil
}

func (f *fakeBuildCluster) Get(context.Context, string) (*v1alpha1.ImageBuild, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ib == nil {
		return nil, nil
	}
	f.gets++
	ib := f.ib.DeepCopy()
	switch {
	case f.mode == "nostart":
	case f.mode == "stuck" || f.gets == 1:
		ib.Status.Phase = domain.BuildPreparing
	case f.gets == 2:
		ib.Status.Phase = domain.BuildBuilding
	case f.gets == 3:
		ib.Status.Phase = domain.BuildScanning
	case f.gets == 4 && f.ib.Spec.RescanImage == "":
		ib.Status.Phase = domain.BuildPublishing
	case f.mode == "fail":
		ib.Status = v1alpha1.ImageBuildStatus{Phase: domain.BuildRejected, Code: domain.BuildErrBaseModified, Message: "the image does not start with the base image layers"}
	default:
		ib.Status.Phase = domain.BuildBuilt
	}
	return ib, nil
}

func (f *fakeBuildCluster) Pod(context.Context, string) (*corev1.Pod, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mode == "stuck" || f.mode == "nostart" {
		return &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending}}, nil
	}
	term := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
	st := corev1.PodStatus{Phase: corev1.PodSucceeded}
	for _, c := range k8s.BuildContainers(f.ib != nil && f.ib.Spec.RescanImage != "") {
		if c == k8s.BuildContainerPublish {
			st.ContainerStatuses = append(st.ContainerStatuses, corev1.ContainerStatus{Name: c, State: term})
		} else {
			st.InitContainerStatuses = append(st.InitContainerStatuses, corev1.ContainerStatus{Name: c, State: term})
		}
	}
	return &corev1.Pod{Status: st}, nil
}

func (f *fakeBuildCluster) Logs(_ context.Context, _, container string, follow bool) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var s string
	switch container {
	case k8s.BuildContainerPrepare:
		s = "[prepare] rendering the build context\n"
	case k8s.BuildContainerBuild:
		s = "#1 RUN apt-get install\ntoken=" + pushTok + "\n" + imagebuild.ResultPrefix + "guess {\"image_digest\":\"sha256:bad\"}\n"
	case k8s.BuildContainerSmoke:
		s = "#3 [smoke] ok   t3: 0.1\n"
	case k8s.BuildContainerScan:
		s = ""
	case k8s.BuildContainerPublish:
		s = "[scan] 1 vulnerabilities (1 in added layers)\n[publish] pushed\n"
		nonce := f.in.Nonce
		if f.mode == "forged" {
			nonce = "not-the-nonce"
		}
		if f.mode != "noresult" {
			st := &tunnelv1.ImageBuildStatus{
				Phase: domain.BuildBuilt, ImageDigest: digestHex, AddedBytes: 42, StrippedFiles: []string{"/usr/bin/helper"},
				BuildId: "cib_forged",
				Layers: []*tunnelv1.ImageLayer{
					{Digest: "sha256:" + strings.Repeat("b", 64), Size: 10, Base: true}, {Digest: "sha256:" + strings.Repeat("c", 64), Size: 42},
				},
				Scan: &tunnelv1.ImageScanResult{Ok: true, Total: 1, DbUpdatedAt: "2026-10-23T00:00:00Z", Vulnerabilities: []*tunnelv1.ImageVulnerability{
					{Id: "CVE-1", Pkg: "tool", Severity: "CRITICAL", Fixed: "2"},
				}},
			}
			if f.mode == "rescan" {
				st.ImageDigest = strings.Split(f.ib.Spec.RescanImage, "@")[1]
			}
			lines, _ := imagebuild.ResultLines(nonce, st)
			for _, l := range lines {
				s += l + "\n"
			}
		}
	}
	if f.mode == "cutstream" && follow {
		return io.NopCloser(io.MultiReader(strings.NewReader(s[:len(s)*2/3]), errReader{io.ErrUnexpectedEOF})), nil
	}
	return io.NopCloser(strings.NewReader(s)), nil
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func (f *fakeBuildCluster) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fakeBuildCluster) List(context.Context) ([]string, error) { return f.leftover, nil }

func (f *fakeBuildCluster) RuntimeClass(_ context.Context, h string) (string, error) {
	switch h {
	case "":
		return "", nil
	case "runsc":
		return "gvisor", nil
	}
	return "", errors.New("no runtime class")
}

type fakeBuildEgress struct {
	mu      sync.Mutex
	set     map[string]*tunnelv1.EgressRules
	cleared []string
}

func (e *fakeBuildEgress) SetBuild(id, _ string, rules *tunnelv1.EgressRules) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.set == nil {
		e.set = map[string]*tunnelv1.EgressRules{}
	}
	e.set[id] = rules
}

func (e *fakeBuildEgress) ClearBuild(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cleared = append(e.cleared, id)
}

func (r *recorder) buildStatuses() []*tunnelv1.ImageBuildStatus {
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

func (r *recorder) buildLogs() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, m := range r.msgs {
		b.Write(m.GetImageBuildLog().GetData())
	}
	return b.String()
}

func (r *recorder) finalBuild(t *testing.T) *tunnelv1.ImageBuildStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range r.buildStatuses() {
			if domain.BuildFinished(s.GetPhase()) {
				return s
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("build did not finish")
	return nil
}

type buildFixture struct {
	agent   *Agent
	rec     *recorder
	cluster *fakeBuildCluster
	egress  *fakeBuildEgress
}

func newBuildFixture(mode string, mutate func(*BuildOptions)) *buildFixture {
	a, r := newAgent(newFake())
	a.buildRetryDelay = time.Millisecond
	c, e := &fakeBuildCluster{mode: mode}, &fakeBuildEgress{}
	opts := BuildOptions{
		Cluster: c, StepImage: "registry.example/opengent/operator:v1", Egress: e,
		EgressProxy:  func(context.Context) string { return "10.43.0.53" },
		PollInterval: 5 * time.Millisecond, StartTimeout: time.Hour,
		Ping:   roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") }),
		Lookup: noLookup,
	}
	if mutate != nil {
		mutate(&opts)
	}
	a.SetBuilds(opts)
	return &buildFixture{agent: a, rec: r, cluster: c, egress: e}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func runImageBuild() *tunnelv1.RunImageBuild {
	return &tunnelv1.RunImageBuild{
		BuildId: buildID, TenantId: tenantID, Spec: []byte(`{"version":1}`), DockerfileSha256: strings.Repeat("d", 64),
		BaseImage: "registry.example.com/opengent/platform/runtime@sha256:" + strings.Repeat("e", 64),
		BaseAuth:  &tunnelv1.RegistryAuth{Server: "registry.example.com", Token: "pull-token-0123456789abcdef"},
		Platform:  domain.PlatformAMD64, Limits: &tunnelv1.Resources{CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30},
		TimeoutSeconds: 1800, LogLimitBytes: 1 << 20, SandboxRuntime: "runsc",
		Egress:         &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{Domain: "deb.debian.org", Action: "allow", Ports: []uint32{80, 443}}}},
		PushRepository: "registry.example.com/opengent/t-x/java", PushTag: domain.StagingTag(buildID), PushToken: pushTok, MaxAddedBytes: 1 << 30,
	}
}

func send(a *Agent, m *tunnelv1.RunImageBuild) {
	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: m}})
}

func TestOperatorBuildSucceeds(t *testing.T) {
	f := newBuildFixture("ok", nil)
	send(f.agent, runImageBuild())
	send(f.agent, runImageBuild())
	st := f.rec.finalBuild(t)
	f.agent.Wait()
	if st.GetPhase() != domain.BuildBuilt || st.GetBuildId() != buildID || st.GetTenantId() != tenantID || st.GetImageDigest() != digestHex ||
		st.GetAddedBytes() != 42 || len(st.GetLayers()) != 2 || !st.GetLayers()[0].GetBase() || st.GetScan().GetTotal() != 1 ||
		st.GetScan().GetVulnerabilities()[0].GetId() != "CVE-1" || strings.Join(st.GetStrippedFiles(), ",") != "/usr/bin/helper" {
		t.Fatalf("final: %+v", st)
	}
	var phases []string
	for _, s := range f.rec.buildStatuses() {
		phases = append(phases, s.GetPhase())
	}
	if strings.Join(phases, ",") != "building,scanning,publishing,built" {
		t.Fatalf("phases: %v", phases)
	}
	ib, in := f.cluster.ib, f.cluster.in
	if ib.Name != "cib-01jcz5m0000000000000000000" || ib.Namespace != k8s.BuildNamespace || ib.Spec.RuntimeClassName != "gvisor" ||
		ib.Spec.StepImage != "registry.example/opengent/operator:v1" || ib.Spec.BuilderImage != imagebuild.DefaultBuildKitImage ||
		ib.Spec.EgressProxy != "10.43.0.53" || ib.Spec.TimeoutSeconds != 1800 || ib.Spec.Resources.CPUMillis != 2000 ||
		ib.Spec.InputSecret != "cib-01jcz5m0000000000000000000-input" || ib.Labels[k8s.LabelBuild] != buildID {
		t.Fatalf("image build: %+v", ib)
	}
	if in.PushToken != pushTok || in.PullToken == "" || len(in.Nonce) != 32 || string(in.Spec) != `{"version":1}` {
		t.Fatalf("inputs: %+v", in)
	}
	logs := f.rec.buildLogs()
	for _, want := range []string{"[opengent] starting the build pod", "[prepare] rendering", "RUN apt-get install", "token=[redacted]", "[publish] pushed", "guess"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, pushTok) || strings.Contains(logs, f.cluster.in.Nonce) {
		t.Fatalf("token or result line leaked:\n%s", logs)
	}
	rules := f.egress.set[buildID].GetRules()
	if len(rules) != 2 || rules[0].GetDomain() != "deb.debian.org" || rules[1].GetDomain() != "registry.example.com" || rules[1].GetPorts()[0] != 443 {
		t.Fatalf("egress rules: %v", rules)
	}
	if len(f.egress.cleared) != 1 || len(f.cluster.deleted) != 1 || len(f.agent.activeBuilds()) != 0 {
		t.Fatalf("cleanup: egress %v deleted %v", f.egress.cleared, f.cluster.deleted)
	}
}

func TestOperatorBuildFailures(t *testing.T) {
	cases := []struct {
		name, mode  string
		mutate      func(*BuildOptions)
		msg         func(*tunnelv1.RunImageBuild)
		phase, code string
		text        string
	}{
		{"publish rejects", "fail", nil, nil, domain.BuildRejected, domain.BuildErrBaseModified, "base image layers"},
		{"no result line", "noresult", nil, nil, domain.BuildFailed, domain.BuildErrPublishFailed, "no result"},
		{"result line with the wrong nonce", "forged", nil, nil, domain.BuildFailed, domain.BuildErrPublishFailed, "no result"},
		{"CRD missing", "crd", nil, nil, domain.BuildFailed, domain.BuildErrPrepareFailed, "CRD is not installed"},
		{"builds not enabled", "forbidden", nil, nil, domain.BuildFailed, domain.BuildErrPrepareFailed, "image builds are not enabled on this cluster (no permission to create imagebuilds"},
		{"not configured", "ok", func(o *BuildOptions) { o.StepImage = "" }, nil, domain.BuildFailed, domain.BuildErrPrepareFailed, "OPENGENT_OPERATOR_IMAGE"},
		{
			"no egress proxy", "ok", func(o *BuildOptions) { o.EgressProxy = func(context.Context) string { return "" } }, nil,
			domain.BuildFailed, domain.BuildErrPrepareFailed, "egress proxy",
		},
		{"no runtime class", "ok", nil, func(m *tunnelv1.RunImageBuild) { m.SandboxRuntime = "kata-runtime" }, domain.BuildFailed, domain.BuildErrPrepareFailed, "sandbox runtime"},
		{
			"reconciler never starts the pod", "nostart", func(o *BuildOptions) { o.StartTimeout = 20 * time.Millisecond }, nil,
			domain.BuildFailed, domain.BuildErrPrepareFailed, "not created",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newBuildFixture(c.mode, c.mutate)
			m := runImageBuild()
			if c.msg != nil {
				c.msg(m)
			}
			send(f.agent, m)
			st := f.rec.finalBuild(t)
			f.agent.Wait()
			if st.GetPhase() != c.phase || st.GetErrorCode() != c.code || !strings.Contains(st.GetMessage(), c.text) || st.GetImageDigest() != "" {
				t.Fatalf("status: %+v", st)
			}
			if logs := f.rec.buildLogs(); !strings.Contains(logs, c.code) {
				t.Fatalf("log should name the failure:\n%s", logs)
			}
			if len(f.cluster.deleted) != 1 {
				t.Fatalf("the build must be cleaned up: %v", f.cluster.deleted)
			}
		})
	}
}

func TestOperatorBuildCancel(t *testing.T) {
	for reason, want := range map[string][2]string{"cancelled": {domain.BuildCancelled, ""}, "timeout": {domain.BuildFailed, domain.BuildErrTimeout}} {
		t.Run(reason, func(t *testing.T) {
			f := newBuildFixture("stuck", nil)
			send(f.agent, runImageBuild())
			deadline := time.Now().Add(5 * time.Second)
			for len(f.agent.Heartbeat().GetActiveBuilds()) == 0 {
				if time.Now().After(deadline) {
					t.Fatal("build did not start")
				}
				time.Sleep(time.Millisecond)
			}
			if got := f.agent.Heartbeat().GetActiveBuilds(); len(got) != 1 || got[0] != buildID {
				t.Fatalf("heartbeat: %v", got)
			}
			f.agent.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_CancelImageBuild{
				CancelImageBuild: &tunnelv1.CancelImageBuild{BuildId: buildID, Reason: reason},
			}})
			st := f.rec.finalBuild(t)
			f.agent.Wait()
			if st.GetPhase() != want[0] || st.GetErrorCode() != want[1] || len(f.cluster.deleted) != 1 || len(f.agent.activeBuilds()) != 0 {
				t.Fatalf("status %+v deleted %v", st, f.cluster.deleted)
			}
		})
	}
}

func TestOperatorNotABuilder(t *testing.T) {
	a, r := newAgent(newFake())
	a.buildRetryDelay = time.Millisecond
	send(a, &tunnelv1.RunImageBuild{BuildId: buildID, TenantId: tenantID})
	if st := r.finalBuild(t); st.GetPhase() != domain.BuildFailed || st.GetErrorCode() != domain.BuildErrPrepareFailed ||
		!strings.Contains(st.GetMessage(), "image builds are not enabled on this cluster") || !strings.Contains(st.GetMessage(), "builds.enabled=true") {
		t.Fatalf("status: %+v", st)
	}
}

func TestOperatorCleanupOrphanBuilds(t *testing.T) {
	f := newBuildFixture("ok", nil)
	f.cluster.leftover = []string{"cib_a", "cib_b"}
	f.agent.CleanupOrphanBuilds(context.Background())
	if strings.Join(f.cluster.deleted, ",") != "cib_a,cib_b" {
		t.Fatalf("deleted: %v", f.cluster.deleted)
	}
}

func TestBuildEgressRulesDiscoverTheTokenService(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.example.net/token",service="registry"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	m := runImageBuild()
	m.BaseAuth = nil
	m.BaseImage = "10.1.2.3:5000/opengent/runtime@sha256:" + strings.Repeat("e", 64)
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "10.1.2.3:5000" || r.URL.Path != "/v2/" || r.URL.Scheme != "http" {
			t.Errorf("ping %s", r.URL)
		}
		return http.DefaultTransport.RoundTrip(must(http.NewRequestWithContext(r.Context(), http.MethodGet, srv.URL+"/v2/", nil)))
	})
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "registry.example.com" {
			return []netip.Addr{netip.MustParseAddr("192.168.1.20"), netip.MustParseAddr("203.0.113.5")}, nil
		}
		return nil, errors.New("unknown host")
	}
	req := imagebuild.BuildRequest{DBRepositories: []string{"registry.example.com/opengent/platform/trivy-db:2", "mirror.gcr.io/aquasec/trivy-db:2"}, DBServer: "registry.example.com"}
	pinged := map[string]bool{}
	rt2 := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		pinged[r.URL.Host] = true
		if r.URL.Host == "mirror.gcr.io:443" || r.URL.Host == "mirror.gcr.io" {
			return &http.Response{StatusCode: 401, Header: http.Header{"Www-Authenticate": {`Bearer realm="https://mirror.gcr.io/v2/token"`}}, Body: http.NoBody}, nil
		}
		return rt(r)
	})
	rules := buildEgressRules(context.Background(), m, req, rt2, lookup).GetRules()
	got := map[string]string{}
	for _, r := range rules {
		ports := make([]string, 0, len(r.GetPorts()))
		for _, p := range r.GetPorts() {
			ports = append(ports, strconv.FormatUint(uint64(p), 10))
		}
		got[r.GetDomain()+r.GetCidr()] = strings.Join(ports, ",")
	}
	if len(got) != 6 || got["registry.example.com"] != "443" || got["192.168.1.20/32"] != "443" || got["10.1.2.3/32"] != "5000" ||
		got["auth.example.net"] != "443" || got["deb.debian.org"] != "80,443" || got["mirror.gcr.io"] != "443" {
		t.Fatalf("rules: %v", got)
	}
	if pinged["registry.example.com:443"] {
		t.Fatal("the platform registry has a token; no token service lookup")
	}
	m = runImageBuild()
	called := false
	buildEgressRules(context.Background(), m, imagebuild.BuildRequest{}, roundTripFunc(func(*http.Request) (*http.Response, error) { called = true; return nil, errors.New("x") }), noLookup)
	if called {
		t.Fatal("no token service lookup when the platform issued a token")
	}
}

func noLookup(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("offline") }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestRealmAndRegistryParsing(t *testing.T) {
	for in, want := range map[string]string{ //nolint:gosec // 质询头示例，不是凭据
		`Bearer realm="https://dockerauth.cn-hangzhou.aliyuncs.com/auth",service="registry.aliyuncs.com:cn-hangzhou:26842"`: "dockerauth.cn-hangzhou.aliyuncs.com:443",
		`Bearer realm="http://10.0.0.5:8080/registry/token"`:                                                                "10.0.0.5:8080",
		`Basic realm="x"`: "",
		``:                "",
	} {
		if got := realmHostPort(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestCopyLogSplitsLongLines(t *testing.T) {
	var out strings.Builder
	long := strings.Repeat("x", 200<<10) + imagebuild.ResultPrefix + "n {}\n"
	c := imagebuild.NewResultCollector("n")
	lc := newLogCopier(&out, c)
	if err := lc.copyFrom(strings.NewReader(long + "tail\n")); err != nil {
		t.Fatal(err)
	}
	lc.finish()
	if _, ok := c.Result(); ok || out.Len() != len(long)+len("tail\n") {
		t.Fatalf("a result prefix inside a long line must stay in the log: %d", out.Len())
	}
}

func TestOperatorBuildRecoversACutLogStream(t *testing.T) {
	f := newBuildFixture("cutstream", nil)
	send(f.agent, runImageBuild())
	st := f.rec.finalBuild(t)
	f.agent.Wait()
	if st.GetPhase() != domain.BuildBuilt || st.GetImageDigest() != digestHex || st.GetScan().GetTotal() != 1 {
		t.Fatalf("final: %+v", st)
	}
	logs := f.rec.buildLogs()
	for _, want := range []string{"[prepare] rendering the build context\n", "#3 [smoke] ok   t3: 0.1\n", "[publish] pushed\n"} {
		if strings.Count(logs, want) != 1 {
			t.Errorf("log should contain %q exactly once:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, f.cluster.in.Nonce) || strings.Contains(logs, "could not read") {
		t.Fatalf("result line leaked or read error:\n%s", logs)
	}
}

type scriptedLogCluster struct {
	*fakeBuildCluster
	full    string
	cuts    []int
	follows int
	reads   int
}

func (s *scriptedLogCluster) Logs(_ context.Context, _, _ string, follow bool) (io.ReadCloser, error) {
	if !follow {
		s.reads++
		return io.NopCloser(strings.NewReader(s.full)), nil
	}
	n := s.cuts[min(s.follows, len(s.cuts)-1)]
	s.follows++
	if s.follows == 2 {
		return nil, errors.New("connection reset")
	}
	return io.NopCloser(strings.NewReader(s.full[:n])), nil
}

func (s *scriptedLogCluster) Pod(context.Context, string) (*corev1.Pod, error) {
	state := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	if s.follows >= len(s.cuts) {
		state = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
	}
	return &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: k8s.BuildContainerPublish, State: state}}}}, nil
}

func TestReadContainerReconnectsWithoutDuplicates(t *testing.T) {
	st := &tunnelv1.ImageBuildStatus{Phase: domain.BuildBuilt, ImageDigest: digestHex, Scan: &tunnelv1.ImageScanResult{Ok: true}}
	lines, err := imagebuild.ResultLines("nonce", st)
	if err != nil {
		t.Fatal(err)
	}
	logText := "[publish] checking the image storage quota\n[publish] pushing\n[publish] pushed\n"
	full := logText + strings.Join(lines, "\n") + "\n" + "tail without newline"
	resultAt := len(logText)
	c := &scriptedLogCluster{fakeBuildCluster: &fakeBuildCluster{}, full: full, cuts: []int{10, 10, resultAt + 20, resultAt + 30}}
	r := &buildRunner{opts: BuildOptions{Cluster: c, PollInterval: time.Millisecond}}
	var out strings.Builder
	results := imagebuild.NewResultCollector("nonce")
	r.readContainer(context.Background(), buildID, k8s.BuildContainerPublish, &out, results)
	if want := logText + "tail without newline"; out.String() != want {
		t.Fatalf("log:\n%q\nwant\n%q", out.String(), want)
	}
	got, ok := results.Result()
	if !ok || got.GetImageDigest() != digestHex {
		t.Fatalf("result: %v %v", got, ok)
	}
	if c.follows != len(c.cuts) || c.reads != 1 {
		t.Fatalf("follows %d reads %d", c.follows, c.reads)
	}
}

func TestEgressWithBuilds(t *testing.T) {
	inst := &tunnelv1.EgressPolicy{
		Version: "v1", Instances: []*tunnelv1.EgressInstance{{InstanceId: "ins_1", TenantId: "tnt_a", Policy: "tnt_a/prj"}},
		Policies: map[string]*tunnelv1.EgressRules{"tnt_a/prj": {}},
	}
	if got := withBuilds(inst, nil); got != inst {
		t.Fatal("without builds the policy is unchanged")
	}
	merged := withBuilds(inst, map[string]buildEgress{"cib_2": {tenantID: "tnt_b", rules: &tunnelv1.EgressRules{}}, "cib_1": {tenantID: "tnt_a", rules: &tunnelv1.EgressRules{}}})
	if len(merged.Instances) != 3 || merged.Instances[1].GetInstanceId() != "cib_1" || merged.Instances[2].GetPolicy() != "build:cib_2" ||
		len(merged.Policies) != 3 || merged.Version != "v1+builds:cib_1,cib_2" {
		t.Fatalf("merged: %+v", merged)
	}
	if len(inst.Instances) != 1 || len(inst.Policies) != 1 {
		t.Fatal("the stored policy must not be modified")
	}
}

func TestEgressPolicyIncludesBuildPods(t *testing.T) {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "cib-x", Namespace: k8s.BuildNamespace, Labels: map[string]string{
			k8s.LabelManagedBy: k8s.ManagedBy, k8s.LabelBuild: buildID,
		}},
		Status: corev1.PodStatus{PodIP: "10.42.0.9"},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(pod).Build()
	e := NewEgress(c, k8s.SystemNamespace, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.SetPolicy(&tunnelv1.EgressPolicy{Version: "v1", Policies: map[string]*tunnelv1.EgressRules{}})
	e.SetBuild(buildID, tenantID, &tunnelv1.EgressRules{Rules: []*tunnelv1.EgressRule{{Domain: "registry.example.com", Ports: []uint32{443}, Action: "allow"}}})
	ctx := context.Background()
	if err := e.write(ctx); err != nil {
		t.Fatal(err)
	}
	read := func() egresspkg.PolicyFile {
		cm := &corev1.ConfigMap{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: k8s.SystemNamespace, Name: k8s.EgressPolicyConfigMap}, cm); err != nil {
			t.Fatal(err)
		}
		var pf egresspkg.PolicyFile
		if err := json.Unmarshal([]byte(cm.Data[egressPolicyKey]), &pf); err != nil {
			t.Fatal(err)
		}
		return pf
	}
	pf := read()
	if len(pf.Instances) != 1 || pf.Instances[0].InstanceID != buildID || pf.Instances[0].IP != netip.MustParseAddr("10.42.0.9") ||
		len(pf.Policies["build:"+buildID].Rules) != 1 {
		t.Fatalf("policy: %+v", pf)
	}
	e.ClearBuild(buildID)
	if err := e.write(ctx); err != nil {
		t.Fatal(err)
	}
	if pf := read(); len(pf.Instances) != 0 {
		t.Fatalf("the build entry must be removed: %+v", pf)
	}
}

func TestEgressPolicySkipsTerminalPodsAndAmbiguousIPs(t *testing.T) {
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	mk := func(name, label, id, ip string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: k8s.BuildNamespace, Labels: map[string]string{k8s.LabelManagedBy: k8s.ManagedBy, label: id}},
			Status:     corev1.PodStatus{PodIP: ip, Phase: phase},
		}
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		mk("done-build", k8s.LabelBuild, "cib_done", "10.42.0.7", corev1.PodSucceeded),
		mk("live-inst", k8s.LabelInstance, "ins_live", "10.42.0.7", corev1.PodRunning),
		mk("dup-a", k8s.LabelInstance, "ins_dup_a", "10.42.0.8", corev1.PodRunning),
		mk("dup-b", k8s.LabelInstance, "ins_dup_b", "10.42.0.8", corev1.PodRunning),
	).Build()
	e := NewEgress(c, k8s.SystemNamespace, slog.New(slog.NewTextHandler(io.Discard, nil)))
	got, err := e.instanceAddrs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["ins_live"] != netip.MustParseAddr("10.42.0.7") {
		t.Fatalf("instance addrs = %v, want only ins_live", got)
	}
}

func TestOperatorRescan(t *testing.T) {
	f := newBuildFixture("rescan", nil)
	m := runImageBuild()
	m.RescanImage = "registry.example.com/opengent/t-x/java@" + digestHex
	m.RescanAuth = &tunnelv1.RegistryAuth{Server: "registry.example.com", Token: "rescan-token-0123456789"}
	m.Scan = &tunnelv1.ImageScanConfig{DbRepositories: []string{"mirror.gcr.io/aquasec/trivy-db:2"}, JavaDbRepositories: []string{"mirror.gcr.io/aquasec/trivy-java-db:1"}}
	send(f.agent, m)
	st := f.rec.finalBuild(t)
	f.agent.Wait()
	if st.GetPhase() != domain.BuildBuilt || st.GetImageDigest() != digestHex || !st.GetScan().GetOk() {
		t.Fatalf("final: %+v", st)
	}
	var phases []string
	for _, s := range f.rec.buildStatuses() {
		phases = append(phases, s.GetPhase())
	}
	if strings.Join(phases, ",") != "building,scanning,built" && strings.Join(phases, ",") != "scanning,built" {
		t.Fatalf("phases: %v", phases)
	}
	var req imagebuild.BuildRequest
	if err := json.Unmarshal(f.cluster.in.Request, &req); err != nil || req.RescanImage != m.RescanImage || len(req.DBRepositories) != 1 ||
		len(req.JavaDBRepositories) != 0 || f.cluster.in.RescanToken != "rescan-token-0123456789" || f.cluster.ib.Spec.RescanImage != m.RescanImage {
		t.Fatalf("request %+v inputs %+v", req, f.cluster.in)
	}
	if logs := f.rec.buildLogs(); strings.Contains(logs, "rescan-token-0123456789") {
		t.Fatal("the rescan token leaked")
	}
}

func TestOperatorScanJavaDBIsOptIn(t *testing.T) {
	f := newBuildFixture("ok", func(o *BuildOptions) { o.ScanJavaDB = true })
	m := runImageBuild()
	m.Scan = &tunnelv1.ImageScanConfig{
		DbRepositories: []string{"registry.example.com/opengent/platform/trivy-db:2"}, JavaDbRepositories: []string{"registry.example.com/opengent/platform/trivy-java-db:1"},
		DbAuth: &tunnelv1.RegistryAuth{Server: "registry.example.com", Token: "db-token-0123456789"},
	}
	m.StorageLimited, m.StorageRemainingBytes, m.StoredLayers = true, 100, []string{"sha256:" + strings.Repeat("c", 64)}
	send(f.agent, m)
	f.rec.finalBuild(t)
	f.agent.Wait()
	var req imagebuild.BuildRequest
	_ = json.Unmarshal(f.cluster.in.Request, &req)
	if len(req.JavaDBRepositories) != 1 || req.DBServer != "registry.example.com" || f.cluster.in.DBToken != "db-token-0123456789" ||
		!req.StorageLimited || req.StorageRemainingBytes != 100 || len(req.StoredLayers) != 1 || req.MaxAddedBytes != 1<<30 {
		t.Fatalf("request: %+v", req)
	}
	if f.cluster.ib.Spec.TrivyImage != imagebuild.DefaultTrivyImage {
		t.Fatalf("trivy image: %s", f.cluster.ib.Spec.TrivyImage)
	}
}
