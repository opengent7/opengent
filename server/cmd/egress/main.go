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

	"github.com/opengent7/opengent/server/internal/app/egressapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/pkg/memlimit"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	env, err := config.LoadEgressEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(2)
	}
	logger := logx.New(os.Stdout, "json", env.LogLevel)
	switch os.Args[1] {
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		policy := fs.String("policy-file", env.PolicyFile, "policy file written by the node agent")
		policyConfigMap := fs.String("policy-configmap", env.PolicyConfig, "namespace/name of the policy ConfigMap written by the K8s operator (replaces --policy-file)")
		listen := fs.String("listen-ip", env.ListenIP, "address to listen on")
		proxyIP := fs.String("proxy-ip", env.ProxyIP, "IPv4 address returned in DNS answers, auto (the local address on the client's network) or service:<namespace>/<name> (its cluster IP)")
		ports := fs.String("ports", env.Ports, "comma-separated ports forwarded by SNI / Host; port=listen-port listens elsewhere (e.g. 443=8443)")
		connect := fs.Uint("connect-port", env.ConnectPort, "HTTP CONNECT port (0 disables)")
		dnsPort := fs.Uint("dns-port", env.DNSPort, "DNS port")
		upstream := fs.String("upstream-dns", env.UpstreamDNS, "upstream DNS host:port (default: system resolver)")
		reload := fs.Duration("reload-interval", env.ReloadInterval, "policy file check interval")
		_ = fs.Parse(os.Args[2:])
		if *policyConfigMap != "" {
			*policy = ""
		}
		cfg, err := buildConfig(*policy, *policyConfigMap, *listen, *proxyIP, *ports, *connect, *dnsPort, *upstream, *reload)
		if err != nil {
			fmt.Fprintln(os.Stderr, "run:", err)
			os.Exit(2)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		memlimit.Apply(logger, config.HasExplicitGOMEMLIMIT())
		logger.Info("starting", "component", "egress", "version", version.Version, "commit", version.Commit)
		if err := egressapp.RunEgress(ctx, cfg, logger); err != nil {
			logger.Error("egress proxy stopped", "error", err)
			os.Exit(1)
		}
	case "version":
		fmt.Println(version.Version, version.Commit)
	default:
		usage()
	}
}

func buildConfig(policy, policyConfigMap, listen, proxyIP, ports string, connect, dnsPort uint, upstream string, reload time.Duration) (egressapp.EgressConfig, error) {
	cfg := egressapp.EgressConfig{PolicyFile: policy, PolicyConfigMap: policyConfigMap, UpstreamDNS: upstream, ReloadInterval: reload}
	var err error
	if cfg.ListenIP, err = netip.ParseAddr(listen); err != nil {
		return cfg, fmt.Errorf("listen-ip: %w", err)
	}
	switch {
	case proxyIP == "auto":
		cfg.AutoProxyIP = true
	case strings.HasPrefix(proxyIP, "service:"):
		cfg.ProxyService = strings.TrimPrefix(proxyIP, "service:")
	default:
		if cfg.ProxyIP, err = netip.ParseAddr(proxyIP); err != nil {
			return cfg, fmt.Errorf("proxy-ip: %w", err)
		}
	}
	parsePort := func(p string) (uint16, error) {
		n, err := strconv.ParseUint(strings.TrimSpace(p), 10, 16)
		if err != nil || n == 0 {
			return 0, fmt.Errorf("invalid port %q", p)
		}
		return uint16(n), nil
	}
	for _, p := range strings.Split(ports, ",") {
		logical, listen, mapped := strings.Cut(p, "=")
		port, err := parsePort(logical)
		if err != nil {
			return cfg, err
		}
		cfg.Ports = append(cfg.Ports, port)
		if mapped {
			l, err := parsePort(listen)
			if err != nil {
				return cfg, err
			}
			if cfg.ListenPorts == nil {
				cfg.ListenPorts = map[uint16]uint16{}
			}
			cfg.ListenPorts[port] = l
		}
	}
	if connect > 65535 || dnsPort == 0 || dnsPort > 65535 {
		return cfg, fmt.Errorf("invalid connect or dns port")
	}
	cfg.ConnectPort, cfg.DNSPort = uint16(connect), uint16(dnsPort)
	return cfg, cfg.Validate()
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: opengent-egress run|version")
	os.Exit(2)
}
