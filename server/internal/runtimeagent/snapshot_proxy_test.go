package runtimeagent

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// connectOnlyProxy 与出站代理一样只接受 HTTP CONNECT：其他请求回 405 并关闭连接。
type connectOnlyProxy struct {
	mu       sync.Mutex
	connects []string
	others   int
}

func (p *connectOnlyProxy) serve(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.handle(c)
		}
	}()
	return ln.Addr().String()
}

func (p *connectOnlyProxy) handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	if req.Method != http.MethodConnect {
		p.mu.Lock()
		p.others++
		p.mu.Unlock()
		_, _ = io.WriteString(c, "HTTP/1.1 405 Method Not Allowed\r\nConnection: close\r\n\r\n")
		return
	}
	p.mu.Lock()
	p.connects = append(p.connects, req.Host)
	p.mu.Unlock()
	up, err := net.Dial("tcp", req.Host)
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer func() { _ = up.Close() }()
	_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
	go func() { _, _ = io.Copy(up, br) }()
	_, _ = io.Copy(c, up)
}

// TestPutSegmentTunnelsHTTPObjectStoreThroughConnect：http:// 的对象存储（例如本地 Silo / MinIO）也经出站代理的
// CONNECT 隧道上传；按转发代理发送绝对 URI 会被出站代理拒绝。
func TestPutSegmentTunnelsHTTPObjectStoreThroughConnect(t *testing.T) {
	var got int
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.ContentLength <= 0 {
			w.WriteHeader(http.StatusLengthRequired)
			return
		}
		b, _ := io.ReadAll(r.Body)
		got = len(b)
	}))
	defer store.Close()
	proxy := &connectOnlyProxy{}
	addr := proxy.serve(t)
	a := &Agent{cfg: Config{EgressProxy: "http://" + addr}}
	data := []byte(strings.Repeat("x", 3<<20))
	if err := a.putSegment(context.Background(), store.URL+"/bucket/key?X-Amz-Signature=s", data); err != nil {
		t.Fatalf("putSegment: %v", err)
	}
	if got != len(data) {
		t.Fatalf("object store received %d bytes, want %d", got, len(data))
	}
	proxy.mu.Lock()
	defer proxy.mu.Unlock()
	if proxy.others != 0 || len(proxy.connects) != 1 || proxy.connects[0] != strings.TrimPrefix(store.URL, "http://") {
		t.Fatalf("proxy saw connects %v and %d other requests", proxy.connects, proxy.others)
	}
}
