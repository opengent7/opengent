package native

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func naiveScrubSecretsText(text string) string {
	lines := strings.Split(text, "\n")
	domain.RedactLines(lines)
	text = strings.Join(lines, "\n")
	return secretScrubExtraRE.ReplaceAllString(text, domain.RedactedMarker)
}

func naiveScrubPreview(raw []byte, maxBytes int) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if maxBytes <= 0 {
		maxBytes = 16384
	}
	const lookahead = 4096
	truncated := len(raw) > maxBytes
	scanSlice := raw
	if len(scanSlice) > maxBytes+lookahead {
		scanSlice = raw[:maxBytes+lookahead]
	}
	text := string(scanSlice)
	for !utf8.ValidString(text) && len(text) > 0 {
		text = text[:len(text)-1]
	}
	text = naiveScrubSecretsText(text)
	if len(text) > maxBytes {
		truncated = true
		text = text[:maxBytes]
		for !utf8.ValidString(text) && len(text) > 0 {
			text = text[:len(text)-1]
		}
	}
	return text, truncated
}

func TestR21UnicodeSimpleFoldToASCIIExhaustive(t *testing.T) {
	var folded []rune
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		cur := unicode.SimpleFold(r)
		for cur != r {
			if cur < utf8.RuneSelf {
				folded = append(folded, r)
				break
			}
			cur = unicode.SimpleFold(cur)
		}
	}
	want := map[rune]bool{0x017F: true, 0x212A: true}
	if len(folded) != len(want) {
		t.Fatalf("unexpected non-ASCII runes folding to ASCII: %U", folded)
	}
	for _, r := range folded {
		if !want[r] {
			t.Fatalf("unhandled Unicode fold rune %U", r)
		}
		var buf [utf8.UTFMax]byte
		n := utf8.EncodeRune(buf[:], r)
		if !hasSecretScrubExtraTrigger("prefix " + string(buf[:n]) + " suffix") {
			t.Fatalf("prefilter missed Unicode fold rune %U", r)
		}
	}
}

func TestR21ScrubSecretsDifferentialParity(t *testing.T) {
	samples := []string{
		"",
		"clean single line payload with numbers 12345 and symbols !@#$%^&*()",
		"clean multi\nline\npayload\nwith trailing newline\n",
		"clean json {\"model\":\"claude\",\"delta\":{\"text\":\"hello — “world”… • →\"}}",
		"clean CJK 中文测试载荷：没有敏感信息，包含标点符号—…“”和数字12345。\n第二行内容正常输出。",
		"og-ph-0123456789abcdef",
		"OG-PH-0123456789ABCDEF",
		"og-ph-0123456789abcde",
		"ogps2.AbCdEf012345",
		"OGPS2.AbCdEf0123456789",
		"ogps2.short12345",
		"ya29.a0AfH6SMBx123456",
		"YA29.A0AFH6SMBX123456789",
		"ya29.too_short12345",
		"sk-abcdefghijkl",
		"SK-ABCDEFGHIJKL",
		"sk-short12345",
		"AIza0123456789abcdefghij",
		"aiza0123456789ABCDEFGHIJ",
		"AIza0123456789abcdefghi",
		"ghp_0123456789abcdefghij",
		"gho_0123456789abcdefghij",
		"ghu_0123456789abcdefghij",
		"ghs_0123456789abcdefghij",
		"ghr_0123456789abcdefghij",
		"GHP_0123456789ABCDEFGHIJ",
		"ghp_0123456789abcdefghi",
		"github_pat_0123456789abcdefghij",
		"GITHUB_PAT_0123456789_ABCDEFGHIJ",
		"github_pat_0123456789abcdefghi",
		"ogt_0123456789ab",
		"ogr_0123456789ab",
		"ogi_0123456789ab",
		"ogn_0123456789ab",
		"ogs_0123456789ab",
		"ogsa_0123456789ab",
		"ogv_0123456789ab",
		"OGSA_0123456789AB",
		"ogvk.0123456789ab",
		"OGVK.0123456789.AB",
		"eyJ0123456789.0123456789.0123456789",
		"EYJ0123456789.abcdefghij.klmnopqrst",
		"eyJshort.0123456789.0123456789",
		"https://example.com/v1?key=abc123&other=1",
		"https://example.com/v1?KEY=abc123&other=1",
		"https://example.com/v1&api_key=abc123",
		"https://example.com/v1;access_token=abc123",
		"https://example.com/v1?client_secret=abc123",
		"https://example.com/v1&refresh_token=abc123",
		"https://example.com/v1?api_key=[bracketed]",
		`{"x-api-key": "val123"}`,
		`{"X-API-KEY" : "val123"}`,
		`api-key=val123`,
		`api_key : val123`,
		`Authorization: Bearer tok_value_123`,
		`authorization = Basic dXNlcjpwYXNz`,
		`x-goog-api-key: gval123`,
		`x-amz-security-token: aval123`,
		`aws_secret_access_key=awsval123`,
		`secret_access_key: secval123`,
		`client_secret = csval123`,
		`refresh_token': 'rtval123'`,
		`access_token" : "atval123"`,
		`password=pw123`,
		`PASSWORD: pw123`,
		`{"password": "[already]"}`,
		`{"key": "not-a-secret-without-query-prefix"}`,
		"ſk-abcdefghijkl",
		"s\u212a-abcdefghijkl",
		"paſſword: secret123",
		"api_\u212aey: secret123",
		"?\u212aey=secret123",
		"AIza\u017f0123456789abcdefghij",
		"-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSj\nline2\n-----END PRIVATE KEY-----",
		"clean before\n-----BEGIN RSA PRIVATE KEY-----\nbody1\nbody2\n-----END RSA PRIVATE KEY-----\nclean after",
		"secret=abc\n-----BEGIN EC PRIVATE KEY-----\nbody1\n-----END EC PRIVATE KEY-----\npassword=def",
		"-----BEGIN PRIVATE KEY-----\nunterminated body\nstill secret\n",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nbody\n-----END OPENSSH PRIVATE KEY----- trailing password=leak",
		"password=-----BEGIN PRIVATE KEY-----\nnext line inside pem\n-----END PRIVATE KEY-----\nafter",
		"-----BEGIN CERTIFICATE-----\nnot a private key\n-----END CERTIFICATE-----",
		"line1\n-----BEGIN PRIVATE KEY-----\nbody1\n-----END PRIVATE KEY-----\nmid\n-----BEGIN RSA PRIVATE KEY-----\nbody2\n",
		"line1\nsecret=abc\n",
		"line1\nsecret=abc\nline3\n",
	}

	for i, s := range samples {
		got := scrubSecretsText(s)
		want := naiveScrubSecretsText(s)
		if got != want {
			t.Fatalf("sample[%d] %q:\n got=%q\nwant=%q", i, s, got, want)
		}
		for _, maxBytes := range []int{0, 16, 64, 1024} {
			gotPrev, gotTrunc := ScrubPreview([]byte(s), maxBytes)
			wantPrev, wantTrunc := naiveScrubPreview([]byte(s), maxBytes)
			if gotPrev != wantPrev || gotTrunc != wantTrunc {
				t.Fatalf("ScrubPreview sample[%d] maxBytes=%d:\n got=(%q,%v)\nwant=(%q,%v)", i, maxBytes, gotPrev, gotTrunc, wantPrev, wantTrunc)
			}
		}
	}

	cleanInputs := []string{
		string(buildR21CleanSSE64KB()),
		string(buildR21CleanJSON64KB()),
		string(buildR21CleanCJK64KB()),
	}
	for i, clean := range cleanInputs {
		if hasSecretScrubExtraTrigger(clean) {
			t.Fatalf("clean input %d unexpectedly tripped extra trigger prefilter", i)
		}
		if got, want := scrubSecretsText(clean), naiveScrubSecretsText(clean); got != want {
			t.Fatalf("clean input %d parity mismatch", i)
		}
		allocs := testing.AllocsPerRun(5, func() {
			if out := scrubSecretsText(clean); len(out) != len(clean) {
				t.Fatalf("len mismatch")
			}
		})
		if allocs != 0 {
			t.Fatalf("clean input %d expected 0 allocs in scrubSecretsText, got %v", i, allocs)
		}
	}
}

func TestR21VertexAccessTokenCacheKeyAndFastPath(t *testing.T) {
	keyCases := []struct {
		tenantID string
		trimmed  string
	}{
		{"", "{}"},
		{"tnt_1", `{"client_email":"a@b.com","private_key":"k"}`},
		{strings.Repeat("t", 300), strings.Repeat("x", 2400)},
		{"tnt_a", "a\x00b"},
	}
	for i, kc := range keyCases {
		got := vertexTokenCacheKey(kc.tenantID, kc.trimmed)
		want := sha256.Sum256([]byte(kc.tenantID + "\x00" + kc.trimmed))
		if got != want {
			t.Fatalf("keyCase[%d]: digest mismatch", i)
		}
	}

	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	validSA, err := json.Marshal(gcpServiceAccount{ //nolint:gosec // synthetic test fixture key
		ClientEmail:  "gw@demo-proj.iam.gserviceaccount.com",
		PrivateKey:   pemStr,
		PrivateKeyID: "kid-r21",
		TokenURI:     vertexDefaultTokenURI,
	})
	if err != nil {
		t.Fatal(err)
	}

	var tokenCalls atomic.Int32
	p := New(Options{
		Client: &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				tokenCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"access_token":"ya29.r21-tok","expires_in":3600}`)),
				}, nil
			}),
		},
		Clock: clock.Real{},
	})

	ctx := context.Background()
	badCreds := []string{
		"",
		"   ",
		"{not-valid-json",
		`{"client_email":"","private_key":"k"}`,
		`{"client_email":"a@b.com","private_key":""}`,
		`{"client_email":"a@b.com","private_key":"not-a-pem"}`,
		`{"client_email":"a@b.com","private_key":"k","token_uri":"http://oauth2.googleapis.com/token"}`,
		`{"client_email":"a@b.com","private_key":"k","token_uri":"https://evil.example/token"}`,
		`{"client_email":"a@b.com","private_key":"k","token_uri":"https://user@oauth2.googleapis.com/token"}`,
		`{"client_email":"a@b.com","private_key":"k","token_uri":"https://oauth2.googleapis.com/token#frag"}`,
	}
	for i, bad := range badCreds {
		for range 2 {
			_, err := p.vertexAccessToken(ctx, "tnt_bad", bad)
			var mge *modelgateway.Error
			if !errors.As(err, &mge) || mge.Class != modelgateway.ErrorAuth {
				t.Fatalf("badCred[%d] %q: got err=%v, want ErrorAuth", i, bad, err)
			}
		}
	}
	if tokenCalls.Load() != 0 {
		t.Fatalf("invalid credentials must not hit token endpoint, got %d calls", tokenCalls.Load())
	}

	tok, err := p.vertexAccessToken(ctx, "tnt_ok", "  "+string(validSA)+"  ")
	if err != nil || tok != "ya29.r21-tok" {
		t.Fatalf("valid SA call failed: tok=%q err=%v", tok, err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected 1 token exchange, got %d", tokenCalls.Load())
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				got, err := p.vertexAccessToken(ctx, "tnt_ok", string(validSA))
				if err != nil || got != "ya29.r21-tok" {
					t.Errorf("concurrent cache hit failed: got=%q err=%v", got, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected still 1 token exchange after concurrent hits, got %d", tokenCalls.Load())
	}

	allocs := testing.AllocsPerRun(50, func() {
		got, err := p.vertexAccessToken(ctx, "tnt_ok", string(validSA))
		if err != nil || got != "ya29.r21-tok" {
			t.Fatalf("cache hit failed: got=%q err=%v", got, err)
		}
	})
	if allocs > 2 {
		t.Fatalf("expected <=2 allocs on Vertex token cache hit, got %v", allocs)
	}

	now := time.Now().UTC()
	var cache vertexTokenCache
	for i := range 260 {
		k := vertexTokenCacheKey("tnt_evict", fmt.Sprintf("cred_%d", i))
		cache.set(k, fmt.Sprintf("tok_%d", i), now.Add(time.Duration(i+10)*time.Minute), now)
	}
	if len(cache.entries) > 256 {
		t.Fatalf("vertexTokenCache exceeded cap 256: len=%d", len(cache.entries))
	}
}
