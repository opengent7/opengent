package egress

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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

func TestGuardedDialerSingleflightStampedeAndCancelIsolation(t *testing.T) {
	const concurrency = 64
	var calls atomic.Int64
	lookupStarted := make(chan struct{}, 1)
	releaseLookup := make(chan struct{})

	d := &GuardedDialer{
		BlockLoopback:    true,
		BlockDNSLoopback: true,
		BlockPrivate:     true,
		Lookup: func(ctx context.Context, _ string) ([]netip.Addr, error) {
			calls.Add(1)
			select {
			case lookupStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseLookup:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []netip.Addr{netip.MustParseAddr("203.0.113.10")}, nil
		},
	}

	ctx0, cancel0 := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	err0 := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := d.resolve(ctx0, "api.example.com")
		err0 <- err
	}()
	<-lookupStarted

	otherErrs := make(chan error, concurrency-1)
	for range concurrency - 1 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			addrs, err := d.resolve(context.Background(), "api.example.com")
			if err != nil {
				otherErrs <- err
				return
			}
			if len(addrs) != 1 || addrs[0] != netip.MustParseAddr("203.0.113.10") {
				otherErrs <- fmt.Errorf("unexpected addrs: %v", addrs)
			}
		}()
	}

	cancel0()
	if err := <-err0; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller 0 got %v, want context.Canceled", err)
	}
	close(releaseLookup)
	wg.Wait()
	close(otherErrs)
	for err := range otherErrs {
		t.Fatalf("other caller failed after caller 0 cancelled: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("singleflight DNS calls = %d, want 1", got)
	}
}

func TestGuardedDialerDNSCacheSecurityInvariants(t *testing.T) {
	var nowUnix atomic.Int64
	nowUnix.Store(time.Unix(1_700_000_000, 0).UnixNano())
	advance := func(d time.Duration) { nowUnix.Add(int64(d)) }

	var (
		mu       sync.Mutex
		response = map[string]struct {
			addrs []netip.Addr
			err   error
		}{}
		calls = map[string]int{}
	)
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		calls[host]++
		r := response[host]
		return r.addrs, r.err
	}

	d := &GuardedDialer{
		Lookup:           lookup,
		BlockLoopback:    true,
		BlockDNSLoopback: true,
		BlockPrivate:     true,
		now:              func() time.Time { return time.Unix(0, nowUnix.Load()) },
		dnsTTL:           5 * time.Second,
	}

	mu.Lock()
	response["flaky.example"] = struct {
		addrs []netip.Addr
		err   error
	}{err: &net.DNSError{Err: "temporary failure", Name: "flaky.example"}}
	mu.Unlock()
	if _, err := d.resolve(context.Background(), "flaky.example"); err == nil {
		t.Fatal("expected error on first flaky lookup")
	}
	mu.Lock()
	response["flaky.example"] = struct {
		addrs []netip.Addr
		err   error
	}{addrs: []netip.Addr{netip.MustParseAddr("203.0.113.20")}}
	mu.Unlock()
	addrs, err := d.resolve(context.Background(), "flaky.example")
	if err != nil || len(addrs) != 1 || addrs[0] != netip.MustParseAddr("203.0.113.20") {
		t.Fatalf("second lookup after failure should retry immediately, got addrs=%v err=%v", addrs, err)
	}

	for _, tc := range []struct {
		host string
		ip   string
	}{
		{"meta.example", "169.254.169.254"},
		{"alibaba.example", "100.100.100.200"},
		{"loop.example", "127.0.0.1"},
		{"priv.example", "10.0.0.5"},
	} {
		mu.Lock()
		response[tc.host] = struct {
			addrs []netip.Addr
			err   error
		}{addrs: []netip.Addr{netip.MustParseAddr(tc.ip)}}
		mu.Unlock()
		if _, err := d.DialContext(context.Background(), "tcp", tc.host+":443"); !errors.Is(err, ErrForbiddenDestination) {
			t.Fatalf("DialContext(%s -> %s) = %v, want ErrForbiddenDestination", tc.host, tc.ip, err)
		}
		if _, cached := d.cachedAddrs(d.dnsCacheKey(tc.host), d.currentTime()); cached {
			t.Fatalf("forbidden/denied lookup for %s (%s) must NEVER be cached", tc.host, tc.ip)
		}
	}

	mu.Lock()
	response["rebind.example"] = struct {
		addrs []netip.Addr
		err   error
	}{addrs: []netip.Addr{netip.MustParseAddr("203.0.113.30")}}
	mu.Unlock()
	if _, err := d.resolve(context.Background(), "rebind.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.resolve(context.Background(), "rebind.example"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if calls["rebind.example"] != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 cached lookup within TTL, got %d", calls["rebind.example"])
	}
	response["rebind.example"] = struct {
		addrs []netip.Addr
		err   error
	}{addrs: []netip.Addr{netip.MustParseAddr("169.254.169.254")}}
	mu.Unlock()
	advance(6 * time.Second)
	if _, err := d.DialContext(context.Background(), "tcp", "rebind.example:443"); !errors.Is(err, ErrForbiddenDestination) {
		t.Fatalf("rebound host after TTL expiry must be blocked, got %v", err)
	}

	for i := range maxDNSCacheEntries + 200 {
		h := fmt.Sprintf("host-%d.example", i)
		d.storeCachedAddrs(h, []netip.Addr{netip.MustParseAddr("203.0.113.40")}, d.currentTime())
	}
	d.dnsMu.RLock()
	size := len(d.dnsCache)
	d.dnsMu.RUnlock()
	if size > maxDNSCacheEntries {
		t.Fatalf("dnsCache size %d exceeded bound %d", size, maxDNSCacheEntries)
	}
}

func TestGuardedTransportProxyCheckDeduplicatesKeepAliveAndRevalidates(t *testing.T) {
	var lookups atomic.Int64
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		lookups.Add(1)
		if host == "bad.example" {
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("203.0.113.50")}, nil
	}
	pu, _ := url.Parse("http://proxy.internal:8080")
	base := &http.Transport{Proxy: http.ProxyURL(pu)}
	gt := GuardTransportWithOptions(base, lookup, GuardOptions{
		BlockLoopback:    true,
		BlockDNSLoopback: true,
		BlockPrivate:     true,
	}).(*guardedTransport)

	reqOK, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://good.example/v1", nil)
	for range 20 {
		viaProxy, err := gt.check(reqOK)
		if err != nil || !viaProxy {
			t.Fatalf("check(good.example): viaProxy=%v err=%v", viaProxy, err)
		}
	}
	if got := lookups.Load(); got != 1 {
		t.Fatalf("expected 1 DNS lookup across 20 keep-alive checks, got %d", got)
	}

	reqBad, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://bad.example/latest", nil)
	if _, err := gt.check(reqBad); !errors.Is(err, ErrForbiddenDestination) {
		t.Fatalf("check(bad.example) = %v, want ErrForbiddenDestination", err)
	}
}

func TestEgressPipePooledBuffersIntegrity(t *testing.T) {
	const size = 1 << 20
	upPayload := make([]byte, size)
	downPayload := make([]byte, size)
	for i := range size {
		upPayload[i] = byte((i*13 + 3) & 0xff)
		downPayload[i] = byte((i*29 + 11) & 0xff)
	}
	wantUp := sha256.Sum256(upPayload)
	wantDown := sha256.Sum256(downPayload)

	c1, p1 := net.Pipe()
	p2, c2 := net.Pipe()

	var pipeWg sync.WaitGroup
	pipeWg.Add(1)
	go func() {
		defer pipeWg.Done()
		pipe(plainConn{p1}, plainConn{p2})
	}()

	gotUp := make([]byte, size)
	gotDown := make([]byte, size)
	errCh := make(chan error, 4)

	var ioWg sync.WaitGroup
	ioWg.Add(4)
	go func() {
		defer ioWg.Done()
		_, err := c1.Write(upPayload)
		errCh <- err
	}()
	go func() {
		defer ioWg.Done()
		_, err := c2.Write(downPayload)
		errCh <- err
	}()
	go func() {
		defer ioWg.Done()
		_, err := io.ReadFull(c2, gotUp)
		errCh <- err
	}()
	go func() {
		defer ioWg.Done()
		_, err := io.ReadFull(c1, gotDown)
		errCh <- err
	}()
	ioWg.Wait()
	_ = c1.Close()
	_ = c2.Close()
	pipeWg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("pipe transfer error: %v", err)
		}
	}
	if h := sha256.Sum256(gotUp); !bytes.Equal(h[:], wantUp[:]) {
		t.Fatal("upstream payload mismatch")
	}
	if h := sha256.Sum256(gotDown); !bytes.Equal(h[:], wantDown[:]) {
		t.Fatal("downstream payload mismatch")
	}
}
