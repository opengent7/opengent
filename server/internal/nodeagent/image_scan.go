package nodeagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/opengent7/opengent/server/internal/imagebuild"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// Trivy 库按 NextUpdate 刷新并只读挂载给无网容器；离线可预置 db/、java-db/ 到 trivy/ 并将来源置空。

const DefaultTrivyImage = imagebuild.DefaultTrivyImage

type Scanner interface {
	RunScan(ctx context.Context, spec docker.ScanSpec, log io.Writer) ([]byte, error)
	EnsureScanDB(ctx context.Context, spec docker.ScanDBSpec) error
	RunSmoke(ctx context.Context, spec docker.SmokeSpec, log io.Writer) error
}

const (
	scanDBRetry  = time.Hour
	scanTimeout  = 20 * time.Minute
	smokeTimeout = 3 * time.Minute
)

type scanDBKind = imagebuild.ScanDBKind

var (
	vulnDB = imagebuild.VulnDB
	javaDB = imagebuild.JavaDB
)

type scanDBMeta = imagebuild.ScanDBMeta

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
	return imagebuild.ReadScanDBMeta(dir, imagebuild.ScanDBKind{File: file})
}

func (r *buildRunner) ensureScanDB(ctx context.Context, buildID string, k scanDBKind, repos []string, auth *tunnelv1.RegistryAuth, log io.Writer) (string, scanDBMeta, error) {
	root := filepath.Join(r.opts.WorkDir, "trivy")
	dir := filepath.Join(root, k.Kind)
	l := r.dbs.lock(k.Kind)
	l.Lock()
	defer l.Unlock()
	meta, ok := readScanDBMeta(dir, k.File)
	now := time.Now()
	if ok && now.Before(meta.NextUpdate) {
		return dir, meta, nil
	}
	r.dbs.mu.Lock()
	recent := now.Sub(r.dbs.lastTry[k.Kind]) < scanDBRetry
	if !recent {
		r.dbs.lastTry[k.Kind] = now
	}
	r.dbs.mu.Unlock()
	if len(repos) == 0 || (ok && recent) {
		if ok {
			return dir, meta, nil
		}
		return "", meta, fmt.Errorf("the %s vulnerability database is not available on this build machine", k.Kind)
	}
	var errs []error
	for i, repo := range repos {
		_, _ = fmt.Fprintf(log, "[scan] downloading the %s vulnerability database from %s\n", k.Kind, repo)
		if err := r.downloadScanDB(ctx, k, repo, auth, root, dir); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo, err))
			if ctx.Err() != nil {
				break
			}
			next := ""
			if i+1 < len(repos) {
				next = repos[i+1]
			}
			_, _ = io.WriteString(log, imagebuild.ScanDBSourceFailure("scan", k, repo, next, err, auth.GetToken()))
			if r.logger != nil {
				r.logger.Warn("vulnerability database source unavailable", "build_id", buildID, "kind", k.Kind, "repo", repo,
					"reason", imagebuild.ScanDBFailureReason(err), "next", next, "error", redact(err.Error(), auth.GetToken()))
			}
			continue
		}
		if m, ok := readScanDBMeta(dir, k.File); ok {
			return dir, m, nil
		}
	}
	if ok {
		_, _ = fmt.Fprintf(log, "[scan] could not refresh the %s vulnerability database; using the copy updated at %s\n", k.Kind, meta.UpdatedAt.UTC().Format(time.RFC3339))
		return dir, meta, nil
	}
	return "", meta, errors.Join(errs...)
}

func (r *buildRunner) downloadScanDB(ctx context.Context, k scanDBKind, repo string, auth *tunnelv1.RegistryAuth, root, dir string) error {
	token := ""
	if auth != nil && auth.GetServer() != "" && imagebuild.RegistryHost(repo) == auth.GetServer() {
		token = auth.GetToken()
	}
	return imagebuild.DownloadScanDB(ctx, k, repo, imagebuild.Registry{Token: token, Transport: r.opts.Transport}, root, dir)
}

func (r *buildRunner) scanDBVolume(ctx context.Context, k scanDBKind, dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "metadata.json")) //nolint:gosec // Node Agent 状态目录
	if err != nil {
		return "", err
	}
	st, err := os.Stat(filepath.Join(dir, k.File))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append(raw, []byte(fmt.Sprint(st.Size()))...))
	vol := "opengent-trivy-" + k.Kind + "-" + hex.EncodeToString(sum[:6])
	l := r.dbs.lock("volume-" + k.Kind)
	l.Lock()
	defer l.Unlock()
	return vol, r.opts.Scanner.EnsureScanDB(ctx, docker.ScanDBSpec{Kind: k.Kind, Volume: vol, Dir: dir, HelperImage: r.opts.TrivyImage})
}

// 扫描失败返回 ok=false 交控制面阻断，仅取消时返回 error。
func (r *buildRunner) scanImage(ctx context.Context, m *tunnelv1.RunImageBuild, imageTar string, baseDiffIDs []string, log io.Writer) (*tunnelv1.ImageScanResult, error) {
	failed := func(msg string) *tunnelv1.ImageScanResult {
		_, _ = fmt.Fprintf(log, "[scan] scan failed: %s\n", msg)
		return &tunnelv1.ImageScanResult{Ok: false, Error: msg}
	}
	cfg := m.GetScan()
	dbDir, meta, err := r.ensureScanDB(ctx, m.GetBuildId(), vulnDB, cfg.GetDbRepositories(), cfg.GetDbAuth(), log)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r.logWarn("vulnerability database unavailable", m.GetBuildId(), errors.New(redact(err.Error(), cfg.GetDbAuth().GetToken())))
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
		if jdir, _, err := r.ensureScanDB(ctx, m.GetBuildId(), javaDB, repos, cfg.GetDbAuth(), log); err == nil {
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
	_, ok := readScanDBMeta(filepath.Join(r.opts.WorkDir, "trivy", k.Kind), k.File)
	return ok
}

func (r *buildRunner) logWarn(msg, buildID string, err error) {
	if r.logger != nil {
		r.logger.Warn(msg, "build_id", buildID, "error", err)
	}
}

func parseTrivyReport(raw []byte, baseDiffIDs []string) (*tunnelv1.ImageScanResult, error) {
	return imagebuild.ParseTrivyReport(raw, baseDiffIDs)
}

func diffIDs(img v1.Image) ([]string, error) { return imagebuild.DiffIDs(img) }

func smokeScript(envNames []string) string { return imagebuild.SmokeScript(envNames) }
