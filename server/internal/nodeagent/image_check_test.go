package nodeagent

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/imagebuild"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// tarEntry 是测试层中的一项。
type tarEntry struct {
	name, content, link string
	typ                 byte
	mode                int64
	uid                 int
	pax                 map[string]string
}

func tarLayer(entries []tarEntry) (v1.Layer, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: e.mode, Uid: e.uid, Gid: e.uid, Linkname: e.link, PAXRecords: e.pax}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.content))
		}
		if h.Mode == 0 {
			h.Mode = 0o644
			if typ == tar.TypeDir {
				h.Mode = 0o755
			}
		}
		if len(e.pax) > 0 {
			h.Format = tar.FormatPAX
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.content)); err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	raw := buf.Bytes()
	return tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil }, tarball.WithMediaType(types.OCILayer))
}

const testPasswd = "root:x:0:0:" + //nolint:gosec // /etc/passwd 测试夹具，不是凭据
	"root:/root:/bin/bash\nagent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/var/lib/opengent-runtime:/usr/sbin/nologin\n"

var testSeal = []string{"tini", "--", "/opt/opengent/runtime/og-init"}

// testRuntimeImage 返回模拟的 Runtime 镜像：一层随机内容 + 一层平台组件（og-init、t3、用户条目），入口与封口一致。
func testRuntimeImage() (v1.Image, error) {
	img, err := random.Image(1024, 1)
	if err != nil {
		return nil, err
	}
	platform, err := tarLayer([]tarEntry{
		{name: "opt/", typ: tar.TypeDir},
		{name: "opt/opengent/", typ: tar.TypeDir},
		{name: "opt/opengent/runtime/", typ: tar.TypeDir},
		{name: "opt/opengent/runtime/og-init", content: "og-init", mode: 0o755},
		{name: "usr/", typ: tar.TypeDir},
		{name: "usr/local/", typ: tar.TypeDir},
		{name: "usr/local/bin/", typ: tar.TypeDir},
		{name: "usr/local/bin/t3", typ: tar.TypeSymlink, link: "/opt/t3/t3"},
		{name: "etc/", typ: tar.TypeDir},
		{name: "etc/passwd", content: testPasswd},
		{name: "etc/group", content: "root:x:0:\nagent:x:10001:\n"},
	})
	if err != nil {
		return nil, err
	}
	if img, err = mutate.AppendLayers(img, platform); err != nil {
		return nil, err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	cfg = cfg.DeepCopy()
	cfg.Config.Entrypoint, cfg.Config.Env = testSeal, []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	return mutate.ConfigFile(img, cfg)
}

func seedScanDB(t *testing.T, dir, file string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"Version":2,"NextUpdate":"%s","UpdatedAt":"2026-10-23T07:12:39Z"}`, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeScanner 代替冒烟容器与 Trivy：报告中基础层与最后一层各有一个漏洞（critical 时最后一层的是有修复版本的 CRITICAL）。
type fakeScanner struct {
	smokeFail, scanFail, critical bool

	mu     sync.Mutex
	smokes []docker.SmokeSpec
	scans  []docker.ScanSpec
	dbs    []docker.ScanDBSpec
}

func (f *fakeScanner) RunSmoke(_ context.Context, spec docker.SmokeSpec, log io.Writer) error {
	f.mu.Lock()
	f.smokes = append(f.smokes, spec)
	f.mu.Unlock()
	if _, err := tarball.ImageFromPath(spec.ImageTar, nil); err != nil {
		return err
	}
	if f.smokeFail {
		_, _ = fmt.Fprintf(log, "[smoke] FAIL t3: not found\n")
		return fmt.Errorf("%w: exit status 1", docker.ErrSmokeFailed)
	}
	_, _ = fmt.Fprintf(log, "[smoke] ok   t3: 1.0.0\n")
	return nil
}

func (f *fakeScanner) EnsureScanDB(_ context.Context, spec docker.ScanDBSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dbs = append(f.dbs, spec)
	return nil
}

func (f *fakeScanner) RunScan(_ context.Context, spec docker.ScanSpec, _ io.Writer) ([]byte, error) {
	f.mu.Lock()
	f.scans = append(f.scans, spec)
	f.mu.Unlock()
	if f.scanFail {
		return nil, errors.New("trivy exited with status 1")
	}
	img, err := tarball.ImageFromPath(spec.ImageTar, nil)
	if err != nil {
		return nil, err
	}
	diffs, err := diffIDs(img)
	if err != nil {
		return nil, err
	}
	sev, fixed := "MEDIUM", ""
	if f.critical {
		sev, fixed = "CRITICAL", "4.17.12"
	}
	return json.Marshal(map[string]any{"Results": []any{
		map[string]any{"Target": "debian", "Type": "debian", "Vulnerabilities": []any{map[string]any{
			"VulnerabilityID": "CVE-2011-3374", "PkgName": "apt", "InstalledVersion": "3.0.3", "Severity": "LOW", "Status": "affected",
			"Layer": map[string]any{"DiffID": diffs[0]},
		}}},
		map[string]any{"Target": "Node.js", "Type": "node-pkg", "Vulnerabilities": []any{map[string]any{
			"VulnerabilityID": "CVE-2019-10744", "PkgName": "lodash", "InstalledVersion": "4.17.11", "FixedVersion": fixed, "Severity": sev,
			"Status": "fixed", "Title": "prototype pollution", "Layer": map[string]any{"DiffID": diffs[len(diffs)-1]},
		}}},
	}})
}

func runBuild(t *testing.T, env *buildEnv, m *tunnelv1.RunImageBuild) *tunnelv1.ImageBuildStatus {
	t.Helper()
	env.agent.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: m}})
	st := env.rec.final(t)
	env.agent.Wait()
	return st
}

func TestBuildScanAndSmoke(t *testing.T) {
	env := newBuildEnv(t, "ok")
	env.scanner.critical = true
	st := runBuild(t, env, buildMsg(t, env, "cib_scan", testSpec))
	if st.GetPhase() != domain.BuildBuilt || !st.GetScan().GetOk() || st.GetScan().GetTotal() != 2 || st.GetScan().GetDbUpdatedAt() != "2026-10-23T07:12:39Z" {
		t.Fatalf("status: %+v", st)
	}
	vulns := st.GetScan().GetVulnerabilities()
	// 新增层的在前，基础层的漏洞标记为 base。
	if len(vulns) != 2 || vulns[0].GetId() != "CVE-2019-10744" || vulns[0].GetBase() || vulns[0].GetSeverity() != "CRITICAL" ||
		vulns[0].GetFixed() != "4.17.12" || !vulns[1].GetBase() {
		t.Fatalf("vulnerabilities: %+v", vulns)
	}
	if st.GetScan().GetJavaDb() {
		t.Fatal("no Java DB was seeded")
	}
	if len(env.scanner.smokes) != 1 || len(env.scanner.scans) != 1 {
		t.Fatalf("smoke %d scan %d", len(env.scanner.smokes), len(env.scanner.scans))
	}
	sm, sc := env.scanner.smokes[0], env.scanner.scans[0]
	if sm.SandboxRuntime != "runsc" || !strings.Contains(sm.Script, "run env.JAVA_HOME bash -lc") || !strings.Contains(sm.Script, "og-init selfcheck") {
		t.Fatalf("smoke spec: %+v", sm)
	}
	if sc.Image != DefaultTrivyImage || sc.SandboxRuntime != "runsc" || !strings.HasPrefix(sc.DBVolume, "opengent-trivy-db-") || sc.JavaDBVolume != "" {
		t.Fatalf("scan spec: %+v", sc)
	}
	if len(env.scanner.dbs) != 1 || env.scanner.dbs[0].Kind != "db" || env.scanner.dbs[0].HelperImage != DefaultTrivyImage {
		t.Fatalf("db volumes: %+v", env.scanner.dbs)
	}
}

func TestBuildScanFailureIsReported(t *testing.T) {
	for name, setup := range map[string]func(*buildEnv){
		"scanner fails":   func(e *buildEnv) { e.scanner.scanFail = true },
		"database absent": func(e *buildEnv) { _ = os.RemoveAll(filepath.Join(e.stateDir, "work", "image-builds", "trivy")) },
	} {
		t.Run(name, func(t *testing.T) {
			env := newBuildEnv(t, "ok")
			setup(env)
			st := runBuild(t, env, buildMsg(t, env, "cib_sf", testSpec))
			// 扫描失败不结束构建：产物照常推送，由控制面按扫描失败阻断（可重新扫描）。
			if st.GetPhase() != domain.BuildBuilt || st.GetScan().GetOk() || st.GetScan().GetError() == "" || st.GetImageDigest() == "" {
				t.Fatalf("status: %+v", st)
			}
		})
	}
}

func TestBuildStructuralChecks(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		entries []tarEntry
		smoke   bool
		code    string
	}{
		{"overwrite og-init", "ok", []tarEntry{{name: "opt/opengent/runtime/og-init", content: "evil", mode: 0o755}}, false, domain.BuildErrProtectedPath},
		{"delete t3", "ok", []tarEntry{{name: "usr/local/bin/.wh.t3"}}, false, domain.BuildErrProtectedPath},
		{"hide runtime dir", "ok", []tarEntry{{name: "opt/opengent/.wh..wh..opq"}}, false, domain.BuildErrProtectedPath},
		{"chmod platform dir", "ok", []tarEntry{{name: "usr/local/bin/", typ: tar.TypeDir, mode: 0o777}}, false, domain.BuildErrProtectedPath},
		{"ld.so.preload", "ok", []tarEntry{{name: "etc/ld.so.preload", content: "/x.so\n"}}, false, domain.BuildErrProtectedPath},
		{"agent entry changed", "ok", []tarEntry{{name: "etc/passwd", content: strings.Replace(testPasswd, "agent:x:10001", "agent:x:0", 1)}}, false, domain.BuildErrUsersModified},
		{"uid 0 reused", "ok", []tarEntry{{name: "etc/passwd", content: testPasswd + "toor:x:0:0::/root:/bin/bash\n"}}, false, domain.BuildErrUsersModified},
		{"account file deleted", "ok", []tarEntry{{name: "etc/.wh.passwd"}}, false, domain.BuildErrUsersModified},
		{"entrypoint changed", "entrypoint", nil, false, domain.BuildErrConfigModified},
		{"smoke fails", "ok", nil, true, domain.BuildErrSmokeFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newBuildEnv(t, c.mode)
			env.kit.entries = c.entries
			env.scanner.smokeFail = c.smoke
			st := runBuild(t, env, buildMsg(t, env, "cib_chk", testSpec))
			if st.GetPhase() != domain.BuildRejected || st.GetErrorCode() != c.code || st.GetImageDigest() != "" {
				t.Fatalf("status: %+v", st)
			}
			if _, ok := env.auth.Load("Bearer " + testPushToken); ok {
				t.Fatal("a rejected image must not be pushed")
			}
		})
	}
}

func TestBuildNormalizesSetuidAndCapabilities(t *testing.T) {
	env := newBuildEnv(t, "ok")
	env.kit.entries = []tarEntry{
		{name: "usr/", typ: tar.TypeDir},
		{name: "usr/local/", typ: tar.TypeDir},
		{name: "usr/local/bin/", typ: tar.TypeDir}, // 元数据不变的目录条目
		{name: "usr/local/bin/pnpm", typ: tar.TypeSymlink, link: "../lib/node_modules/pnpm/bin/pnpm.cjs"},
		{name: "usr/bin/newtool", content: "x", mode: 0o4755},
		{name: "usr/bin/ping2", content: "y", mode: 0o755, pax: map[string]string{"SCHILY.xattr.security.capability": "\x01\x00\x00\x02"}},
		{name: "var/mail/", typ: tar.TypeDir, mode: 0o2775},
		{name: "etc/passwd", content: testPasswd + "postgres:x:105:110::/var/lib/postgresql:/bin/bash\n"},
	}
	st := runBuild(t, env, buildMsg(t, env, "cib_norm", testSpec))
	if st.GetPhase() != domain.BuildBuilt {
		t.Fatalf("status: %+v", st)
	}
	got := st.GetStrippedFiles()
	slices.Sort(got)
	if strings.Join(got, ",") != "/usr/bin/newtool,/usr/bin/ping2,/var/mail" {
		t.Fatalf("stripped: %v", got)
	}
	// 推送的产物中已经去掉 setuid 位与文件能力，基础层不变。
	ref, _ := name.ParseReference(env.repo + "@" + st.GetImageDigest())
	img, err := remote.Image(ref)
	if err != nil {
		t.Fatal(err)
	}
	layers, _ := img.Layers()
	if len(layers) != 3 {
		t.Fatalf("layers: %d", len(layers))
	}
	rc, _ := layers[2].Uncompressed()
	defer func() { _ = rc.Close() }()
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Mode&0o6000 != 0 || hasCapability(h) {
			t.Fatalf("%s still has mode %o / capability", h.Name, h.Mode)
		}
	}
	cfg, _ := img.ConfigFile()
	if !slices.Equal(cfg.Config.Entrypoint, testSeal) || len(cfg.RootFS.DiffIDs) != 3 || len(cfg.History) != len(cfg.RootFS.DiffIDs) {
		t.Fatalf("config after normalization: %+v", cfg)
	}
}

func TestBuildStorageQuotaBeforePush(t *testing.T) {
	env := newBuildEnv(t, "ok")
	m := buildMsg(t, env, "cib_quota", testSpec)
	m.StorageLimited, m.StorageRemainingBytes = true, 10
	st := runBuild(t, env, m)
	if st.GetPhase() != domain.BuildRejected || st.GetErrorCode() != domain.BuildErrQuotaExceeded {
		t.Fatalf("status: %+v", st)
	}
	if _, ok := env.auth.Load("Bearer " + testPushToken); ok {
		t.Fatal("an over-quota image must not be pushed")
	}
	// 新增层已经存放过（按 digest 去重）时不占用剩余配额。
	env.kit.entries = []tarEntry{{name: "opt/tools/x", content: "same"}}
	env.rec.msgs = nil
	m = buildMsg(t, env, "cib_quota2", testSpec)
	m.StorageLimited, m.StorageRemainingBytes = true, 1<<20
	first := runBuild(t, env, m)
	if first.GetPhase() != domain.BuildBuilt {
		t.Fatalf("first: %+v", first)
	}
	env.rec.msgs = nil
	m = buildMsg(t, env, "cib_quota3", testSpec)
	m.StorageLimited, m.StorageRemainingBytes, m.StoredLayers = true, 0, []string{first.GetLayers()[2].GetDigest()}
	if st := runBuild(t, env, m); st.GetPhase() != domain.BuildBuilt {
		t.Fatalf("deduplicated layer: %+v", st)
	}
}

func TestBuildRescan(t *testing.T) {
	env := newBuildEnv(t, "ok")
	built := runBuild(t, env, buildMsg(t, env, "cib_src", testSpec))
	if built.GetPhase() != domain.BuildBuilt {
		t.Fatalf("source build: %+v", built)
	}
	env.rec.msgs = nil
	env.scanner.critical = true
	m := buildMsg(t, env, "cib_rescan", testSpec)
	m.PushToken, m.PushRepository, m.PushTag = "", "", ""
	m.RescanImage, m.RescanAuth = env.repo+"@"+built.GetImageDigest(), &tunnelv1.RegistryAuth{Token: "rescan-token-0123456789"}
	st := runBuild(t, env, m)
	if st.GetPhase() != domain.BuildBuilt || st.GetImageDigest() != built.GetImageDigest() || len(st.GetLayers()) != 3 ||
		st.GetAddedBytes() != built.GetAddedBytes() || st.GetScan().GetVulnerabilities()[0].GetSeverity() != "CRITICAL" {
		t.Fatalf("rescan: %+v", st)
	}
	var phases []string
	for _, s := range env.rec.statuses() {
		phases = append(phases, s.GetPhase())
	}
	if strings.Join(phases, ",") != "scanning,built" || len(env.kit.specs) != 1 || len(env.scanner.smokes) != 1 {
		t.Fatalf("rescan must not build or smoke again: phases %v builds %d smokes %d", phases, len(env.kit.specs), len(env.scanner.smokes))
	}
}

func TestParseTrivyReportAndSmokeScript(t *testing.T) {
	var vulns []any
	for i := range imagebuild.MaxReportedVulns + 5 {
		vulns = append(vulns, map[string]any{"VulnerabilityID": fmt.Sprintf("CVE-%d", i), "PkgName": "p", "Severity": "low", "Layer": map[string]any{"DiffID": "sha256:base"}})
	}
	vulns = append(vulns, map[string]any{"VulnerabilityID": "CVE-X", "PkgName": "lodash", "Severity": "CRITICAL", "FixedVersion": "1", "Title": strings.Repeat("é", 300)})
	raw, _ := json.Marshal(map[string]any{"Results": []any{map[string]any{"Target": "t", "Type": "node-pkg", "Vulnerabilities": vulns}}})
	r, err := parseTrivyReport(raw, []string{"sha256:base"})
	if err != nil {
		t.Fatal(err)
	}
	first := r.GetVulnerabilities()[0]
	if !r.GetTruncated() || int(r.GetTotal()) != imagebuild.MaxReportedVulns+6 || len(r.GetVulnerabilities()) != imagebuild.MaxReportedVulns ||
		first.GetId() != "CVE-X" || first.GetBase() || len(first.GetTitle()) > 200 || r.GetVulnerabilities()[1].GetSeverity() != "LOW" || !r.GetVulnerabilities()[1].GetBase() {
		t.Fatalf("parsed: total %d truncated %v first %+v", r.GetTotal(), r.GetTruncated(), first)
	}
	if _, err := parseTrivyReport([]byte("not json"), nil); err == nil {
		t.Fatal("invalid report must fail")
	}
	script := smokeScript([]string{"ZED", "ALPHA"})
	if !strings.Contains(script, "run env.ALPHA bash -lc 'test -n \"${ALPHA+x}\"'") || strings.Index(script, "env.ALPHA") > strings.Index(script, "env.ZED") ||
		!strings.HasSuffix(script, "exit $fail\n") {
		t.Fatalf("script:\n%s", script)
	}
	args := strings.Join(docker.TrivyArgs(time.Minute, false), " ")
	if !strings.Contains(args, "--skip-db-update") || !strings.Contains(args, "--offline-scan") || !strings.Contains(args, "--skip-files **/*.jar") {
		t.Fatalf("trivy args: %s", args)
	}
	if strings.Contains(strings.Join(docker.TrivyArgs(time.Minute, true), " "), "--skip-files") {
		t.Fatal("Java archives are scanned when the Java DB is available")
	}
}
