package egressapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"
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
	tables := &egress.Tables{}
	report := egress.LogReporter{Logger: logger}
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
		dns.ProxyIPFor = func(client netip.Addr) netip.Addr {
			if addr := egress.LocalAddrFor(client, cache.get(false)); addr.IsValid() {
				return addr
			}
			return egress.LocalAddrFor(client, cache.get(true))
		}
	}

	addr := func(port uint16) string { return net.JoinHostPort(cfg.ListenIP.String(), strconv.Itoa(int(port))) }
	var lc net.ListenConfig
	runCtx, cancel := context.WithCancel(ctx)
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

type interfacePrefixCache struct {
	ttl      time.Duration
	mu       sync.RWMutex
	prefixes []netip.Prefix
	expires  time.Time
}

func newInterfacePrefixCache(ttl time.Duration) *interfacePrefixCache {
	return &interfacePrefixCache{ttl: ttl}
}

func (c *interfacePrefixCache) get(force bool) []netip.Prefix {
	now := time.Now()
	if !force {
		c.mu.RLock()
		if now.Before(c.expires) {
			out := c.prefixes
			c.mu.RUnlock()
			return out
		}
		c.mu.RUnlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !force && now.Before(c.expires) {
		return c.prefixes
	}
	c.prefixes = interfacePrefixes()
	c.expires = time.Now().Add(c.ttl)
	return c.prefixes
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
