package eval

import (
	"strings"
	"testing"
)

func makeBenchmarkCleanPayload(size int) string {
	const chunk = `{"role":"assistant","content":"The task-12345678901234 build completed cleanly. Status: ok_ready, body_bytes=4096, base_branch=main, bearing=north, key_count=12, header=X-Request-ID: abcdef1234567890."}` + "\n"
	var b strings.Builder
	b.Grow(size + len(chunk))
	for b.Len() < size {
		b.WriteString(chunk)
	}
	return b.String()[:size]
}

func makeBenchmarkDirtyPayload(size int) string {
	clean := makeBenchmarkCleanPayload(size)
	const secret = " Authorization: Bearer secret_token_value_1234567890 and sk-proj-SYNTHETIC1234567890ABC "
	mid := len(clean) / 2
	return clean[:mid] + secret + clean[mid:]
}

func BenchmarkScrubEvalPayloadSecrets_Clean64KB(b *testing.B) {
	payload := makeBenchmarkCleanPayload(64 << 10)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for b.Loop() {
		out := ScrubEvalPayloadSecrets(payload)
		if len(out) != len(payload) {
			b.Fatalf("unexpected length: %d", len(out))
		}
	}
}

func BenchmarkScrubEvalPayloadSecrets_Dirty64KB(b *testing.B) {
	payload := makeBenchmarkDirtyPayload(64 << 10)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for b.Loop() {
		out := ScrubEvalPayloadSecrets(payload)
		if out == payload {
			b.Fatal("expected secret to be scrubbed")
		}
	}
}

func BenchmarkScanSecretsForFixture_Clean64KB(b *testing.B) {
	chunk := makeBenchmarkCleanPayload(4 << 10)
	turns := make([]RecordedFixtureTurn, 8)
	for i := range turns {
		turns[i] = RecordedFixtureTurn{
			Index:        i,
			RequestBody:  chunk,
			ResponseBody: chunk,
		}
	}
	b.SetBytes(64 << 10)
	b.ReportAllocs()
	for b.Loop() {
		findings := ScanSecretsForFixture(turns)
		if len(findings) != 0 {
			b.Fatalf("expected 0 findings, got %d", len(findings))
		}
	}
}
