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
	data := bytes.Repeat([]byte("0123456789"), maxFrame/5) // 两帧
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
	// 没有结束帧的流是截断。
	var cut bytes.Buffer
	_, _ = (FrameWriter{W: &cut}).Write([]byte("abc"))
	if _, err := io.ReadAll(&FrameReader{R: &cut}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated stream: %v", err)
	}
}

// streamServer 启动只接受 og-runtime 的 init.sock（TCP 代替 Unix 套接字）。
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
	rt := &fakeRuntime{running: true}
	ag := &fakeAgent{packed: []byte("tar.zst bytes")}
	addr := streamServer(t, rt, ag)

	// T3 仍在运行时拒绝打包（数据库 WAL 未合并）。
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

	// 打包中途失败：流照常以结束帧收尾，响应给出错误。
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

	// 被截断的流（没有结束帧）不能当作成功。
	br, conn := request(t, addr, OpUnpackVolumes, func(c net.Conn) {
		_, _ = (FrameWriter{W: c}).Write([]byte("partial"))
	})
	_ = conn.(*net.TCPConn).CloseWrite()
	if r := response(t, br); r.OK {
		t.Fatalf("truncated unpack succeeded: %+v", r)
	}
}
