// Command egress：出站代理 opengent-egress（需求文档 §8.6.7；M1b 任务 N1）。
//
//	opengent-egress run --proxy-ip 172.30.0.2 --policy-file /etc/opengent-egress/policy.json
//	opengent-egress version
//
// 参数也可以用环境变量 OPENGENT_EGRESS_<参数名大写，横线换成下划线> 提供。
package main

import (
	"context"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	logger := logx.New(os.Stdout, "json", envOr("OPENGENT_EGRESS_LOG_LEVEL", "info"))
	switch os.Args[1] {
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		policy := fs.String("policy-file", envOr("OPENGENT_EGRESS_POLICY_FILE", "/etc/opengent-egress/policy.json"), "policy file written by the node agent")
		listen := fs.String("listen-ip", envOr("OPENGENT_EGRESS_LISTEN_IP", "0.0.0.0"), "address to listen on")
		proxyIP := fs.String("proxy-ip", envOr("OPENGENT_EGRESS_PROXY_IP", ""), "IPv4 address returned in DNS answers, or auto (the local address on the client's network)")
		ports := fs.String("ports", envOr("OPENGENT_EGRESS_PORTS", "80,443"), "comma-separated ports forwarded by SNI / Host")
		connect := fs.Uint("connect-port", envUint("OPENGENT_EGRESS_CONNECT_PORT", 3128), "HTTP CONNECT port (0 disables)")
		dnsPort := fs.Uint("dns-port", envUint("OPENGENT_EGRESS_DNS_PORT", 53), "DNS port")
		upstream := fs.String("upstream-dns", envOr("OPENGENT_EGRESS_UPSTREAM_DNS", ""), "upstream DNS host:port (default: system resolver)")
		reload := fs.Duration("reload-interval", 5*time.Second, "policy file check interval")
		_ = fs.Parse(os.Args[2:])
		cfg, err := buildConfig(*policy, *listen, *proxyIP, *ports, *connect, *dnsPort, *upstream, *reload)
		if err != nil {
			fmt.Fprintln(os.Stderr, "run:", err)
			os.Exit(2)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		logger.Info("starting", "component", "egress", "version", version.Version, "commit", version.Commit)
		if err := app.RunEgress(ctx, cfg, logger); err != nil {
			logger.Error("egress proxy stopped", "error", err)
			os.Exit(1)
		}
	case "version":
		fmt.Println(version.Version, version.Commit)
	default:
		usage()
	}
}

func buildConfig(policy, listen, proxyIP, ports string, connect, dnsPort uint, upstream string, reload time.Duration) (app.EgressConfig, error) {
	cfg := app.EgressConfig{PolicyFile: policy, UpstreamDNS: upstream, ReloadInterval: reload}
	var err error
	if cfg.ListenIP, err = netip.ParseAddr(listen); err != nil {
		return cfg, fmt.Errorf("listen-ip: %w", err)
	}
	if proxyIP == "auto" {
		cfg.AutoProxyIP = true
	} else if cfg.ProxyIP, err = netip.ParseAddr(proxyIP); err != nil {
		return cfg, fmt.Errorf("proxy-ip: %w", err)
	}
	for _, p := range strings.Split(ports, ",") {
		n, err := strconv.ParseUint(strings.TrimSpace(p), 10, 16)
		if err != nil || n == 0 {
			return cfg, fmt.Errorf("invalid port %q", p)
		}
		cfg.Ports = append(cfg.Ports, uint16(n))
	}
	if connect > 65535 || dnsPort == 0 || dnsPort > 65535 {
		return cfg, fmt.Errorf("invalid connect or dns port")
	}
	cfg.ConnectPort, cfg.DNSPort = uint16(connect), uint16(dnsPort)
	return cfg, cfg.Validate()
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envUint(k string, def uint) uint {
	if v, err := strconv.ParseUint(os.Getenv(k), 10, 16); err == nil {
		return uint(v)
	}
	return def
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: opengent-egress run|version")
	os.Exit(2)
}
