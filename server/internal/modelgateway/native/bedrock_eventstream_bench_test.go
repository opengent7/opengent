package native

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"strconv"
	"sync/atomic"
	"testing"
)

func buildBenchEventStreamFrame(msgType, eventType string, payload []byte) []byte {
	var hdr bytes.Buffer
	writeStrHdr := func(name, val string) {
		hdr.WriteByte(byte(len(name))) //nolint:gosec // benchmark fixture header name < 255 bytes
		hdr.WriteString(name)
		hdr.WriteByte(7)
		_ = binary.Write(&hdr, binary.BigEndian, uint16(len(val))) //nolint:gosec // benchmark fixture header value < 65535 bytes
		hdr.WriteString(val)
	}
	writeStrHdr(":message-type", msgType)
	if eventType != "" {
		writeStrHdr(":event-type", eventType)
	}
	hdrBytes := hdr.Bytes()
	totalLen := uint32(12 + len(hdrBytes) + len(payload) + 4) //nolint:gosec // benchmark fixture frame size
	var out bytes.Buffer
	out.Grow(int(totalLen))
	_ = binary.Write(&out, binary.BigEndian, totalLen)
	_ = binary.Write(&out, binary.BigEndian, uint32(len(hdrBytes))) //nolint:gosec // benchmark fixture header size
	preludeCRC := crc32.ChecksumIEEE(out.Bytes()[:8])
	_ = binary.Write(&out, binary.BigEndian, preludeCRC)
	out.Write(hdrBytes)
	out.Write(payload)
	msgCRC := crc32.ChecksumIEEE(out.Bytes())
	_ = binary.Write(&out, binary.BigEndian, msgCRC)
	return out.Bytes()
}

func buildBenchBedrockConverseFrames(chunks int) ([][]byte, []byte) {
	frames := make([][]byte, 0, chunks+3)
	frames = append(frames, buildBenchEventStreamFrame("event", "messageStart", []byte(`{"role":"assistant"}`)))
	for i := range chunks {
		payload := []byte(`{"contentBlockIndex":0,"delta":{"text":"token_` + strconv.Itoa(i) + ` hello world from bedrock converse "}}`)
		frames = append(frames, buildBenchEventStreamFrame("event", "contentBlockDelta", payload))
	}
	frames = append(frames,
		buildBenchEventStreamFrame("event", "messageStop", []byte(`{"stopReason":"end_turn"}`)),
		buildBenchEventStreamFrame("event", "metadata", []byte(`{"usage":{"inputTokens":128,"outputTokens":5000,"cacheReadInputTokens":32}}`)),
	)
	var flat bytes.Buffer
	for _, f := range frames {
		flat.Write(f)
	}
	return frames, flat.Bytes()
}

func buildBenchBedrockAnthropicFrames(chunks int) ([][]byte, []byte) {
	frames := make([][]byte, 0, chunks+3)
	wrap := func(raw string) []byte {
		ev, _ := json.Marshal(map[string]string{
			"bytes": base64.StdEncoding.EncodeToString([]byte(raw)),
		})
		return buildBenchEventStreamFrame("event", "chunk", ev)
	}
	frames = append(frames, wrap(`{"type":"message_start","message":{"id":"msg_bench","usage":{"input_tokens":128}}}`))
	for i := range chunks {
		frames = append(frames, wrap(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"token_`+strconv.Itoa(i)+` hello world "}}`))
	}
	frames = append(frames,
		wrap(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5000}}`),
		wrap(`{"type":"message_stop"}`),
	)
	var flat bytes.Buffer
	for _, f := range frames {
		flat.Write(f)
	}
	return frames, flat.Bytes()
}

type benchFrameReadCloser struct {
	frames     [][]byte
	idx        int
	off        int
	framesRead *atomic.Int64
}

func (r *benchFrameReadCloser) Read(p []byte) (int, error) {
	if r.idx >= len(r.frames) {
		return 0, io.EOF
	}
	if r.off == 0 && r.framesRead != nil {
		r.framesRead.Add(1)
	}
	cur := r.frames[r.idx]
	n := copy(p, cur[r.off:])
	r.off += n
	if r.off >= len(cur) {
		r.idx++
		r.off = 0
	}
	return n, nil
}

func (r *benchFrameReadCloser) Close() error { return nil }

type plainDiscardWriter struct{}

func (plainDiscardWriter) Write(p []byte) (int, error) { return len(p), nil }

func measureExpectedStreamLen(b *testing.B, mk func() io.ReadCloser) int64 {
	b.Helper()
	r := mk()
	n, err := io.Copy(plainDiscardWriter{}, r)
	_ = r.Close()
	if err != nil || n == 0 {
		b.Fatalf("expected length probe failed: n=%d err=%v", n, err)
	}
	return n
}

func BenchmarkBedrockEventStream(b *testing.B) {
	const numChunks = 5000
	converseFrames, converseFlat := buildBenchBedrockConverseFrames(numChunks)
	anthropicFrames, anthropicFlat := buildBenchBedrockAnthropicFrames(numChunks)
	wantConverseBytes := measureExpectedStreamLen(b, func() io.ReadCloser {
		return newBedrockConverseSSEReader(io.NopCloser(bytes.NewReader(converseFlat)), "amazon.nova-pro-v1:0")
	})
	wantAnthropicBytes := measureExpectedStreamLen(b, func() io.ReadCloser {
		return newBedrockEventStreamSSEReader(io.NopCloser(bytes.NewReader(anthropicFlat)))
	})

	b.Run("BedrockConverseSSE_5000Chunks", func(b *testing.B) {
		buf := make([]byte, copyChunk)
		var src bytes.Reader
		b.SetBytes(int64(len(converseFlat)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			src.Reset(converseFlat)
			r := newBedrockConverseSSEReader(io.NopCloser(&src), "amazon.nova-pro-v1:0")
			n, err := io.CopyBuffer(plainDiscardWriter{}, r, buf)
			_ = r.Close()
			if err != nil || n != wantConverseBytes {
				b.Fatalf("copy failed: n=%d want=%d err=%v", n, wantConverseBytes, err)
			}
		}
	})

	b.Run("BedrockAnthropicEventStreamSSE_5000Chunks", func(b *testing.B) {
		buf := make([]byte, copyChunk)
		var src bytes.Reader
		b.SetBytes(int64(len(anthropicFlat)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			src.Reset(anthropicFlat)
			r := newBedrockEventStreamSSEReader(io.NopCloser(&src))
			n, err := io.CopyBuffer(plainDiscardWriter{}, r, buf)
			_ = r.Close()
			if err != nil || n != wantAnthropicBytes {
				b.Fatalf("copy failed: n=%d want=%d err=%v", n, wantAnthropicBytes, err)
			}
		}
	})

	b.Run("BedrockConverseSSE_DroppedAfter1Chunk", func(b *testing.B) {
		var readBuf [256]byte
		var totalFrames atomic.Int64
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			src := &benchFrameReadCloser{frames: converseFrames, framesRead: &totalFrames}
			r := newBedrockConverseSSEReader(src, "amazon.nova-pro-v1:0")
			n, err := r.Read(readBuf[:])
			_ = r.Close()
			if err != nil || n == 0 {
				b.Fatalf("first read failed: n=%d err=%v", n, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(totalFrames.Load())/float64(b.N), "frames/op")
	})

	b.Run("BedrockAnthropicEventStreamSSE_DroppedAfter1Chunk", func(b *testing.B) {
		var readBuf [256]byte
		var totalFrames atomic.Int64
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			src := &benchFrameReadCloser{frames: anthropicFrames, framesRead: &totalFrames}
			r := newBedrockEventStreamSSEReader(src)
			n, err := r.Read(readBuf[:])
			_ = r.Close()
			if err != nil || n == 0 {
				b.Fatalf("first read failed: n=%d err=%v", n, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(totalFrames.Load())/float64(b.N), "frames/op")
	})

	b.Run("BedrockConverseSSE_Fragmented64B", func(b *testing.B) {
		var smallBuf [64]byte
		var src bytes.Reader
		b.SetBytes(int64(len(converseFlat)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			src.Reset(converseFlat)
			r := newBedrockConverseSSEReader(io.NopCloser(&src), "amazon.nova-pro-v1:0")
			total := 0
			for {
				n, err := r.Read(smallBuf[:])
				total += n
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					b.Fatalf("fragmented read failed: %v", err)
				}
			}
			_ = r.Close()
			if int64(total) != wantConverseBytes {
				b.Fatalf("fragmented output mismatch: got=%d want=%d", total, wantConverseBytes)
			}
		}
	})

	b.Run("BedrockAnthropicEventStreamSSE_Fragmented64B", func(b *testing.B) {
		var smallBuf [64]byte
		var src bytes.Reader
		b.SetBytes(int64(len(anthropicFlat)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			src.Reset(anthropicFlat)
			r := newBedrockEventStreamSSEReader(io.NopCloser(&src))
			total := 0
			for {
				n, err := r.Read(smallBuf[:])
				total += n
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					b.Fatalf("fragmented read failed: %v", err)
				}
			}
			_ = r.Close()
			if int64(total) != wantAnthropicBytes {
				b.Fatalf("fragmented output mismatch: got=%d want=%d", total, wantAnthropicBytes)
			}
		}
	})

	badCRC := append([]byte(nil), converseFrames[0]...)
	badCRC[len(badCRC)-1] ^= 0xff

	var oversized [16]byte
	binary.BigEndian.PutUint32(oversized[0:4], (16<<20)+1)
	binary.BigEndian.PutUint32(oversized[4:8], 0)
	binary.BigEndian.PutUint32(oversized[8:12], crc32.ChecksumIEEE(oversized[0:8]))

	b.Run("BedrockConverseSSE_MalformedCRC", func(b *testing.B) {
		var buf [256]byte
		var src bytes.Reader
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			src.Reset(badCRC)
			r := newBedrockConverseSSEReader(io.NopCloser(&src), "amazon.nova-pro-v1:0")
			_, err := r.Read(buf[:])
			_ = r.Close()
			if err == nil {
				b.Fatal("expected CRC error")
			}
		}
	})

	b.Run("BedrockConverseSSE_OversizedFrame", func(b *testing.B) {
		var buf [256]byte
		var src bytes.Reader
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			src.Reset(oversized[:])
			r := newBedrockConverseSSEReader(io.NopCloser(&src), "amazon.nova-pro-v1:0")
			_, err := r.Read(buf[:])
			_ = r.Close()
			if err == nil {
				b.Fatal("expected oversized frame error")
			}
		}
	})
}
