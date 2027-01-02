package gateway

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

var cookieTestIDs = map[string]string{}

func validCookieTestID(kind ids.Kind, value string) string {
	if ids.Valid(kind, value) {
		return value
	}
	key := string(kind) + ":" + value
	if id := cookieTestIDs[key]; id != "" {
		return id
	}
	id := ids.New(kind)
	cookieTestIDs[key] = id
	return id
}

func testBoundRoute(id, user, session, grant string) Route {
	id = validCookieTestID(ids.Instance, id)
	user = validCookieTestID(ids.User, user)
	session = validCookieTestID(ids.Session, session)
	if grant != "" {
		grant = validCookieTestID(ids.BreakGlassGrant, grant)
	}
	r := Route{InstanceID: id, TenantID: validCookieTestID(ids.Tenant, "tnt_1"), UserID: user, SessionID: session, AccessKind: "owner", Version: domain.ParseClientVersionEvidence(""), AllowedScopes: slices.Clone(oginit.MemberScopes)}
	r.Run.RuntimeID = validCookieTestID(ids.RuntimeVersion, "rtv_test")
	if grant != "" {
		r.Grant = true
		r.GrantID = grant
		r.AccessKind = "share"
		r.AllowedScopes = domain.BreakGlassScopes(false)
	}
	return r
}

func testCookie(t *testing.T, c cookieCodec, r Route, port int, now time.Time) string {
	t.Helper()
	claims, err := claimsForRoute(r, port, now.Add(SessionTTL))
	if err != nil {
		t.Fatal(err)
	}
	v, err := c.encode(claims)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSessionCookieCodec(t *testing.T) {
	c := cookieCodec{key: DeriveCookieKey([]byte("seed-0123456789abcdef0123456789ab"))}
	now := time.Unix(1_800_000_000, 0)
	route := testBoundRoute("ins_1", "usr_1", "ses_1", "")
	claims, err := claimsForRoute(route, 0, now.Add(SessionTTL))
	if err != nil {
		t.Fatal(err)
	}
	v := testCookie(t, c, route, 0, now)
	got, err := c.decode(v, now)
	if err != nil || got != claims {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if _, err := c.decode(v, now.Add(SessionTTL)); err == nil {
		t.Fatal("expired cookie must be rejected")
	}
	p, sig, _ := strings.Cut(v, ".")
	forged := testCookie(t, c, testBoundRoute("ins_2", "usr_1", "ses_1", ""), 0, now)
	old := hmac.New(sha256.New, c.key)
	_, _ = old.Write([]byte("og_gw.v1." + p))
	fp, _, _ := strings.Cut(forged, ".")
	for name, bad := range map[string]string{
		"swapped payload":  fp + "." + sig,
		"no signature":     p,
		"garbage":          "x.y",
		"other key":        testCookie(t, cookieCodec{key: []byte("other")}, route, 0, now),
		"legacy signature": p + "." + base64.RawURLEncoding.EncodeToString(old.Sum(nil)),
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

func TestBoundCookieScopeVersionAndLength(t *testing.T) {
	codec := cookieCodec{key: DeriveCookieKey([]byte("test"))}
	now := time.Unix(1_800_000_000, 0)
	r := testBoundRoute(ids.New(ids.Instance), ids.New(ids.User), ids.New(ids.Session), ids.New(ids.BreakGlassGrant))
	r.TenantID = ids.New(ids.Tenant)
	r.AccessKind = "break_glass"
	r.Run.OperationID = ids.New(ids.Operation)
	r.Run.MutationSeq = math.MaxInt64
	r.Run.PolicyGeneration = math.MaxInt64
	r.TokenExpires = math.MaxInt64
	r.Version = domain.ParseClientVersionEvidence("1-" + strings.Repeat("a", 254))
	if r.Version.State != "valid" {
		t.Fatal("maximum prerelease must be valid")
	}
	r.AllowedScopes = slices.Clone(oginit.MemberScopes)
	v := testCookie(t, codec, r, 0, now)
	s, err := codec.decode(v, now)
	if err != nil || !r.SameAccess(s.binding()) || s.evidence() != r.Version {
		t.Fatalf("long cookie failed, length=%d: %v", len(v), err)
	}
	missingRun := s
	missingRun.RuntimeID = ""
	if _, err := codec.encode(missingRun); err == nil {
		t.Fatal("accepted missing runtime binding")
	}
	unknown := s
	unknown.ScopesV1 |= 1 << 12
	if _, err := codec.encode(unknown); err == nil {
		t.Fatal("accepted unknown scope bit")
	}
	r.AllowedScopes = append(r.AllowedScopes, "unknown")
	if _, err := claimsForRoute(r, 0, now.Add(SessionTTL)); err == nil {
		t.Fatal("accepted unknown scope")
	}
	for len(v) <= 1024 {
		s.RuntimeOpID += "x"
		candidate, encodeErr := codec.encode(s)
		if encodeErr != nil {
			break
		}
		v = candidate
		if len(v) == 1023 || len(v) == 1024 {
			got, err := codec.decode(v, now)
			if err != nil || got != s {
				t.Fatalf("length %d round trip: %v", len(v), err)
			}
		}
	}
	if len(v) != 1024 {
		t.Fatalf("did not exercise the maximum cookie length, got %d", len(v))
	}
	s.RuntimeOpID += "x"
	if _, err := codec.encode(s); err == nil {
		t.Fatal("silently truncated oversized cookie")
	}
}

func TestCookieRenewalBoundaries(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	key := DeriveCookieKey([]byte("test"))
	c := cookieCodec{key: key}
	r := testBoundRoute("ins_a", "usr_a", "ses_a", "")
	r.Version = domain.ParseClientVersionEvidence("1.2.3-rc.1+private")
	auth := &routeReturningAuthorizer{route: r}
	for _, port := range []int{0, 5173} {
		value := testCookie(t, c, r, port, now)
		for _, age := range []int{449, 450, 451, 899, 900} {
			at := func() time.Time { return now.Add(time.Duration(age) * time.Second) }
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "https://example.test/", nil)
			creds := Credentials{Session: value}
			var got Route
			var err error
			if port == 0 {
				proxy := instanceProxy{o: InstanceOptions{CookieKey: key, Authorizer: auth, Now: at}, cookies: c}
				got, err = proxy.authorize(rec, req, r.InstanceID, creds)
				if err == nil && got.RefreshCookie {
					err = proxy.sessionCookie(rec.Header(), got)
				}
			} else {
				proxy := previewProxy{o: PreviewOptions{CookieKey: key, Authorizer: auth, Now: at}, cookies: c}
				got, err = proxy.authorize(rec, req, r.InstanceID, port, creds)
				if err == nil && got.RefreshCookie {
					err = proxy.setCookie(rec, got, port)
				}
			}
			cookies := rec.Result().Cookies()
			if age == 900 {
				if err == nil || len(cookies) != 1 || cookies[0].MaxAge >= 0 || cookies[0].Domain != "" || cookies[0].Path != "/" {
					t.Fatal("expired cookie not cleared")
				}
			} else if err != nil || (len(cookies) == 1) != (age > 450) {
				t.Fatalf("port=%d age=%d count=%d err=%v", port, age, len(cookies), err)
			} else if age > 450 {
				claims, err := c.decode(cookies[0].Value, at())
				if err != nil || claims.evidence() != r.Version || !claims.binding().SameAccess(r) {
					t.Fatal("refresh replaced original binding")
				}
			}
		}
	}
}
