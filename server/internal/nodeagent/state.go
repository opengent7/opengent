package nodeagent

import (
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/opengent7/opengent/server/internal/tunnel"
)

type State struct {
	NodeID     string `json:"node_id"`
	TargetID   string `json:"target_id"`
	HubAddr    string `json:"hub_addr"`
	ServerName string `json:"server_name"`
}

const (
	stateFile = "node.json"
	certFile  = "node.pem"
	keyFile   = "node-key.pem"
	caFile    = "ca.pem"
)

func Save(dir string, st State, e *tunnel.Enrollment) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create node state directory: %w", err)
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode node state: %w", err)
	}
	if err := writeAtomic(filepath.Join(dir, stateFile), b, 0o600); err != nil {
		return fmt.Errorf("write node state: %w", err)
	}
	if err := writeAtomic(filepath.Join(dir, caFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: e.CA.Raw}), 0o644); err != nil {
		return fmt.Errorf("write node ca certificate: %w", err)
	}
	return (&FileCertStore{dir: dir}).Replace(e.Cert)
}

func Load(dir string) (State, *x509.Certificate, *FileCertStore, error) {
	var st State
	b, err := os.ReadFile(filepath.Join(dir, stateFile)) //nolint:gosec // 路径来自本机配置
	if err != nil {
		return st, nil, nil, fmt.Errorf("read node state (did you run 'register'?): %w", err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, nil, nil, fmt.Errorf("parse node state: %w", err)
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, caFile)) //nolint:gosec // 同上
	if err != nil {
		return st, nil, nil, fmt.Errorf("read node ca certificate: %w", err)
	}
	blk, _ := pem.Decode(caPEM)
	if blk == nil {
		return st, nil, nil, errors.New("ca.pem: no certificate")
	}
	ca, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return st, nil, nil, fmt.Errorf("parse node ca certificate: %w", err)
	}
	store := &FileCertStore{dir: dir}
	if _, err := store.Certificate(); err != nil {
		return st, nil, nil, err
	}
	return st, ca, store, nil
}

type FileCertStore struct {
	dir string
	mu  sync.Mutex
}

func (s *FileCertStore) Certificate() (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	certPEM, err := os.ReadFile(filepath.Join(s.dir, certFile)) //nolint:gosec // 路径来自本机配置
	if err != nil {
		return nil, fmt.Errorf("read node certificate: %w", err)
	}
	keyPEM := certPEM
	// 旧版本分开保存证书和私钥。只在没有内嵌私钥时读取旧文件，避免损坏的新身份回退到旧私钥。
	if !hasPrivateKey(certPEM) {
		keyPEM, err = os.ReadFile(filepath.Join(s.dir, keyFile)) //nolint:gosec // 同上
		if err != nil {
			return nil, fmt.Errorf("read node private key: %w", err)
		}
	}
	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("load node certificate: %w", err)
	}
	return &c, nil
}

func (s *FileCertStore) Replace(cert tls.Certificate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, ok := cert.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return errors.New("node key must be ECDSA")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("encode node private key: %w", err)
	}
	var certPEM []byte
	for _, c := range cert.Certificate {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c})...)
	}
	certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})...)
	if _, err := tls.X509KeyPair(certPEM, certPEM); err != nil {
		return fmt.Errorf("validate node certificate: %w", err)
	}
	if err := writeAtomic(filepath.Join(s.dir, certFile), certPEM, 0o600); err != nil {
		return fmt.Errorf("write node certificate: %w", err)
	}
	return nil
}

var _ tunnel.CertStore = (*FileCertStore)(nil)

func hasPrivateKey(data []byte) bool {
	for len(data) > 0 {
		block, rest := pem.Decode(data)
		if block == nil {
			return false
		}
		switch block.Type {
		case "PRIVATE KEY", "EC PRIVATE KEY", "RSA PRIVATE KEY":
			return true
		}
		data = rest
	}
	return false
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDirectory(dir)
}
