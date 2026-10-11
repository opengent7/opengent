package app

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// loadCA 加载平台内部 CA。未配置文件时返回 nil（节点接入未启用）；文件不存在时，
// development 模式或显式开启 tunnel.ca_generate 时生成新的 CA 并写入（私钥 0600），否则报错，
// 避免误用新 CA 导致所有节点证书失效。
func loadCA(cfg *config.Server, logger *slog.Logger) (*pki.CA, error) {
	return loadCAFiles(cfg.Tunnel, cfg.IsDevelopment() || cfg.Tunnel.CAGenerate, logger)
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
		certTmp, err := writeTempFile(t.CACertFile, certPEM, 0o644)
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.Remove(certTmp) }()
		keyTmp, err := writeTempFile(t.CAKeyFile, keyPEM, 0o600)
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.Remove(keyTmp) }()
		certInstalled := false
		keyInstalled := false
		defer func() {
			if !certInstalled {
				return
			}
			if !keyInstalled {
				_ = os.Remove(t.CACertFile)
			}
		}()
		if err := os.Rename(certTmp, t.CACertFile); err != nil {
			return nil, fmt.Errorf("install %s: %w", t.CACertFile, err)
		}
		certInstalled = true
		if err := os.Rename(keyTmp, t.CAKeyFile); err != nil {
			_ = os.Remove(t.CACertFile)
			return nil, fmt.Errorf("install %s: %w", t.CAKeyFile, err)
		}
		keyInstalled = true
		logger.Warn("generated a new platform CA", "cert", t.CACertFile,
			"fingerprint", tunnelFingerprint(ca))
		return ca, nil
	default:
		return nil, fmt.Errorf("load platform CA (%s, %s): %w", t.CACertFile, t.CAKeyFile, errors.Join(certErr, keyErr))
	}
}

func writeTempFile(path string, content []byte, mode fs.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("create temporary %s: %w", path, err)
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(mode); err != nil {
		cleanup()
		return "", fmt.Errorf("chmod temporary %s: %w", path, err)
	}
	if _, err := f.Write(content); err != nil {
		cleanup()
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("sync %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("close %s: %w", path, err)
	}
	return tmp, nil
}

func tunnelFingerprint(ca *pki.CA) string { return tunnel.CertificateFingerprint(ca.Certificate()) }
