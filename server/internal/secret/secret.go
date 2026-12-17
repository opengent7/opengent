package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
)

const (
	version   = 1
	keySize   = 32
	nonceSize = 12
	tagSize   = 16
	wrapped   = nonceSize + keySize + tagSize
)

var ErrNotConfigured = errors.New("secrets master key is not configured (secrets.master_key)")

var ErrDecrypt = errors.New("cannot decrypt secret")

// 零值（未配置主密钥）所有操作返回 ErrNotConfigured。
type Box struct {
	kek cipher.AEAD
	// 仅用于 DeriveKey 派生子密钥，不直接加密。
	master []byte
	// 滚动升级过渡期兼容开关：开启时写入维持 aad_version=0，读取始终兼容 v0/v1（D-150）。
	legacyAADWrite bool
}

func (b *Box) SetLegacyAADWrite(v bool) {
	if b != nil {
		b.legacyAADWrite = v
	}
}

func (b *Box) LegacyAADWrite() bool {
	return b != nil && b.legacyAADWrite
}

func New(masterKey []byte) (*Box, error) {
	if masterKey == nil {
		return &Box{}, nil
	}
	if len(masterKey) != keySize {
		return nil, fmt.Errorf("master key must be %d bytes, got %d", keySize, len(masterKey))
	}
	aead, err := newAEAD(masterKey)
	if err != nil {
		return nil, err
	}
	return &Box{kek: aead, master: append([]byte(nil), masterKey...)}, nil
}

// 按 label 以 HKDF-SHA256 派生独立 32B 子密钥（如 HMAC）；轮换主密钥会改变全部子密钥。
func (b *Box) DeriveKey(label string) ([]byte, error) {
	if b.kek == nil {
		return nil, ErrNotConfigured
	}
	if label == "" {
		return nil, errors.New("derive key: label is required")
	}
	return hkdf.Key(sha256.New, b.master, nil, "opengent-secret-derive/"+label, keySize)
}

func ParseMasterKey(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	k, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("secrets.master_key is not valid base64: %w", err)
	}
	if len(k) != keySize {
		return nil, fmt.Errorf("secrets.master_key must decode to %d bytes, got %d", keySize, len(k))
	}
	return k, nil
}

func (b *Box) Configured() bool { return b.kek != nil }

func (b *Box) Seal(plaintext []byte, purpose string) ([]byte, error) {
	if b.kek == nil {
		return nil, ErrNotConfigured
	}
	dek := make([]byte, keySize)
	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}
	dekNonce, dataNonce := make([]byte, nonceSize), make([]byte, nonceSize)
	if _, err := rand.Read(dekNonce); err != nil {
		return nil, err
	}
	if _, err := rand.Read(dataNonce); err != nil {
		return nil, err
	}
	data, err := newAEAD(dek)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, 1+wrapped+nonceSize+len(plaintext)+tagSize)
	out = append(out, version)
	out = append(out, dekNonce...)
	out = b.kek.Seal(out, dekNonce, dek, []byte(purpose))
	out = append(out, dataNonce...)
	out = data.Seal(out, dataNonce, plaintext, []byte(purpose))
	return out, nil
}

func (b *Box) Open(ciphertext []byte, purpose string) ([]byte, error) {
	if b.kek == nil {
		return nil, ErrNotConfigured
	}
	if len(ciphertext) < 1+wrapped+nonceSize+tagSize || ciphertext[0] != version {
		return nil, ErrDecrypt
	}
	p := ciphertext[1:]
	dek, err := b.kek.Open(nil, p[:nonceSize], p[nonceSize:wrapped], []byte(purpose))
	if err != nil {
		return nil, ErrDecrypt
	}
	data, err := newAEAD(dek)
	if err != nil {
		return nil, err
	}
	p = p[wrapped:]
	plain, err := data.Open(nil, p[:nonceSize], p[nonceSize:], []byte(purpose))
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}

// 不足 8 字符返回空串，避免泄露短密钥。
func Last4(s string) string {
	runes := []rune(s)
	if len(runes) < 8 {
		return ""
	}
	return string(runes[len(runes)-4:])
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
