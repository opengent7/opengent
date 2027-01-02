package egressapp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/egress"
)

type EgressConfig struct {
	PolicyFile      string
	PolicyConfigMap string
	ProxyService    string
	ListenIP        netip.Addr
	ProxyIP         netip.Addr
	AutoProxyIP     bool
	Ports           []uint16
	ListenPorts     map[uint16]uint16
	ConnectPort     uint16
	DNSPort         uint16
	UpstreamDNS     string
	ReloadInterval  time.Duration
}

func (c EgressConfig) Validate() error {
	switch {
	case (c.PolicyFile == "") == (c.PolicyConfigMap == ""):
		return errors.New("exactly one of policy file and policy configmap is required")
	case c.ProxyService == "" && !c.AutoProxyIP && !c.ProxyIP.Is4():
		return errors.New("proxy ip must be an IPv4 address, auto or service:<namespace>/<name>")
	case !c.ListenIP.IsValid():
		return errors.New("listen ip is required")
	case len(c.Ports) == 0:
		return errors.New("at least one port is required")
	case c.DNSPort == 0:
		return errors.New("dns port is required")
	case c.ReloadInterval <= 0 || c.ReloadInterval > 30*time.Second:
		return errors.New("reload interval must be between 0 and 30s (rules must apply within 60s)")
	}
	seen := map[uint16]string{c.DNSPort: "dns port"}
	for _, port := range c.Ports {
		if port == 0 {
			return errors.New("transparent port must be between 1 and 65535")
		}
		listen := c.listenPort(port)
		if owner, ok := seen[listen]; ok {
			return fmt.Errorf("port %d conflicts with %s", listen, owner)
		}
		seen[listen] = "transparent port"
	}
	if c.ConnectPort != 0 {
		if owner, ok := seen[c.ConnectPort]; ok {
			return fmt.Errorf("connect port %d conflicts with %s", c.ConnectPort, owner)
		}
	}
	return nil
}

func (c EgressConfig) listenPort(port uint16) uint16 {
	if l, ok := c.ListenPorts[port]; ok {
		return l
	}
	return port
}

func RunEgress(ctx context.Context, cfg EgressConfig, logger *slog.Logger) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	var k8s *egressKubernetes
	if cfg.PolicyConfigMap != "" || cfg.ProxyService != "" {
		var err error
		if k8s, err = newEgressKubernetes(); err != nil {
			return err
		}
		if cfg.ProxyService != "" {
			if cfg.ProxyIP, err = k8s.serviceIP(ctx, cfg.ProxyService, logger); err != nil {
				return err
			}
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	tables := &egress.Tables{}
	report := egress.NewAsyncLogReporter(runCtx, logger)
	defer report.Close()
	now := func() time.Time { return time.Now().UTC() }
	resolver := net.DefaultResolver
	if cfg.UpstreamDNS != "" {
		resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, cfg.UpstreamDNS)
		}}
	}
	dialer := &net.Dialer{KeepAlive: 30 * time.Second, Control: egress.DialControlNoLoopback}
	proxy := newEgressProxy(tables, resolver, dialer, report, now, logger)
	dns := &egress.DNSServer{Tables: tables, ProxyIP: cfg.ProxyIP, TTL: 30, Report: report, Now: now, Logger: logger}
	if cfg.AutoProxyIP {
		cache := newInterfacePrefixCache(3 * time.Second)
		dns.ProxyIPFor = cache.lookup
	}

	addr := func(port uint16) string { return net.JoinHostPort(cfg.ListenIP.String(), strconv.Itoa(int(port))) }
	var lc net.ListenConfig
	g, gctx := errgroup.WithContext(runCtx)
	var listeners []io.Closer
	defer func() {
		cancel()
		for _, listener := range listeners {
			_ = listener.Close()
		}
		_ = g.Wait()
	}()
	if cfg.PolicyConfigMap != "" {
		g.Go(func() error { return k8s.watchPolicy(gctx, cfg.PolicyConfigMap, tables, logger) })
	} else {
		g.Go(func() error { tables.Watch(gctx, cfg.PolicyFile, cfg.ReloadInterval, logger); return nil })
	}
	udpAddr, err := net.ResolveUDPAddr("udp", addr(cfg.DNSPort))
	if err != nil {
		return err
	}
	udp, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return fmt.Errorf("listen dns/udp: %w", err)
	}
	listeners = append(listeners, udp)
	g.Go(func() error { return dns.ServeUDP(gctx, udp) })
	tcpDNS, err := lc.Listen(runCtx, "tcp", addr(cfg.DNSPort))
	if err != nil {
		return fmt.Errorf("listen dns/tcp: %w", err)
	}
	listeners = append(listeners, tcpDNS)
	g.Go(func() error { return dns.ServeTCP(gctx, tcpDNS) })
	for _, port := range cfg.Ports {
		l, err := lc.Listen(runCtx, "tcp", addr(cfg.listenPort(port)))
		if err != nil {
			return fmt.Errorf("listen %d (for %d): %w", cfg.listenPort(port), port, err)
		}
		listeners = append(listeners, l)
		g.Go(func() error { return proxy.ServeTransparent(gctx, l, port) })
	}
	if cfg.ConnectPort != 0 {
		l, err := lc.Listen(runCtx, "tcp", addr(cfg.ConnectPort))
		if err != nil {
			return fmt.Errorf("listen connect %d: %w", cfg.ConnectPort, err)
		}
		listeners = append(listeners, l)
		g.Go(func() error { return proxy.ServeConnect(gctx, l) })
	}
	logger.InfoContext(ctx, "egress proxy listening", "listen_ip", cfg.ListenIP, "proxy_ip", cfg.ProxyIP,
		"ports", cfg.Ports, "connect_port", cfg.ConnectPort, "dns_port", cfg.DNSPort)
	return g.Wait()
}

func newEgressProxy(
	tables *egress.Tables,
	resolver *net.Resolver,
	dialer *net.Dialer,
	report egress.Reporter,
	now func() time.Time,
	logger *slog.Logger,
) *egress.Proxy {
	return &egress.Proxy{
		Tables: tables,
		Resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return resolver.LookupNetIP(ctx, "ip4", host)
		},
		ResolveAll: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return resolver.LookupNetIP(ctx, "ip", host)
		},
		Dial: dialer.DialContext, Report: report, Now: now, Logger: logger,
		SniffTimeout: 10 * time.Second, DialTimeout: 10 * time.Second,
	}
}

const (
	defaultInterfaceNegativeCacheTTL = 500 * time.Millisecond
	maxInterfaceNegativeCacheEntries = 4096
)

type prefixBucket struct {
	bits  int
	mask  uint32
	addrs map[uint32]netip.Addr
}

type prefixIndex struct {
	buckets []prefixBucket
}

func buildPrefixIndex(prefixes []netip.Prefix) *prefixIndex {
	var byBits [33]map[uint32]netip.Addr
	bucketCount := 0
	for _, p := range prefixes {
		addr := p.Addr()
		if !addr.Is4() {
			continue
		}
		bits := p.Bits()
		if bits < 0 || bits > 32 {
			continue
		}
		var mask uint32
		if bits > 0 {
			mask = ^uint32(0) << (32 - bits)
		}
		a4 := addr.As4()
		netKey := binary.BigEndian.Uint32(a4[:]) & mask
		m := byBits[bits]
		if m == nil {
			m = make(map[uint32]netip.Addr)
			byBits[bits] = m
			bucketCount++
		}
		if _, exists := m[netKey]; !exists {
			m[netKey] = addr
		}
	}
	if bucketCount == 0 {
		return &prefixIndex{}
	}
	buckets := make([]prefixBucket, 0, bucketCount)
	for bits := 32; bits >= 0; bits-- {
		m := byBits[bits]
		if m == nil {
			continue
		}
		var mask uint32
		if bits > 0 {
			mask = ^uint32(0) << (32 - bits)
		}
		buckets = append(buckets, prefixBucket{bits: bits, mask: mask, addrs: m})
	}
	return &prefixIndex{buckets: buckets}
}

func (idx *prefixIndex) lookup(client netip.Addr) netip.Addr {
	if idx == nil || len(idx.buckets) == 0 {
		return netip.Addr{}
	}
	client = client.Unmap()
	if !client.Is4() {
		return netip.Addr{}
	}
	a4 := client.As4()
	ip := binary.BigEndian.Uint32(a4[:])
	for i := range idx.buckets {
		b := &idx.buckets[i]
		if addr, ok := b.addrs[ip&b.mask]; ok {
			return addr
		}
	}
	return netip.Addr{}
}

type interfacePrefixSnapshot struct {
	gen     uint64
	index   *prefixIndex
	expires time.Time
}

type interfacePrefixCache struct {
	ttl    time.Duration
	negTTL time.Duration
	negCap int
	now    func() time.Time
	load   func() []netip.Prefix
	snap   atomic.Pointer[interfacePrefixSnapshot]
	mu     sync.Mutex
	gen    uint64
	negMu  sync.RWMutex
	neg    map[netip.Addr]time.Time
}

func newInterfacePrefixCache(ttl time.Duration) *interfacePrefixCache {
	return &interfacePrefixCache{
		ttl:    ttl,
		negTTL: defaultInterfaceNegativeCacheTTL,
		negCap: maxInterfaceNegativeCacheEntries,
		now:    time.Now,
		load:   interfacePrefixes,
	}
}

func (c *interfacePrefixCache) currentTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *interfacePrefixCache) loadPrefixes() []netip.Prefix {
	if c.load != nil {
		return c.load()
	}
	return interfacePrefixes()
}

func (c *interfacePrefixCache) refreshLocked() *interfacePrefixSnapshot {
	prefixes := c.loadPrefixes()
	refreshedAt := c.currentTime()
	c.gen++
	next := &interfacePrefixSnapshot{
		gen:     c.gen,
		index:   buildPrefixIndex(prefixes),
		expires: refreshedAt.Add(c.ttl),
	}
	c.snap.Store(next)
	return next
}

func (c *interfacePrefixCache) currentSnapshot(now time.Time) *interfacePrefixSnapshot {
	if cur := c.snap.Load(); cur != nil && now.Before(cur.expires) {
		return cur
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now = c.currentTime()
	if cur := c.snap.Load(); cur != nil && now.Before(cur.expires) {
		return cur
	}
	return c.refreshLocked()
}

func (c *interfacePrefixCache) refreshAfter(seenGen uint64) *interfacePrefixSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur := c.snap.Load(); cur != nil && cur.gen != seenGen {
		return cur
	}
	return c.refreshLocked()
}

func (c *interfacePrefixCache) isNegativelyCached(client netip.Addr, now time.Time) bool {
	if c.negTTL <= 0 {
		return false
	}
	c.negMu.RLock()
	exp, ok := c.neg[client]
	c.negMu.RUnlock()
	return ok && now.Before(exp)
}

func (c *interfacePrefixCache) recordNegative(client netip.Addr, now time.Time) {
	if c.negTTL <= 0 {
		return
	}
	limit := c.negCap
	if limit <= 0 {
		limit = maxInterfaceNegativeCacheEntries
	}
	c.negMu.Lock()
	if c.neg == nil {
		c.neg = make(map[netip.Addr]time.Time)
	}
	if _, exists := c.neg[client]; !exists && len(c.neg) >= limit {
		for k, exp := range c.neg {
			if !now.Before(exp) {
				delete(c.neg, k)
			}
		}
		if len(c.neg) >= limit {
			clear(c.neg)
		}
	}
	c.neg[client] = now.Add(c.negTTL)
	c.negMu.Unlock()
}

func (c *interfacePrefixCache) clearNegative(client netip.Addr) {
	c.negMu.RLock()
	_, exists := c.neg[client]
	c.negMu.RUnlock()
	if !exists {
		return
	}
	c.negMu.Lock()
	delete(c.neg, client)
	c.negMu.Unlock()
}

func (c *interfacePrefixCache) lookup(client netip.Addr) netip.Addr {
	client = client.Unmap()
	if !client.Is4() {
		return netip.Addr{}
	}
	now := c.currentTime()
	snap := c.currentSnapshot(now)
	if addr := snap.index.lookup(client); addr.IsValid() {
		return addr
	}
	if c.isNegativelyCached(client, now) {
		return netip.Addr{}
	}
	next := c.refreshAfter(snap.gen)
	if addr := next.index.lookup(client); addr.IsValid() {
		c.clearNegative(client)
		return addr
	}
	c.recordNegative(client, c.currentTime())
	return netip.Addr{}
}

func interfacePrefixes() []netip.Prefix {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	out := make([]netip.Prefix, 0, len(addrs))
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if p, err := netip.ParsePrefix(n.String()); err == nil {
				out = append(out, p)
			}
		}
	}
	return out
}
