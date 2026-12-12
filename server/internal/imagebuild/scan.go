package imagebuild

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const DefaultTrivyImage = "aquasec/trivy:0.76.1@sha256:790fd66d1697395d8693d1acaa1ea702406a20f109b6fc7bac8db623eca6c06c"

const MaxReportedVulns = 3000

const maxScanDBBytes = 16 << 30

type ScanDBKind struct {
	Kind, File string
}

var (
	VulnDB = ScanDBKind{Kind: "db", File: "trivy.db"}
	JavaDB = ScanDBKind{Kind: "java-db", File: "trivy-java.db"}
)

type ScanDBMeta struct {
	NextUpdate time.Time `json:"NextUpdate"`
	UpdatedAt  time.Time `json:"UpdatedAt"`
}

func ReadScanDBMeta(dir string, k ScanDBKind) (ScanDBMeta, bool) {
	var m ScanDBMeta
	raw, err := os.ReadFile(filepath.Join(dir, "metadata.json")) //nolint:gosec // 构建机的漏洞库目录
	if err != nil || json.Unmarshal(raw, &m) != nil {
		return m, false
	}
	if st, err := os.Stat(filepath.Join(dir, k.File)); err != nil || !st.Mode().IsRegular() {
		return m, false
	}
	return m, true
}

func DownloadScanDB(ctx context.Context, k ScanDBKind, repo string, reg Registry, root, dir string) error {
	ref, err := name.ParseReference(repo)
	if err != nil {
		return err
	}
	img, err := remote.Image(ref, reg.options(ctx)...)
	if err != nil {
		return err
	}
	layers, err := img.Layers()
	if err != nil {
		return err
	}
	if len(layers) != 1 {
		return fmt.Errorf("expected one layer, got %d", len(layers))
	}
	if err := os.MkdirAll(root, 0o755); err != nil { //nolint:gosec // 扫描容器（同一用户）读取
		return err
	}
	tmp, err := os.MkdirTemp(root, ".download-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	rc, err := layers[0].Uncompressed()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	if err := ExtractScanDB(rc, tmp, k.File); err != nil {
		return err
	}
	if _, ok := ReadScanDBMeta(tmp, k); !ok {
		return errors.New("the artifact does not contain the database and metadata.json")
	}
	old := dir + ".old"
	_ = os.RemoveAll(old)
	if err := os.Rename(dir, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.Rename(old, dir)
		return err
	}
	_ = os.Chmod(dir, 0o755) //nolint:gosec // 扫描容器读取
	_ = os.RemoveAll(old)
	return nil
}

func RegistryHost(repo string) string {
	ref, err := name.ParseReference(repo)
	if err != nil {
		return ""
	}
	return ref.Context().RegistryStr()
}

func ExtractScanDB(r io.Reader, dir, file string) error {
	tr := tar.NewReader(r)
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		base := filepath.Base(filepath.Clean("/" + h.Name))
		if h.Typeflag != tar.TypeReg || (base != file && base != "metadata.json") {
			continue
		}
		total += h.Size
		if total > maxScanDBBytes {
			return errors.New("the vulnerability database is too large")
		}
		f, err := os.OpenFile(filepath.Join(dir, base), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644) //nolint:gosec // 名称固定；扫描容器读取
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, tr, h.Size)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
}

func TrivyArgs(input, output, cacheDir string, timeout time.Duration, javaDB bool) []string {
	args := []string{
		"image", "--input", input, "--cache-dir", cacheDir,
		"--skip-db-update", "--skip-java-db-update", "--offline-scan", "--scanners", "vuln", "--list-all-pkgs=false",
		"--disable-telemetry", "--skip-version-check", "--format", "json", "--output", output, "--quiet",
		"--timeout", timeout.String(),
	}
	if !javaDB {
		// 无 Java 索引库时 Trivy 遇到 jar 会失败，须跳过并在报告注明 java_db=false。
		for _, g := range []string{"**/*.jar", "**/*.war", "**/*.ear", "**/*.par"} {
			args = append(args, "--skip-files", g)
		}
	}
	return args
}

type trivyReport struct {
	Results []struct {
		Target          string `json:"Target"`
		Type            string `json:"Type"`
		Vulnerabilities []struct {
			VulnerabilityID  string `json:"VulnerabilityID"`
			PkgName          string `json:"PkgName"`
			InstalledVersion string `json:"InstalledVersion"`
			FixedVersion     string `json:"FixedVersion"`
			Severity         string `json:"Severity"`
			Status           string `json:"Status"`
			Title            string `json:"Title"`
			Layer            struct {
				DiffID string `json:"DiffID"`
			} `json:"Layer"`
		} `json:"Vulnerabilities"`
	} `json:"Results"`
}

func clip(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "")
}

func ParseTrivyReport(raw []byte, baseDiffIDs []string) (*tunnelv1.ImageScanResult, error) {
	var rep trivyReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil, err
	}
	out := &tunnelv1.ImageScanResult{Ok: true}
	var all []*tunnelv1.ImageVulnerability
	for _, res := range rep.Results {
		for _, v := range res.Vulnerabilities {
			all = append(all, &tunnelv1.ImageVulnerability{
				Id: clip(v.VulnerabilityID, 64), Pkg: clip(v.PkgName, 256), Installed: clip(v.InstalledVersion, 128),
				Fixed: clip(v.FixedVersion, 256), Severity: domain.NormalizeSeverity(v.Severity), Status: clip(v.Status, 32),
				Base:   v.Layer.DiffID != "" && slices.Contains(baseDiffIDs, v.Layer.DiffID),
				Target: clip(res.Target, 256), Type: clip(res.Type, 32), Title: clip(v.Title, 200),
			})
		}
	}
	slices.SortStableFunc(all, func(a, b *tunnelv1.ImageVulnerability) int {
		if a.GetBase() != b.GetBase() {
			if a.GetBase() {
				return 1
			}
			return -1
		}
		if d := domain.SeverityRank(b.GetSeverity()) - domain.SeverityRank(a.GetSeverity()); d != 0 {
			return d
		}
		return strings.Compare(a.GetId(), b.GetId())
	})
	out.Total = int32(min(len(all), 1<<30)) //nolint:gosec // 已限制范围
	if len(all) > MaxReportedVulns {
		all, out.Truncated = all[:MaxReportedVulns], true
	}
	out.Vulnerabilities = all
	return out, nil
}

func DiffIDs(img v1.Image) ([]string, error) {
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(cfg.RootFS.DiffIDs))
	for _, d := range cfg.RootFS.DiffIDs {
		out = append(out, d.String())
	}
	return out, nil
}

// 非安全边界，仅用于在 agent 用户无网络环境下发现损坏镜像。
func SmokeScript(envNames []string) string {
	var b strings.Builder
	b.WriteString(`fail=0
run() {
  name=$1; shift
  if out=$("$@" 2>&1 </dev/null); then
    printf '[smoke] ok   %s: %.120s\n' "$name" "$(printf '%s' "$out" | head -n 1)"
  else
    printf '[smoke] FAIL %s: %.200s\n' "$name" "$(printf '%s' "$out" | tail -n 1)"
    fail=1
  fi
}
run_optional_cli() {
  name=$1; key=$2; bin=$3; shift 3
  resolved=$(command -v "$bin" 2>/dev/null || true)
  if [ -f "/opt/opengent/runtime.d/cli/$key.json" ] || [ ! -d /opt/opengent/runtime.d/cli ] || [ -x "/usr/local/bin/$bin" ] || { [ -n "$resolved" ] && [ "$resolved" != "/opt/opengent/bin/$bin" ]; }; then
    run "$name" "$@"
  else
    printf '[smoke] skip %s: not installed\n' "$name"
  fi
}
run og-init test -x /opt/opengent/runtime/og-init
run runtime-agent test -x /opt/opengent/runtime/runtime-agent
run og-init-selfcheck sh -c 'h=$(mktemp -d) && HOME=$h /opt/opengent/runtime/og-init selfcheck t3 | grep -q "\"name\":\"t3\",\"status\":\"pass\""'
run t3 t3 --version
run node node --version
run_optional_cli codex codex codex codex --version
run_optional_cli claude claude-code claude claude --version
run login-shell-path bash -lc 'command -v t3'
`)
	names := slices.Clone(envNames)
	slices.Sort(names)
	for _, n := range names {
		fmt.Fprintf(&b, "run env.%s bash -lc 'test -n \"${%s+x}\"'\n", n, n)
	}
	b.WriteString("exit $fail\n")
	return b.String()
}

func SpecEnvNames(spec []byte) []string {
	s, err := domain.ParseCustomImageSpec(spec)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(s.Env))
	for k := range s.Env {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// 产物必须以基础镜像的全部层开头。
func ImageLayers(img v1.Image, baseLayers []string) ([]Layer, int64, int, error) {
	mf, err := img.Manifest()
	if err != nil {
		return nil, 0, 0, Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "read the image manifest: %v", err)
	}
	built := make([]string, 0, len(mf.Layers))
	for _, l := range mf.Layers {
		built = append(built, l.Digest.String())
	}
	first, err := domain.CheckBaseLayers(baseLayers, built)
	if err != nil {
		return nil, 0, 0, Fail(domain.BuildRejected, domain.BuildErrBaseModified, "the image does not start with the base image layers")
	}
	var (
		out   []Layer
		added int64
	)
	for i, l := range mf.Layers {
		isBase := i < first
		if !isBase {
			added += l.Size
		}
		out = append(out, Layer{Digest: l.Digest.String(), Size: l.Size, Base: isBase})
	}
	return out, added, first, nil
}

func StorageNewBytes(layers []Layer, stored []string) int64 {
	var n int64
	seen := map[string]bool{}
	for _, l := range layers {
		if l.Base || seen[l.Digest] || slices.Contains(stored, l.Digest) {
			continue
		}
		seen[l.Digest] = true
		n += l.Size
	}
	return n
}
