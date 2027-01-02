package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestStripCookiePreservesQuotedValues(t *testing.T) {
	h := http.Header{"Cookie": {`og_gw=secret; message="hello world"; list="a,b"; quoted="plain"`}}
	stripCookie(h, SessionCookie)
	if got, want := h.Get("Cookie"), `message="hello world"; list="a,b"; quoted="plain"`; got != want {
		t.Fatalf("cookie = %q, want %q", got, want)
	}
	if _, err := (&http.Request{Header: h}).Cookie(SessionCookie); !errors.Is(err, http.ErrNoCookie) {
		t.Fatalf("platform cookie was not removed: %v", err)
	}
}

func TestSessionRenewalUsesInjectedClock(t *testing.T) {
	now := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	key := DeriveCookieKey([]byte("test clock seed"))
	codec := cookieCodec{key: key}
	route := testBoundRoute(ids.New(ids.Instance), ids.New(ids.User), ids.New(ids.Session), "")
	route.TenantID = ids.New(ids.Tenant)
	authorizer := &routeReturningAuthorizer{route: route}
	for _, tt := range []struct {
		name        string
		remaining   time.Duration
		wantRenewal bool
	}{
		{name: "new session", remaining: SessionTTL},
		{name: "renew near expiry", remaining: SessionTTL / 4, wantRenewal: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, preview := range []bool{false, true} {
				port := 0
				if preview {
					port = 8080
				}
				claims, buildErr := claimsForRoute(route, port, now.Add(tt.remaining))
				if buildErr != nil {
					t.Fatal(buildErr)
				}
				value, encodeErr := codec.encode(claims)
				if encodeErr != nil {
					t.Fatal(encodeErr)
				}
				creds := Credentials{Session: value}
				r := httptest.NewRequest(http.MethodGet, "https://instance.example/", nil)
				w := httptest.NewRecorder()
				var err error
				if preview {
					p := &previewProxy{o: PreviewOptions{Authorizer: authorizer, CookieKey: key, Now: func() time.Time { return now }}, cookies: codec}
					var got Route
					got, err = p.authorize(w, r, route.InstanceID, 8080, creds)
					if err == nil && got.RefreshCookie {
						err = p.setCookie(w, got, 8080)
					}
				} else {
					p := &instanceProxy{o: InstanceOptions{Authorizer: authorizer, CookieKey: key, Now: func() time.Time { return now }}, cookies: codec}
					var got Route
					got, err = p.authorize(w, r, route.InstanceID, creds)
					if err == nil && got.RefreshCookie {
						err = p.sessionCookie(w.Header(), got)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				if renewed := w.Header().Get("Set-Cookie") != ""; renewed != tt.wantRenewal {
					t.Fatalf("preview=%v: renewed=%v, want %v", preview, renewed, tt.wantRenewal)
				}
			}
		})
	}
}

func TestAccessLogRecordsFinalHTTPStatus(t *testing.T) {
	for _, tt := range []struct {
		name    string
		handler http.HandlerFunc
		want    int
	}{
		{name: "implicit empty response", handler: func(http.ResponseWriter, *http.Request) {}, want: http.StatusOK},
		{name: "early hints then final", handler: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusNoContent)
		}, want: http.StatusNoContent},
		{name: "flush commits response", handler: func(w http.ResponseWriter, _ *http.Request) {
			if err := http.NewResponseController(w).Flush(); err != nil {
				panic(err)
			}
			w.WriteHeader(http.StatusInternalServerError)
		}, want: http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			logs := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var buf bytes.Buffer
				accessLogWithDemote(slog.New(slog.NewJSONHandler(&buf, nil)), nil, true, tt.handler).ServeHTTP(w, r)
				logs <- buf.String()
			}))
			defer srv.Close()
			resp, err := srv.Client().Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			var entry struct {
				Status int `json:"status"`
			}
			if err := json.Unmarshal([]byte(<-logs), &entry); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tt.want || entry.Status != tt.want {
				t.Fatalf("response=%d log=%d, want %d", resp.StatusCode, entry.Status, tt.want)
			}
		})
	}
}

type failingHijacker struct {
	http.ResponseWriter
	err error
}

func (w failingHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, w.err
}

func TestStatusRecorderDoesNotRecordFailedHijackAsUpgrade(t *testing.T) {
	failed := errors.New("hijack failed")
	w := &statusRecorder{ResponseWriter: failingHijacker{ResponseWriter: httptest.NewRecorder(), err: failed}}
	if _, _, err := w.Hijack(); !errors.Is(err, failed) {
		t.Fatalf("hijack error = %v, want %v", err, failed)
	}
	w.WriteHeader(http.StatusBadGateway)
	if w.status != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", w.status, http.StatusBadGateway)
	}
}
