package runtimeagent

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/opengent7/opengent/server/internal/domain"
)

const (
	ManifestErrorUnreadable        = "unreadable"
	ManifestErrorNotRegularFile    = "not_regular_file"
	ManifestErrorTooLarge          = "too_large"
	ManifestErrorUnsupportedSchema = "unsupported_schema"
	ManifestErrorInvalid           = "invalid"
)

// 仅在路径非空时读取只读镜像清单；文件不存在静默视为旧版镜像，其余错误返回封闭错误类别而不阻塞启动。
func loadRuntimeManifest(path string) (*domain.RuntimeManifest, string, error) {
	if path == "" {
		return nil, "", nil
	}
	f, err := os.Open(path) //nolint:gosec // 固定镜像路径由 main 或测试显式注入，不来自外部输入
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", nil
		}
		return nil, ManifestErrorUnreadable, fmt.Errorf("open runtime manifest: %w", err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, ManifestErrorUnreadable, fmt.Errorf("stat runtime manifest: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, ManifestErrorNotRegularFile, fmt.Errorf("runtime manifest is not a regular file (%s)", info.Mode().Type())
	}
	if info.Size() > domain.MaxRuntimeManifestBytes {
		return nil, ManifestErrorTooLarge, domain.ErrRuntimeManifestTooLarge
	}

	raw, err := io.ReadAll(io.LimitReader(f, domain.MaxRuntimeManifestBytes+1))
	if err != nil {
		return nil, ManifestErrorUnreadable, fmt.Errorf("read runtime manifest: %w", err)
	}
	if len(raw) > domain.MaxRuntimeManifestBytes {
		return nil, ManifestErrorTooLarge, domain.ErrRuntimeManifestTooLarge
	}

	manifest, err := domain.ParseRuntimeManifestJSON(raw)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrUnsupportedRuntimeManifestSchema):
			return nil, ManifestErrorUnsupportedSchema, err
		case errors.Is(err, domain.ErrRuntimeManifestTooLarge):
			return nil, ManifestErrorTooLarge, err
		default:
			return nil, ManifestErrorInvalid, err
		}
	}
	return &manifest, "", nil
}
