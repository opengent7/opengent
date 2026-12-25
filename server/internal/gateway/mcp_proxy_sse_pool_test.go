package gateway

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
)

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDecodeSSEBodyGzipPoolBadConditionsAndConcurrency(t *testing.T) {
	good1 := []byte("event: endpoint\ndata: /messages?id=1\n\n")
	good2 := []byte("event: message\ndata: {\"ok\":true}\n\n")
	gz1 := gzipBytes(t, good1)
	gz2 := gzipBytes(t, good2)

	t.Run("corrupted_header_does_not_poison_pool", func(t *testing.T) {
		r1 := &http.Response{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: io.NopCloser(bytes.NewReader(gz1))}
		rc1, err := decodeSSEBody(r1)
		if err != nil {
			t.Fatalf("prime decodeSSEBody: %v", err)
		}
		got1, err := io.ReadAll(rc1)
		if err != nil || !bytes.Equal(got1, good1) {
			t.Fatalf("prime read: got=%q err=%v", got1, err)
		}
		if err := rc1.Close(); err != nil {
			t.Fatalf("prime close: %v", err)
		}
		if err := rc1.Close(); err != nil {
			t.Fatalf("double close: %v", err)
		}

		badResp := &http.Response{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: io.NopCloser(bytes.NewReader([]byte("not-a-gzip-stream")))}
		if _, err := decodeSSEBody(badResp); !errors.Is(err, errUnsupportedSSEEncoding) {
			t.Fatalf("expected errUnsupportedSSEEncoding on corrupt header, got %v", err)
		}

		r2 := &http.Response{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: io.NopCloser(bytes.NewReader(gz2))}
		rc2, err := decodeSSEBody(r2)
		if err != nil {
			t.Fatalf("post-corrupt decodeSSEBody: %v", err)
		}
		got2, err := io.ReadAll(rc2)
		if err != nil || !bytes.Equal(got2, good2) {
			t.Fatalf("post-corrupt read: got=%q err=%v", got2, err)
		}
		if err := rc2.Close(); err != nil {
			t.Fatalf("post-corrupt close: %v", err)
		}
	})

	t.Run("truncated_and_bad_crc_body_drops_reader_from_pool", func(t *testing.T) {
		trunc := gz1[:len(gz1)-6]
		rTrunc := &http.Response{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: io.NopCloser(bytes.NewReader(trunc))}
		rc, err := decodeSSEBody(rTrunc)
		if err != nil {
			t.Fatalf("decodeSSEBody(truncated header should succeed): %v", err)
		}
		if _, err := io.ReadAll(rc); err == nil {
			t.Fatal("expected error reading truncated gzip stream")
		}
		_ = rc.Close()

		badCRC := bytes.Clone(gz1)
		badCRC[len(badCRC)-5] ^= 0xff
		rCRC := &http.Response{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: io.NopCloser(bytes.NewReader(badCRC))}
		rcCRC, err := decodeSSEBody(rCRC)
		if err != nil {
			t.Fatalf("decodeSSEBody(bad crc): %v", err)
		}
		if _, err := io.ReadAll(rcCRC); err == nil {
			t.Fatal("expected checksum error on bad CRC gzip stream")
		}
		_ = rcCRC.Close()

		rOK := &http.Response{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: io.NopCloser(bytes.NewReader(gz2))}
		rcOK, err := decodeSSEBody(rOK)
		if err != nil {
			t.Fatalf("post-error decodeSSEBody: %v", err)
		}
		got, err := io.ReadAll(rcOK)
		if err != nil || !bytes.Equal(got, good2) {
			t.Fatalf("post-error read: got=%q err=%v", got, err)
		}
		if err := rcOK.Close(); err != nil {
			t.Fatalf("post-error close: %v", err)
		}
	})

	t.Run("concurrent_pool_reuse_race", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := range 16 {
			payload := fmt.Appendf(nil, "event: message\ndata: {\"worker\":%d,\"text\":\"%s\"}\n\n", i, bytes.Repeat([]byte{'a' + byte(i)}, 512))
			compressed := gzipBytes(t, payload)
			wg.Add(1)
			go func() {
				defer wg.Done()
				for iter := range 30 {
					if iter%7 == 0 {
						bad := &http.Response{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: io.NopCloser(bytes.NewReader([]byte{0x1f, 0x8b, 0x00, 0x00}))}
						_, _ = decodeSSEBody(bad)
						continue
					}
					resp := &http.Response{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: io.NopCloser(bytes.NewReader(compressed))}
					rc, err := decodeSSEBody(resp)
					if err != nil {
						t.Errorf("decodeSSEBody: %v", err)
						return
					}
					got, err := io.ReadAll(rc)
					if err != nil || !bytes.Equal(got, payload) {
						t.Errorf("worker %d mismatch: err=%v len=%d want=%d", i, err, len(got), len(payload))
						_ = rc.Close()
						return
					}
					if err := rc.Close(); err != nil {
						t.Errorf("close: %v", err)
						return
					}
				}
			}()
		}
		wg.Wait()
	})
}
