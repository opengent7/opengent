package runtimeagent

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// connectOnlyProxy 与出站代理一样只接受 HTTP CONNECT：其他请求回 405 并关闭连接。
type connectOnlyProxy struct {
	mu       sync.Mutex
	connects []string
	others   int
	// refuse 是先拒绝的 CONNECT 次数（403，模拟出站策略尚未下发）；小于 0 表示一直拒绝。
	refuse int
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
	refused := p.refuse != 0
	if p.refuse > 0 {
		p.refuse--
	}
	p.mu.Unlock()
	if refused {
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
		return
	}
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

// TestPutSegmentRetriesWhileEgressPolicyIsPending：实例刚连上隧道时出站策略还没下发，代理先拒绝 CONNECT；
// 上传按退避重试直到放行。一直被拒绝时在重试窗口结束后失败。
func TestPutSegmentRetriesWhileEgressPolicyIsPending(t *testing.T) {
	store := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }))
	defer store.Close()
	proxy := &connectOnlyProxy{refuse: 2}
	a := &Agent{cfg: Config{EgressProxy: "http://" + proxy.serve(t)}}
	if err := a.putSegment(context.Background(), store.URL+"/bucket/key", []byte("data")); err != nil {
		t.Fatalf("putSegment must succeed once the policy arrives: %v", err)
	}
	proxy.mu.Lock()
	if len(proxy.connects) != 3 {
		t.Fatalf("expected 2 refused and 1 accepted CONNECT, got %d", len(proxy.connects))
	}
	proxy.mu.Unlock()

	old := egressRetryWindow
	egressRetryWindow = 1200 * time.Millisecond
	t.Cleanup(func() { egressRetryWindow = old })
	denied := &connectOnlyProxy{refuse: -1}
	a = &Agent{cfg: Config{EgressProxy: "http://" + denied.serve(t)}}
	err := a.putSegment(context.Background(), store.URL+"/bucket/key", []byte("data"))
	if !errors.Is(err, errEgressRefused) {
		t.Fatalf("a permanently refused upload must fail with errEgressRefused, got %v", err)
	}
}
