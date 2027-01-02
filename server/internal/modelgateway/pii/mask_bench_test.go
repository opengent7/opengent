package pii

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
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

func buildCodingFalsePositivePayload(targetBytes int) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":4096,"system":"Review Java and Go code.","messages":[`)
	snippet := strings.Repeat(`func runTask(ctx context.Context, v string) error { return ctx.Err() }\n`, 30)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"// @Override\n// task-runner ts=1700000000123 card=4532-0151-1283-0367 ver=1.2.3\n%s"}]}`, snippet)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func buildDirtyCustomAndIPPayload(targetBytes int) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":4096,"system":"You are a coding assistant.","messages":[`)
	snippet := strings.Repeat(`func processOrder(ctx context.Context, orderID string) error { return validateOrder(ctx, orderID) }\n`, 40)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		if i == 10 {
			fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Deploy Project Apollo to 10.20.30.40 and notify alice@corp.example\n%s"}]}`, snippet)
		} else {
			fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Turn %d source context v1.2.3:\n%s"}]}`, i, snippet)
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

var benchCustomTerms12 = []string{
	"Project Apollo",
	"Project Hermes",
	"Project Athena",
	"Project Poseidon",
	"InternalCodenameAlpha",
	"InternalCodenameBeta",
	"InternalCodenameGamma",
	"AcmeSecretVault",
	"QuarterlyMergerPlan",
	"NorthstarRoadmap",
	"TitanClusterProd",
	"Apollo",
}

func makeBenchTerms(prefix string, n int) []string {
	terms := make([]string, n)
	for i := range n {
		terms[i] = fmt.Sprintf("%s_%04d_ConfidentialToken", prefix, i)
	}
	return terms
}

func makeDiverseBenchTerms(n int) []string {
	const starts = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	terms := make([]string, n)
	for i := range n {
		c0 := starts[i%len(starts)]
		c1 := starts[(i*7+3)%len(starts)]
		terms[i] = fmt.Sprintf("%c%cSecretTerm_%04d_Vault", c0, c1, i)
	}
	return terms
}

func buildAnthropicCodeSSEChunks(n int) [][]byte {
	snippets := []string{
		`def __init__(self, x): `,
		`obj.__proto__ = null; `,
		`if a \u003c b \u0026\u0026 c \u003e d { `,
		`**__bold__** and __name__ == '__main__' `,
		`return __dirname + '/src' `,
	}
	chunks := make([][]byte, 0, n+3)
	chunks = append(chunks, []byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
	for i := range n {
		chunks = append(chunks, []byte(fmt.Sprintf(
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"%s\"}}\n\n",
			snippets[i%len(snippets)],
		)))
	}
	chunks = append(chunks, []byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
	chunks = append(chunks, []byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	return chunks
}

func BenchmarkMaskRequestBody(b *testing.B) {
	reg := NewRegistry(16)
	clean512 := buildPIIBenchPayload(512<<10, false)
	dirty512 := buildPIIBenchPayload(512<<10, true)
	clean1M := buildPIIBenchPayload(1<<20, false)
	dirtyCustom1M := buildDirtyCustomAndIPPayload(1 << 20)
	codingFP512 := buildCodingFalsePositivePayload(512 << 10)
	codingFP1M := buildCodingFalsePositivePayload(1 << 20)
	customTerms100 := makeBenchTerms("CustomSecret", 100)
	allowTerms50 := makeBenchTerms("AllowTerm", 50)
	customTerms1000 := makeBenchTerms("CustomSecret", 1000)
	customTerms1000Diverse := makeDiverseBenchTerms(1000)
	allowTerms500 := makeBenchTerms("AllowTerm", 500)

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

	b.Run("Clean_1MB_Default", func(b *testing.B) {
		cfg := DefaultConfig()
		b.SetBytes(int64(len(clean1M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_1m_def")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, clean1M, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected clean payload unchanged")
			}
		}
	})

	b.Run("Clean_1MB_IPsEnabled", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.IPs = true
		b.SetBytes(int64(len(clean1M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_1m_ips")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, clean1M, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected clean payload unchanged")
			}
		}
	})

	b.Run("Clean_1MB_CustomTerms1", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.CustomTerms = []string{"Project Apollo"}
		b.SetBytes(int64(len(clean1M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_1m_ct1")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, clean1M, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected clean payload unchanged")
			}
		}
	})

	b.Run("Clean_1MB_CustomTerms12", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.IPs = true
		cfg.CustomTerms = benchCustomTerms12
		b.SetBytes(int64(len(clean1M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_1m_ct12")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, clean1M, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected clean payload unchanged")
			}
		}
	})

	b.Run("Dirty_1MB_IPsAndCustomTerms12", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.IPs = true
		cfg.CustomTerms = benchCustomTerms12
		b.SetBytes(int64(len(dirtyCustom1M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_1m_dirty_ct12")
			out, chg := MaskRequestBodyWithConfig(wire.Anthropic, dirtyCustom1M, sess, cfg)
			sess.Clear()
			if !chg || len(out) == 0 {
				b.Fatal("expected dirty payload masked")
			}
		}
	})

	b.Run("CodingPrompt_512KB_FalsePositives", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.IPs = true
		b.SetBytes(int64(len(codingFP512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_coding_fp")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, codingFP512, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected coding false positives unchanged")
			}
		}
	})

	b.Run("Clean_1MB_Custom100", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.CustomTerms = customTerms100
		cfg.AllowlistTerms = allowTerms50
		b.SetBytes(int64(len(clean1M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_1m_ct100")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, clean1M, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected clean payload unchanged")
			}
		}
	})

	b.Run("Clean_1MB_Custom1000", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.CustomTerms = customTerms1000
		cfg.AllowlistTerms = allowTerms500
		b.SetBytes(int64(len(clean1M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_1m_ct1000")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, clean1M, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected clean payload unchanged")
			}
		}
	})

	b.Run("Clean_1MB_Custom1000_Diverse", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.CustomTerms = customTerms1000Diverse
		cfg.AllowlistTerms = allowTerms500
		b.SetBytes(int64(len(clean1M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_1m_ct1000_div")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, clean1M, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected clean payload unchanged")
			}
		}
	})

	b.Run("CodingFalsePositive_1MB_Custom100", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.IPs = true
		cfg.CustomTerms = customTerms100
		cfg.AllowlistTerms = allowTerms50
		b.SetBytes(int64(len(codingFP1M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_1m_fp_ct100")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, codingFP1M, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected coding false positives unchanged")
			}
		}
	})

	codingFP2M := buildCodingFalsePositivePayload(2 << 20)
	dirty2MSingle := buildPIIBenchPayload(2<<20, true)

	b.Run("CodingPrompt_2MB_FalsePositives", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.IPs = true
		b.SetBytes(int64(len(codingFP2M)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_coding_fp_2m")
			_, chg := MaskRequestBodyWithConfig(wire.Anthropic, codingFP2M, sess, cfg)
			sess.Clear()
			if chg {
				b.Fatal("expected coding false positives unchanged")
			}
		}
	})

	b.Run("Dirty_2MB_SingleMatch", func(b *testing.B) {
		cfg := DefaultConfig()
		b.SetBytes(int64(len(dirty2MSingle)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_bench_dirty_2m")
			out, chg := MaskRequestBodyWithConfig(wire.Anthropic, dirty2MSingle, sess, cfg)
			sess.Clear()
			if !chg || len(out) == 0 {
				b.Fatal("expected dirty 2MB payload masked")
			}
		}
	})
}

func BenchmarkMaskText(b *testing.B) {
	reg := NewRegistry(16)
	clean := strings.Repeat("func processOrder(ctx context.Context, orderID string) error { return validateOrder(ctx, orderID) }\n", 80)
	dirty := clean + "Contact alice@corp.example about sk-1234567890abcdefghij1234 and 13812345678"
	code64K := strings.Repeat("func processOrder(ctx context.Context, orderID string) error { return validateOrder(ctx, orderID) }\n", 640)
	singleEmail64K := "// @Override\n" + code64K
	singleSecret64K := "// task-runner\n" + code64K
	single11Digits64K := "// ts=1700000000123\n" + code64K
	singleCard64K := "// ref=4532-0151-1283-0367\n" + code64K
	customDirty64K := code64K[:10000] + "Project Apollo" + code64K[10000:30000] + "Project Hermes" + code64K[30000:50000] + "Apollo" + code64K[50000:]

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

	b.Run("SingleEmailTrigger_64KB", func(b *testing.B) {
		b.SetBytes(int64(len(singleEmail64K)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_txt_email_fp")
			_, chg := MaskText(singleEmail64K, sess)
			sess.Clear()
			if chg {
				b.Fatal("unexpected change")
			}
		}
	})

	b.Run("SingleSecretPrefix_64KB", func(b *testing.B) {
		b.SetBytes(int64(len(singleSecret64K)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_txt_sec_fp")
			_, chg := MaskText(singleSecret64K, sess)
			sess.Clear()
			if chg {
				b.Fatal("unexpected change")
			}
		}
	})

	b.Run("Single11Digits_64KB", func(b *testing.B) {
		b.SetBytes(int64(len(single11Digits64K)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_txt_11d_fp")
			_, chg := MaskText(single11Digits64K, sess)
			sess.Clear()
			if chg {
				b.Fatal("unexpected change")
			}
		}
	})

	b.Run("SingleCardTrigger_64KB", func(b *testing.B) {
		b.SetBytes(int64(len(singleCard64K)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_txt_card_fp")
			_, chg := MaskText(singleCard64K, sess)
			sess.Clear()
			if chg {
				b.Fatal("unexpected change")
			}
		}
	})

	b.Run("CustomTerms12_Dirty_64KB", func(b *testing.B) {
		cfg := DefaultConfig()
		cfg.CustomTerms = benchCustomTerms12
		b.SetBytes(int64(len(customDirty64K)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sess := reg.NewSession("tnt_txt_ct12_dirty")
			_, chg := MaskTextWithConfig(customDirty64K, sess, cfg)
			sess.Clear()
			if !chg {
				b.Fatal("expected change")
			}
		}
	})
}

type discardResponseWriter struct {
	hdr http.Header
}

func (d *discardResponseWriter) Header() http.Header         { return d.hdr }
func (d *discardResponseWriter) Write(p []byte) (int, error) { return io.Discard.Write(p) }
func (d *discardResponseWriter) WriteHeader(int)             {}

func buildChatSSEChunks(n int) [][]byte {
	chunks := make([][]byte, 0, n+2)
	for i := range n {
		chunks = append(chunks, []byte(fmt.Sprintf(
			"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"token %d \"},\"finish_reason\":null}]}\n\n",
			i,
		)))
	}
	chunks = append(chunks, []byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
	chunks = append(chunks, []byte("data: [DONE]\n\n"))
	return chunks
}

func buildAnthropicSSEChunks(n int) [][]byte {
	chunks := make([][]byte, 0, n+3)
	chunks = append(chunks, []byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
	for i := range n {
		chunks = append(chunks, []byte(fmt.Sprintf(
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"token %d \"}}\n\n",
			i,
		)))
	}
	chunks = append(chunks, []byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
	chunks = append(chunks, []byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	return chunks
}

func buildGeminiSSEChunks(n int) [][]byte {
	chunks := make([][]byte, 0, n+1)
	for i := range n {
		chunks = append(chunks, []byte(fmt.Sprintf(
			"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"token %d \"}]},\"index\":0}]}\n\n",
			i,
		)))
	}
	chunks = append(chunks, []byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"done\"}]},\"finishReason\":\"STOP\",\"index\":0}]}\n\n"))
	return chunks
}

func buildResponsesSSEChunks(n int) [][]byte {
	chunks := make([][]byte, 0, n+2)
	for i := range n {
		chunks = append(chunks, []byte(fmt.Sprintf(
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"token %d \"}\n\n",
			i,
		)))
	}
	chunks = append(chunks, []byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"output\":[]}}\n\n"))
	return chunks
}

func BenchmarkRestore(b *testing.B) {
	reg := NewRegistry(16)
	sess := reg.NewSession("tnt_restore_bench")
	defer sess.Clear()
	tok, _ := MaskText("alice@corp.example", sess)

	chat1000 := buildChatSSEChunks(1000)
	chat5000 := buildChatSSEChunks(5000)
	ant1000 := buildAnthropicSSEChunks(1000)
	ant5000 := buildAnthropicSSEChunks(5000)
	ant5000Code := buildAnthropicCodeSSEChunks(5000)
	ant5000CodeBad := buildAnthropicCodeSSEChunks(5000)
	ant5000CodeBad[2500] = []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"def __init__(self): _\"}}\n\n")
	ant5000CodeBad[2501] = []byte(fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"%s\"}}\n\n", tok[1:]))
	ant5000CodeBad[3500] = []byte(fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"esc \\u005f%s ok\"}}\n\n", tok[1:]))
	gem1000 := buildGeminiSSEChunks(1000)
	resp1000 := buildResponsesSSEChunks(1000)

	chat1000Split := buildChatSSEChunks(1000)
	chat1000Split[500] = []byte(fmt.Sprintf("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Contact %s\"},\"finish_reason\":null}]}\n\n", tok[:6]))
	chat1000Split[501] = []byte(fmt.Sprintf("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"%s\"},\"finish_reason\":null}]}\n\n", tok[6:16]))
	chat1000Split[502] = []byte(fmt.Sprintf("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"%s!\"},\"finish_reason\":null}]}\n\n", tok[16:]))

	chat1000Unicode := buildChatSSEChunks(1000)
	escapedTok := `\u005f` + tok[1:]
	chat1000Unicode[500] = []byte(fmt.Sprintf("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Contact %s!\"},\"finish_reason\":null}]}\n\n", escapedTok))

	ant200Raw := bytes.Join(buildAnthropicSSEChunks(200), nil)

	json512Clean := buildPIIBenchPayload(512<<10, false)
	json512WithTok := append([]byte(nil), json512Clean...)
	json512WithTok = bytes.Replace(json512WithTok, []byte("refactor Go services"), []byte("refactor "+tok), 1)
	json2MClean := buildPIIBenchPayload(2<<20, false)
	json2MWithTok := append([]byte(nil), json2MClean...)
	json2MWithTok = bytes.Replace(json2MWithTok, []byte("refactor Go services"), []byte("refactor "+tok), 1)

	runSSEBench := func(b *testing.B, proto wire.Protocol, chunks [][]byte) {
		var total int64
		for _, ch := range chunks {
			total += int64(len(ch))
		}
		b.SetBytes(total)
		b.ReportAllocs()
		dw := &discardResponseWriter{hdr: make(http.Header)}
		b.ResetTimer()
		for range b.N {
			dw.hdr = make(http.Header)
			rw := NewResponseWriter(dw, proto, sess)
			rw.Header().Set("Content-Type", "text/event-stream")
			rw.WriteHeader(http.StatusOK)
			for _, ch := range chunks {
				if _, err := rw.Write(ch); err != nil {
					b.Fatal(err)
				}
			}
			if err := rw.Finish(); err != nil {
				b.Fatal(err)
			}
		}
	}

	b.Run("Chat_SSE_1000Chunks_NoPlaceholder", func(b *testing.B) {
		runSSEBench(b, wire.Chat, chat1000)
	})
	b.Run("Chat_SSE_5000Chunks_NoPlaceholder", func(b *testing.B) {
		runSSEBench(b, wire.Chat, chat5000)
	})
	b.Run("Chat_SSE_1000Chunks_SplitPlaceholder", func(b *testing.B) {
		runSSEBench(b, wire.Chat, chat1000Split)
	})
	b.Run("Chat_SSE_1000Chunks_UnicodeEscapePlaceholder", func(b *testing.B) {
		runSSEBench(b, wire.Chat, chat1000Unicode)
	})
	b.Run("Anthropic_SSE_1000Chunks_NoPlaceholder", func(b *testing.B) {
		runSSEBench(b, wire.Anthropic, ant1000)
	})
	b.Run("Anthropic_SSE_5000Chunks_NoPlaceholder", func(b *testing.B) {
		runSSEBench(b, wire.Anthropic, ant5000)
	})
	b.Run("Anthropic_SSE_5000Chunks_Code", func(b *testing.B) {
		runSSEBench(b, wire.Anthropic, ant5000Code)
	})
	b.Run("Anthropic_SSE_5000Chunks_Code_SplitAndEscaped", func(b *testing.B) {
		runSSEBench(b, wire.Anthropic, ant5000CodeBad)
	})
	b.Run("Gemini_SSE_1000Chunks_NoPlaceholder", func(b *testing.B) {
		runSSEBench(b, wire.Gemini, gem1000)
	})
	b.Run("Responses_SSE_1000Chunks_NoPlaceholder", func(b *testing.B) {
		runSSEBench(b, wire.Responses, resp1000)
	})
	b.Run("Anthropic_SSE_200Chunks_1ByteWrites", func(b *testing.B) {
		b.SetBytes(int64(len(ant200Raw)))
		b.ReportAllocs()
		dw := &discardResponseWriter{hdr: make(http.Header)}
		b.ResetTimer()
		for range b.N {
			dw.hdr = make(http.Header)
			rw := NewResponseWriter(dw, wire.Anthropic, sess)
			rw.Header().Set("Content-Type", "text/event-stream")
			rw.WriteHeader(http.StatusOK)
			for i := range len(ant200Raw) {
				if _, err := rw.Write(ant200Raw[i : i+1]); err != nil {
					b.Fatal(err)
				}
			}
			if err := rw.Finish(); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("JSON_512KB_NoPlaceholder", func(b *testing.B) {
		b.SetBytes(int64(len(json512Clean)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out := restoreJSONBody(json512Clean, sess)
			if len(out) != len(json512Clean) {
				b.Fatal("unexpected length")
			}
		}
	})
	b.Run("JSON_512KB_WithPlaceholder", func(b *testing.B) {
		b.SetBytes(int64(len(json512WithTok)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out := restoreJSONBody(json512WithTok, sess)
			if !bytes.Contains(out, []byte("alice@corp.example")) {
				b.Fatal("expected restored email")
			}
		}
	})
	b.Run("JSON_2MB_1Placeholder", func(b *testing.B) {
		b.SetBytes(int64(len(json2MWithTok)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out := restoreJSONBody(json2MWithTok, sess)
			if !bytes.Contains(out, []byte("alice@corp.example")) {
				b.Fatal("expected restored email")
			}
		}
	})
}

func buildTrailingUnderscoreSSEChunks(proto wire.Protocol, n int) [][]byte {
	tokens := []string{
		"user_",
		"profile_",
		"get_",
		"account_id = ",
		"order_",
		"status_",
		"validate(",
		"tenant_",
		"session_key)\n",
		"return_",
	}
	chunks := make([][]byte, 0, n+3)
	switch proto {
	case wire.Anthropic:
		chunks = append(chunks, []byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
		for i := range n {
			chunks = append(chunks, []byte(fmt.Sprintf(
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\n",
				mustJSON(tokens[i%len(tokens)]),
			)))
		}
		chunks = append(chunks, []byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
		chunks = append(chunks, []byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	case wire.Chat:
		for i := range n {
			chunks = append(chunks, []byte(fmt.Sprintf(
				"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%s},\"finish_reason\":null}]}\n\n",
				mustJSON(tokens[i%len(tokens)]),
			)))
		}
		chunks = append(chunks, []byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1700000000,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		chunks = append(chunks, []byte("data: [DONE]\n\n"))
	case wire.Responses:
		for i := range n {
			chunks = append(chunks, []byte(fmt.Sprintf(
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":%s}\n\n",
				mustJSON(tokens[i%len(tokens)]),
			)))
		}
		chunks = append(chunks, []byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"output\":[]}}\n\n"))
	case wire.Gemini:
		for i := range n {
			chunks = append(chunks, []byte(fmt.Sprintf(
				"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":%s}]},\"index\":0}]}\n\n",
				mustJSON(tokens[i%len(tokens)]),
			)))
		}
		chunks = append(chunks, []byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"done\"}]},\"finishReason\":\"STOP\",\"index\":0}]}\n\n"))
	}
	return chunks
}

func BenchmarkPIIRestoreCodingSSE_TrailingUnderscore_10k(b *testing.B) {
	reg := NewRegistry(16)
	sess := reg.NewSession("tnt_restore_underscore_10k")
	defer sess.Clear()
	_, _ = MaskText("alice@corp.example", sess)

	for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses, wire.Gemini} {
		chunks := buildTrailingUnderscoreSSEChunks(proto, 10000)
		var total int64
		for _, ch := range chunks {
			total += int64(len(ch))
		}
		b.Run(string(proto), func(b *testing.B) {
			b.SetBytes(total)
			b.ReportAllocs()
			dw := &discardResponseWriter{hdr: make(http.Header)}
			b.ResetTimer()
			for range b.N {
				dw.hdr = make(http.Header)
				rw := NewResponseWriter(dw, proto, sess)
				rw.Header().Set("Content-Type", "text/event-stream")
				rw.WriteHeader(http.StatusOK)
				for _, ch := range chunks {
					if _, err := rw.Write(ch); err != nil {
						b.Fatal(err)
					}
				}
				if err := rw.Finish(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
