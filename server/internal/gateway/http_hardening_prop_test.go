package gateway

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func TestPropGatewayCredentialAndCookieScrubbing(t *testing.T) {
	ip := &instanceProxy{o: InstanceOptions{PublicScheme: "https"}}
	pp := &previewProxy{o: PreviewOptions{PublicScheme: "https"}}

	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		instID := ids.New(ids.Instance)
		port := g.Int(3000, 9999)
		method := proptest.OneOf(g, http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete)

		q := url.Values{}
		userQueryKey := "k_" + g.AlphaNum(2, 6)
		userQueryVal := g.AlphaNum(2, 10)
		q.Set(userQueryKey, userQueryVal)
		for range g.Int(1, 3) {
			q.Add(TicketParam, "tkt_"+g.AlphaNum(8, 20))
		}

		targetURL := "https://" + instID + ".env.example.com/app/" + g.AlphaNum(1, 8) + "?" + q.Encode()
		in := httptest.NewRequest(method, targetURL, nil)

		// Inject X-OpenGent-Authorization with random casing/token.
		if g.Bool() {
			in.Header.Set(AuthorizationHeader, "Bearer secret_"+g.AlphaNum(12, 24))
		}

		// Mix user cookies with case-varied og_gw / og_pv cookies.
		var cookieParts []string
		wantUserCookies := map[string]string{}
		for range g.Int(0, 3) {
			name := "u_" + strings.ToLower(g.AlphaNum(2, 6))
			val := g.AlphaNum(3, 12)
			wantUserCookies[name] = val
			cookieParts = append(cookieParts, name+"="+val)
		}
		gwNames := []string{"og_gw", "OG_GW", "Og_Gw"}
		pvNames := []string{"og_pv", "OG_PV", "Og_Pv"}
		for range g.Int(1, 2) {
			cookieParts = append(cookieParts, proptest.OneOf(g, gwNames...)+"=sess_"+g.AlphaNum(8, 16))
		}
		for range g.Int(1, 2) {
			cookieParts = append(cookieParts, proptest.OneOf(g, pvNames...)+"=prev_"+g.AlphaNum(8, 16))
		}
		cookieParts = proptest.Shuffle(g, cookieParts)
		in.Header.Set("Cookie", strings.Join(cookieParts, "; "))

		// Random Upgrade / Connection combinations.
		upgradeMode := g.Int(0, 4)
		switch upgradeMode {
		case 1:
			in.Header.Set("Connection", "Upgrade")
			in.Header.Set("Upgrade", "websocket")
		case 2:
			in.Header.Set("Connection", "keep-alive, upgrade")
			in.Header.Set("Upgrade", "websocket, h2c")
		case 3:
			in.Header.Set("Upgrade", "h2c")
		case 4:
			in.Header.Set("Connection", "upgrade")
			in.Header.Set("Upgrade", "h2c")
		}

		checkOut := func(kind string, out *http.Request) {
			t.Helper()
			if got := out.Header.Get(AuthorizationHeader); got != "" {
				t.Fatalf("%s leaked %s=%q", kind, AuthorizationHeader, got)
			}
			if out.URL.Query().Has(TicketParam) {
				t.Fatalf("%s leaked %s in query %q", kind, TicketParam, out.URL.RawQuery)
			}
			if out.URL.Query().Get(userQueryKey) != userQueryVal {
				t.Fatalf("%s lost user query param %s", kind, userQueryKey)
			}
			gotCookies := map[string]string{}
			for _, ck := range out.Cookies() {
				if strings.EqualFold(ck.Name, SessionCookie) || strings.EqualFold(ck.Name, PreviewCookie) {
					t.Fatalf("%s leaked gateway cookie %q", kind, ck.Name)
				}
				gotCookies[ck.Name] = ck.Value
			}
			for k, want := range wantUserCookies {
				if gotCookies[k] != want {
					t.Fatalf("%s dropped/corrupted user cookie %s: got %q want %q", kind, k, gotCookies[k], want)
				}
			}
			if !isWebSocketUpgrade(in) && out.Header.Get("Upgrade") != "" {
				t.Fatalf("%s leaked non-WS Upgrade header %q (method=%s)", kind, out.Header.Get("Upgrade"), in.Method)
			}
		}

		// Check instanceProxy.rewrite.
		inInst := in.Clone(context.WithValue(context.Background(), routeKey{}, Route{InstanceID: instID}))
		outInst := inInst.Clone(context.Background())
		ip.rewrite(&httputil.ProxyRequest{In: inInst, Out: outInst})
		checkOut("instanceProxy", outInst)

		// Check previewProxy.rewrite.
		inPrev := in.Clone(context.WithValue(context.Background(), previewRouteKey{}, previewRoute{
			Route: Route{InstanceID: instID}, port: port,
		}))
		outPrev := inPrev.Clone(context.Background())
		pp.rewrite(&httputil.ProxyRequest{In: inPrev, Out: outPrev})
		checkOut("previewProxy", outPrev)
		if outPrev.Host != fmt.Sprintf("localhost:%d", port) {
			t.Fatalf("previewProxy host = %q, want localhost:%d", outPrev.Host, port)
		}
	})
}

func TestPropGatewayFailClosedSetCookieStripping(t *testing.T) {
	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		h := make(http.Header)

		// Benign user cookies that MUST survive.
		var benign []string
		for range g.Int(0, 4) {
			name := "app_" + strings.ToLower(g.AlphaNum(2, 8))
			val := g.AlphaNum(4, 16)
			hdr := fmt.Sprintf("%s=%s; Path=/; HttpOnly", name, val)
			benign = append(benign, hdr)
			h.Add("Set-Cookie", hdr)
		}

		// Hostile gateway cookie overwrite attempts (valid + malformed/control-char fail-closed).
		hostile := []string{
			"og_gw=forged; Path=/; HttpOnly",
			"OG_GW=forged; Path=/",
			"Og_Gw=forged; Secure; SameSite=None",
			"og_pv=forged; Path=/",
			"OG_PV=forged; HttpOnly",
			"  og_gw = forged; Path=/",
			"\tog_pv=forged; Path=/",
			"no-equals-sign-at-all",
			"=empty-cookie-name",
			"   =whitespace-name",
			"og\x00gw=nul; Path=/",
			"og\x1fgw=ctrl; Path=/",
			"og\x7fgw=del; Path=/",
			"bad\x01name=val; Path=/",
			"og_gw\x0b=vtab; Path=/",
		}
		nHostile := g.Int(1, 5)
		for range nHostile {
			h.Add("Set-Cookie", proptest.OneOf(g, hostile...))
		}
		h["Set-Cookie"] = proptest.Shuffle(g, h["Set-Cookie"])

		stripGatewayCookie(h)

		remaining := h.Values("Set-Cookie")
		for _, v := range remaining {
			if c, err := http.ParseSetCookie(v); err == nil {
				if strings.EqualFold(c.Name, SessionCookie) || strings.EqualFold(c.Name, PreviewCookie) {
					t.Fatalf("gateway cookie survived stripGatewayCookie: %q", v)
				}
			} else {
				// Any surviving unparseable header must still have a valid visible-ASCII token name before '='.
				pair, _, _ := strings.Cut(v, ";")
				rawName, _, hasEq := strings.Cut(pair, "=")
				trimmed := strings.TrimSpace(rawName)
				if !hasEq || trimmed == "" || strings.EqualFold(trimmed, SessionCookie) || strings.EqualFold(trimmed, PreviewCookie) {
					t.Fatalf("malformed/hostile Set-Cookie survived stripGatewayCookie: %q", v)
				}
				for i := range len(trimmed) {
					if trimmed[i] <= 0x20 || trimmed[i] >= 0x7f {
						t.Fatalf("control/non-ASCII Set-Cookie name survived stripGatewayCookie: %q", v)
					}
				}
			}
		}
		for _, want := range benign {
			if !slices.Contains(remaining, want) {
				t.Fatalf("benign Set-Cookie %q was stripped; remaining=%v", want, remaining)
			}
		}
	})
}

func TestPropGatewaySingleHeaderCORSAllowlist(t *testing.T) {
	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		nAllowed := g.Int(1, 4)
		allowed := make([]string, nAllowed)
		for i := range nAllowed {
			allowed[i] = fmt.Sprintf("https://app-%s.example.com", strings.ToLower(g.AlphaNum(3, 8)))
		}
		ip := &instanceProxy{o: InstanceOptions{
			Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
			AllowedOrigins: allowed,
		}}

		isAllowed := g.Bool()
		var origin string
		if isAllowed {
			origin = proptest.OneOf(g, allowed...)
		} else {
			origin = proptest.OneOf(g,
				"",
				"null",
				"*",
				"https://evil.example.com",
				allowed[0]+".evil.com",
				strings.Replace(allowed[0], "https://", "http://", 1),
				allowed[0]+":8443",
				strings.ToUpper(allowed[0]),
			)
		}

		// Test modifyResponse against upstream trying to widen CORS with multiple/wildcard headers.
		req := httptest.NewRequest(http.MethodGet, "https://ins_1.env.example.com/api", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Request:    req,
		}
		resp.Header.Add("Access-Control-Allow-Origin", "*")
		resp.Header.Add("Access-Control-Allow-Origin", "https://evil.example.com")
		resp.Header.Set("Access-Control-Allow-Credentials", "true")
		resp.Header.Set("Access-Control-Allow-Private-Network", "true")
		resp.Header.Set("Access-Control-Allow-Headers", "*")
		resp.Header.Set("Access-Control-Allow-Methods", "*")
		resp.Header.Set("Access-Control-Max-Age", "99999")
		resp.Header.Add("Set-Cookie", "og_gw=forged; Path=/")
		resp.Header.Add("Set-Cookie", "og_pv=forged; Path=/")

		if err := ip.modifyResponse(resp); err != nil {
			t.Fatalf("modifyResponse error: %v", err)
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("missing nosniff header")
		}
		if resp.Header.Get("Access-Control-Allow-Private-Network") != "" {
			t.Fatalf("Access-Control-Allow-Private-Network leaked")
		}
		if len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Fatalf("gateway Set-Cookie leaked in modifyResponse: %v", resp.Header.Values("Set-Cookie"))
		}
		acao := resp.Header.Values("Access-Control-Allow-Origin")
		if isAllowed {
			if len(acao) != 1 || acao[0] != origin {
				t.Fatalf("allowed origin ACAO = %v, want single [%q]", acao, origin)
			}
			if resp.Header.Get("Access-Control-Allow-Credentials") != "true" {
				t.Fatalf("allowed origin missing Allow-Credentials=true")
			}
		} else {
			if len(acao) != 0 {
				t.Fatalf("disallowed origin %q received ACAO=%v", origin, acao)
			}
			if resp.Header.Get("Access-Control-Allow-Credentials") != "" {
				t.Fatalf("disallowed origin %q received Allow-Credentials", origin)
			}
		}

		// Test apiCORS middleware: NEVER returns Allow-Credentials, rejects disallowed preflights with 403.
		apiHandler := apiCORS(allowed, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		preReq := httptest.NewRequest(http.MethodOptions, "https://platform.example.com/api/v1/me", nil)
		if origin != "" {
			preReq.Header.Set("Origin", origin)
		}
		preReq.Header.Set("Access-Control-Request-Method", http.MethodPost)
		preRec := httptest.NewRecorder()
		apiHandler.ServeHTTP(preRec, preReq)
		if preRec.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("apiCORS must NEVER set Access-Control-Allow-Credentials")
		}
		if isAllowed {
			if preRec.Code != http.StatusNoContent {
				t.Fatalf("allowed apiCORS preflight code = %d, want 204", preRec.Code)
			}
			if vals := preRec.Header().Values("Access-Control-Allow-Origin"); len(vals) != 1 || vals[0] != origin {
				t.Fatalf("allowed apiCORS preflight ACAO = %v, want [%q]", vals, origin)
			}
		} else if preRec.Code != http.StatusForbidden {
			t.Fatalf("disallowed apiCORS preflight for %q code = %d, want 403", origin, preRec.Code)
		}
	})
}

func TestPropPreviewSameOriginAndCookieAuthHardening(t *testing.T) {
	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		scheme := proptest.OneOf(g, "https", "http")
		altScheme := "http"
		if scheme == "http" {
			altScheme = "https"
		}
		portSuffix := proptest.OneOf(g, "", ":8443", ":3000")
		host := fmt.Sprintf("%d-ins-%s.preview.example.com%s", g.Int(3000, 9999), strings.ToLower(g.AlphaNum(6, 10)), portSuffix)
		method := proptest.OneOf(g, http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete)

		hasUpgrade := g.Bool()
		req := httptest.NewRequest(method, scheme+"://"+host+"/api/save", nil)
		req.Host = host
		if hasUpgrade {
			if g.Bool() {
				req.Header.Set("Connection", "upgrade")
			}
			req.Header.Set("Upgrade", proptest.OneOf(g, "websocket", "h2c"))
		}

		needsSameOrigin := (method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions) || hasUpgrade

		sfs := proptest.OneOf(g, "", "same-origin", "none", "same-site", "cross-site", "evil")
		if sfs != "" {
			req.Header.Set("Sec-Fetch-Site", sfs)
		}

		originKind := g.Int(0, 8)
		var origin string
		switch originKind {
		case 0:
			origin = ""
		case 1:
			origin = scheme + "://" + host
		case 2:
			origin = strings.ToUpper(scheme) + "://" + strings.ToUpper(host)
		case 3:
			origin = altScheme + "://" + host
		case 4:
			origin = scheme + "://other.preview.example.com" + portSuffix
		case 5:
			origin = scheme + "://" + host + "/path"
		case 6:
			origin = scheme + "://user@" + host
		case 7:
			origin = "null"
		case 8:
			origin = scheme + "://" + host + "#frag"
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}

		blocked := previewCrossOriginForScheme(req, scheme)

		// Compute oracle expectation.
		var wantBlocked bool
		if needsSameOrigin {
			switch sfs {
			case "same-origin", "none":
				wantBlocked = false
			case "":
				wantBlocked = origin != "" && originKind >= 3
			default:
				wantBlocked = true
			}
		}
		if blocked != wantBlocked {
			t.Fatalf("previewCrossOriginForScheme(method=%s upgrade=%v sfs=%q origin=%q host=%q scheme=%q) = %v, want %v",
				method, hasUpgrade, sfs, origin, host, scheme, blocked, wantBlocked)
		}

		// Verify og_gw cookie auth on instanceProxy strictly rejects state-changing methods and ANY Upgrade header.
		key := []byte("0123456789abcdef0123456789abcdef")
		instID := ids.New(ids.Instance)
		now := time.Unix(1_700_000_000, 0)
		ip := &instanceProxy{
			o:       InstanceOptions{CookieKey: key, Now: func() time.Time { return now }},
			cookies: cookieCodec{key: key},
		}
		tok := ip.cookies.encode(sessionClaims{
			InstanceID: instID, UserID: "usr_1", SessionID: "ses_1", Expires: now.Add(time.Hour).Unix(),
		})
		if (method != http.MethodGet && method != http.MethodHead) || hasUpgrade {
			_, err := ip.authorize(httptest.NewRecorder(), req, instID, Credentials{Session: tok})
			if err == nil {
				t.Fatalf("instanceProxy.authorize accepted og_gw cookie for method=%s upgrade=%v", method, hasUpgrade)
			}
		}

		// Verify safeReturnTo rejects open-redirect smuggling payloads.
		for _, bad := range []string{
			"", "//evil.com", "/\\evil.com", "https://evil.com", "/a\tb", "/a\rb", "/a\nb",
		} {
			if safeReturnTo(bad) {
				t.Fatalf("safeReturnTo accepted unsafe path %q", bad)
			}
		}
	})
}
