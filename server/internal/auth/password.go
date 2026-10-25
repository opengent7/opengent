package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2Params 是 Argon2id 参数。哈希串中记录参数，因此调整参数后旧哈希仍可校验。
type Argon2Params struct {
	MemoryKiB uint32
	Time      uint32
	Threads   uint8
	SaltLen   uint32
	KeyLen    uint32
}

// DefaultArgon2Params 取 RFC 9106 的第二推荐配置（64 MiB、3 轮、4 线程）。
var DefaultArgon2Params = Argon2Params{MemoryKiB: 64 * 1024, Time: 3, Threads: 4, SaltLen: 16, KeyLen: 32}

var errMalformedHash = errors.New("malformed password hash")

// Hasher 以 Argon2id 哈希与校验密码，输出 PHC 字符串格式：
// $argon2id$v=19$m=65536,t=3,p=4$<salt>$<hash>。
type Hasher struct {
	params Argon2Params
	// dummy 用于账号不存在时执行一次等价校验，使响应时间不暴露账号是否存在。
	dummy string
}

// NewHasher 创建 Hasher，并预先生成账号不存在时使用的等价校验哈希。
// 轮数或线程数为零时返回错误，避免 Argon2 在初始化时 panic。
func NewHasher(p Argon2Params) (*Hasher, error) {
	h := &Hasher{params: p}
	dummy, err := h.Hash("opengent-dummy-password")
	if err != nil {
		return nil, fmt.Errorf("initialize password hasher: %w", err)
	}
	h.dummy = dummy
	return h, nil
}

// Hash 返回密码的 Argon2id 哈希串。
func (h *Hasher) Hash(password string) (string, error) {
	if h.params.Time == 0 || h.params.Threads == 0 {
		return "", errors.New("argon2 time and threads must be positive")
	}
	salt := make([]byte, h.params.SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	p := h.params
	key := argon2.IDKey([]byte(password), salt, p.Time, p.MemoryKiB, p.Threads, p.KeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.MemoryKiB, p.Time, p.Threads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// Verify 校验密码与哈希串是否匹配。哈希串格式错误时返回错误。
func (h *Hasher) Verify(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errMalformedHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errMalformedHash
	}
	var p Argon2Params
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.MemoryKiB, &p.Time, &p.Threads); err != nil {
		return false, errMalformedHash
	}
	// 存储中的 PHC 参数也必须校验，否则损坏的哈希会使 Argon2 panic。
	if p.Time == 0 || p.Threads == 0 {
		return false, errMalformedHash
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false, errMalformedHash
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false, errMalformedHash
	}
	got := argon2.IDKey([]byte(password), salt, p.Time, p.MemoryKiB, p.Threads, uint32(len(want))) //nolint:gosec // 长度来自自身生成的哈希，远小于 uint32 上限
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// VerifyDummy 执行一次与真实校验耗时相当的计算，丢弃结果以掩盖账号是否存在。
func (h *Hasher) VerifyDummy(password string) {
	_, _ = h.Verify(password, h.dummy)
}
