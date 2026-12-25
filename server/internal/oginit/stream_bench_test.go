package oginit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"testing"
)

type streamBenchAgent struct {
	fakeAgent
	payload []byte
}

func (a *streamBenchAgent) PackVolumes(_ context.Context, w io.Writer, _ int) error {
	const step = 4096
	for off := 0; off < len(a.payload); off += step {
		end := min(off+step, len(a.payload))
		if _, err := w.Write(a.payload[off:end]); err != nil {
			return err
		}
	}
	return nil
}

func (a *streamBenchAgent) UnpackVolumes(_ context.Context, r io.Reader, _ int) error {
	_, err := io.Copy(io.Discard, r)
	return err
}

func BenchmarkFramedIPCThroughput(b *testing.B) {
	const payloadSize = 16 << 20
	payload := bytes.Repeat([]byte("opengent-framed-ipc-bench-012345"), payloadSize/32)
	sockPath := filepath.Join(b.TempDir(), "init.sock")
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = lis.Close() })
	ag := &streamBenchAgent{payload: payload}
	srv := &Server{
		Runtime:    &fakeRuntime{running: false},
		Agent:      ag,
		Logger:     quiet,
		AllowedUID: 10002,
		PeerUID:    func(net.Conn) (uint32, error) { return 10002, nil },
	}
	go func() { _ = srv.Serve(lis) }()

	b.Run("PackVolumes_ServerStream", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(payloadSize)
		b.ResetTimer()
		for range b.N {
			conn, err := net.Dial("unix", sockPath)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := conn.Write([]byte(`{"op":"pack_volumes"}` + "\n")); err != nil {
				_ = conn.Close()
				b.Fatal(err)
			}
			br := bufio.NewReader(conn)
			n, err := io.Copy(io.Discard, &FrameReader{R: br})
			if err != nil || n != payloadSize {
				_ = conn.Close()
				b.Fatalf("pack read n=%d err=%v", n, err)
			}
			var resp Response
			if err := json.NewDecoder(br).Decode(&resp); err != nil || !resp.OK {
				_ = conn.Close()
				b.Fatalf("pack resp=%+v err=%v", resp, err)
			}
			_ = conn.Close()
		}
	})

	b.Run("UnpackVolumes_ServerStream", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(payloadSize)
		b.ResetTimer()
		for range b.N {
			conn, err := net.Dial("unix", sockPath)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := conn.Write([]byte(`{"op":"unpack_volumes"}` + "\n")); err != nil {
				_ = conn.Close()
				b.Fatal(err)
			}
			fw := FrameWriter{W: conn}
			const step = 4096
			for off := 0; off < len(payload); off += step {
				end := min(off+step, len(payload))
				if _, err := fw.Write(payload[off:end]); err != nil {
					_ = conn.Close()
					b.Fatal(err)
				}
			}
			if err := fw.Close(); err != nil {
				_ = conn.Close()
				b.Fatal(err)
			}
			var resp Response
			if err := json.NewDecoder(conn).Decode(&resp); err != nil || !resp.OK {
				_ = conn.Close()
				b.Fatalf("unpack resp=%+v err=%v", resp, err)
			}
			_ = conn.Close()
		}
	})

	b.Run("UnpackVolumes_BufferedClientAndServer", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(payloadSize)
		b.ResetTimer()
		for range b.N {
			conn, err := net.Dial("unix", sockPath)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := conn.Write([]byte(`{"op":"unpack_volumes"}` + "\n")); err != nil {
				_ = conn.Close()
				b.Fatal(err)
			}
			fw := NewFrameWriter(conn)
			const step = 4096
			for off := 0; off < len(payload); off += step {
				end := min(off+step, len(payload))
				if _, err := fw.Write(payload[off:end]); err != nil {
					_ = conn.Close()
					b.Fatal(err)
				}
			}
			if err := fw.Close(); err != nil {
				_ = conn.Close()
				b.Fatal(err)
			}
			var resp Response
			if err := json.NewDecoder(conn).Decode(&resp); err != nil || !resp.OK {
				_ = conn.Close()
				b.Fatalf("unpack resp=%+v err=%v", resp, err)
			}
			_ = conn.Close()
		}
	})
}
