package gateway

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

type chunkedReadCloser struct {
	chunks [][]byte
	idx    int
	off    int
}

func (c *chunkedReadCloser) Read(p []byte) (int, error) {
	for c.idx < len(c.chunks) {
		cur := c.chunks[c.idx][c.off:]
		if len(cur) == 0 {
			c.idx++
			c.off = 0
			continue
		}
		n := copy(p, cur)
		c.off += n
		if c.off >= len(c.chunks[c.idx]) {
			c.idx++
			c.off = 0
		}
		return n, nil
	}
	return 0, io.EOF
}

func (c *chunkedReadCloser) Close() error { return nil }

func genHTTPSBaseURL(g *proptest.Gen) *url.URL {
	host := fmt.Sprintf("mcp-%s.example.com", strings.ToLower(g.AlphaNum(3, 8)))
	port := proptest.OneOf(g, "", ":443", ":8443", ":9443")
	prefix := proptest.OneOf(g, "", "/", "/v1", "/v1/sse", "/api/v2/mcp/sse", "/tenant/a/b/stream")
	u, err := url.Parse("https://" + host + port + prefix)
	if err != nil {
		panic(err)
	}
	return u
}

func BenchmarkSSEEndpointRewriter(b *testing.B) {
	base, _ := url.Parse("https://mcp.example.com/v1/sse")
	proxy := &CredentialProxy{SSEEndpointKey: []byte("0123456789abcdef0123456789abcdef")}
	origin := canonicalOrigin(base)
	sign := func(inst, id, cleanPath, rawQuery string) string {
		return proxy.signSSEEndpoint(inst, id, origin, 1, cleanPath, rawQuery)
	}

	buildStream := func(payloadBytes int, events int) []byte {
		var sb strings.Builder
		sb.WriteString(": keepalive\n")
		sb.WriteString("event: endpoint\ndata: /messages?session_id=bench42\n\n")
		payload := `{"jsonrpc":"2.0","id":1,"result":{"content":"` + strings.Repeat("x", payloadBytes) + `"}}`
		for range events {
			sb.WriteString("event: message\ndata: ")
			sb.WriteString(payload)
			sb.WriteString("\n\n")
		}
		return []byte(sb.String())
	}

	for _, tc := range []struct {
		name         string
		payloadBytes int
		events       int
	}{
		{"4KiB_x16", 4 << 10, 16},
		{"16KiB_x8", 16 << 10, 8},
	} {
		stream := buildStream(tc.payloadBytes, tc.events)
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				rw := newSSEEndpointRewriter(io.NopCloser(bytes.NewReader(stream)), base, "ins_bench", "mcp_bench", sign, nil)
				n, err := io.Copy(io.Discard, rw)
				if err != nil {
					b.Fatal(err)
				}
				if n == 0 {
					b.Fatal("empty rewritten output")
				}
			}
		})
	}
}

func TestPropSSEEndpointHMACBinding(t *testing.T) {
	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		key := g.Bytes(16, 48)
		proxy := &CredentialProxy{SSEEndpointKey: key}
		instID := "ins_" + strings.ToLower(g.AlphaNum(8, 16))
		mcpID := "mcp_" + strings.ToLower(g.AlphaNum(8, 16))
		base := genHTTPSBaseURL(g)
		origin := canonicalOrigin(base)
		cfgVer := int32(g.Int(1, 10000)) //nolint:gosec // bounded test version
		cleanPath := "/" + g.AlphaNum(1, 12) + "/" + g.AlphaNum(1, 12)
		rawQuery := "sid=" + g.AlphaNum(4, 16)
		if g.Bool() {
			rawQuery = ""
		}

		sig := proxy.signSSEEndpoint(instID, mcpID, origin, cfgVer, cleanPath, rawQuery)
		if !proxy.verifySSEEndpoint(instID, mcpID, origin, cfgVer, cleanPath, rawQuery, sig) {
			t.Fatalf("valid signature failed verification")
		}

		// Mutating ANY bound field must fail verification.
		if proxy.verifySSEEndpoint(instID+"x", mcpID, origin, cfgVer, cleanPath, rawQuery, sig) {
			t.Fatalf("mutated instanceID verified")
		}
		if proxy.verifySSEEndpoint(instID, mcpID+"x", origin, cfgVer, cleanPath, rawQuery, sig) {
			t.Fatalf("mutated mcpID verified")
		}
		altOrigin := "https://other-" + strings.ToLower(g.AlphaNum(3, 8)) + ".example.com:443"
		if altOrigin == origin {
			altOrigin = "https://evil.example.com:8443"
		}
		if proxy.verifySSEEndpoint(instID, mcpID, altOrigin, cfgVer, cleanPath, rawQuery, sig) {
			t.Fatalf("mutated origin verified")
		}
		if proxy.verifySSEEndpoint(instID, mcpID, "", cfgVer, cleanPath, rawQuery, sig) {
			t.Fatalf("empty origin verified")
		}
		if proxy.verifySSEEndpoint(instID, mcpID, origin, cfgVer+1, cleanPath, rawQuery, sig) {
			t.Fatalf("mutated configVersion verified")
		}
		if proxy.verifySSEEndpoint(instID, mcpID, origin, cfgVer, cleanPath+"/extra", rawQuery, sig) {
			t.Fatalf("mutated path verified")
		}
		if proxy.verifySSEEndpoint(instID, mcpID, origin, cfgVer, cleanPath, rawQuery+"&tamper=1", sig) {
			t.Fatalf("mutated query verified")
		}
		if proxy.verifySSEEndpoint(instID, mcpID, origin, cfgVer, cleanPath, rawQuery, "") {
			t.Fatalf("empty signature verified")
		}
		// Bit-flip in signature must fail.
		badSig := []byte(sig)
		badSig[0] ^= 0x01
		if string(badSig) != sig && proxy.verifySSEEndpoint(instID, mcpID, origin, cfgVer, cleanPath, rawQuery, string(badSig)) {
			t.Fatalf("tampered signature verified")
		}
	})
}

func TestPropRewriteSSEEndpointURLSameOriginAndAdversarial(t *testing.T) {
	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		proxy := &CredentialProxy{SSEEndpointKey: g.Bytes(32, 32)}
		instID := ids.New(ids.Instance)
		mcpID := ids.New(ids.MCPServer)
		base := genHTTPSBaseURL(g)
		origin := canonicalOrigin(base)
		cfgVer := int32(g.Int(1, 100)) //nolint:gosec // bounded test version
		sign := func(inst, id, cleanPath, rawQuery string) string {
			return proxy.signSSEEndpoint(inst, id, origin, cfgVer, cleanPath, rawQuery)
		}

		// Valid same-origin endpoint forms must rewrite and round-trip through resolveMCPTarget.
		seg1 := g.AlphaNum(1, 10)
		seg2 := g.AlphaNum(1, 10)
		q := "session=" + g.AlphaNum(4, 12)
		validCandidates := []string{
			"/" + seg1 + "/" + seg2 + "?" + q,
			seg1 + "?" + q,
			base.Scheme + "://" + base.Host + "/" + seg1 + "?" + q,
			"?" + q,
		}
		if base.Port() == "" {
			validCandidates = append(validCandidates, "https://"+base.Hostname()+":443/"+seg1+"?"+q)
		}
		rawValid := proptest.OneOf(g, validCandidates...)
		rewritten, err := rewriteSSEEndpointURL(rawValid, base, instID, mcpID, sign)
		if err != nil {
			t.Fatalf("valid same-origin endpoint %q under %s rejected: %v", rawValid, base, err)
		}
		wantPrefix := "/mcp/" + mcpID + "/" + mcpSSEEndpointPrefix
		if !strings.HasPrefix(rewritten, wantPrefix) {
			t.Fatalf("rewritten %q missing prefix %q", rewritten, wantPrefix)
		}
		req := httptest.NewRequest(http.MethodPost, "https://gateway.local"+rewritten, nil)
		up := MCPUpstream{MCPServerID: mcpID, ConfigVersion: cfgVer, Transport: "sse", BaseURL: base}
		subPath := strings.TrimPrefix(req.URL.Path, "/mcp/"+mcpID+"/")
		target, status, _, ok := proxy.resolveMCPTarget(req, up, instID, mcpID, subPath, true)
		if !ok || status != 0 || !sameOrigin(base, target) {
			t.Fatalf("resolveMCPTarget failed for rewritten %q: ok=%v status=%d target=%v base=%v", rewritten, ok, status, target, base)
		}

		// Adversarial cross-origin / traversal / injection endpoints must ALWAYS be rejected.
		otherPort := ":8444"
		if base.Port() == "8444" {
			otherPort = ":9444"
		}
		adversarial := []string{
			"",
			"   ",
			"http://" + base.Host + "/messages",
			"https://evil-" + g.AlphaNum(3, 6) + ".example.com/messages",
			"https://" + base.Hostname() + otherPort + "/messages",
			"//" + "evil.example.com/messages",
			"https://user:pass@" + base.Host + "/messages",
			"https://169.254.169.254/latest/meta-data",
			"https://127.0.0.1/messages",
			"/../secret",
			"/a/../b",
			"/a/%2e%2e/b",
			"/a/%2E./b",
			"/a/.%2e/b",
			"/a/%2Fsecret",
			"/a/%2fsecret",
			"/a/%5csecret",
			"/a\\secret",
			"/messages\r\nevent: message",
			"/messages\ninjected",
			"/messages\x00null",
			"/messages#frag",
			"https://" + base.Host + "/messages#frag",
			"javascript:alert(1)",
		}
		bad := proptest.OneOf(g, adversarial...)
		if got, rerr := rewriteSSEEndpointURL(bad, base, instID, mcpID, sign); rerr == nil {
			t.Fatalf("adversarial endpoint %q under %s was accepted as %q", bad, base, got)
		}
	})
}

func TestPropJoinEscapedUnderConfinement(t *testing.T) {
	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		base := genHTTPSBaseURL(g)
		basePrefix := strings.TrimSuffix(base.EscapedPath(), "/")

		// Valid subpaths stay same-origin and confined under base prefix.
		parts := make([]string, g.Int(1, 4))
		for i := range parts {
			parts[i] = url.PathEscape(g.AlphaNum(1, 8))
		}
		sub := strings.Join(parts, "/")
		got, ok := joinEscapedUnder(base, sub)
		if !ok {
			t.Fatalf("valid escaped subpath %q under %s rejected", sub, base)
		}
		if !sameOrigin(base, got) {
			t.Fatalf("origin escaped: base=%s got=%s", base, got)
		}
		if !strings.HasPrefix(got.EscapedPath(), basePrefix+"/") {
			t.Fatalf("prefix escaped: basePrefix=%q got=%q", basePrefix, got.EscapedPath())
		}
		if got.User != nil || got.Fragment != "" || got.RawQuery != "" {
			t.Fatalf("unexpected user/query/fragment in joined URL: %s", got)
		}

		// Traversal & smuggling subpaths must ALWAYS fail.
		badSubs := []string{
			"..",
			".",
			"a/../b",
			"../secret",
			"%2e%2e/secret",
			"%2E/secret",
			".%2e/secret",
			"%2e./secret",
			"a/%2f/b",
			"a/%2F/b",
			"a/%5c/b",
			"a\\b",
			"a%00b",
			"a\x00b",
			"a\rb",
			"a\nb",
		}
		bad := proptest.OneOf(g, badSubs...)
		if escaped, ok := joinEscapedUnder(base, bad); ok {
			t.Fatalf("adversarial subpath %q accepted under %s as %s", bad, base, escaped)
		}
	})
}

func TestPropSSEEndpointRewriterChunkingInvariance(t *testing.T) {
	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		base := genHTTPSBaseURL(g)
		proxy := &CredentialProxy{SSEEndpointKey: []byte("fixed-prop-test-key-0123456789ab")}
		instID := "ins_prop"
		mcpID := "mcp_prop"
		origin := canonicalOrigin(base)
		sign := func(inst, id, cleanPath, rawQuery string) string {
			return proxy.signSSEEndpoint(inst, id, origin, 7, cleanPath, rawQuery)
		}

		eol := proptest.OneOf(g, "\n", "\r\n", "\r")
		var sb strings.Builder
		if g.Bool() {
			sb.WriteString("\xEF\xBB\xBF")
		}
		if g.Bool() {
			sb.WriteString(": keepalive-" + g.AlphaNum(1, 16) + eol)
		}

		// Randomly emit either valid stream or adversarial stream (>8KiB endpoint / cross-origin).
		expectReject := g.Int(0, 3) == 0
		if expectReject {
			switch g.Int(0, 2) {
			case 0:
				// Cross-origin endpoint after message
				sb.WriteString("event: message" + eol + "data: ok" + eol + eol)
				sb.WriteString("event: endpoint" + eol + "data: https://evil.example.com/pwn" + eol + eol)
			case 1:
				// Oversized >8KiB endpoint block
				pad := strings.Repeat("a", maxSSEEndpointBlockBytes+g.Int(1, 256))
				sb.WriteString("event: endpoint" + eol + ": " + pad + eol + "data: /messages" + eol + eol)
			case 2:
				// Oversized non-endpoint prefix followed by smuggled event: endpoint in same block
				pad := strings.Repeat("p", maxSSEEndpointBlockBytes+g.Int(1, 256))
				sb.WriteString("id: 1" + eol + ": " + pad + eol + "event: endpoint" + eol + "data: /messages" + eol + eol)
			}
		} else {
			// Mix of valid endpoint events, normal messages, and occasional >8KiB / >16KiB message payloads.
			nBlocks := g.Int(1, 5)
			for i := range nBlocks {
				if i == 0 || g.Int(0, 3) == 0 {
					path := "/" + g.AlphaNum(1, 8) + "?sid=" + g.AlphaNum(3, 10)
					if g.Bool() {
						sb.WriteString("event: endpoint" + eol + "data: " + path + eol + eol)
					} else {
						// data before event
						sb.WriteString("data: " + path + eol + "event: endpoint" + eol + eol)
					}
				} else {
					var payload string
					switch g.Int(0, 3) {
					case 0:
						payload = strings.Repeat("M", maxSSEEndpointBlockBytes+g.Int(10, 200))
					case 1:
						payload = strings.Repeat("L", maxSSELineChunk+g.Int(10, 200))
					case 2:
						// Exact chunk boundary
						payload = strings.Repeat("E", maxSSELineChunk-6)
					default:
						payload = g.AlphaNum(1, 128)
					}
					sb.WriteString("event: message" + eol + "data: " + payload + eol + eol)
				}
			}
		}

		raw := []byte(sb.String())

		// Run 1: single contiguous read.
		var rej1 bool
		out1, err1 := io.ReadAll(newSSEEndpointRewriter(
			io.NopCloser(bytes.NewReader(raw)), base, instID, mcpID, sign, func() { rej1 = true },
		))

		// Run 2: random 1..32 byte chunks.
		chunks := g.ChunkSplit(raw, 1, 32)
		var rej2 bool
		out2, err2 := io.ReadAll(newSSEEndpointRewriter(
			&chunkedReadCloser{chunks: chunks}, base, instID, mcpID, sign, func() { rej2 = true },
		))

		if expectReject {
			if !errors.Is(err1, errCrossOriginMCPEndpoint) || !rej1 {
				t.Fatalf("contiguous run failed to reject adversarial SSE: err=%v rej=%v", err1, rej1)
			}
			if !errors.Is(err2, errCrossOriginMCPEndpoint) || !rej2 {
				t.Fatalf("chunked run failed to reject adversarial SSE: err=%v rej=%v", err2, rej2)
			}
			if bytes.Contains(out1, []byte("evil.example.com")) || bytes.Contains(out2, []byte("evil.example.com")) {
				t.Fatalf("adversarial endpoint leaked to output")
			}
			return
		}

		if err1 != nil || err2 != nil {
			t.Fatalf("unexpected error: contiguous=%v chunked=%v", err1, err2)
		}
		if rej1 || rej2 {
			t.Fatalf("unexpected reject on valid stream: rej1=%v rej2=%v", rej1, rej2)
		}
		if !bytes.Equal(out1, out2) {
			t.Fatalf("chunking invariance violated:\ncontiguous=%q\nchunked=%q", out1[:min(len(out1), 200)], out2[:min(len(out2), 200)])
		}
		if !bytes.Contains(out1, []byte("/mcp/"+mcpID+"/"+mcpSSEEndpointPrefix)) {
			t.Fatalf("expected rewritten endpoint in output")
		}
	})
}
