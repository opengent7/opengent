package apppki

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

// 仅 development 或显式开启 ca_generate 时自动建 CA，否则缺失直接报错，避免新 CA 使节点证书全部失效。
func LoadCA(cfg *config.Server, logger *slog.Logger) (*pki.CA, error) {
	return LoadCAFiles(cfg.Tunnel, cfg.IsDevelopment() || cfg.Tunnel.CAGenerate, logger)
}

// 仅控制面允许自动生成 CA，Gateway 只读，防止双进程并发生成不同 CA。
func LoadCAFiles(t config.Tunnel, allowGenerate bool, logger *slog.Logger) (*pki.CA, error) {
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
			"fingerprint", TunnelFingerprint(ca))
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

func TunnelFingerprint(ca *pki.CA) string { return tunnel.CertificateFingerprint(ca.Certificate()) }
