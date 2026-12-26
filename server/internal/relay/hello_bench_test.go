package relay

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

type sliceConn struct {
	data      []byte
	pos       int
	chunkSize int
}

func (c *sliceConn) reset(data []byte, chunkSize int) {
	c.data = data
	c.pos = 0
	c.chunkSize = chunkSize
}

func (c *sliceConn) Read(p []byte) (int, error) {
	if c.pos >= len(c.data) {
		return 0, io.EOF
	}
	rem := c.data[c.pos:]
	if c.chunkSize > 0 && len(rem) > c.chunkSize {
		rem = rem[:c.chunkSize]
	}
	n := copy(p, rem)
	c.pos += n
	return n, nil
}

func (*sliceConn) Write([]byte) (int, error)        { return 0, io.ErrClosedPipe }
func (*sliceConn) Close() error                     { return nil }
func (*sliceConn) LocalAddr() net.Addr              { return dummyAddr{} }
func (*sliceConn) RemoteAddr() net.Addr             { return dummyAddr{} }
func (*sliceConn) SetDeadline(time.Time) error      { return nil }
func (*sliceConn) SetReadDeadline(time.Time) error  { return nil }
func (*sliceConn) SetWriteDeadline(time.Time) error { return nil }

type dummyAddr struct{}

func (dummyAddr) Network() string { return "tcp" }
func (dummyAddr) String() string  { return "127.0.0.1:0" }

func captureClientHelloBytes(tb testing.TB, cfg *tls.Config) []byte {
	tb.Helper()
	client, server := net.Pipe()
	rec := &recordingConn{Conn: client}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = tls.Client(rec, cfg).Handshake()
	}()
	_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, raw, err := readClientHello(server, 16*1024)
	_ = server.Close()
	_ = client.Close()
	<-done
	if err != nil {
		tb.Fatal(err)
	}
	return raw
}

func splitIntoTLSRecords(raw []byte, fragSize int) []byte {
	if len(raw) < 5 {
		return raw
	}
	contentType := raw[0]
	verHi, verLo := raw[1], raw[2]
	payload := raw[5:]
	out := make([]byte, 0, len(raw)+32)
	for len(payload) > 0 {
		n := min(len(payload), fragSize)
		out = append(out, contentType, verHi, verLo, byte(n>>8), byte(n)) //nolint:gosec // test TLS record length fits in uint16
		out = append(out, payload[:n]...)
		payload = payload[n:]
	}
	return out
}

func BenchmarkReadClientHello(b *testing.B) {
	validRaw := captureClientHelloBytes(b, clientConfig(testServerName, "h2"))
	mismatchRaw := captureClientHelloBytes(b, clientConfig("evil.example.com", "h2"))
	garbageRaw := []byte("GET / HTTP/1.1\r\nHost: tunnel.example.com\r\nUser-Agent: probe\r\n\r\n")
	fragmentedRaw := splitIntoTLSRecords(validRaw, 37)

	cases := []struct {
		name      string
		raw       []byte
		chunkSize int
		wantCheck error
		wantParse error
	}{
		{"valid_tls13_h2", validRaw, 0, nil, nil},
		{"sni_mismatch", mismatchRaw, 0, errSNIMismatch, nil},
		{"non_tls_garbage", garbageRaw, 0, nil, errBadHello},
		{"fragmented_multi_record", fragmentedRaw, 19, nil, nil},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			var conn sliceConn
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				conn.reset(tc.raw, tc.chunkSize)
				info, rawBuf, err := readClientHelloPooled(&conn, 16*1024)
				if tc.wantParse != nil {
					if !errors.Is(err, tc.wantParse) {
						b.Fatalf("parse err = %v, want %v", err, tc.wantParse)
					}
					continue
				}
				if err != nil {
					b.Fatalf("unexpected parse err: %v", err)
				}
				cerr := info.check(testServerName, true)
				rawBuf.release()
				if !errors.Is(cerr, tc.wantCheck) {
					b.Fatalf("check err = %v, want %v", cerr, tc.wantCheck)
				}
			}
		})
	}
}
