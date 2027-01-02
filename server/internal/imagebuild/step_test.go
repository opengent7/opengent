package imagebuild

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	stdlog "log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func tarLayer(t *testing.T, entries ...tar.Header) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range entries {
		content := []byte("x\n")
		h.Size, h.Typeflag = int64(len(content)), tar.TypeReg
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(content)
	}
	_ = tw.Close()
	b := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil },
		tarball.WithMediaType(types.OCILayer))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func fakeBuild(t *testing.T, e *stepEnv, mode string) {
	t.Helper()
	base, err := openLayoutImage(filepath.Join(e.base, Layout), filepath.Join(e.base, Digest))
	if err != nil {
		t.Fatal(err)
	}
	extra := tarLayer(t, tar.Header{Name: "opt/tools/bin/tool"})
	switch mode {
	case "modify":
		base = empty.Image
	case "setuid":
		extra = tarLayer(t, tar.Header{Name: "usr/bin/helper", Mode: 0o4755}, tar.Header{Name: "opt/tools/plain"})
	case "preload":
		extra = tarLayer(t, tar.Header{Name: "etc/ld.so.preload"})
	}
	img, err := mutate.AppendLayers(base, extra)
	if err != nil {
		t.Fatal(err)
	}
	lp, err := layout.Write(filepath.Join(t.TempDir(), "oci"), empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	root := string(lp)
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		b, _ := os.ReadFile(p) //nolint:gosec // 测试文件
		_ = tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(b)
		return nil
	})
	_ = tw.Close()
	if err := os.WriteFile(filepath.Join(e.work, WorkOut, OutputFile), buf.Bytes(), 0o644); err != nil { //nolint:gosec // 测试文件
		t.Fatal(err)
	}
}

func TestBaseCacheStoreAndReuse(t *testing.T) {
	root := t.TempDir()
	ref, platform := "registry.example/runtime@sha256:"+strings.Repeat("a", 64), "linux/amd64"
	img, err := mutate.AppendLayers(empty.Image, tarLayer(t, tar.Header{Name: "opt/runtime/base"}))
	if err != nil {
		t.Fatal(err)
	}
	d, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	mf, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	b := Base{Digest: d.String()}
	for _, l := range mf.Layers {
		b.Layers = append(b.Layers, l.Digest.String())
	}
	if err := storeBaseCacheContext(t.Context(), root, ref, platform, img, b); err != nil {
		t.Fatal(err)
	}
	got, err := cachedBase(root, ref, platform)
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != b.Digest || !slices.Equal(got.Layers, b.Layers) {
		t.Fatalf("cached base mismatch: got=%+v want=%+v", got, b)
	}
	active := t.TempDir()
	if err := activateBaseCache(active, root, ref, platform, got); err != nil {
		t.Fatal(err)
	}
	if _, err := openLayoutImage(filepath.Join(active, Layout), filepath.Join(active, Digest)); err != nil {
		t.Fatalf("activated cache is not a readable OCI layout: %v", err)
	}
	if target, err := os.Readlink(filepath.Join(active, Layout)); err != nil || !strings.Contains(target, filepath.Join("base", cacheKey(ref, platform), Layout)) {
		t.Fatalf("unexpected activated cache link %q: %v", target, err)
	}
}

func TestStoreBaseCacheContextSingleBlobDownload(t *testing.T) {
	ctx := t.Context()
	layers := []v1.Layer{
		tarLayer(t,
			tar.Header{Name: "etc/passwd", Mode: 0o644},
			tar.Header{Name: "etc/group", Mode: 0o644},
		),
		tarLayer(t, tar.Header{Name: "opt/opengent/bin/og-init", Mode: 0o755}),
		tarLayer(t, tar.Header{Name: "usr/local/bin/t3", Mode: 0o755}),
		tarLayer(t, tar.Header{Name: "usr/share/doc/readme.txt", Mode: 0o644}),
	}
	img, err := mutate.AppendLayers(empty.Image, layers...)
	if err != nil {
		t.Fatal(err)
	}
	mf, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	layerDigests := make([]string, 0, len(mf.Layers))
	for _, l := range mf.Layers {
		layerDigests = append(layerDigests, l.Digest.String())
	}

	reg := ggcrregistry.New(ggcrregistry.Logger(stdlog.New(io.Discard, "", 0)))
	var (
		mu       sync.Mutex
		blobGets = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/") {
			dg := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			mu.Lock()
			blobGets[dg]++
			mu.Unlock()
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	host := strings.TrimPrefix(srv.URL, "http://")
	tag, err := name.NewTag(host + "/opengent/platform/runtime:v1")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(tag, img); err != nil {
		t.Fatal(err)
	}
	d, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	ref := host + "/opengent/platform/runtime@" + d.String()

	remoteImg, baseInfo, err := baseImage(ctx, ref, domain.PlatformAMD64, Registry{})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	clear(blobGets)
	mu.Unlock()

	cacheRoot := t.TempDir()
	if err := storeBaseCacheContext(ctx, cacheRoot, ref, domain.PlatformAMD64, remoteImg, baseInfo); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	for _, dg := range layerDigests {
		if got := blobGets[dg]; got != 1 {
			t.Errorf("layer blob %s fetched %d times during storeBaseCacheContext, want exactly 1", dg, got)
		}
	}
	mu.Unlock()

	indexPath := filepath.Join(cacheRoot, "base", cacheKey(ref, domain.PlatformAMD64), BaseIndexFile)
	idx, ok := LoadBaseIndex(indexPath, baseInfo.Digest, domain.PlatformAMD64)
	if !ok {
		t.Fatalf("expected valid cached BaseIndex at %s", indexPath)
	}
	if idx.Passwd == "" || idx.Group == "" {
		t.Fatalf("expected cached passwd and group, got %+v", idx)
	}
	if _, exists := idx.Files["/opt/opengent/bin/og-init"]; !exists {
		t.Fatalf("expected /opt/opengent/bin/og-init in cached BaseIndex: %+v", idx.Files)
	}
	if _, exists := idx.Files["/usr/local/bin/t3"]; !exists {
		t.Fatalf("expected /usr/local/bin/t3 in cached BaseIndex: %+v", idx.Files)
	}

	mu.Lock()
	clear(blobGets)
	mu.Unlock()

	gotBase, err := cachedBase(cacheRoot, ref, domain.PlatformAMD64)
	if err != nil {
		t.Fatal(err)
	}
	ensureCachedBaseIndex(ctx, cacheRoot, ref, domain.PlatformAMD64, gotBase)
	mu.Lock()
	if len(blobGets) != 0 {
		t.Fatalf("expected zero registry blob fetches on cached reuse, got %+v", blobGets)
	}
	mu.Unlock()
}

func fakeScan(t *testing.T, e *stepEnv, exit string, report any) {
	t.Helper()
	if exit != "nodb" {
		if _, err := os.Stat(filepath.Join(e.checked, CheckedTar)); err != nil {
			t.Fatalf("the scan input is missing: %v", err)
		}
	}
	if report != nil {
		raw, _ := json.Marshal(report)
		if err := os.WriteFile(filepath.Join(e.scan, ScanReport), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(e.scan, ScanExit), []byte(exit+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func trivyReportFor(t *testing.T, e *stepEnv) map[string]any {
	t.Helper()
	var meta CheckMeta
	raw, _ := os.ReadFile(filepath.Join(e.checked, CheckedMeta)) //nolint:gosec // 测试临时目录
	_ = json.Unmarshal(raw, &meta)
	img, err := openLayoutImage(filepath.Join(e.checked, Layout), filepath.Join(e.checked, Digest))
	if err != nil {
		t.Fatal(err)
	}
	diffs, _ := DiffIDs(img)
	return map[string]any{"Results": []map[string]any{{
		"Target": "image", "Type": "debian",
		"Vulnerabilities": []map[string]any{
			{"VulnerabilityID": "CVE-1", "PkgName": "tool", "InstalledVersion": "1", "FixedVersion": "2", "Severity": "CRITICAL", "Layer": map[string]string{"DiffID": diffs[len(diffs)-1]}},
			{"VulnerabilityID": "CVE-2", "PkgName": "libc", "InstalledVersion": "1", "Severity": "HIGH", "Layer": map[string]string{"DiffID": meta.BaseDiffIDs[0]}},
		},
	}}}
}

type stepEnv struct {
	reg                                       *testRegistry
	baseRef                                   string
	input, work, base, checked, trivy, scan   string
	scratch, termination, dfSHA256, dbArtRepo string
	request                                   BuildRequest
}

func (r *testRegistry) pushScanDB(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	meta, _ := json.Marshal(ScanDBMeta{UpdatedAt: time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC), NextUpdate: time.Now().Add(time.Hour)})
	for n, c := range map[string][]byte{"trivy.db": []byte("db"), "metadata.json": meta} {
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(c)
	}
	_ = tw.Close()
	_ = gz.Close()
	b := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil })
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, l)
	if err != nil {
		t.Fatal(err)
	}
	repo := r.host + "/opengent/platform/trivy-db:2"
	tag, _ := name.NewTag(repo)
	if err := remote.Write(tag, img); err != nil {
		t.Fatal(err)
	}
	return repo
}

func newStepEnv(t *testing.T) *stepEnv {
	t.Helper()
	reg := newTestRegistry(t)
	base, _ := reg.pushBase(t)
	raw, sum := specInput(t)
	e := &stepEnv{
		reg: reg, baseRef: base, input: t.TempDir(), work: t.TempDir(), base: t.TempDir(), checked: t.TempDir(), trivy: t.TempDir(),
		scan: t.TempDir(), scratch: t.TempDir(), dfSHA256: sum, termination: filepath.Join(t.TempDir(), "termination-log"),
	}
	e.dbArtRepo = reg.pushScanDB(t)
	e.request = BuildRequest{DBRepositories: []string{e.dbArtRepo}, MaxAddedBytes: 1 << 30}
	for k, v := range map[string]string{InputSpec: string(raw), InputPullToken: pullToken + "\n", InputPushToken: pushToken, InputNonce: "nonce-1"} {
		if err := os.WriteFile(filepath.Join(e.input, k), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *stepEnv) run(t *testing.T, step string, extra ...string) (int, string, StepOutcome) {
	t.Helper()
	req, _ := json.Marshal(e.request)
	if err := os.WriteFile(filepath.Join(e.input, InputRequest), req, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(e.termination)
	args := []string{
		step, "--base-image=" + e.baseRef, "--platform=linux/amd64", "--input=" + e.input, "--work=" + e.work, "--base=" + e.base,
		"--checked=" + e.checked, "--trivy=" + e.trivy, "--scan=" + e.scan, "--scratch=" + e.scratch,
		"--termination-log=" + e.termination, "--registry-wait=0s", "--max-output-bytes=104857600",
	}
	switch step {
	case "prepare":
		args = append(args, "--dockerfile-sha256="+e.dfSHA256)
	case "publish":
		args = append(args, "--repository="+e.reg.host+"/opengent/t-tnt/java", "--tag=staging-cib_x")
	}
	var out bytes.Buffer
	code := RunStep(context.Background(), append(args, extra...), &out)
	raw, _ := os.ReadFile(e.termination)
	o, _ := ParseStepOutcome(string(raw))
	return code, out.String(), o
}

func (e *stepEnv) pipeline(t *testing.T, mode, scanExit string) (string, *tunnelv1.ImageBuildStatus) {
	t.Helper()
	if code, out, o := e.run(t, "prepare"); code != 0 {
		t.Fatalf("prepare: %+v\n%s", o, out)
	}
	fakeBuild(t, e, mode)
	if code, out, o := e.run(t, "check"); code != 0 {
		t.Fatalf("check: %+v\n%s", o, out)
	}
	var report any
	if scanExit == "0" {
		report = trivyReportFor(t, e)
	}
	fakeScan(t, e, scanExit, report)
	code, out, o := e.run(t, "publish")
	if code != 0 {
		t.Fatalf("publish: %+v\n%s", o, out)
	}
	return out, collect(t, out, "nonce-1")
}

func collect(t *testing.T, out, nonce string) *tunnelv1.ImageBuildStatus {
	t.Helper()
	c := NewResultCollector(nonce)
	other := NewResultCollector("other-nonce")
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		c.Add(sc.Text())
		other.Add(sc.Text())
	}
	if _, ok := other.Result(); ok {
		t.Fatal("a result must only be read with its nonce")
	}
	st, ok := c.Result()
	if !ok {
		t.Fatalf("no result in:\n%s", out)
	}
	return st
}

func TestStepsBuildPipeline(t *testing.T) {
	e := newStepEnv(t)
	out, st := e.pipeline(t, "ok", "0")
	if st.GetPhase() != domain.BuildBuilt || len(st.GetLayers()) != 3 || !st.GetLayers()[0].GetBase() || st.GetLayers()[2].GetBase() ||
		st.GetAddedBytes() != st.GetLayers()[2].GetSize() || len(st.GetStrippedFiles()) != 0 {
		t.Fatalf("status: %+v", st)
	}
	scan := st.GetScan()
	if !scan.GetOk() || scan.GetTotal() != 2 || scan.GetDbUpdatedAt() != "2026-10-23T00:00:00Z" || scan.GetJavaDb() ||
		scan.GetVulnerabilities()[0].GetId() != "CVE-1" || scan.GetVulnerabilities()[0].GetBase() || !scan.GetVulnerabilities()[1].GetBase() {
		t.Fatalf("scan: %+v", scan)
	}
	tag, _ := name.NewTag(e.reg.host + "/opengent/t-tnt/java:staging-cib_x")
	desc, err := remote.Head(tag)
	if err != nil || desc.Digest.String() != st.GetImageDigest() {
		t.Fatalf("pushed: %v %v", desc, err)
	}
	for _, tok := range []string{"Bearer " + pullToken, "Bearer " + pushToken} {
		if _, ok := e.reg.auth.Load(tok); !ok {
			t.Fatalf("registry never saw %s", tok)
		}
	}
	if strings.Contains(out, pullToken) || strings.Contains(out, pushToken) {
		t.Fatalf("tokens in the step output:\n%s", out)
	}
	df, _ := os.ReadFile(filepath.Join(e.checked, SmokeDir, "Dockerfile")) //nolint:gosec // 测试临时目录
	sh, _ := os.ReadFile(filepath.Join(e.checked, SmokeDir, "smoke.sh"))   //nolint:gosec // 测试临时目录
	if !strings.Contains(string(df), "USER 10001:10001") || !strings.Contains(string(df), "--network=none") || !strings.Contains(string(sh), "env.JAVA_HOME") {
		t.Fatalf("smoke context:\n%s\n%s", df, sh)
	}
	for _, p := range []string{filepath.Join(e.checked, Layout, "ingest"), filepath.Join(e.base, Layout, "ingest")} {
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			t.Fatalf("%s: %v", p, err)
		}
	}
}

func TestStepsNormalizeSetuid(t *testing.T) {
	e := newStepEnv(t)
	_, st := e.pipeline(t, "setuid", "0")
	if strings.Join(st.GetStrippedFiles(), ",") != "/usr/bin/helper" {
		t.Fatalf("stripped: %v", st.GetStrippedFiles())
	}
	ref, _ := name.NewDigest(e.reg.host + "/opengent/t-tnt/java@" + st.GetImageDigest())
	img, err := remote.Image(ref)
	if err != nil {
		t.Fatal(err)
	}
	layers, _ := img.Layers()
	rc, _ := layers[len(layers)-1].Uncompressed()
	defer func() { _ = rc.Close() }()
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Mode&0o6000 != 0 {
			t.Fatalf("%s still has mode %o", h.Name, h.Mode)
		}
	}
}

func TestStepsScanFailures(t *testing.T) {
	for exit, want := range map[string]string{"nodb": "not available", "1": "the scanner failed"} {
		t.Run(exit, func(t *testing.T) {
			e := newStepEnv(t)
			_, st := e.pipeline(t, "ok", exit)
			if st.GetScan().GetOk() || !strings.Contains(st.GetScan().GetError(), want) || st.GetImageDigest() == "" {
				t.Fatalf("a failed scan is reported (and the image still pushed): %+v", st)
			}
		})
	}
	t.Run("first database source fails", func(t *testing.T) {
		e := newStepEnv(t)
		missing := e.reg.host + "/opengent/platform/missing:2"
		e.request.DBRepositories = []string{missing, e.dbArtRepo}
		code, out, o := e.run(t, "prepare")
		if code != 0 {
			t.Fatalf("prepare: %+v\n%s", o, out)
		}
		want := "[prepare] could not download the db vulnerability database from " + missing + " (not found): "
		if !strings.Contains(out, want) || !strings.Contains(out, "; trying "+e.dbArtRepo+"\n") {
			t.Fatalf("log lacks the fallback reason:\n%s", out)
		}
		if _, ok := ReadScanDBMeta(filepath.Join(e.trivy, VulnDB.Kind), VulnDB); !ok {
			t.Fatal("the second source should provide the database")
		}
	})
	t.Run("database download fails", func(t *testing.T) {
		e := newStepEnv(t)
		e.request.DBRepositories = []string{e.reg.host + "/opengent/platform/missing:2"}
		_, st := e.pipeline(t, "ok", "0")
		if st.GetScan().GetOk() || !strings.Contains(st.GetScan().GetError(), "not available") {
			t.Fatalf("scan: %+v", st.GetScan())
		}
	})
}

func TestStepsRescan(t *testing.T) {
	e := newStepEnv(t)
	_, built := e.pipeline(t, "ok", "0")
	pushed := e.reg.host + "/opengent/t-tnt/java@" + built.GetImageDigest()
	e2 := newStepEnv(t)
	e2.reg, e2.baseRef = e.reg, e.baseRef
	e2.request = BuildRequest{DBRepositories: []string{e.dbArtRepo}, RescanImage: pushed}
	_ = os.WriteFile(filepath.Join(e2.input, InputRescanToken), []byte("rescan-token-0123456789"), 0o600)
	if code, out, o := e2.run(t, "prepare"); code != 0 {
		t.Fatalf("prepare: %+v\n%s", o, out)
	}
	if _, err := os.Stat(filepath.Join(e2.work, WorkContext)); err == nil {
		t.Fatal("a rescan renders no build context")
	}
	fakeScan(t, e2, "0", trivyReportFor(t, e2))
	code, out, o := e2.run(t, "publish")
	if code != 0 {
		t.Fatalf("publish: %+v\n%s", o, out)
	}
	st := collect(t, out, "nonce-1")
	if st.GetImageDigest() != built.GetImageDigest() || !st.GetScan().GetOk() || strings.Contains(out, "[publish] pushing") {
		t.Fatalf("rescan: %+v\n%s", st, out)
	}
	if _, ok := e.reg.auth.Load("Bearer rescan-token-0123456789"); !ok {
		t.Fatal("the rescan pulls with the rescan token")
	}
}

func TestStepFailures(t *testing.T) {
	t.Run("prepare digest mismatch", func(t *testing.T) {
		e := newStepEnv(t)
		e.dfSHA256 = strings.Repeat("0", 64)
		if code, _, o := e.run(t, "prepare"); code != 1 || o.Phase != domain.BuildFailed || o.Code != domain.BuildErrPrepareFailed {
			t.Fatalf("%d %+v", code, o)
		}
	})
	t.Run("prepare base not reachable", func(t *testing.T) {
		e := newStepEnv(t)
		e.baseRef = "127.0.0.1:1/opengent/platform/runtime@sha256:" + strings.Repeat("a", 64)
		if code, _, o := e.run(t, "prepare"); code != 1 || o.Code != domain.BuildErrPrepareFailed || !strings.Contains(o.Message, "pull base image") {
			t.Fatalf("%d %+v", code, o)
		}
	})
	for _, c := range []struct {
		name, mode  string
		mutate      func(*stepEnv)
		extra       []string
		phase, code string
	}{
		{"base layers modified", "modify", nil, nil, domain.BuildRejected, domain.BuildErrBaseModified},
		{"ld.so.preload", "preload", nil, nil, domain.BuildRejected, domain.BuildErrProtectedPath},
		{"added layers too large", "ok", func(e *stepEnv) { e.request.MaxAddedBytes = 10 }, nil, domain.BuildRejected, domain.BuildErrImageTooLarge},
		{"output larger than the disk limit", "ok", nil, []string{"--max-output-bytes=100"}, domain.BuildRejected, domain.BuildErrImageTooLarge},
		{"output is a symlink to the push token", "symlink", nil, nil, domain.BuildFailed, domain.BuildErrPublishFailed},
		{"output directory is a symlink", "dirlink", nil, nil, domain.BuildFailed, domain.BuildErrPublishFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newStepEnv(t)
			if c.mutate != nil {
				c.mutate(e)
			}
			if code, out, _ := e.run(t, "prepare"); code != 0 {
				t.Fatal(out)
			}
			switch c.mode {
			case "dirlink":
				fakeBuild(t, e, "ok")
				out := filepath.Join(e.work, WorkOut)
				moved := filepath.Join(t.TempDir(), "out")
				if err := os.Rename(out, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, out); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				out := filepath.Join(e.work, WorkOut, OutputFile)
				if err := os.Symlink(filepath.Join(e.input, InputPushToken), out); err != nil {
					t.Fatal(err)
				}
			default:
				fakeBuild(t, e, c.mode)
			}
			code, out, o := e.run(t, "check", c.extra...)
			if code != 1 || o.Phase != c.phase || o.Code != c.code {
				t.Fatalf("%d %+v\n%s", code, o, out)
			}
			if strings.Contains(out, pushToken) {
				t.Fatalf("token in the output:\n%s", out)
			}
		})
	}
	t.Run("storage quota exceeded before the push", func(t *testing.T) {
		e := newStepEnv(t)
		e.request.StorageLimited, e.request.StorageRemainingBytes = true, 10
		if code, out, _ := e.run(t, "prepare"); code != 0 {
			t.Fatal(out)
		}
		fakeBuild(t, e, "ok")
		if code, out, _ := e.run(t, "check"); code != 0 {
			t.Fatal(out)
		}
		fakeScan(t, e, "0", trivyReportFor(t, e))
		code, out, o := e.run(t, "publish")
		if code != 1 || o.Phase != domain.BuildRejected || o.Code != domain.BuildErrQuotaExceeded || strings.Contains(out, "[publish] pushing") {
			t.Fatalf("%d %+v\n%s", code, o, out)
		}
		var meta CheckMeta
		raw, _ := os.ReadFile(filepath.Join(e.checked, CheckedMeta)) //nolint:gosec // 测试临时目录
		_ = json.Unmarshal(raw, &meta)
		e.request.StoredLayers = []string{meta.Layers[len(meta.Layers)-1].Digest}
		if code, out, o := e.run(t, "publish"); code != 0 {
			t.Fatalf("stored layers are not counted: %+v\n%s", o, out)
		}
	})
	t.Run("unknown step", func(t *testing.T) {
		if code := RunStep(context.Background(), []string{"bogus"}, io.Discard); code != 2 {
			t.Fatal(code)
		}
	})
}

func TestResultLinesRoundTrip(t *testing.T) {
	st := &tunnelv1.ImageBuildStatus{Phase: domain.BuildBuilt, ImageDigest: "sha256:" + strings.Repeat("a", 64), Scan: &tunnelv1.ImageScanResult{Ok: true}}
	for i := range MaxReportedVulns {
		st.Scan.Vulnerabilities = append(st.Scan.Vulnerabilities, &tunnelv1.ImageVulnerability{
			Id: fmt.Sprintf("CVE-2026-%05d", i), Pkg: "pkg", Severity: "HIGH", Title: randomText(t, 100),
		})
	}
	lines, err := ResultLines("n1", st)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) < 2 {
		t.Fatalf("a large result is split: %d lines", len(lines))
	}
	for _, l := range lines {
		if len(l) > 64<<10 {
			t.Fatalf("a result line of %d bytes exceeds the log line limit", len(l))
		}
	}
	c := NewResultCollector("n1")
	for i := len(lines) - 1; i >= 1; i-- {
		if !c.Add(lines[i]) {
			t.Fatal("a result line must be consumed")
		}
	}
	if _, ok := c.Result(); ok {
		t.Fatal("an incomplete result must not decode")
	}
	c.Add(lines[0])
	got, ok := c.Result()
	if !ok || len(got.GetScan().GetVulnerabilities()) != MaxReportedVulns || got.GetImageDigest() != st.GetImageDigest() {
		t.Fatal("round trip failed")
	}
	if NewResultCollector("").Add(lines[0]) {
		t.Fatal("an empty nonce never matches")
	}
	if NewResultCollector("n1").Add("x" + lines[0]) {
		t.Fatal("the prefix must start the line")
	}
}

func randomText(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n/2)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}
