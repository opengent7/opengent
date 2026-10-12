// Command runtime-agent：实例内的 Runtime Agent（以 og-runtime 身份由 og-init 启动；D-011）。
//
// 环境变量：
//
//	OPENGENT_PLATFORM_CA        平台内部 CA 证书（PEM），只接受它签发的客户端证书（必填）
//	OPENGENT_FORWARD_ADDR       转发端口，默认 :7443
//	OPENGENT_CONTROL_ADDR       控制端口，默认 :7444
//	OPENGENT_RUNTIME_ADDR       T3 Runtime 地址，默认 127.0.0.1:3773
package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	logger := logx.New(os.Stdout, "json", envOr("OPENGENT_LOG_LEVEL", "info")).With("component", "runtime-agent")
	ca, err := parseCA(os.Getenv("OPENGENT_PLATFORM_CA"))
	if err != nil {
		logger.Error("invalid OPENGENT_PLATFORM_CA", "error", err)
		os.Exit(2)
	}
	agent, err := runtimeagent.New(runtimeagent.Config{
		ForwardAddr: envOr("OPENGENT_FORWARD_ADDR", ":7443"),
		ControlAddr: envOr("OPENGENT_CONTROL_ADDR", ":7444"),
		RuntimeAddr: envOr("OPENGENT_RUNTIME_ADDR", "127.0.0.1:3773"),
		CA:          ca,
		Init:        &runtimeagent.SocketInit{Path: envOr("OPENGENT_INIT_SOCKET", "/run/opengent/init.sock")},
		Version:     version.Version,
		Logger:      logger,
		AgentUID:    agentUID(),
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
	if err := agent.Serve(ctx); err != nil {
		logger.Error("runtime agent exited", "error", err)
		os.Exit(1)
	}
}

func parseCA(s string) (*x509.Certificate, error) {
	b, _ := pem.Decode([]byte(s))
	if b == nil {
		return nil, errors.New("no PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// agentUID 是实例中 agent 用户的 uid（与 og-init 的固定值一致，可用 OPENGENT_AGENT_UID 覆盖）。
func agentUID() int {
	if v, err := strconv.Atoi(os.Getenv("OPENGENT_AGENT_UID")); err == nil {
		return v
	}
	return 10001
}
