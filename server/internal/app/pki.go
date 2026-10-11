package app

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
)

// loadCA 加载平台内部 CA。未配置文件时返回 nil（节点接入未启用）；文件不存在时，
// development 模式生成新的 CA 并写入（私钥 0600），production 模式报错，避免每次启动换 CA 导致所有节点证书失效。
func loadCA(cfg *config.Server, logger *slog.Logger) (*pki.CA, error) {
	return loadCAFiles(cfg.Tunnel, cfg.IsDevelopment(), logger)
}

// loadCAFiles 加载 CA 文件；allowGenerate 为 true 时文件不存在则生成（只有控制面在 development 模式下生成，
// Gateway 只读取，避免两个进程同时生成不同的 CA）。
func loadCAFiles(t config.Tunnel, allowGenerate bool, logger *slog.Logger) (*pki.CA, error) {
	if t.CACertFile == "" || t.CAKeyFile == "" {
		return nil, nil
	}
	certPEM, certErr := os.ReadFile(t.CACertFile)
	keyPEM, keyErr := os.ReadFile(t.CAKeyFile)
	switch {
	case certErr == nil && keyErr == nil:
		return pki.LoadCA(certPEM, keyPEM, clock.Real{})
	case errors.Is(certErr, fs.ErrNotExist) && errors.Is(keyErr, fs.ErrNotExist) && allowGenerate:
		ca, certPEM, keyPEM, err := pki.GenerateCA("OpenGent Platform CA", clock.Real{})
		if err != nil {
			return nil, err
		}
		if err := writeSecretFile(t.CAKeyFile, string(keyPEM)); err != nil {
			return nil, err
		}
		if err := os.WriteFile(t.CACertFile, certPEM, 0o644); err != nil { //nolint:gosec // CA 证书是公开信息
			return nil, fmt.Errorf("write %s: %w", t.CACertFile, err)
		}
		logger.Warn("generated a new platform CA (development mode)", "cert", t.CACertFile)
		return ca, nil
	default:
		return nil, fmt.Errorf("load platform CA (%s, %s): %w", t.CACertFile, t.CAKeyFile, errors.Join(certErr, keyErr))
	}
}
