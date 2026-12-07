package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 格式 ogvk.<key_id>.<secret>：key_id 仅用于索引，数据库只存完整令牌的 HashToken。
const (
	VirtualKeyPrefix      = "ogvk"
	virtualKeySecretBytes = 32
	MaxVirtualKeyLength   = 128
)

var virtualKeySecretLen = base64.RawURLEncoding.EncodedLen(virtualKeySecretBytes)

func NewVirtualKeyToken(keyID string) (token, hash, last4 string, err error) {
	if !ids.Valid(ids.ModelVirtualKey, keyID) {
		return "", "", "", fmt.Errorf("invalid virtual key id %q", keyID)
	}
	b := make([]byte, virtualKeySecretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", "", "", fmt.Errorf("generate virtual key secret: %w", err)
	}
	token = VirtualKeyPrefix + "." + keyID + "." + base64.RawURLEncoding.EncodeToString(b)
	clear(b)
	return token, HashToken(token), token[len(token)-4:], nil
}

func ParseVirtualKeyToken(token string) (keyID string, ok bool) {
	if len(token) > MaxVirtualKeyLength {
		return "", false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != VirtualKeyPrefix || !ids.Valid(ids.ModelVirtualKey, parts[1]) ||
		len(parts[2]) != virtualKeySecretLen {
		return "", false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil || len(raw) != virtualKeySecretBytes {
		return "", false
	}
	clear(raw)
	return parts[1], true
}

// 长度不符时仍以等长切片完成恒定时间比较，防时序侧信道。
func VirtualKeyMatches(token, storedHash string) bool {
	got := HashToken(token)
	if len(storedHash) != len(got) {
		subtle.ConstantTimeCompare([]byte(got), []byte(got))
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(storedHash)) == 1
}
