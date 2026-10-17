// Command runtime-agent：实例内的 Runtime Agent（以 og-runtime 身份由 og-init 启动；D-011）。
//
// 环境变量：
//
//	OPENGENT_PLATFORM_CA        平台内部 CA 证书（PEM），只接受它签发的客户端证书（必填）
//	OPENGENT_FORWARD_ADDR       转发端口，默认 :7443
//	OPENGENT_CONTROL_ADDR       控制端口，默认 :7444
//	OPENGENT_RUNTIME_ADDR       T3 Runtime 地址，默认 127.0.0.1:3773
//	OPENGENT_TUNNEL_*           实例主动隧道的引导配置（没有节点的目标；令牌一次性，M2 U3）
package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/opengent7/opengent/server/internal/config"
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
	if cfg.TunnelToken != "" {
		tc, err := tunnelConfig(cfg)
		if err != nil {
			logger.Error("invalid instance tunnel configuration", "error", err)
			os.Exit(2)
		}
		tc.Logger = logger.With("component", "instance-tunnel")
		go func() {
			// 隧道是平台到达实例的唯一路径：注册被拒绝或隧道退出时让 Runtime Agent 退出，由 og-init 重启并在控制面
			// 的就绪检查中暴露问题。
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

// tunnelConfig 组装实例主动隧道的配置：只允许经隧道访问 Runtime Agent 的转发端口与控制端口。
func tunnelConfig(cfg config.RuntimeAgentEntrypoint) (runtimeagent.TunnelConfig, error) {
	if cfg.InstanceID == "" || cfg.TunnelEnroll == "" || cfg.TunnelHub == "" || cfg.TunnelServerName == "" || cfg.TunnelCAFingerprint == "" {
		return runtimeagent.TunnelConfig{}, errors.New("OPENGENT_INSTANCE_ID and OPENGENT_TUNNEL_{ENROLL,HUB,SERVER_NAME,CA_FINGERPRINT} are required with OPENGENT_TUNNEL_TOKEN")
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
		InstanceID: cfg.InstanceID, EnrollAddr: cfg.TunnelEnroll, HubAddr: cfg.TunnelHub, ServerName: cfg.TunnelServerName,
		CAFingerprint: cfg.TunnelCAFingerprint, Token: cfg.TunnelToken, Version: version.Version, Targets: targets,
	}, nil
}

func parseCA(s string) (*x509.Certificate, error) {
	b, _ := pem.Decode([]byte(s))
	if b == nil {
		return nil, errors.New("no PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}
