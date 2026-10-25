package gateway

import (
	"strings"
	"testing"
	"time"
)

func TestSessionCookieCodec(t *testing.T) {
	c := cookieCodec{key: DeriveCookieKey([]byte("seed-0123456789abcdef0123456789ab"))}
	now := time.Unix(1_800_000_000, 0)
	claims := sessionClaims{InstanceID: "ins_1", UserID: "usr_1", SessionID: "ses_1", Expires: now.Add(SessionTTL).Unix()}
	v := c.encode(claims)
	got, err := c.decode(v, now)
	if err != nil || got != claims {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if _, err := c.decode(v, now.Add(SessionTTL)); err == nil {
		t.Fatal("expired cookie must be rejected")
	}
	p, sig, _ := strings.Cut(v, ".")
	forged := c.encode(sessionClaims{InstanceID: "ins_2", UserID: "usr_1", SessionID: "ses_1", Expires: claims.Expires})
	fp, _, _ := strings.Cut(forged, ".")
	for name, bad := range map[string]string{
		"swapped payload": fp + "." + sig,
		"no signature":    p,
		"garbage":         "x.y",
		"other key":       cookieCodec{key: []byte("other")}.encode(claims),
	} {
		if _, err := c.decode(bad, now); err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
}

func TestSafeReturnTo(t *testing.T) {
	for to, want := range map[string]bool{
		"/pair#token=abc": true, "/": true, "": false, "//evil.example/": false,
		"https://evil.example": false, "/\\evil": false, "/a\r\nSet-Cookie: x": false,
		"/\t/evil.example/": false, "/\t\t/evil.example/": false,
	} {
		if got := safeReturnTo(to); got != want {
			t.Errorf("%q: got %v", to, got)
		}
	}
}
