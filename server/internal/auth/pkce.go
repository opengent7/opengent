package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
)

const nativeCodePrefix = "ogn_"

func NewNativeCode() (code, hash string, err error) { return NewOpaqueToken(nativeCodePrefix) }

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

func VerifyPKCE(challenge, verifier string) bool {
	if !ValidPKCEValue(verifier) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(want), []byte(challenge)) == 1
}
