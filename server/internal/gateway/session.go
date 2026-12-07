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

const SessionTTL = 15 * time.Minute

type sessionClaims struct {
	InstanceID string `json:"i"`
	UserID     string `json:"u"`
	SessionID  string `json:"s"`
	Port       int    `json:"p,omitempty"`
	Expires    int64  `json:"e"`
}

type cookieCodec struct{ key []byte }

var errBadCookie = errors.New("invalid og_gw cookie")

func (c cookieCodec) encode(s sessionClaims) string {
	payload, _ := json.Marshal(s)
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

// 独立派生 og_gw 签名密钥，与 Access Token 密钥用途隔离。
func DeriveCookieKey(seed []byte) []byte {
	h := hmac.New(sha256.New, seed)
	_, _ = h.Write([]byte("opengent/gateway/og_gw/v1"))
	return h.Sum(nil)
}
