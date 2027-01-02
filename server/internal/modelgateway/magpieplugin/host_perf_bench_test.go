package magpieplugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type benchNopWriteCloser struct {
	err     error
	written atomic.Int64
}

func (w *benchNopWriteCloser) Write(p []byte) (int, error) {
	w.written.Add(int64(len(p)))
	if w.err != nil {
		return 0, w.err
	}
	return len(p), nil
}

func (w *benchNopWriteCloser) Close() error { return nil }

func buildChunkFramesNDJSON(id string, chunkCount int, rawChunk []byte) []byte {
	encoded := base64.StdEncoding.EncodeToString(rawChunk)
	line := `{"id":"` + id + `","event":"chunk","data":"` + encoded + `"}` + "\n"
	var buf bytes.Buffer
	buf.Grow(len(line) * chunkCount)
	for range chunkCount {
		buf.WriteString(line)
	}
	return buf.Bytes()
}

func runReadLoopDispatchBench(b *testing.B, chunkCount int, rawChunk []byte, contend bool) {
	b.Helper()
	const fetchID = "f_bench_stream_01"
	ndjson := buildChunkFramesNDJSON(fetchID, chunkCount, rawChunk)
	b.SetBytes(int64(len(ndjson)))
	b.ReportAllocs()

	var totalWaitNS atomic.Int64
	var totalWaitOps atomic.Int64
	var maxWaitNS atomic.Int64

	b.ResetTimer()
	for range b.N {
		pr, pw := io.Pipe()
		pf := &pendingFetch{
			headCh:   make(chan rpcFrame, 1),
			headSent: true,
			chunks:   make(chan []byte, chunkCount),
			abortCh:  make(chan struct{}),
			pw:       pw,
		}
		p := &pluginProc{
			stdin:   &benchNopWriteCloser{},
			calls:   make(map[string]*pendingCall),
			fetches: map[string]*pendingFetch{fetchID: pf},
			done:    make(chan struct{}),
		}

		var drainWG sync.WaitGroup
		drainWG.Add(1)
		var drainedBytes atomic.Int64
		go func() {
			defer drainWG.Done()
			for ch := range pf.chunks {
				drainedBytes.Add(int64(len(ch)))
			}
		}()

		var stopContend atomic.Bool
		var contendWG sync.WaitGroup
		if contend {
			contendWG.Add(1)
			go func() {
				defer contendWG.Done()
				for !stopContend.Load() {
					start := time.Now()
					p.mu.Lock()
					p.lastUsed = start.UnixNano()
					p.mu.Unlock()
					d := time.Since(start).Nanoseconds()
					totalWaitNS.Add(d)
					totalWaitOps.Add(1)
					for {
						cur := maxWaitNS.Load()
						if d <= cur || maxWaitNS.CompareAndSwap(cur, d) {
							break
						}
					}
					runtime.Gosched()
				}
			}()
		}

		p.readLoop(io.NopCloser(bytes.NewReader(ndjson)))
		stopContend.Store(true)
		contendWG.Wait()
		drainWG.Wait()
		_ = pr.Close()

		want := int64(chunkCount) * int64(len(rawChunk))
		if drainedBytes.Load() != want {
			b.Fatalf("drained %d bytes, want %d", drainedBytes.Load(), want)
		}
	}
	b.StopTimer()
	if contend {
		ops := totalWaitOps.Load()
		if ops > 0 {
			b.ReportMetric(float64(totalWaitNS.Load())/float64(ops), "mu_wait_ns/op")
		}
		b.ReportMetric(float64(maxWaitNS.Load()), "mu_wait_max_ns")
	}
}

func BenchmarkPerf10WHPluginProc_ReadLoopDispatch_10kSSEChunks(b *testing.B) {
	sseChunk := []byte(`data: {"id":"chatcmpl-10wh","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hello world token stream payload"}}],"usage":null}` + "\n\n")
	large64K := bytes.Repeat([]byte("a"), 64<<10)
	large1M := bytes.Repeat([]byte("b"), 1<<20)

	b.Run("10kSSE_Contended", func(b *testing.B) {
		runReadLoopDispatchBench(b, 10000, sseChunk, true)
	})
	b.Run("10kSSE_Uncontended", func(b *testing.B) {
		runReadLoopDispatchBench(b, 10000, sseChunk, false)
	})
	b.Run("64KBx64_Contended", func(b *testing.B) {
		runReadLoopDispatchBench(b, 64, large64K, true)
	})
	b.Run("1MBx8_Contended", func(b *testing.B) {
		runReadLoopDispatchBench(b, 8, large1M, true)
	})
}

func BenchmarkPerf10WHPluginProc_EncodeFetch_2MB(b *testing.B) {
	errStop := errors.New("bench stop after encode")
	body2MB := bytes.Repeat([]byte(`{"role":"user","content":"prompt-payload-0123456789abcdef"}`), (2<<20)/60)
	authJSON := json.RawMessage(`{"type":"oauth","access":"tok_secret_bench_0123456789abcdef","refresh":"ref_secret_bench_0123456789abcdef","expires":1999999999000,"accountId":"bench@example.com"}`)
	req := FetchRequest{
		TenantID:       "ten_bench",
		Spec:           "opencode-fixture-auth",
		ExpectedDigest: "sha256:0000000000000000000000000000000000000000000000000000000000000000",
		ProviderID:     "fixture-vendor",
		AccountKey:     "acc_bench_01",
		Model:          "fixture-pro",
		NPM:            "@ai-sdk/openai-compatible",
		URL:            "https://magpie-plugin.opengent.invalid/v1/chat/completions",
		Method:         http.MethodPost,
		Headers: map[string]string{
			"Content-Type":    "application/json",
			"Accept":          "text/event-stream",
			"X-OpenGent-Mode": "platform",
		},
		Body:      body2MB,
		AuthJSON:  authJSON,
		Options:   map[string]bool{"free_only": false, "fast": true},
		SessionID: "sess_bench_01",
	}

	b.SetBytes(int64(len(body2MB)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		stdin := &benchNopWriteCloser{err: errStop}
		p := &pluginProc{
			stdin:   stdin,
			calls:   make(map[string]*pendingCall),
			fetches: make(map[string]*pendingFetch),
			done:    make(chan struct{}),
		}
		_, err := p.fetch(context.Background(), req)
		if !errors.Is(err, errStop) {
			b.Fatalf("fetch err = %v, want %v", err, errStop)
		}
		if stdin.written.Load() <= int64(len(body2MB)) {
			b.Fatalf("written = %d, want > %d", stdin.written.Load(), len(body2MB))
		}
	}
}
