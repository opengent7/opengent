// Package secret 实现密钥的信封加密（AGENTS.md §3.6）：每个密钥用独立的数据密钥（DEK，AES-256-GCM）加密，
// DEK 再用主密钥（KEK）加密后与密文一起存储。轮换主密钥只需重新包装 DEK，不必重新加密数据。
//
// 密文格式：版本(1) | 包装后的 DEK（nonce 12 + 密文 32 + tag 16） | 数据 nonce(12) | 数据密文与 tag。
// 加密时把用途（如 "tenant_sso:tnt_…"）作为附加认证数据，防止密文被挪到别的记录上解密。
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

// ErrNotConfigured 表示未配置主密钥。
var ErrNotConfigured = errors.New("secrets master key is not configured (secrets.master_key)")

// ErrDecrypt 表示密文损坏、主密钥不符或附加认证数据不匹配。
var ErrDecrypt = errors.New("cannot decrypt secret")

// Box 加解密密钥。零值（未配置主密钥）的所有操作返回 ErrNotConfigured。
type Box struct {
	kek cipher.AEAD
	// master 只用于 DeriveKey 派生独立用途的子密钥，不直接参与加密。
	master []byte
}

// New 用 32 字节主密钥创建 Box；masterKey 为 nil 时返回未配置的 Box。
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

// DeriveKey 以 HKDF-SHA256 从主密钥派生 32 字节的子密钥，label 区分用途（如 "idempotency-fingerprint/v1"）。
// 子密钥用于 HMAC 等与信封加密无关的场合：不同 label 的子密钥彼此独立，泄露其一不暴露主密钥。
// 轮换主密钥会改变所有子密钥。
func (b *Box) DeriveKey(label string) ([]byte, error) {
	if b.kek == nil {
		return nil, ErrNotConfigured
	}
	if label == "" {
		return nil, errors.New("derive key: label is required")
	}
	return hkdf.Key(sha256.New, b.master, nil, "opengent-secret-derive/"+label, keySize)
}

// ParseMasterKey 解码标准 Base64 编码的主密钥；空字符串返回 nil。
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

// Configured 返回是否配置了主密钥。
func (b *Box) Configured() bool { return b.kek != nil }

// Seal 加密 plaintext；purpose 必须与解密时一致。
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

// Open 解密 Seal 的输出。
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

// Last4 返回用于展示的末 4 位（不足 8 个字符时返回空串，避免泄露短密钥）。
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
