package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/egress"
)

// EgressConfig 是出站代理 opengent-egress 的启动参数（需求文档 §8.6.7）。
type EgressConfig struct {
	// PolicyFile 是"来源地址 → 实例与规则"的策略文件，由 Node Agent 写入并热加载。
	PolicyFile string
	// PolicyConfigMap（namespace/name）在 K8s 中代替 PolicyFile：直接 watch Operator 写入的 ConfigMap（键 policy.json），
	// 不经卷挂载，更新即时生效（M2 N1）。
	PolicyConfigMap string
	// ProxyService（namespace/name）在 K8s 中代替 ProxyIP：DNS 应答该 Service 的 ClusterIP（实例经它访问代理）。
	ProxyService string
	// ListenIP 是监听地址（代理在租户内部网络中的地址，或 0.0.0.0）。
	ListenIP netip.Addr
	// ProxyIP 是 DNS 应答给实例的地址（代理在内部网络中的 IPv4 地址）；AutoProxyIP 为真时按来源选择同网段的本机地址
	// （Docker 节点上代理接入每个租户网络）。
	ProxyIP     netip.Addr
	AutoProxyIP bool
	// Ports 是透明转发的端口（实例按 DNS 应答直接连接这些端口）。
	Ports []uint16
	// ListenPorts 把透明转发端口映射为实际监听的端口（K8s 中 Service 的 80 → 8080，代理不需要 NET_BIND_SERVICE）；
	// 没有映射的端口直接监听。
	ListenPorts map[uint16]uint16
	// ConnectPort 是 HTTP CONNECT 端口；0 表示不提供。
	ConnectPort uint16
	DNSPort     uint16
	// UpstreamDNS 是解析真实地址的上游 DNS（host:port）；为空时使用系统解析器。
	UpstreamDNS    string
	ReloadInterval time.Duration
}

// Validate 校验参数。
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

// listenPort 返回透明转发端口实际监听的端口。
func (c EgressConfig) listenPort(port uint16) uint16 {
	if l, ok := c.ListenPorts[port]; ok {
		return l
	}
	return port
}

// RunEgress 启动 DNS 与转发端口并持续热加载策略，直到 ctx 结束。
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
	dialer := &net.Dialer{KeepAlive: 30 * time.Second}
	proxy := &egress.Proxy{
		Tables: tables,
		Resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return resolver.LookupNetIP(ctx, "ip4", host)
		},
		Dial: dialer.DialContext, Report: report, Now: now, Logger: logger,
		SniffTimeout: 10 * time.Second, DialTimeout: 10 * time.Second,
	}
	dns := &egress.DNSServer{Tables: tables, ProxyIP: cfg.ProxyIP, TTL: 30, Report: report, Now: now, Logger: logger}
	if cfg.AutoProxyIP {
		dns.ProxyIPFor = func(client netip.Addr) netip.Addr { return egress.LocalAddrFor(client, interfacePrefixes()) }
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

// interfacePrefixes 返回本机接口的地址与网段（每次查询时读取：代理运行中会被接入新的租户网络）。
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
