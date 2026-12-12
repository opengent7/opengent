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

type connectOnlyProxy struct {
	mu       sync.Mutex
	connects []string
	others   int
	refuse   int
	dropRST  int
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
	reset := p.dropRST != 0
	if p.dropRST > 0 {
		p.dropRST--
	}
	refused := !reset && p.refuse != 0
	if !reset && p.refuse > 0 {
		p.refuse--
	}
	p.mu.Unlock()
	if reset {
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetLinger(0)
		}
		return
	}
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

func TestPutSegmentRetriesWhileEgressPolicyIsPending(t *testing.T) {
	oldDelay := egressRetryInitialDelay
	egressRetryInitialDelay = 10 * time.Millisecond
	t.Cleanup(func() { egressRetryInitialDelay = oldDelay })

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
	egressRetryWindow = 80 * time.Millisecond
	t.Cleanup(func() { egressRetryWindow = old })
	denied := &connectOnlyProxy{refuse: -1}
	a = &Agent{cfg: Config{EgressProxy: "http://" + denied.serve(t)}}
	err := a.putSegment(context.Background(), store.URL+"/bucket/key", []byte("data"))
	if !errors.Is(err, errEgressRefused) {
		t.Fatalf("a permanently refused upload must fail with errEgressRefused, got %v", err)
	}
}

func TestGetRangeRetriesWhileEgressPolicyIsPending(t *testing.T) {
	oldDelay := egressRetryInitialDelay
	egressRetryInitialDelay = 10 * time.Millisecond
	t.Cleanup(func() { egressRetryInitialDelay = oldDelay })

	payload := []byte("0123456789abcdef")
	var gotRange string
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		if gotRange == "bytes=4-9" {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[4:10])
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer store.Close()

	for _, tc := range []struct {
		name  string
		proxy *connectOnlyProxy
	}{
		{name: "403 refusal", proxy: &connectOnlyProxy{refuse: 2}},
		{name: "legacy tcp reset refusal", proxy: &connectOnlyProxy{dropRST: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotRange = ""
			a := &Agent{cfg: Config{EgressProxy: "http://" + tc.proxy.serve(t)}}
			rc, err := a.getRange(context.Background(), store.URL+"/bucket/pack", 4, 6)
			if err != nil {
				t.Fatalf("getRange must succeed once policy arrives: %v", err)
			}
			got, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("read range body: %v", err)
			}
			if string(got) != "456789" || gotRange != "bytes=4-9" {
				t.Fatalf("got %q (Range=%q), want %q (Range=bytes=4-9)", got, gotRange, "456789")
			}
			tc.proxy.mu.Lock()
			connects := len(tc.proxy.connects)
			tc.proxy.mu.Unlock()
			if connects != 3 {
				t.Fatalf("expected 2 refused and 1 accepted CONNECT, got %d", connects)
			}
		})
	}

	oldWindow := egressRetryWindow
	egressRetryWindow = 80 * time.Millisecond
	t.Cleanup(func() { egressRetryWindow = oldWindow })
	denied := &connectOnlyProxy{refuse: -1}
	a := &Agent{cfg: Config{EgressProxy: "http://" + denied.serve(t)}}
	rc, err := a.getRange(context.Background(), store.URL+"/bucket/pack", 4, 6)
	if rc != nil {
		_ = rc.Close()
	}
	if !errors.Is(err, errEgressRefused) {
		t.Fatalf("a permanently refused range download must fail with errEgressRefused, got %v", err)
	}
}
