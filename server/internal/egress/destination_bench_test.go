package egress

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func BenchmarkGuardedDialer_ResolveStampede64(b *testing.B) {
	const concurrency = 64
	var lookups atomic.Int64
	lookup := func(_ context.Context, _ string) ([]netip.Addr, error) {
		lookups.Add(1)
		time.Sleep(2 * time.Millisecond)
		return []netip.Addr{netip.MustParseAddr("203.0.113.10")}, nil
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		d := &GuardedDialer{Lookup: lookup, BlockPrivate: true, BlockLoopback: true}
		var wg sync.WaitGroup
		wg.Add(concurrency)
		for range concurrency {
			go func() {
				defer wg.Done()
				if _, err := d.resolve(context.Background(), "api.example.com"); err != nil {
					b.Error(err)
				}
			}()
		}
		wg.Wait()
	}
	b.ReportMetric(float64(lookups.Load())/float64(b.N), "dns_lookups/op")
}

func BenchmarkGuardedTransport_ProxyCheckKeepAlive(b *testing.B) {
	var lookups atomic.Int64
	lookup := func(_ context.Context, _ string) ([]netip.Addr, error) {
		lookups.Add(1)
		time.Sleep(1 * time.Millisecond)
		return []netip.Addr{netip.MustParseAddr("203.0.113.10")}, nil
	}
	pu, _ := url.Parse("http://proxy.internal:8080")
	base := &http.Transport{Proxy: http.ProxyURL(pu)}
	gt := GuardTransportWithOptions(base, lookup, GuardOptions{
		BlockLoopback:    true,
		BlockDNSLoopback: true,
		BlockPrivate:     true,
	}).(*guardedTransport)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.com/v1/chat", nil)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := gt.check(req); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(lookups.Load())/float64(b.N), "dns_lookups/op")
}

type plainConn struct{ net.Conn }

func (c plainConn) Read(p []byte) (int, error)  { return c.Conn.Read(p) }
func (c plainConn) Write(p []byte) (int, error) { return c.Conn.Write(p) }

func BenchmarkEgressPipe_1MiB(b *testing.B) {
	const payloadSize = 1 << 20
	payload := make([]byte, payloadSize)
	b.SetBytes(payloadSize)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		c1, p1 := net.Pipe()
		p2, c2 := net.Pipe()
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			pipe(plainConn{p1}, plainConn{p2})
		}()
		go func() {
			defer wg.Done()
			_, _ = c1.Write(payload)
			_ = c1.Close()
		}()
		go func() {
			defer wg.Done()
			_, _ = io.Copy(io.Discard, c2)
			_ = c2.Close()
		}()
		wg.Wait()
	}
}
