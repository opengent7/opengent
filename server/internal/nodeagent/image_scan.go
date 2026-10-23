package nodeagent

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 漏洞扫描（CI4，plan-custom-images.md 6.1）：Node Agent 下载并缓存 Trivy 漏洞库（OCI 制品，按 metadata.json 的 NextUpdate
// 刷新；下载失败时继续用已有的库），以只读卷交给一次性 Trivy 容器（无网络），再解析报告中的固定字段。离线部署可以把库同步到
// 平台仓库或内网仓库（控制面配置 image_build.trivy_db_repository），或直接把 Trivy 缓存目录中的 db/ 与 java-db/ 放到
// <state-dir>/image-builds/trivy/ 下并把来源设为空（不下载）。

// DefaultTrivyImage 是扫描使用的 Trivy 镜像（v0.76.1，index digest 固定）。
const DefaultTrivyImage = "aquasec/trivy:0.76.1@sha256:790fd66d1697395d8693d1acaa1ea702406a20f109b6fc7bac8db623eca6c06c"

// Scanner 运行扫描与冒烟（*docker.Provider 满足）。
type Scanner interface {
	RunScan(ctx context.Context, spec docker.ScanSpec, log io.Writer) ([]byte, error)
	EnsureScanDB(ctx context.Context, spec docker.ScanDBSpec) error
	RunSmoke(ctx context.Context, spec docker.SmokeSpec, log io.Writer) error
}

// 扫描相关的上限。
const (
	maxReportedVulns = 3000
	// scanDBRetry 是漏洞库下载失败后再次尝试的最短间隔。
	scanDBRetry = time.Hour
	// maxScanDBBytes 是漏洞库解包后的大小上限。
	maxScanDBBytes = 16 << 30
	scanTimeout    = 20 * time.Minute
	smokeTimeout   = 3 * time.Minute
)

// scanDBKind 是一种漏洞库。
type scanDBKind struct {
	kind, file string
}

var (
	vulnDB = scanDBKind{kind: "db", file: "trivy.db"}
	javaDB = scanDBKind{kind: "java-db", file: "trivy-java.db"}
)

type scanDBMeta struct {
	NextUpdate time.Time `json:"NextUpdate"`
	UpdatedAt  time.Time `json:"UpdatedAt"`
}

// scanDBs 管理本机的漏洞库缓存（同一种库串行下载）。
type scanDBs struct {
	mu      sync.Mutex
	locks   map[string]*sync.Mutex
	lastTry map[string]time.Time
}

func (d *scanDBs) lock(kind string) *sync.Mutex {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.locks == nil {
		d.locks, d.lastTry = map[string]*sync.Mutex{}, map[string]time.Time{}
	}
	if d.locks[kind] == nil {
		d.locks[kind] = &sync.Mutex{}
	}
	return d.locks[kind]
}

func readScanDBMeta(dir, file string) (scanDBMeta, bool) {
	var m scanDBMeta
	raw, err := os.ReadFile(filepath.Join(dir, "metadata.json")) //nolint:gosec // Node Agent 状态目录
	if err != nil || json.Unmarshal(raw, &m) != nil {
		return m, false
	}
	if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
		return m, false
	}
	return m, true
}

// ensureScanDB 返回可用的漏洞库目录与元数据：库不存在或已过期时按顺序从 repos 下载；下载失败时用已有的库。
func (r *buildRunner) ensureScanDB(ctx context.Context, k scanDBKind, repos []string, auth *tunnelv1.RegistryAuth, log io.Writer) (string, scanDBMeta, error) {
	root := filepath.Join(r.opts.WorkDir, "trivy")
	dir := filepath.Join(root, k.kind)
	l := r.dbs.lock(k.kind)
	l.Lock()
	defer l.Unlock()
	meta, ok := readScanDBMeta(dir, k.file)
	now := time.Now()
	if ok && now.Before(meta.NextUpdate) {
		return dir, meta, nil
	}
	r.dbs.mu.Lock()
	recent := now.Sub(r.dbs.lastTry[k.kind]) < scanDBRetry
	if !recent {
		r.dbs.lastTry[k.kind] = now
	}
	r.dbs.mu.Unlock()
	if len(repos) == 0 || (ok && recent) {
		if ok {
			return dir, meta, nil
		}
		return "", meta, fmt.Errorf("the %s vulnerability database is not available on this build machine", k.kind)
	}
	var errs []error
	for _, repo := range repos {
		_, _ = fmt.Fprintf(log, "[scan] downloading the %s vulnerability database from %s\n", k.kind, repo)
		if err := r.downloadScanDB(ctx, k, repo, auth, root, dir); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo, err))
			continue
		}
		if m, ok := readScanDBMeta(dir, k.file); ok {
			return dir, m, nil
		}
	}
	if ok {
		_, _ = fmt.Fprintf(log, "[scan] could not refresh the %s vulnerability database; using the copy updated at %s\n", k.kind, meta.UpdatedAt.UTC().Format(time.RFC3339))
		return dir, meta, nil
	}
	return "", meta, errors.Join(errs...)
}

func (r *buildRunner) downloadScanDB(ctx context.Context, k scanDBKind, repo string, auth *tunnelv1.RegistryAuth, root, dir string) error {
	ref, err := name.ParseReference(repo)
	if err != nil {
		return err
	}
	token := ""
	if auth != nil && auth.GetServer() != "" && ref.Context().RegistryStr() == auth.GetServer() {
		token = auth.GetToken()
	}
	img, err := remote.Image(ref, r.remoteOptions(ctx, token)...)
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
	if err := os.MkdirAll(root, 0o700); err != nil {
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
	if err := extractScanDB(rc, tmp, k.file); err != nil {
		return err
	}
	if _, ok := readScanDBMeta(tmp, k.file); !ok {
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
	_ = os.RemoveAll(old)
	return nil
}

// extractScanDB 只解出库文件与 metadata.json（普通文件，名称固定）。
func extractScanDB(r io.Reader, dir, file string) error {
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
		f, err := os.OpenFile(filepath.Join(dir, base), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // 名称固定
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

// scanDBVolume 准备漏洞库的只读卷（按 metadata.json 与库文件大小命名，库更新后换新卷）。
func (r *buildRunner) scanDBVolume(ctx context.Context, k scanDBKind, dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "metadata.json")) //nolint:gosec // Node Agent 状态目录
	if err != nil {
		return "", err
	}
	st, err := os.Stat(filepath.Join(dir, k.file))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append(raw, []byte(fmt.Sprint(st.Size()))...))
	vol := "opengent-trivy-" + k.kind + "-" + hex.EncodeToString(sum[:6])
	l := r.dbs.lock("volume-" + k.kind)
	l.Lock()
	defer l.Unlock()
	return vol, r.opts.Scanner.EnsureScanDB(ctx, docker.ScanDBSpec{Kind: k.kind, Volume: vol, Dir: dir, HelperImage: r.opts.TrivyImage})
}

// scanImage 扫描 docker-archive 格式的产物；baseDiffIDs 是基础层（用于区分漏洞所在层）。扫描失败时返回 ok = false 的结果
// （由控制面按扫描失败阻断），只有取消才返回错误。
func (r *buildRunner) scanImage(ctx context.Context, m *tunnelv1.RunImageBuild, imageTar string, baseDiffIDs []string, log io.Writer) (*tunnelv1.ImageScanResult, error) {
	failed := func(msg string) *tunnelv1.ImageScanResult {
		_, _ = fmt.Fprintf(log, "[scan] scan failed: %s\n", msg)
		return &tunnelv1.ImageScanResult{Ok: false, Error: msg}
	}
	cfg := m.GetScan()
	dbDir, meta, err := r.ensureScanDB(ctx, vulnDB, cfg.GetDbRepositories(), cfg.GetDbAuth(), log)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r.logWarn("vulnerability database unavailable", m.GetBuildId(), err)
		return failed("the vulnerability database is not available"), nil
	}
	dbVol, err := r.scanDBVolume(ctx, vulnDB, dbDir)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r.logWarn("prepare vulnerability database volume", m.GetBuildId(), err)
		return failed("the vulnerability database could not be prepared"), nil
	}
	javaVol := ""
	if repos := cfg.GetJavaDbRepositories(); len(repos) > 0 || r.hasLocalDB(javaDB) {
		if jdir, _, err := r.ensureScanDB(ctx, javaDB, repos, cfg.GetDbAuth(), log); err == nil {
			if javaVol, err = r.scanDBVolume(ctx, javaDB, jdir); err != nil {
				javaVol = ""
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if javaVol == "" {
		_, _ = fmt.Fprintf(log, "[scan] the Java index database is not available; Java archives are not scanned\n")
	}
	_, _ = fmt.Fprintf(log, "[scan] scanning with the vulnerability database updated at %s\n", meta.UpdatedAt.UTC().Format(time.RFC3339))
	report, err := r.opts.Scanner.RunScan(ctx, docker.ScanSpec{
		BuildID: m.GetBuildId(), TenantID: m.GetTenantId(), Image: r.opts.TrivyImage, ImageTar: imageTar,
		DBVolume: dbVol, JavaDBVolume: javaVol, SandboxRuntime: m.GetSandboxRuntime(),
		CPUMillis: 1000, MemoryBytes: 2 << 30, Timeout: scanTimeout,
	}, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r.logWarn("trivy scan", m.GetBuildId(), err)
		return failed("the scanner failed"), nil
	}
	res, err := parseTrivyReport(report, baseDiffIDs)
	if err != nil {
		return failed("the scan report could not be read"), nil
	}
	res.DbUpdatedAt, res.JavaDb = meta.UpdatedAt.UTC().Format(time.RFC3339), javaVol != ""
	added := 0
	for _, v := range res.GetVulnerabilities() {
		if !v.GetBase() {
			added++
		}
	}
	_, _ = fmt.Fprintf(log, "[scan] %d vulnerabilities (%d in added layers)\n", res.GetTotal(), added)
	return res, nil
}

func (r *buildRunner) hasLocalDB(k scanDBKind) bool {
	_, ok := readScanDBMeta(filepath.Join(r.opts.WorkDir, "trivy", k.kind), k.file)
	return ok
}

func (r *buildRunner) logWarn(msg, buildID string, err error) {
	if r.logger != nil {
		r.logger.Warn(msg, "build_id", buildID, "error", err)
	}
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

// parseTrivyReport 把 Trivy JSON 报告转为固定字段：所在层不属于基础层（或未知）时记为新增层；新增层与严重级别高的在前，
// 最多 maxReportedVulns 条。
func parseTrivyReport(raw []byte, baseDiffIDs []string) (*tunnelv1.ImageScanResult, error) {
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
	if len(all) > maxReportedVulns {
		all, out.Truncated = all[:maxReportedVulns], true
	}
	out.Vulnerabilities = all
	return out, nil
}

// diffIDs 返回镜像的层 diff ID。
func diffIDs(img v1.Image) ([]string, error) {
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

// smokeScript 生成冒烟检查（plan 2.3 第 6 点）：平台组件存在且可执行（og-init 以 selfcheck 子命令实际运行）、T3 / Node /
// Agent CLI 的版本命令、登录 shell 中能找到 t3，以及规范中声明的环境变量在登录 shell 中可见。名称都经过规范校验，可以直接
// 拼进脚本。检查在 agent 用户、无网络的容器中运行，不是安全边界（产物可以伪造输出），只用于发现损坏的镜像。
func smokeScript(envNames []string) string {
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
run og-init test -x /opt/opengent/runtime/og-init
run runtime-agent test -x /opt/opengent/runtime/runtime-agent
run og-init-selfcheck sh -c 'h=$(mktemp -d) && HOME=$h /opt/opengent/runtime/og-init selfcheck t3 | grep -q "\"name\":\"t3\",\"status\":\"pass\""'
run t3 t3 --version
run node node --version
run codex codex --version
run claude claude --version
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
