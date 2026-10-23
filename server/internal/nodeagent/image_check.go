package nodeagent

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/imagebuild"
)

// 产物的结构检查与规范化（CI4，plan-custom-images.md 2.3），在 Node Agent 进程内执行（受信）。规则在 domain，实现与 K8s
// 构建机共用 internal/imagebuild；这里只负责打开本机缓存的基础镜像，并把基础镜像的路径索引按 digest 缓存。

// imageRejected 是结构检查不通过（含第一处违规）。
type imageRejected = imagebuild.ImageRejected

// checkResult 是结构检查与规范化的结果。
type checkResult struct {
	img      v1.Image
	stripped []string
}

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
	idx, err := imagebuild.BaseIndex(ctx, img)
	if err != nil {
		return idx, err
	}
	if raw, err := json.Marshal(idx); err == nil { //nolint:gosec // /etc/passwd 与 /etc/group 是镜像中的公开内容，不含口令
		_ = os.WriteFile(cache, raw, 0o600)
	}
	return idx, nil
}

// checkImage 对产物执行 plan 2.3 的检查并规范化新增层（imagebuild.CheckImage）。
func (r *buildRunner) checkImage(ctx context.Context, base baseImage, built v1.Image, first int, workDir string, log io.Writer) (checkResult, error) {
	baseImg, err := r.baseImageOf(base)
	if err != nil {
		return checkResult{}, fmt.Errorf("open base image: %w", err)
	}
	idx, err := r.baseIndex(ctx, base, baseImg)
	if err != nil {
		return checkResult{}, err
	}
	res, err := imagebuild.CheckImage(ctx, baseImg, idx, built, first, workDir, log)
	if err != nil {
		return checkResult{}, err
	}
	return checkResult{img: res.Image, stripped: res.Stripped}, nil
}

func hasCapability(h *tar.Header) bool { return imagebuild.HasCapability(h) }
