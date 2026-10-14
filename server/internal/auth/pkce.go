package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
)

// nativeCodePrefix 是桌面端一次性授权码的前缀。
const nativeCodePrefix = "ogn_"

// NewNativeCode 生成桌面端登录的一次性授权码，返回明文与存储哈希。
func NewNativeCode() (code, hash string, err error) { return NewOpaqueToken(nativeCodePrefix) }

// ValidPKCEValue 判断 code_verifier 或 S256 code_challenge 的格式（RFC 7636 第 4.1、4.2 节：43–128 个
// [A-Za-z0-9-._~] 字符）。
func ValidPKCEValue(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for _, c := range v {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '.', c == '_', c == '~':
		default:
			return false
		}
	}
	return true
}

// VerifyPKCE 校验 code_verifier 与 S256 code_challenge 是否匹配（常量时间比较）。
func VerifyPKCE(challenge, verifier string) bool {
	if !ValidPKCEValue(verifier) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(want), []byte(challenge)) == 1
}
