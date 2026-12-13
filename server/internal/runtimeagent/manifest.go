package runtimeagent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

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
	if err := mergeRuntimeCLIFragments(&manifest, filepath.Join(filepath.Dir(path), "runtime.d", "cli")); err != nil {
		if errors.Is(err, domain.ErrRuntimeManifestTooLarge) {
			return nil, ManifestErrorTooLarge, err
		}
		return nil, ManifestErrorInvalid, err
	}
	return &manifest, "", nil
}

// mergeRuntimeCLIFragments 读取模块化 CLI 镜像层写入的 runtime.d/cli/*.json 片段并经 domain.MergeRuntimeCLIFragments 校验合并（D-143）。
// 目录不存在时静默跳过，兼容单文件 runtime.json 旧版镜像。
func mergeRuntimeCLIFragments(manifest *domain.RuntimeManifest, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read runtime cli fragments dir: %w", err)
	}
	var frags []domain.RuntimeCLIFragment
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		fp := filepath.Join(dir, entry.Name())
		f, err := os.Open(fp) //nolint:gosec // 仅读取镜像内固定目录 runtime.d/cli 下的只读清单片段
		if err != nil {
			return fmt.Errorf("open cli fragment %s: %w", entry.Name(), err)
		}
		info, statErr := f.Stat()
		if statErr != nil {
			_ = f.Close()
			return fmt.Errorf("stat cli fragment %s: %w", entry.Name(), statErr)
		}
		if !info.Mode().IsRegular() {
			_ = f.Close()
			continue
		}
		if info.Size() > domain.MaxRuntimeCLIFragmentBytes {
			_ = f.Close()
			return fmt.Errorf("cli fragment %s: %w", entry.Name(), domain.ErrRuntimeManifestTooLarge)
		}
		raw, readErr := io.ReadAll(io.LimitReader(f, domain.MaxRuntimeCLIFragmentBytes+1))
		_ = f.Close()
		if readErr != nil {
			return fmt.Errorf("read cli fragment %s: %w", entry.Name(), readErr)
		}
		if len(raw) > domain.MaxRuntimeCLIFragmentBytes {
			return fmt.Errorf("cli fragment %s: %w", entry.Name(), domain.ErrRuntimeManifestTooLarge)
		}
		frag, parseErr := domain.ParseRuntimeCLIFragmentJSON(raw)
		if parseErr != nil {
			return fmt.Errorf("parse cli fragment %s: %w", entry.Name(), parseErr)
		}
		frags = append(frags, frag)
	}
	merged, err := domain.MergeRuntimeCLIFragments(*manifest, frags)
	if err != nil {
		return err
	}
	*manifest = merged
	return nil
}
