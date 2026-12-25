package pii

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildPIIBenchPayload(targetBytes int, dirty bool) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":4096,"system":"You are a coding assistant helping refactor Go services.","messages":[`)
	snippet := strings.Repeat(`func processOrder(ctx context.Context, orderID string) error { return validateOrder(ctx, orderID) }\n`, 40)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		if dirty && i == 10 {
			fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Contact alice@corp.example or phone 13812345678 about key sk-1234567890abcdefghij1234\n%s"}]}`, snippet)
		} else {
			fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Turn %d source context 2026-12-07 16:56:31:\n%s"}]}`, i, snippet)
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkMaskRequestBody(b *testing.B) {
	reg := NewRegistry(16)
	clean512 := buildPIIBenchPayload(512<<10, false)
	dirty512 := buildPIIBenchPayload(512<<10, true)

	b.Run("Clean_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(clean512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_clean")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, clean512, sess, DefaultConfig())
			sess.Clear()
			if chg {
				b.Fatal("expected clean payload unchanged")
			}
		}
	})

	b.Run("Dirty_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(dirty512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_dirty")
			out, chg := MaskRequestBodyWithConfig(wire.Anthropic, dirty512, sess, DefaultConfig())
			sess.Clear()
			if !chg || len(out) == 0 {
				b.Fatal("expected dirty payload masked")
			}
		}
	})
}

func BenchmarkMaskText(b *testing.B) {
	reg := NewRegistry(16)
	clean := strings.Repeat("func processOrder(ctx context.Context, orderID string) error { return validateOrder(ctx, orderID) }\n", 80)
	dirty := clean + "Contact alice@corp.example about sk-1234567890abcdefghij1234 and 13812345678"

	b.Run("Clean_8KB", func(b *testing.B) {
		b.SetBytes(int64(len(clean)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_txt_clean")
			_, chg := MaskText(clean, sess)
			sess.Clear()
			if chg {
				b.Fatal("unexpected change")
			}
		}
	})

	b.Run("Dirty_8KB", func(b *testing.B) {
		b.SetBytes(int64(len(dirty)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_txt_dirty")
			_, chg := MaskText(dirty, sess)
			sess.Clear()
			if !chg {
				b.Fatal("expected change")
			}
		}
	})
}
