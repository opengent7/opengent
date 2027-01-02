package imagebuild

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/domain"
)

const (
	maxAccountFile = 1 << 20

	MaxStrippedFiles = 200

	BaseIndexFile          = "base-index.json"
	baseIndexSchemaVersion = 1
	maxBaseIndexBytes      = 16 << 20
)

type cachedBaseIndex struct {
	Version         int                   `json:"version"`
	BaseDigest      string                `json:"base_digest"`
	Platform        string                `json:"platform"`
	PolicyDigest    string                `json:"policy_digest"`
	FileCount       int                   `json:"file_count"`
	IntegritySHA256 string                `json:"integrity_sha256"`
	Index           domain.ImageBaseIndex `json:"index"`
}

func computeBaseIndexIntegrity(version int, baseDigest, platform, policyDigest string, fileCount int, canonicalIndexJSON []byte) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "v%d\x00%s\x00%s\x00%s\x00%d\x00", version, baseDigest, platform, policyDigest, fileCount)
	_, _ = h.Write(canonicalIndexJSON)
	return hex.EncodeToString(h.Sum(nil))
}

func baseIndexPolicyDigest() string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "v%d\nroots:\n", baseIndexSchemaVersion)
	roots := slices.Clone(domain.ImageProtectedRoots)
	slices.Sort(roots)
	for _, r := range roots {
		_, _ = io.WriteString(h, r)
		_, _ = io.WriteString(h, "\n")
	}
	_, _ = io.WriteString(h, "forbidden:\n")
	forbidden := slices.Clone(domain.ImageForbiddenPaths)
	slices.Sort(forbidden)
	for _, p := range forbidden {
		_, _ = io.WriteString(h, p)
		_, _ = io.WriteString(h, "\n")
	}
	return hex.EncodeToString(h.Sum(nil))
}

func LoadBaseIndex(indexPath, baseDigest, platform string) (domain.ImageBaseIndex, bool) {
	if baseDigest == "" {
		return domain.ImageBaseIndex{}, false
	}
	st, err := os.Stat(indexPath)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxBaseIndexBytes {
		return domain.ImageBaseIndex{}, false
	}
	raw, err := os.ReadFile(indexPath) //nolint:gosec // trusted build/cache path
	if err != nil {
		return domain.ImageBaseIndex{}, false
	}
	var cached cachedBaseIndex
	if err := json.Unmarshal(raw, &cached); err != nil {
		return domain.ImageBaseIndex{}, false
	}
	policyDigest := baseIndexPolicyDigest()
	if cached.Version != baseIndexSchemaVersion ||
		cached.BaseDigest != baseDigest ||
		cached.Platform != platform ||
		cached.PolicyDigest != policyDigest ||
		cached.IntegritySHA256 == "" ||
		len(cached.Index.Files) == 0 ||
		cached.FileCount != len(cached.Index.Files) {
		return domain.ImageBaseIndex{}, false
	}
	canonicalIndexJSON, err := json.Marshal(cached.Index) //nolint:gosec // /etc/passwd index metadata, not a credential
	if err != nil {
		return domain.ImageBaseIndex{}, false
	}
	wantIntegrity := computeBaseIndexIntegrity(
		cached.Version, cached.BaseDigest, cached.Platform, policyDigest, cached.FileCount, canonicalIndexJSON,
	)
	if cached.IntegritySHA256 != wantIntegrity {
		return domain.ImageBaseIndex{}, false
	}
	return cached.Index, true
}

func SaveBaseIndex(indexPath, baseDigest, platform string, idx domain.ImageBaseIndex) error {
	if baseDigest == "" {
		return errors.New("base digest is required")
	}
	if idx.Files == nil {
		idx.Files = map[string]domain.ImageFileInfo{}
	}
	canonicalIndexJSON, err := json.Marshal(idx) //nolint:gosec // /etc/passwd index metadata, not a credential
	if err != nil {
		return err
	}
	policyDigest := baseIndexPolicyDigest()
	fileCount := len(idx.Files)
	raw, err := json.Marshal(cachedBaseIndex{
		Version:         baseIndexSchemaVersion,
		BaseDigest:      baseDigest,
		Platform:        platform,
		PolicyDigest:    policyDigest,
		FileCount:       fileCount,
		IntegritySHA256: computeBaseIndexIntegrity(baseIndexSchemaVersion, baseDigest, platform, policyDigest, fileCount, canonicalIndexJSON),
		Index:           idx,
	})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(indexPath), ".base-index-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil { //nolint:gosec // read by check container in same pod
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, indexPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func loadOrBuildBaseIndex(ctx context.Context, baseDir, baseDigest, platform string, baseImg v1.Image) (domain.ImageBaseIndex, error) {
	indexPath := filepath.Join(baseDir, BaseIndexFile)
	if idx, ok := LoadBaseIndex(indexPath, baseDigest, platform); ok {
		return idx, nil
	}
	idx, err := BaseIndex(ctx, baseImg)
	if err != nil {
		return domain.ImageBaseIndex{}, err
	}
	// external: /base is mounted read-only in K8s check containers, so cache persistence is best-effort.
	_ = SaveBaseIndex(indexPath, baseDigest, platform, idx)
	return idx, nil
}

type ImageRejected struct{ V domain.ImageViolation }

func (e *ImageRejected) Error() string { return e.V.Code + ": " + e.V.Path + ": " + e.V.Message }

const (
	ociWhiteoutPrefix = ".wh."
	ociOpaqueWhiteout = ".wh..wh..opq"
)

type basePathMatcher struct {
	matchAll    bool
	exactAbs    map[string]struct{}
	exactRel    map[string]struct{}
	prefixesAbs []string
	prefixesRel []string
}

func newBasePathMatcher() *basePathMatcher {
	m := &basePathMatcher{
		exactAbs: make(map[string]struct{}, 32),
		exactRel: make(map[string]struct{}, 32),
	}
	addAncestors := func(p string) {
		for cur := p; ; {
			m.exactAbs[cur] = struct{}{}
			if cur == "/" {
				m.exactRel["."] = struct{}{}
				break
			}
			m.exactRel[cur[1:]] = struct{}{}
			next := path.Dir(cur)
			if next == cur {
				break
			}
			cur = next
		}
	}
	addAncestors("/etc/passwd")
	addAncestors("/etc/group")
	for _, r := range domain.ImageProtectedRoots {
		clean := path.Clean("/" + strings.TrimPrefix(r, "/"))
		addAncestors(clean)
		if clean == "/" {
			m.matchAll = true
			continue
		}
		m.prefixesAbs = append(m.prefixesAbs, clean+"/")
		m.prefixesRel = append(m.prefixesRel, clean[1:]+"/")
	}
	for _, fp := range domain.ImageForbiddenPaths {
		clean := path.Clean("/" + strings.TrimPrefix(fp, "/"))
		addAncestors(clean)
	}
	return m
}

func (m *basePathMatcher) trackedAbs(p string) bool {
	if m.matchAll {
		return true
	}
	if _, ok := m.exactAbs[p]; ok {
		return true
	}
	for _, pre := range m.prefixesAbs {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

func (m *basePathMatcher) trackedRaw(raw string) bool {
	if m.matchAll {
		return true
	}
	if strings.HasPrefix(raw, "/") {
		return m.trackedAbs(raw)
	}
	if _, ok := m.exactRel[raw]; ok {
		return true
	}
	for _, pre := range m.prefixesRel {
		if strings.HasPrefix(raw, pre) {
			return true
		}
	}
	return false
}

type baseLayerRecord struct {
	path       string
	opaque     bool
	tombstone  bool
	isDir      bool
	isReg      bool
	info       domain.ImageFileInfo
	account    string
	accountErr error
}

type scannedBaseLayer struct {
	entries []baseLayerRecord
}

func cleanArchivePath(name string) string {
	if !strings.ContainsRune(name, '\\') {
		return path.Clean(name)
	}
	return path.Clean(strings.ReplaceAll(name, "\\", "/"))
}

func hasWindowsDrivePrefix(name string) bool {
	return len(name) >= 2 &&
		(('A' <= name[0] && name[0] <= 'Z') || ('a' <= name[0] && name[0] <= 'z')) &&
		name[1] == ':'
}

func unsafeArchivePath(name string) bool {
	clean := cleanArchivePath(name)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return true
	}
	if strings.HasPrefix(name, "\\") {
		return true
	}
	return hasWindowsDrivePrefix(clean)
}

func unsafeRelativeLink(name, linkname string) bool {
	clean := cleanArchivePath(linkname)
	if path.IsAbs(clean) {
		return false
	}
	if hasWindowsDrivePrefix(clean) {
		return true
	}
	resolved := path.Clean(path.Join(path.Dir(name), clean))
	return strings.HasPrefix(resolved, "..")
}

func inWhiteoutDir(fileMap map[string]bool, p string) bool {
	for p != "" && p != "/" {
		dir := path.Dir(p)
		if dir == p {
			break
		}
		if fileMap[dir] {
			return true
		}
		p = dir
	}
	return false
}

func inOpaqueDir(opaqueDirs map[string]bool, p string) bool {
	for p != "" && p != "/" {
		dir := path.Dir(p)
		if dir == p {
			break
		}
		if opaqueDirs[dir] {
			return true
		}
		p = dir
	}
	return false
}

func drainLayer(ctx context.Context, r io.Reader) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := io.CopyN(io.Discard, r, 64<<10)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func scanBaseLayer(ctx context.Context, layer v1.Layer, matcher *basePathMatcher) (scannedBaseLayer, error) {
	if err := ctx.Err(); err != nil {
		return scannedBaseLayer{}, err
	}
	lr, err := layer.Uncompressed()
	if err != nil {
		return scannedBaseLayer{}, fmt.Errorf("read base image: %w", err)
	}
	defer func() { _ = lr.Close() }()

	var (
		out                   scannedBaseLayer
		seenPasswd, seenGroup bool
	)
	tr := tar.NewReader(lr)
	for {
		if err := ctx.Err(); err != nil {
			return scannedBaseLayer{}, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return scannedBaseLayer{}, fmt.Errorf("read base image: %w", err)
		}
		raw := path.Clean(h.Name)
		if unsafeArchivePath(raw) {
			return scannedBaseLayer{}, fmt.Errorf("read base image: unsafe tar path %q", raw)
		}
		if h.Typeflag == tar.TypeSymlink || h.Typeflag == tar.TypeLink {
			if unsafeRelativeLink(raw, h.Linkname) {
				continue
			}
		}
		base := path.Base(raw)
		if base == ociOpaqueWhiteout {
			p := domain.CleanImagePath(path.Dir(raw))
			if matcher.trackedAbs(p) {
				out.entries = append(out.entries, baseLayerRecord{path: p, opaque: true})
			}
			continue
		}
		if strings.HasPrefix(base, ociWhiteoutPrefix) {
			targetRaw := raw
			if h.Typeflag != tar.TypeDir {
				targetRaw = path.Join(path.Dir(raw), base[len(ociWhiteoutPrefix):])
			}
			p := domain.CleanImagePath(targetRaw)
			if !matcher.trackedAbs(p) {
				continue
			}
			switch p {
			case "/etc/passwd":
				seenPasswd = true
			case "/etc/group":
				seenGroup = true
			}
			out.entries = append(out.entries, baseLayerRecord{path: p, tombstone: true})
			continue
		}
		if !matcher.trackedRaw(raw) {
			continue
		}
		p := domain.CleanImagePath(raw)
		rec := baseLayerRecord{
			path:  p,
			isDir: h.Typeflag == tar.TypeDir,
			isReg: h.Typeflag == tar.TypeReg,
			info:  fileInfo(h),
		}
		switch p {
		case "/etc/passwd":
			if !seenPasswd {
				seenPasswd = true
				if rec.isReg {
					if h.Size > maxAccountFile {
						rec.accountErr = fmt.Errorf("account file too large (%d bytes)", h.Size)
					} else {
						rec.account, err = readSmall(tr, h.Size)
						if err != nil {
							return scannedBaseLayer{}, fmt.Errorf("read base image: %w", err)
						}
					}
				}
			}
		case "/etc/group":
			if !seenGroup {
				seenGroup = true
				if rec.isReg {
					if h.Size > maxAccountFile {
						rec.accountErr = fmt.Errorf("account file too large (%d bytes)", h.Size)
					} else {
						rec.account, err = readSmall(tr, h.Size)
						if err != nil {
							return scannedBaseLayer{}, fmt.Errorf("read base image: %w", err)
						}
					}
				}
			}
		}
		out.entries = append(out.entries, rec)
	}
	if err := drainLayer(ctx, lr); err != nil {
		if ctx.Err() != nil {
			return scannedBaseLayer{}, ctx.Err()
		}
		return scannedBaseLayer{}, fmt.Errorf("read base image: verifying layer: %w", err)
	}
	return out, nil
}

func foldBaseLayers(ctx context.Context, scanned []scannedBaseLayer) (domain.ImageBaseIndex, error) {
	idx := domain.ImageBaseIndex{Files: map[string]domain.ImageFileInfo{}}
	fileMap := map[string]bool{}
	opaqueDirs := map[string]bool{}
	for i := len(scanned) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return idx, err
		}
		var layerOpaque []string
		for _, rec := range scanned[i].entries {
			if rec.opaque {
				layerOpaque = append(layerOpaque, rec.path)
				continue
			}
			if _, ok := fileMap[rec.path]; ok && !rec.tombstone {
				continue
			}
			if inWhiteoutDir(fileMap, rec.path) {
				continue
			}
			if inOpaqueDir(opaqueDirs, rec.path) {
				continue
			}
			fileMap[rec.path] = rec.tombstone || !rec.isDir
			if rec.tombstone {
				continue
			}
			if rec.isReg {
				switch rec.path {
				case "/etc/passwd":
					if rec.accountErr != nil {
						return idx, rec.accountErr
					}
					idx.Passwd = rec.account
				case "/etc/group":
					if rec.accountErr != nil {
						return idx, rec.accountErr
					}
					idx.Group = rec.account
				}
			}
			if domain.ImageIndexRelevant(rec.path) {
				idx.Files[rec.path] = rec.info
			}
		}
		for _, d := range layerOpaque {
			opaqueDirs[d] = true
		}
	}
	return idx, nil
}

func BaseIndex(ctx context.Context, img v1.Image) (domain.ImageBaseIndex, error) {
	idx := domain.ImageBaseIndex{Files: map[string]domain.ImageFileInfo{}}
	if err := ctx.Err(); err != nil {
		return idx, err
	}
	layers, err := img.Layers()
	if err != nil {
		return idx, fmt.Errorf("read base image: %w", err)
	}
	if len(layers) == 0 {
		return idx, nil
	}
	matcher := newBasePathMatcher()
	scanned := make([]scannedBaseLayer, len(layers))
	limit := min(len(layers), max(runtime.GOMAXPROCS(0), 1))
	if limit <= 1 {
		for i := len(layers) - 1; i >= 0; i-- {
			rec, err := scanBaseLayer(ctx, layers[i], matcher)
			if err != nil {
				return idx, err
			}
			scanned[i] = rec
		}
	} else {
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(limit)
		for i := len(layers) - 1; i >= 0; i-- {
			g.Go(func() error {
				rec, err := scanBaseLayer(gctx, layers[i], matcher)
				if err != nil {
					return err
				}
				scanned[i] = rec
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			if ctx.Err() != nil {
				return idx, ctx.Err()
			}
			return idx, err
		}
	}
	return foldBaseLayers(ctx, scanned)
}

func readSmall(r io.Reader, size int64) (string, error) {
	if size > maxAccountFile {
		return "", fmt.Errorf("account file too large (%d bytes)", size)
	}
	b, err := io.ReadAll(io.LimitReader(r, maxAccountFile))
	return string(b), err
}

func fileInfo(h *tar.Header) domain.ImageFileInfo {
	t := byte(domain.ImageFileOther)
	switch h.Typeflag {
	case tar.TypeDir:
		t = domain.ImageFileDir
	case tar.TypeReg:
		t = domain.ImageFileRegular
	case tar.TypeSymlink:
		t = domain.ImageFileSymlink
	case tar.TypeLink:
		t = domain.ImageFileLink
	}
	return domain.ImageFileInfo{Type: t, Mode: h.Mode & 0o7777, UID: h.Uid, GID: h.Gid, Linkname: h.Linkname}
}

func layerEntry(h *tar.Header) (domain.ImageLayerEntry, bool) {
	p := domain.CleanImagePath(h.Name)
	if p == "" {
		return domain.ImageLayerEntry{}, false
	}
	dir, base := path.Split(p)
	dir = path.Clean(dir)
	switch {
	case base == ".wh..wh..opq":
		return domain.ImageLayerEntry{Path: dir, Opaque: true}, true
	case strings.HasPrefix(base, ".wh."):
		return domain.ImageLayerEntry{Path: path.Join(dir, strings.TrimPrefix(base, ".wh.")), Whiteout: true}, true
	}
	return domain.ImageLayerEntry{Path: p, Info: fileInfo(h)}, true
}

func NeedsNormalize(h *tar.Header) bool {
	if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
		return false
	}
	if _, changed := domain.NormalizeImageMode(h.Mode); changed {
		return true
	}
	return HasCapability(h)
}

func HasCapability(h *tar.Header) bool {
	if _, ok := h.PAXRecords["SCHILY.xattr."+domain.ImageCapabilityXattr]; ok {
		return true
	}
	_, ok := h.Xattrs[domain.ImageCapabilityXattr] //nolint:staticcheck // 旧格式的扩展属性
	return ok
}

type CheckResult struct {
	Image    v1.Image
	Stripped []string
}

func CheckImage(ctx context.Context, baseImg v1.Image, idx domain.ImageBaseIndex, built v1.Image, first int, workDir string, log io.Writer) (CheckResult, error) {
	baseCfg, err := baseImg.ConfigFile()
	if err != nil {
		return CheckResult{}, err
	}
	builtCfg, err := built.ConfigFile()
	if err != nil {
		return CheckResult{}, err
	}
	if v := domain.CheckImageConfig(ConfigView(baseCfg.Config), ConfigView(builtCfg.Config)); len(v) > 0 {
		return CheckResult{}, &ImageRejected{v[0]}
	}
	layers, err := built.Layers()
	if err != nil {
		return CheckResult{}, err
	}
	var (
		passwd, group       *string
		normalize           []int
		stripped            []string
		strippedTotal       int
		accountsWhitedOut   string
		passwdSeen, grpSeen bool
	)
	for i := first; i < len(layers); i++ {
		rc, err := layers[i].Uncompressed()
		if err != nil {
			return CheckResult{}, fmt.Errorf("read layer %d: %w", i, err)
		}
		needs := false
		tr := tar.NewReader(rc)
		for {
			if err := ctx.Err(); err != nil {
				_ = rc.Close()
				return CheckResult{}, err
			}
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				_ = rc.Close()
				return CheckResult{}, fmt.Errorf("read layer %d: %w", i, err)
			}
			e, ok := layerEntry(h)
			if !ok {
				_ = rc.Close()
				return CheckResult{}, &ImageRejected{domain.ImageViolation{Code: domain.BuildErrProtectedPath, Path: h.Name, Message: "unsafe path in layer"}}
			}
			if v := domain.CheckImageLayerEntry(e, idx); v != nil {
				_ = rc.Close()
				return CheckResult{}, &ImageRejected{*v}
			}
			switch {
			case (e.Whiteout && (e.Path == "/etc/passwd" || e.Path == "/etc/group")) || (e.Opaque && e.Path == "/etc"):
				accountsWhitedOut = e.Path
			case e.Path == "/etc/passwd" && h.Typeflag == tar.TypeReg:
				s, err := readSmall(tr, h.Size)
				if err != nil {
					_ = rc.Close()
					return CheckResult{}, err
				}
				passwd, passwdSeen = &s, true
			case e.Path == "/etc/group" && h.Typeflag == tar.TypeReg:
				s, err := readSmall(tr, h.Size)
				if err != nil {
					_ = rc.Close()
					return CheckResult{}, err
				}
				group, grpSeen = &s, true
			}
			if NeedsNormalize(h) {
				needs = true
				strippedTotal++
				if len(stripped) < MaxStrippedFiles && !slices.Contains(stripped, e.Path) {
					stripped = append(stripped, e.Path)
				}
			}
		}
		_ = rc.Close()
		if needs {
			normalize = append(normalize, i)
		}
	}
	if accountsWhitedOut != "" && (idx.Passwd != "" || idx.Group != "") {
		return CheckResult{}, &ImageRejected{domain.ImageViolation{Code: domain.BuildErrUsersModified, Path: accountsWhitedOut, Message: "deletes the account files"}}
	}
	if passwdSeen {
		if v := domain.CheckImageAccounts("passwd", idx.Passwd, *passwd); len(v) > 0 {
			return CheckResult{}, &ImageRejected{v[0]}
		}
	}
	if grpSeen {
		if v := domain.CheckImageAccounts("group", idx.Group, *group); len(v) > 0 {
			return CheckResult{}, &ImageRejected{v[0]}
		}
	}
	if len(normalize) == 0 {
		return CheckResult{Image: built, Stripped: []string{}}, nil
	}
	_, _ = fmt.Fprintf(log, "[check] removing setuid / setgid bits and file capabilities from %d files\n", strippedTotal)
	replaced := map[int]v1.Layer{}
	for _, i := range normalize {
		l, err := rewriteLayer(layers[i], filepath.Join(workDir, fmt.Sprintf("normalized-%d.tar.gz", i)))
		if err != nil {
			return CheckResult{}, fmt.Errorf("normalize layer %d: %w", i, err)
		}
		replaced[i] = l
	}
	img, err := replaceLayers(built, replaced)
	if err != nil {
		return CheckResult{}, err
	}
	return CheckResult{Image: img, Stripped: stripped}, nil
}

func ConfigView(c v1.Config) domain.ImageConfigView {
	keys := func(m map[string]struct{}) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		return out
	}
	hc := ""
	if c.Healthcheck != nil {
		b, _ := json.Marshal(c.Healthcheck)
		hc = string(b)
	}
	return domain.ImageConfigView{
		Entrypoint: c.Entrypoint, Cmd: c.Cmd, Env: c.Env, User: c.User, WorkingDir: c.WorkingDir, StopSignal: c.StopSignal,
		Volumes: keys(c.Volumes), Ports: keys(c.ExposedPorts), Healthcheck: hc,
	}
}

func rewriteLayer(l v1.Layer, dst string) (v1.Layer, error) {
	rc, err := l.Uncompressed()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // 构建工作目录
	if err != nil {
		return nil, err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		if NeedsNormalize(h) {
			h.Mode, _ = domain.NormalizeImageMode(h.Mode)
			delete(h.PAXRecords, "SCHILY.xattr."+domain.ImageCapabilityXattr)
			delete(h.Xattrs, domain.ImageCapabilityXattr) //nolint:staticcheck // 旧格式的扩展属性
		}
		if err := tw.WriteHeader(h); err != nil {
			_ = f.Close()
			return nil, err
		}
		if _, err := io.Copy(tw, tr); err != nil { //nolint:gosec // 层大小已受产物上限约束
			_ = f.Close()
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return tarball.LayerFromFile(dst, tarball.WithMediaType(types.OCILayer))
}

func replaceLayers(img v1.Image, replaced map[int]v1.Layer) (v1.Image, error) {
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	layers, err := img.Layers()
	if err != nil {
		return nil, err
	}
	mt, err := img.MediaType()
	if err != nil {
		return nil, err
	}
	history := slices.Clone(cfg.History)
	clean := cfg.DeepCopy()
	clean.RootFS.DiffIDs, clean.History = nil, nil
	out := mutate.MediaType(empty.Image, mt)
	if mt == types.OCIManifestSchema1 {
		out = mutate.ConfigMediaType(out, types.OCIConfigJSON)
	}
	if out, err = mutate.ConfigFile(out, clean); err != nil {
		return nil, err
	}
	adds := make([]mutate.Addendum, 0, len(layers))
	for i, l := range layers {
		if r, ok := replaced[i]; ok {
			l = r
		}
		adds = append(adds, mutate.Addendum{Layer: l})
	}
	if out, err = mutate.Append(out, adds...); err != nil {
		return nil, err
	}
	cf, err := out.ConfigFile()
	if err != nil {
		return nil, err
	}
	cf = cf.DeepCopy()
	cf.History = history
	return mutate.ConfigFile(out, cf)
}
