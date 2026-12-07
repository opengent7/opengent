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

type imageRejected = imagebuild.ImageRejected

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
