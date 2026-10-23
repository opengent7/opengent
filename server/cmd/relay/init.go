package main

import (
	"crypto"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/opengent7/opengent/server/internal/pki"
)

type initResult struct {
	csrPEM []byte
	spki   string
	reused bool
}

// initRelay 读取已有私钥，不存在时生成 ECDSA P-256 私钥（0600，目录 0700），并生成 CSR。
func initRelay(name, keyFile string) (initResult, error) {
	if !pki.ValidRelayName(name) {
		return initResult{}, fmt.Errorf("invalid relay name %q: use lowercase letters, digits and '-' (at most 63)", name)
	}
	var key crypto.Signer
	reused := false
	data, err := os.ReadFile(keyFile) //nolint:gosec // 路径来自命令行参数
	switch {
	case err == nil:
		if key, err = pki.ParsePrivateKeyPEM(data); err != nil {
			return initResult{}, fmt.Errorf("existing key %s: %w", keyFile, err)
		}
		reused = true
	case errors.Is(err, fs.ErrNotExist):
		k, keyPEM, err := pki.NewKey()
		if err != nil {
			return initResult{}, err
		}
		if err := os.MkdirAll(filepath.Dir(keyFile), 0o700); err != nil {
			return initResult{}, err
		}
		// O_EXCL：不覆盖并发创建的私钥。
		f, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // 路径来自命令行参数
		if err != nil {
			return initResult{}, fmt.Errorf("create key file: %w", err)
		}
		if _, err := f.Write(keyPEM); err != nil {
			_ = f.Close()
			return initResult{}, err
		}
		if err := f.Close(); err != nil {
			return initResult{}, err
		}
		key = k
	default:
		return initResult{}, fmt.Errorf("read key file: %w", err)
	}
	csr, err := pki.NewCSR(key, "opengent relay "+name)
	if err != nil {
		return initResult{}, err
	}
	spki, err := pki.PublicKeySPKIFingerprint(key.Public())
	if err != nil {
		return initResult{}, err
	}
	return initResult{
		csrPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr}),
		spki:   spki, reused: reused,
	}, nil
}
