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
	t := cfg.Tunnel
	if t.CACertFile == "" || t.CAKeyFile == "" {
		return nil, nil
	}
	certPEM, certErr := os.ReadFile(t.CACertFile)
	keyPEM, keyErr := os.ReadFile(t.CAKeyFile)
	switch {
	case certErr == nil && keyErr == nil:
		return pki.LoadCA(certPEM, keyPEM, clock.Real{})
	case errors.Is(certErr, fs.ErrNotExist) && errors.Is(keyErr, fs.ErrNotExist) && cfg.IsDevelopment():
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
