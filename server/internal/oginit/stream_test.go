package oginit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
)

func TestFrames(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("0123456789"), maxFrame/5)
	var buf bytes.Buffer
	fw := FrameWriter{W: &buf}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	_ = fw.Close()
	buf.WriteString(`{"ok":true}` + "\n")
	br := bufio.NewReader(&buf)
	got, err := io.ReadAll(&FrameReader{R: br})
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("frames: %d bytes, %v", len(got), err)
	}
	if rest, _ := io.ReadAll(br); string(rest) != `{"ok":true}`+"\n" {
		t.Fatalf("response after the end frame: %q", rest)
	}
	var cut bytes.Buffer
	_, _ = (FrameWriter{W: &cut}).Write([]byte("abc"))
	if _, err := io.ReadAll(&FrameReader{R: &cut}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated stream: %v", err)
	}
}

func TestBufferedFramesAndProtocolBoundary(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("abcdefgh01234567"), (3*maxFrame+12345)/16)
	var wire bytes.Buffer
	fw := NewFrameWriter(&wire)
	for off := 0; off < len(data); off += 4096 {
		end := min(off+4096, len(data))
		if _, err := fw.Write(data[off:end]); err != nil {
			t.Fatal(err)
		}
	}
	if err := fw.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	wire.WriteString(`{"ok":true}` + "\n")

	br := bufio.NewReaderSize(&wire, StreamBufferSize)
	got, err := io.ReadAll(NewFrameReader(br))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("buffered frames mismatch: len=%d want=%d err=%v", len(got), len(data), err)
	}
	if rest, _ := io.ReadAll(br); string(rest) != `{"ok":true}`+"\n" {
		t.Fatalf("trailing response lost: %q", rest)
	}

	bad := []byte{0xff, 0xff, 0xff, 0xff}
	if _, err := io.ReadAll(NewFrameReader(bytes.NewReader(bad))); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("bad frame = %v, want ErrBadFrame", err)
	}
}

func streamServer(t *testing.T, rt *fakeRuntime, ag *fakeAgent) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	s := &Server{Runtime: rt, Agent: ag, Logger: quiet, AllowedUID: 10002, PeerUID: func(net.Conn) (uint32, error) { return 10002, nil }}
	go func() { _ = s.Serve(lis) }()
	return lis.Addr().String()
}

func request(t *testing.T, addr, op string, body func(net.Conn)) (*bufio.Reader, net.Conn) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, _ = conn.Write([]byte(`{"op":"` + op + `"}` + "\n"))
	if body != nil {
		body(conn)
	}
	return bufio.NewReader(conn), conn
}

func response(t *testing.T, br *bufio.Reader) Response {
	t.Helper()
	var r Response
	if err := json.NewDecoder(br).Decode(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPackAndUnpackVolumes(t *testing.T) {
	t.Parallel()
	rt := &fakeRuntime{running: true}
	ag := &fakeAgent{packed: []byte("tar.zst bytes")}
	addr := streamServer(t, rt, ag)

	br, _ := request(t, addr, OpPackVolumes, nil)
	if got, _ := io.ReadAll(&FrameReader{R: br}); len(got) != 0 {
		t.Fatalf("data sent while the runtime runs: %q", got)
	}
	if r := response(t, br); r.OK || !strings.Contains(r.Error, "stop the runtime") {
		t.Fatalf("pack while running: %+v", r)
	}

	br, _ = request(t, addr, OpStopRuntime, nil)
	if r := response(t, br); !r.OK || rt.running {
		t.Fatalf("stop: %+v running=%v", r, rt.running)
	}

	br, _ = request(t, addr, OpPackVolumes, nil)
	got, err := io.ReadAll(&FrameReader{R: br})
	if err != nil || string(got) != "tar.zst bytes" {
		t.Fatalf("pack stream: %q %v", got, err)
	}
	if r := response(t, br); !r.OK {
		t.Fatalf("pack: %+v", r)
	}

	ag.packErr = errors.New("disk read error")
	br, _ = request(t, addr, OpPackVolumes, nil)
	_, _ = io.ReadAll(&FrameReader{R: br})
	if r := response(t, br); r.OK || !strings.Contains(r.Error, "disk read error") {
		t.Fatalf("failed pack: %+v", r)
	}

	br, _ = request(t, addr, OpUnpackVolumes, func(c net.Conn) {
		fw := FrameWriter{W: c}
		_, _ = fw.Write([]byte("archive"))
		_ = fw.Close()
	})
	if r := response(t, br); !r.OK || string(ag.unpacked) != "archive" {
		t.Fatalf("unpack: %+v %q", r, ag.unpacked)
	}

	br, conn := request(t, addr, OpUnpackVolumes, func(c net.Conn) {
		_, _ = (FrameWriter{W: c}).Write([]byte("partial"))
	})
	_ = conn.(*net.TCPConn).CloseWrite()
	if r := response(t, br); r.OK {
		t.Fatalf("truncated unpack succeeded: %+v", r)
	}
}
