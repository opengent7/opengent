package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 模型网关虚拟 Key 的令牌（plan-model-gateway-plugins.md §5.3）：`ogvk.<key_id>.<secret>`。key_id 是带 mvk_ 前缀的
// model_virtual_keys.id，只用于定位，不代表已认证；secret 是 256 位密码学随机数的无填充 base64url 编码。数据库只保存完整令牌
// 的 HashToken。
const (
	// VirtualKeyPrefix 是令牌的第一段，便于密钥扫描识别。
	VirtualKeyPrefix = "ogvk"
	// virtualKeySecretBytes 是 secret 的随机字节数（256 位）。
	virtualKeySecretBytes = 32
	// MaxVirtualKeyLength 是可接受的令牌最大长度：超过即为格式错误，不查库。
	MaxVirtualKeyLength = 128
)

// virtualKeySecretLen 是 secret 编码后的长度（32 字节无填充 base64url 为 43 个字符）。
var virtualKeySecretLen = base64.RawURLEncoding.EncodedLen(virtualKeySecretBytes)

// NewVirtualKeyToken 为 keyID 生成新的令牌（签发与轮换），返回令牌原文、存储哈希与原文的末 4 位。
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

// ParseVirtualKeyToken 校验令牌的格式与长度并取出 Key ID。格式不对时 ok 为 false（调用方按认证失败处理，不查库）。
// 取出 ID 只说明格式正确，不说明令牌有效。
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

// VirtualKeyMatches 以恒定时间比较令牌的哈希与存储的哈希。两者都是固定长度（64 个十六进制字符）；存储值长度不对时
// 仍完成一次同样长度的比较再返回 false，比较时间不随哪一个字节不同而变化。
func VirtualKeyMatches(token, storedHash string) bool {
	got := HashToken(token)
	if len(storedHash) != len(got) {
		subtle.ConstantTimeCompare([]byte(got), []byte(got))
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(storedHash)) == 1
}
