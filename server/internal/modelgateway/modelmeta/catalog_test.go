package modelmeta

import (
	"bytes"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/modelmeta/codec"
)

func TestSameModel(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"anthropic/claude-sonnet-4.5", "claude-sonnet-4-5"},
		{"claude-opus-5-5-20260801", "claude-opus-5-5"},
		{"vertex/claude-opus-5-5@20260801", "claude-opus-5-5"},
		{"accounts/fireworks/models/deepseek-v4p1", "deepseek-v4-1"},
		{"deepseek-v4-1-flash-260910", "deepseek-v4-1-flash"},
		{"GPT-6 Sol", "gpt-6-sol"},
		{"gpt-4o-2024-08-06", "gpt-4o-2024-08-06"},
		{"deepseek/deepseek-chat:free", "deepseek-chat:free"},
	}
	for _, tc := range cases {
		if got := SameModel(tc.in); got != tc.want {
			t.Errorf("SameModel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBundledCatalogLookup(t *testing.T) {
	provs, models := Stats()
	if provs < 50 || models < 500 {
		t.Fatalf("unexpected bundled catalog size: providers=%d models=%d", provs, models)
	}

	m, ok := Lookup("anthropic", "claude-opus-5")
	if !ok {
		t.Fatal("expected claude-opus-5 in bundled catalog")
	}
	if m.ContextTokens <= 0 || !m.HasPrice || m.InputPerMTok == "" || m.OutputPerMTok == "" {
		t.Fatalf("expected context and price for claude-opus-5, got %+v", m)
	}

	m2, ok := Lookup("openai_compatible", "anthropic/claude-opus-5-20260724")
	if !ok || !m2.HasPrice {
		t.Fatalf("expected SameModel lookup for prefixed+dated model, got ok=%v meta=%+v", ok, m2)
	}

	if _, ok := Lookup("openai", "totally-nonexistent-model-xyz-9999"); ok {
		t.Fatal("expected unknown model to return false")
	}
}

func TestBundledBinaryMatchesSourceAndIsDeterministic(t *testing.T) {
	src, err := os.ReadFile("bundled/api.json.gz")
	if err != nil {
		t.Fatalf("read bundled/api.json.gz: %v", err)
	}
	compiled1, err := codec.CompileJSONGzip(src)
	if err != nil {
		t.Fatalf("CompileJSONGzip(1): %v", err)
	}
	compiled2, err := codec.CompileJSONGzip(src)
	if err != nil {
		t.Fatalf("CompileJSONGzip(2): %v", err)
	}
	if !bytes.Equal(compiled1, compiled2) {
		t.Fatal("CompileJSONGzip is not deterministic across runs")
	}
	if !bytes.Equal(compiled1, bundledGzip) {
		t.Fatalf("bundled/catalog.bin.gz is out of sync with bundled/api.json.gz (run make gen); embedded=%d bytes compiled=%d bytes", len(bundledGzip), len(compiled1))
	}
}

func TestBuildIndexFallbackOnInvalidGzip(t *testing.T) {
	for _, raw := range [][]byte{nil, {}, []byte("not-gzip")} {
		fallback := buildIndex(raw)
		if fallback == nil {
			t.Fatal("buildIndex returned nil")
		}
		if p, m := fallback.Stats(); p != 0 || m != 0 {
			t.Fatalf("expected zero stats on fallback index, got (%d,%d)", p, m)
		}
		if _, ok := fallback.Lookup("anthropic", "claude-opus-5"); ok {
			t.Fatal("expected lookup miss on fallback empty index")
		}
	}
}

func TestConcurrentFirstLookupStorm(t *testing.T) {
	const goroutines = 64

	var (
		localOnce  sync.Once
		localInst  *codec.Index
		buildCalls atomic.Int32
	)
	localLoad := func() *codec.Index {
		localOnce.Do(func() {
			buildCalls.Add(1)
			localInst = buildIndex(bundledGzip)
		})
		return localInst
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan string, goroutines*2)

	for i := range goroutines {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start

			idx := localLoad()
			m, ok := idx.Lookup("anthropic", "claude-opus-5")
			if !ok || m.ID != "claude-opus-5" || !m.HasPrice {
				errs <- "local storm lookup failed"
				return
			}
			gm, gok := Lookup("anthropic", "claude-opus-5")
			if !gok || gm != m {
				errs <- "global lookup mismatch"
				return
			}
			if id%2 == 0 {
				p, cnt := Stats()
				ip, icnt := idx.Stats()
				if p != ip || cnt != icnt {
					errs <- "stats mismatch"
				}
			}
		}(i)
	}

	close(start)
	wg.Wait()
	close(errs)

	for msg := range errs {
		t.Fatal(msg)
	}
	if got := buildCalls.Load(); got != 1 {
		t.Fatalf("expected sync.Once loader to run once, ran %d times", got)
	}
}

func BenchmarkBuildIndex(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		idx := buildIndex(bundledGzip)
		if _, models := idx.Stats(); models == 0 {
			b.Fatal("empty index")
		}
	}
}

func BenchmarkLookupExact(b *testing.B) {
	_ = loadIndex()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m, ok := Lookup("anthropic", "claude-opus-5")
		if !ok || m.ID == "" {
			b.Fatal("unexpected miss")
		}
	}
}

func BenchmarkLookupSameModel(b *testing.B) {
	_ = loadIndex()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m, ok := Lookup("openai_compatible", "anthropic/claude-opus-5-20260724")
		if !ok || m.ID == "" {
			b.Fatal("unexpected miss")
		}
	}
}

func BenchmarkLookupMiss(b *testing.B) {
	_ = loadIndex()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, ok := Lookup("openai", "totally-nonexistent-model-xyz-9999"); ok {
			b.Fatal("unexpected hit")
		}
	}
}
