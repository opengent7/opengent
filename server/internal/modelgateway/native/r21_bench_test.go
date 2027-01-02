package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func buildR21CleanSSE64KB() []byte {
	var b bytes.Buffer
	b.Grow(68 << 10)
	for i := 0; b.Len() < 64<<10; i++ {
		fmt.Fprintf(&b, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Step %04d: processed module %d cleanly.\\n\"}}\n\n", i, i%37)
	}
	return b.Bytes()[:64<<10]
}

func buildR21CleanJSON64KB() []byte {
	var b bytes.Buffer
	b.Grow(68 << 10)
	b.WriteString(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"`)
	chunk := `func handleRequest(ctx context.Context, idx int) int { return idx*2 + 1 } `
	for b.Len() < (64<<10)-4 {
		b.WriteString(chunk)
	}
	b.WriteString(`"}]}`)
	return b.Bytes()[:64<<10]
}

func buildR21CleanCJK64KB() []byte {
	var b bytes.Buffer
	b.Grow(68 << 10)
	line := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"正在分析网关热路径与缓存命中率，确认输出稳定无泄漏。\"}}]}\n\n"
	for b.Len() < 64<<10 {
		b.WriteString(line)
	}
	out := b.Bytes()
	if len(out) > 64<<10 {
		out = out[:64<<10]
	}
	return out
}

func buildR21DirtySSE64KB() []byte {
	clean := append([]byte(nil), buildR21CleanSSE64KB()...)
	secret := []byte("sk-proj-abcdef1234567890abcdef1234567890")
	copy(clean[1024:], secret)
	copy(clean[32768:], secret)
	return clean
}

func buildR21VertexSAJSON(b *testing.B) string {
	b.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		b.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		b.Fatal(err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	raw, err := json.Marshal(map[string]string{
		"type":                        "service_account",
		"project_id":                  "opengent-bench-prod-001",
		"private_key_id":              "9f8e7d6c5b4a3210fedcba9876543210abcdef12",
		"private_key":                 pemStr,
		"client_email":                "model-gateway@opengent-bench-prod-001.iam.gserviceaccount.com",
		"client_id":                   "109876543210987654321",
		"auth_uri":                    "https://accounts.google.com/o/oauth2/auth",
		"token_uri":                   vertexDefaultTokenURI,
		"auth_provider_x509_cert_url": "https://www.googleapis.com/oauth2/v1/certs",
		"client_x509_cert_url":        "https://www.googleapis.com/robot/v1/metadata/x509/model-gateway%40opengent-bench-prod-001.iam.gserviceaccount.com",
		"universe_domain":             "googleapis.com",
	})
	if err != nil {
		b.Fatal(err)
	}
	return string(raw)
}

func BenchmarkR21ScrubPreview(b *testing.B) {
	cleanSSE := buildR21CleanSSE64KB()
	cleanJSON := buildR21CleanJSON64KB()
	cleanCJK := buildR21CleanCJK64KB()
	dirtySSE := buildR21DirtySSE64KB()

	b.Run("64KB_CleanSSE", func(b *testing.B) {
		b.SetBytes(int64(len(cleanSSE)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, _ := ScrubPreview(cleanSSE, 64<<10)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})

	b.Run("64KB_CleanJSON", func(b *testing.B) {
		b.SetBytes(int64(len(cleanJSON)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, _ := ScrubPreview(cleanJSON, 64<<10)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})

	b.Run("64KB_CleanCJK", func(b *testing.B) {
		b.SetBytes(int64(len(cleanCJK)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, _ := ScrubPreview(cleanCJK, 64<<10)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})

	b.Run("64KB_DirtySSE_WithSecret", func(b *testing.B) {
		b.SetBytes(int64(len(dirtySSE)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, _ := ScrubPreview(dirtySSE, 64<<10)
			if strings.Contains(out, "sk-proj-") {
				b.Fatal("secret leaked")
			}
		}
	})
}

func BenchmarkR21VertexAccessTokenCacheHit(b *testing.B) {
	saJSON := buildR21VertexSAJSON(b)
	p := New(Options{
		Client: &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"access_token":"ya29.cached-bench-token","expires_in":3600}`)),
				}, nil
			}),
		},
		Clock: clock.Real{},
	})
	ctx := context.Background()
	tok, err := p.vertexAccessToken(ctx, "tnt_bench", saJSON)
	if err != nil || tok != "ya29.cached-bench-token" {
		b.Fatalf("warm vertexAccessToken: tok=%q err=%v", tok, err)
	}

	b.Run("Sequential_2.4KB_SA_JSON", func(b *testing.B) {
		b.SetBytes(int64(len(saJSON)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			got, err := p.vertexAccessToken(ctx, "tnt_bench", saJSON)
			if err != nil || got != "ya29.cached-bench-token" {
				b.Fatalf("got=%q err=%v", got, err)
			}
		}
	})

	b.Run("Parallel_2.4KB_SA_JSON", func(b *testing.B) {
		b.SetBytes(int64(len(saJSON)))
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				got, err := p.vertexAccessToken(ctx, "tnt_bench", saJSON)
				if err != nil || got != "ya29.cached-bench-token" {
					b.Fatalf("got=%q err=%v", got, err)
				}
			}
		})
	})
}
