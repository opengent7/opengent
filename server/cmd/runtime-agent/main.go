package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	cfg, err := config.LoadRuntimeAgentEnv()
	logger := logx.New(os.Stdout, "json", cfg.LogLevel).With("component", "runtime-agent")
	if err != nil {
		logger.Error("invalid runtime agent configuration", "error", err)
		os.Exit(2)
	}
	ca, err := parseCA(cfg.PlatformCA)
	if err != nil {
		logger.Error("invalid OPENGENT_PLATFORM_CA", "error", err)
		os.Exit(2)
	}
	agent, err := runtimeagent.New(runtimeagent.Config{
		ForwardAddr: cfg.ForwardAddr,
		ControlAddr: cfg.ControlAddr,
		RuntimeAddr: cfg.RuntimeAddr,
		CA:          ca,
		Init:        &runtimeagent.SocketInit{Path: cfg.InitSocket},
		Version:     version.Version,
		Logger:      logger,
		AgentUID:    cfg.AgentUID,
		EgressProxy: cfg.EgressProxy,
		ObjectProxy: connectEntryProxy(cfg.InstanceTunnel, cfg.EgressProxy),
		AgentProxy:  agentProxy(cfg),
		ModelAddr:   cfg.ModelAddr, CredentialEndpoint: cfg.CredentialEndpoint, CredentialServerName: cfg.TunnelServerName,
		ManifestPath: domain.RuntimeManifestPath,
	})
	if err == nil {
		err = agent.Listen()
	}
	if err != nil {
		logger.Error("start runtime agent", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if cfg.TunnelToken != "" || cfg.InstanceTunnel {
		ic, err := identityConfig(cfg)
		if err != nil {
			logger.Error("invalid instance identity configuration", "error", err)
			os.Exit(2)
		}
		ic.Logger = logger.With("component", "instance-identity")
		go func() {
			id, err := runtimeagent.LoadOrEnrollIdentity(ctx, ic)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				logger.Error("instance certificate unavailable", "error", err)
				if cfg.InstanceTunnel {
					// 隧道是平台到达实例的唯一路径：让 Runtime Agent 退出，由 og-init 重启并在控制面的就绪检查中暴露问题。
					stop()
				}
				return
			}
			agent.SetIdentity(id)
			if !cfg.InstanceTunnel {
				if cfg.CredentialEndpoint != "" {
					id.RenewLoop(ctx, cfg.CredentialEndpoint, cfg.TunnelServerName, cfg.EgressProxy, logger.With("component", "instance-identity"))
				}
				return
			}
			tc, err := tunnelConfig(cfg, id)
			if err != nil {
				logger.Error("invalid instance tunnel configuration", "error", err)
				stop()
				return
			}
			reconnectCh := make(chan struct{}, 1)
			hupCh := make(chan os.Signal, 1)
			signal.Notify(hupCh, syscall.SIGHUP)
			defer signal.Stop(hupCh)
			go func() {
				for {
					select {
					case <-hupCh:
						select {
						case reconnectCh <- struct{}{}:
						default:
						}
					case <-ctx.Done():
						return
					}
				}
			}()
			if cfg.IdentityDir != "" {
				kickPath := filepath.Join(cfg.IdentityDir, runtimeagent.TunnelKickFile)
				if werr := os.WriteFile(kickPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); werr == nil {
					defer func() { _ = os.Remove(kickPath) }()
				}
			}
			tc.Reconnect = reconnectCh
			tc.Logger = logger.With("component", "instance-tunnel")
			if err := runtimeagent.RunInstanceTunnel(ctx, tc); err != nil && ctx.Err() == nil {
				logger.Error("instance tunnel stopped", "error", err)
				stop()
			}
		}()
	}
	if err := agent.Serve(ctx); err != nil {
		logger.Error("runtime agent exited", "error", err)
		os.Exit(1)
	}
}

func identityConfig(cfg config.RuntimeAgentEntrypoint) (runtimeagent.IdentityConfig, error) {
	if cfg.InstanceID == "" || cfg.TunnelEnroll == "" || cfg.TunnelServerName == "" || cfg.TunnelCAFingerprint == "" {
		return runtimeagent.IdentityConfig{}, errors.New("OPENGENT_INSTANCE_ID and OPENGENT_TUNNEL_{ENROLL,SERVER_NAME,CA_FINGERPRINT} are required with OPENGENT_TUNNEL_TOKEN")
	}
	ic := runtimeagent.IdentityConfig{
		InstanceID: cfg.InstanceID, EnrollAddr: cfg.TunnelEnroll, ServerName: cfg.TunnelServerName,
		CAFingerprint: cfg.TunnelCAFingerprint, Token: cfg.TunnelToken, Dir: cfg.IdentityDir, Version: version.Version,
	}
	if !cfg.InstanceTunnel {
		ic.EgressProxy = cfg.EgressProxy
	}
	return ic, nil
}

func tunnelConfig(cfg config.RuntimeAgentEntrypoint, id *runtimeagent.Identity) (runtimeagent.TunnelConfig, error) {
	if cfg.TunnelHub == "" {
		return runtimeagent.TunnelConfig{}, errors.New("OPENGENT_TUNNEL_HUB is required with OPENGENT_INSTANCE_TUNNEL=1")
	}
	targets := map[uint32]string{}
	for _, addr := range []string{cfg.ForwardAddr, cfg.ControlAddr} {
		_, p, err := net.SplitHostPort(addr)
		if err != nil {
			return runtimeagent.TunnelConfig{}, err
		}
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return runtimeagent.TunnelConfig{}, err
		}
		targets[uint32(n)] = net.JoinHostPort("127.0.0.1", p)
	}
	return runtimeagent.TunnelConfig{
		InstanceID: cfg.InstanceID, HubAddr: cfg.TunnelHub, ServerName: cfg.TunnelServerName, Identity: id,
		Version: version.Version, Targets: targets,
		// egress=platform 时 Agent 进程直连，仅保留 CONNECT 入口供 Runtime Agent 经隧道访问快照对象存储。
		Egress: &runtimeagent.EgressEntryConfig{ConnectOnly: platformEgress(cfg)},
	}, nil
}

func parseCA(s string) (*x509.Certificate, error) {
	b, _ := pem.Decode([]byte(s))
	if b == nil {
		return nil, errors.New("no PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}

func platformEgress(cfg config.RuntimeAgentEntrypoint) bool {
	return cfg.InstanceTunnel && cfg.EgressMode == "platform"
}

// egress=platform 时返回空串使 Agent 直连，Gateway 隧道出站仍对旧版或显式走 127.0.0.1:3128 的流量生效。
func agentProxy(cfg config.RuntimeAgentEntrypoint) string {
	if platformEgress(cfg) {
		return ""
	}
	return connectEntryProxy(cfg.InstanceTunnel, cfg.EgressProxy)
}

func connectEntryProxy(instanceTunnel bool, egressProxy string) string {
	if instanceTunnel && egressProxy == "" {
		return "http://" + runtimeagent.DefaultConnectAddr
	}
	return ""
}
