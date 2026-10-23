// Command runtime-agent：实例内的 Runtime Agent（以 og-runtime 身份由 og-init 启动；D-011）。
//
// 环境变量：
//
//	OPENGENT_PLATFORM_CA        平台内部 CA 证书（PEM），只接受它签发的客户端证书（必填）
//	OPENGENT_FORWARD_ADDR       转发端口，默认 :7443
//	OPENGENT_CONTROL_ADDR       控制端口，默认 :7444
//	OPENGENT_RUNTIME_ADDR       T3 Runtime 地址，默认 127.0.0.1:3773
//	OPENGENT_TUNNEL_*           实例证书的引导配置（令牌一次性，M2 U3、V1）
//	OPENGENT_INSTANCE_TUNNEL    为 1 时以实例证书建立实例主动隧道（没有节点的目标）
//	OPENGENT_EGRESS_MODE        platform 时出站由沙箱平台的原生策略执行（M7-6）：Agent 进程不设代理，不启用回环 DNS 与透明入口
//	OPENGENT_IDENTITY_DIR       保存实例证书的目录，默认 /var/lib/opengent-runtime/identity
//	OPENGENT_CREDENTIAL_ENDPOINT 模型凭据代换端点（host:port，D-057）
//	OPENGENT_MODEL_ADDR         本地模型端点的回环地址，默认 127.0.0.1:7447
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
		ObjectProxy: connectEntryProxy(cfg.InstanceTunnel, cfg.EgressProxy),
		AgentProxy:  agentProxy(cfg),
		// 模型凭据代换（D-057）：回环上的本地模型端点，经实例证书转给 Gateway。
		ModelAddr: cfg.ModelAddr, CredentialEndpoint: cfg.CredentialEndpoint, CredentialServerName: cfg.TunnelServerName,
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
				// 节点型目标的实例没有隧道：经凭据代换端点续期证书。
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

// identityConfig 组装兑换实例证书的配置。节点型目标的实例经出站代理访问注册服务（隧道目标经实例自身的网络）。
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

// tunnelConfig 组装实例主动隧道的配置：只允许经隧道访问 Runtime Agent 的转发端口与控制端口。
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
		// 沙箱上的实例只能访问 Gateway：出站经隧道交给平台（D-061），入口使用默认地址。egress=platform（M7-6）时 Agent 进程
		// 直连，只保留 CONNECT 入口供 Runtime Agent 经隧道访问对象存储（快照）。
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

// platformEgress 报告出站是否由沙箱平台的原生策略执行（M7-6）：只对实例主动隧道的实例有意义。
func platformEgress(cfg config.RuntimeAgentEntrypoint) bool {
	return cfg.InstanceTunnel && cfg.EgressMode == "platform"
}

// agentProxy 返回 Agent 进程（T3、终端、Agent CLI）的代理：egress=platform 时为空（直连，由平台策略判定；Gateway 的隧道
// 出站判定仍然开启，旧版 Runtime 或显式使用 127.0.0.1:3128 的工具经隧道出站时结果相同）。
func agentProxy(cfg config.RuntimeAgentEntrypoint) string {
	if platformEgress(cfg) {
		return ""
	}
	return connectEntryProxy(cfg.InstanceTunnel, cfg.EgressProxy)
}

// connectEntryProxy 返回访问对象存储与 Agent 进程出站的代理：实例主动隧道的实例经本地 CONNECT 入口（出站经隧道交给 Gateway），其余实例用
// 执行目标注入的出站代理。
func connectEntryProxy(instanceTunnel bool, egressProxy string) string {
	if instanceTunnel && egressProxy == "" {
		return "http://" + runtimeagent.DefaultConnectAddr
	}
	return ""
}
