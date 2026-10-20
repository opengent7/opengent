package gateway

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// SessionTTL 是 og_gw Cookie 的有效期；剩余不足一半时随响应自动续期（需求文档 §7.3 第 3 条）。
const SessionTTL = 15 * time.Minute

// sessionClaims 是 og_gw Cookie 的内容：绑定实例、用户与平台登录会话。
type sessionClaims struct {
	InstanceID string `json:"i"`
	UserID     string `json:"u"`
	SessionID  string `json:"s"`
	// Port 只用于 og_pv（端口预览）：Cookie 绑定的实例内端口。
	Port    int   `json:"p,omitempty"`
	Expires int64 `json:"e"`
}

// cookieCodec 以 HMAC-SHA256 签名 og_gw Cookie。只有 Gateway 签发与校验，多副本共用同一密钥。
type cookieCodec struct{ key []byte }

var errBadCookie = errors.New("invalid og_gw cookie")

func (c cookieCodec) encode(s sessionClaims) string {
	payload, _ := json.Marshal(s) // 只含字符串与整数，不会失败
	p := base64.RawURLEncoding.EncodeToString(payload)
	return p + "." + base64.RawURLEncoding.EncodeToString(c.mac(p))
}

func (c cookieCodec) decode(v string, now time.Time) (sessionClaims, error) {
	p, sig, ok := strings.Cut(v, ".")
	if !ok || len(v) > 1024 {
		return sessionClaims{}, errBadCookie
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, c.mac(p)) {
		return sessionClaims{}, errBadCookie
	}
	payload, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return sessionClaims{}, errBadCookie
	}
	var s sessionClaims
	if err := json.Unmarshal(payload, &s); err != nil || s.InstanceID == "" || s.UserID == "" || s.SessionID == "" {
		return sessionClaims{}, errBadCookie
	}
	if now.Unix() >= s.Expires {
		return sessionClaims{}, errBadCookie
	}
	return s, nil
}

func (c cookieCodec) mac(payload string) []byte {
	h := hmac.New(sha256.New, c.key)
	_, _ = h.Write([]byte("og_gw.v1." + payload))
	return h.Sum(nil)
}

// DeriveCookieKey 从平台签名密钥种子派生 og_gw 的签名密钥（与 Access Token 的签名用途分离）。
func DeriveCookieKey(seed []byte) []byte {
	h := hmac.New(sha256.New, seed)
	_, _ = h.Write([]byte("opengent/gateway/og_gw/v1"))
	return h.Sum(nil)
}
