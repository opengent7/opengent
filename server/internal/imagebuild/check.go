package imagebuild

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
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/opengent7/opengent/server/internal/domain"
)

// 产物的结构检查与规范化（CI4，plan-custom-images.md 2.3），由受信步骤执行（Docker 构建机在 Node Agent 进程内，K8s 构建机
// 在构建 Pod 的 check 容器中）。规则在 domain；这里负责读取基础镜像（展平后只记与检查有关的路径）与新增层的 tar，并在需要时
// 重写新增层：去掉 setuid / setgid 位与 security.capability 扩展属性。

// maxAccountFile 是读取 /etc/passwd、/etc/group 的大小上限。
const maxAccountFile = 1 << 20

// MaxStrippedFiles 是上报的规范化文件数上限。
const MaxStrippedFiles = 200

// ImageRejected 是结构检查不通过（含第一处违规）。
type ImageRejected struct{ V domain.ImageViolation }

// Error 返回首个违规项的错误码、路径与原因。
func (e *ImageRejected) Error() string { return e.V.Code + ": " + e.V.Path + ": " + e.V.Message }

// BaseIndex 返回基础镜像中与检查有关的路径与账号文件（展平全部层）。
func BaseIndex(ctx context.Context, img v1.Image) (domain.ImageBaseIndex, error) {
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

// NeedsNormalize 报告条目是否带 setuid / setgid 位或文件能力。
func NeedsNormalize(h *tar.Header) bool {
	if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
		return false
	}
	if _, changed := domain.NormalizeImageMode(h.Mode); changed {
		return true
	}
	return HasCapability(h)
}

// HasCapability 报告条目是否带 security.capability 扩展属性（文件能力）。
func HasCapability(h *tar.Header) bool {
	if _, ok := h.PAXRecords["SCHILY.xattr."+domain.ImageCapabilityXattr]; ok {
		return true
	}
	_, ok := h.Xattrs[domain.ImageCapabilityXattr] //nolint:staticcheck // 旧格式的扩展属性
	return ok
}

// CheckResult 是结构检查与规范化的结果。
type CheckResult struct {
	Image    v1.Image
	Stripped []string
}

// CheckImage 对产物执行 plan 2.3 的检查（配置、受保护路径、用户条目、ld.so.preload），并规范化新增层（重写的层写在
// workDir 中）。idx 是 BaseIndex 的结果；first 是新增层的起始下标（基础层前缀已经检查过）。第一处违规以 ImageRejected 返回。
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

// ConfigView 取出结构检查比较的镜像配置字段。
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
