package nodeagent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/opengent7/opengent/server/internal/domain"
)

// 产物的结构检查与规范化（CI4，plan-custom-images.md 2.3），在 Node Agent 进程内执行（受信）。规则在 domain；这里负责
// 读取基础镜像（展平后只记与检查有关的路径，按 digest 缓存）与新增层的 tar，并在需要时重写新增层：去掉 setuid / setgid 位与
// security.capability 扩展属性。

// maxAccountFile 是读取 /etc/passwd、/etc/group 的大小上限。
const maxAccountFile = 1 << 20

// maxStrippedFiles 是上报的规范化文件数上限。
const maxStrippedFiles = 200

// imageRejected 是结构检查不通过（含第一处违规）。
type imageRejected struct{ v domain.ImageViolation }

func (e *imageRejected) Error() string { return e.v.Code + ": " + e.v.Path + ": " + e.v.Message }

func (r *buildRunner) baseImageOf(base baseImage) (v1.Image, error) {
	idx, err := layout.ImageIndexFromPath(base.dir)
	if err != nil {
		return nil, err
	}
	h, err := v1.NewHash(base.digest)
	if err != nil {
		return nil, err
	}
	return idx.Image(h)
}

// baseIndex 返回基础镜像中与检查有关的路径，缓存在 <base>/<hex>.index.json（只读平台内容）。
func (r *buildRunner) baseIndex(ctx context.Context, base baseImage, img v1.Image) (domain.ImageBaseIndex, error) {
	cache := base.dir + ".index.json"
	if raw, err := os.ReadFile(cache); err == nil { //nolint:gosec // Node Agent 状态目录
		var idx domain.ImageBaseIndex
		if json.Unmarshal(raw, &idx) == nil && idx.Files != nil {
			return idx, nil
		}
	}
	idx := domain.ImageBaseIndex{Files: map[string]domain.ImageFileInfo{}}
	rc := mutate.Extract(img)
	defer func() { _ = rc.Close() }()
	tr := tar.NewReader(rc)
	for {
		if err := ctx.Err(); err != nil {
			return idx, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return idx, fmt.Errorf("read base image: %w", err)
		}
		p := domain.CleanImagePath(h.Name)
		if p == "" {
			continue
		}
		switch {
		case p == "/etc/passwd" && h.Typeflag == tar.TypeReg:
			idx.Passwd, err = readSmall(tr, h.Size)
		case p == "/etc/group" && h.Typeflag == tar.TypeReg:
			idx.Group, err = readSmall(tr, h.Size)
		}
		if err != nil {
			return idx, err
		}
		if domain.ImageIndexRelevant(p) {
			idx.Files[p] = fileInfo(h)
		}
	}
	if raw, err := json.Marshal(idx); err == nil { //nolint:gosec // /etc/passwd 与 /etc/group 是镜像中的公开内容，不含口令
		_ = os.WriteFile(cache, raw, 0o600)
	}
	return idx, nil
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

// layerEntry 把 tar 条目转为检查用的形式（还原 whiteout）。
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

// needsNormalize 报告条目是否带 setuid / setgid 位或文件能力。
func needsNormalize(h *tar.Header) bool {
	if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
		return false
	}
	if _, changed := domain.NormalizeImageMode(h.Mode); changed {
		return true
	}
	return hasCapability(h)
}

func hasCapability(h *tar.Header) bool {
	if _, ok := h.PAXRecords["SCHILY.xattr."+domain.ImageCapabilityXattr]; ok {
		return true
	}
	_, ok := h.Xattrs[domain.ImageCapabilityXattr] //nolint:staticcheck // 旧格式的扩展属性
	return ok
}

// checkResult 是结构检查与规范化的结果。
type checkResult struct {
	img      v1.Image
	stripped []string
}

// checkImage 对产物执行 plan 2.3 的检查（配置、受保护路径、用户条目、ld.so.preload），并规范化新增层。first 是新增层的
// 起始下标（基础层前缀已经检查过）。第一处违规以 imageRejected 返回。
func (r *buildRunner) checkImage(ctx context.Context, base baseImage, built v1.Image, first int, workDir string, log io.Writer) (checkResult, error) {
	baseImg, err := r.baseImageOf(base)
	if err != nil {
		return checkResult{}, fmt.Errorf("open base image: %w", err)
	}
	baseCfg, err := baseImg.ConfigFile()
	if err != nil {
		return checkResult{}, err
	}
	builtCfg, err := built.ConfigFile()
	if err != nil {
		return checkResult{}, err
	}
	if v := domain.CheckImageConfig(configView(baseCfg.Config), configView(builtCfg.Config)); len(v) > 0 {
		return checkResult{}, &imageRejected{v[0]}
	}
	idx, err := r.baseIndex(ctx, base, baseImg)
	if err != nil {
		return checkResult{}, err
	}
	layers, err := built.Layers()
	if err != nil {
		return checkResult{}, err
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
			return checkResult{}, fmt.Errorf("read layer %d: %w", i, err)
		}
		needs := false
		tr := tar.NewReader(rc)
		for {
			if err := ctx.Err(); err != nil {
				_ = rc.Close()
				return checkResult{}, err
			}
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				_ = rc.Close()
				return checkResult{}, fmt.Errorf("read layer %d: %w", i, err)
			}
			e, ok := layerEntry(h)
			if !ok {
				_ = rc.Close()
				return checkResult{}, &imageRejected{domain.ImageViolation{Code: domain.BuildErrProtectedPath, Path: h.Name, Message: "unsafe path in layer"}}
			}
			if v := domain.CheckImageLayerEntry(e, idx); v != nil {
				_ = rc.Close()
				return checkResult{}, &imageRejected{*v}
			}
			switch {
			case (e.Whiteout && (e.Path == "/etc/passwd" || e.Path == "/etc/group")) || (e.Opaque && e.Path == "/etc"):
				accountsWhitedOut = e.Path
			case e.Path == "/etc/passwd" && h.Typeflag == tar.TypeReg:
				s, err := readSmall(tr, h.Size)
				if err != nil {
					_ = rc.Close()
					return checkResult{}, err
				}
				passwd, passwdSeen = &s, true
			case e.Path == "/etc/group" && h.Typeflag == tar.TypeReg:
				s, err := readSmall(tr, h.Size)
				if err != nil {
					_ = rc.Close()
					return checkResult{}, err
				}
				group, grpSeen = &s, true
			}
			if needsNormalize(h) {
				needs = true
				strippedTotal++
				if len(stripped) < maxStrippedFiles && !slices.Contains(stripped, e.Path) {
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
		return checkResult{}, &imageRejected{domain.ImageViolation{Code: domain.BuildErrUsersModified, Path: accountsWhitedOut, Message: "deletes the account files"}}
	}
	if passwdSeen {
		if v := domain.CheckImageAccounts("passwd", idx.Passwd, *passwd); len(v) > 0 {
			return checkResult{}, &imageRejected{v[0]}
		}
	}
	if grpSeen {
		if v := domain.CheckImageAccounts("group", idx.Group, *group); len(v) > 0 {
			return checkResult{}, &imageRejected{v[0]}
		}
	}
	if len(normalize) == 0 {
		return checkResult{img: built, stripped: []string{}}, nil
	}
	_, _ = fmt.Fprintf(log, "[check] removing setuid / setgid bits and file capabilities from %d files\n", strippedTotal)
	replaced := map[int]v1.Layer{}
	for _, i := range normalize {
		l, err := rewriteLayer(layers[i], filepath.Join(workDir, fmt.Sprintf("normalized-%d.tar.gz", i)))
		if err != nil {
			return checkResult{}, fmt.Errorf("normalize layer %d: %w", i, err)
		}
		replaced[i] = l
	}
	img, err := replaceLayers(built, replaced)
	if err != nil {
		return checkResult{}, err
	}
	return checkResult{img: img, stripped: stripped}, nil
}

func configView(c v1.Config) domain.ImageConfigView {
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

// rewriteLayer 重写一个新增层：去掉 setuid / setgid 位与 security.capability，其余内容不变；写成 gzip 压缩的 OCI 层。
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
		if needsNormalize(h) {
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

// replaceLayers 返回把指定下标的层替换后的镜像：配置（入口、环境变量、历史等）不变，diff ID 与 manifest 随新层更新。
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
