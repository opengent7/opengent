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

// State 是节点持久化的身份（状态目录中的 node.json）。证书与私钥另存为 PEM 文件。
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

// Save 把注册结果写入状态目录（私钥 0600、目录 0700）。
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

// Load 读取状态目录。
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

// FileCertStore 把节点证书与私钥保存在状态目录中，读写通过同一把锁串行化（tunnel.CertStore）。
type FileCertStore struct {
	dir string
	mu  sync.Mutex
}

// Certificate 读取当前证书。
func (s *FileCertStore) Certificate() (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := tls.LoadX509KeyPair(filepath.Join(s.dir, certFile), filepath.Join(s.dir, keyFile))
	if err != nil {
		return nil, fmt.Errorf("load node certificate: %w", err)
	}
	return &c, nil
}

// Replace 先写私钥再写证书，每个文件都用临时文件 + rename 替换。
// 互斥锁避免进程内读写交错，但两次 rename 不构成跨文件的原子事务。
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
	if err := writeAtomic(filepath.Join(s.dir, keyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		return fmt.Errorf("write node private key: %w", err)
	}
	var certPEM []byte
	for _, c := range cert.Certificate {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c})...)
	}
	if err := writeAtomic(filepath.Join(s.dir, certFile), certPEM, 0o644); err != nil {
		return fmt.Errorf("write node certificate: %w", err)
	}
	return nil
}

var _ tunnel.CertStore = (*FileCertStore)(nil)

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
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
	return os.Rename(tmp.Name(), path)
}
