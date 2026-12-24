package gateway

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

const SessionTTL = 15 * time.Minute

// external: Cookie scope bit positions are part of the v2 wire format.
var cookieScopesV1 = [...]string{
	"orchestration:read", "orchestration:operate", "settings:write", "providers:manage",
	"environment:maintain", "preview:operate", "diagnostics:read", "terminal:read",
	"terminal:operate", "source-control:write", "filesystem:read", "filesystem:write",
}

type sessionClaims struct {
	Version            int       `json:"v"`
	InstanceID         string    `json:"i"`
	TenantID           string    `json:"t"`
	UserID             string    `json:"u"`
	SessionID          string    `json:"s"`
	GrantID            string    `json:"g,omitempty"`
	AccessKind         string    `json:"a"`
	Purpose            string    `json:"d"`
	ScopesV1           uint16    `json:"c1"`
	ClientVersionState string    `json:"vs"`
	ClientVersionParts [4]string `json:"vp"`
	RuntimeOpID        string    `json:"ro"`
	RuntimeID          string    `json:"ri"`
	MutationSeq        int64     `json:"ms"`
	PolicyGeneration   int64     `json:"pg"`
	TokenExpires       int64     `json:"te,omitempty"`
	Port               int       `json:"p,omitempty"`
	Expires            int64     `json:"e"`
}

func claimsForRoute(route Route, port int, exp time.Time) (sessionClaims, error) {
	s := sessionClaims{
		Version: 2, InstanceID: route.InstanceID, TenantID: route.TenantID, UserID: route.UserID, SessionID: route.SessionID,
		GrantID: route.GrantID, AccessKind: route.AccessKind, Purpose: "instance",
		ClientVersionState: route.Version.State, ClientVersionParts: route.Version.Parts,
		RuntimeOpID: route.Run.OperationID, RuntimeID: route.Run.RuntimeID, MutationSeq: route.Run.MutationSeq,
		PolicyGeneration: route.Run.PolicyGeneration, TokenExpires: route.TokenExpires,
		Port: port, Expires: exp.Unix(),
	}
	if port != 0 {
		s.Purpose = "preview"
	}
	for _, scope := range route.AllowedScopes {
		i := slices.Index(cookieScopesV1[:], scope)
		if i < 0 || s.ScopesV1&(1<<i) != 0 {
			return sessionClaims{}, errBadCookie
		}
		s.ScopesV1 |= 1 << i
	}
	if !s.valid() {
		return sessionClaims{}, errBadCookie
	}
	return s, nil
}

func (s sessionClaims) valid() bool {
	if s.Version != 2 || !ids.Valid(ids.Instance, s.InstanceID) || !ids.Valid(ids.Tenant, s.TenantID) || !ids.Valid(ids.User, s.UserID) || !ids.Valid(ids.Session, s.SessionID) || s.Expires <= 0 ||
		s.RuntimeID == "" || s.MutationSeq < 0 || s.PolicyGeneration < 0 || s.TokenExpires < 0 ||
		s.ScopesV1 == 0 || s.ScopesV1>>len(cookieScopesV1) != 0 || s.evidence().Validate() != nil {
		return false
	}
	switch s.Purpose {
	case "instance":
		if s.Port != 0 {
			return false
		}
	case "preview":
		if s.Port < 1024 || s.Port > 65535 || s.AccessKind != "owner" {
			return false
		}
	default:
		return false
	}
	switch s.AccessKind {
	case "owner":
		return s.GrantID == ""
	case "share", "break_glass":
		return ids.Valid(ids.BreakGlassGrant, s.GrantID)
	default:
		return false
	}
}

func (s sessionClaims) evidence() domain.ClientVersionEvidence {
	return domain.ClientVersionEvidence{State: s.ClientVersionState, Parts: s.ClientVersionParts}
}

func (s sessionClaims) binding() Route {
	r := Route{
		InstanceID: s.InstanceID, TenantID: s.TenantID, UserID: s.UserID, SessionID: s.SessionID,
		AccessKind: s.AccessKind, Grant: s.GrantID != "", GrantID: s.GrantID, Version: s.evidence(),
		Run: RunGeneration{OperationID: s.RuntimeOpID, RuntimeID: s.RuntimeID, MutationSeq: s.MutationSeq, PolicyGeneration: s.PolicyGeneration}, TokenExpires: s.TokenExpires,
	}
	for i, scope := range cookieScopesV1 {
		if s.ScopesV1&(1<<i) != 0 {
			r.AllowedScopes = append(r.AllowedScopes, scope)
		}
	}
	return r
}

type cookieCodec struct{ key []byte }

var errBadCookie = errors.New("invalid og_gw cookie")

func (c cookieCodec) encode(s sessionClaims) (string, error) {
	if !s.valid() {
		return "", errBadCookie
	}
	payload, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	p := base64.RawURLEncoding.EncodeToString(payload)
	value := p + "." + base64.RawURLEncoding.EncodeToString(c.mac(p))
	if len(value) > 1024 {
		return "", errors.New("gateway session cookie exceeds the supported size")
	}
	return value, nil
}

func (c cookieCodec) decode(v string, now time.Time) (sessionClaims, error) {
	p, sig, ok := strings.Cut(v, ".")
	if !ok || len(v) > 1024 {
		return sessionClaims{}, errBadCookie
	}
	got, err := base64.RawURLEncoding.Strict().DecodeString(sig)
	if err != nil || !hmac.Equal(got, c.mac(p)) {
		return sessionClaims{}, errBadCookie
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(p)
	if err != nil {
		return sessionClaims{}, errBadCookie
	}
	var s sessionClaims
	if err := json.Unmarshal(payload, &s); err != nil || !s.valid() || now.Unix() >= s.Expires {
		return sessionClaims{}, errBadCookie
	}
	// external: Require four canonical version parts because JSON ignores duplicate fields and extra items.
	canonical, err := c.encode(s)
	if err != nil || canonical != v {
		return sessionClaims{}, errBadCookie
	}
	return s, nil
}

func (c cookieCodec) mac(payload string) []byte {
	h := hmac.New(sha256.New, c.key)
	_, _ = h.Write([]byte("og_gw.v2." + payload))
	return h.Sum(nil)
}

func DeriveCookieKey(seed []byte) []byte {
	h := hmac.New(sha256.New, seed)
	_, _ = h.Write([]byte("opengent/gateway/og_gw/v2"))
	return h.Sum(nil)
}
