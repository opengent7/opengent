package app

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"time"

	"k8s.io/client-go/rest"

	"github.com/opengent7/opengent/server/internal/app/egressapp"
	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/app/nodeapp"
	"github.com/opengent7/opengent/server/internal/app/operatorapp"
	"github.com/opengent7/opengent/server/internal/app/relayapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// 下列薄封装保留给 server/test 集成测试与 cmd/server 子命令复用；
// 各独立组件入口（cmd/{gateway,node,egress,operator,relay}）直接导入对应子包以消除传递依赖膨胀。

const (
	EgressOpen = nodeapp.EgressOpen
	ModeDocker = nodeapp.ModeDocker
	ModeSSH    = nodeapp.ModeSSH
)

type (
	GatewayDeps      = gatewayapp.GatewayDeps
	RelaySigned      = gatewayapp.RelaySigned
	NodeRegistration = nodeapp.NodeRegistration
	NodeOptions      = nodeapp.NodeOptions
	EgressConfig     = egressapp.EgressConfig
)

func RunGateway(ctx context.Context, cfg *config.Gateway, logger *slog.Logger) error {
	return gatewayapp.RunGateway(ctx, cfg, logger)
}

func GatewayHandler(cfg *config.Gateway, deps GatewayDeps, logger *slog.Logger) (http.Handler, error) {
	return gatewayapp.GatewayHandler(cfg, deps, logger)
}

func NewCredentialProxy(cfg *config.Gateway, db *store.Store, ca *pki.CA, clk clock.Clock, logger *slog.Logger) (*gateway.CredentialProxy, error) {
	return gatewayapp.NewCredentialProxy(cfg, db, ca, clk, logger)
}

func NewModelKeyEntry(mg config.ModelGateway, proxy *gateway.CredentialProxy, db *store.Store, clk clock.Clock, logger *slog.Logger) (http.Handler, error) {
	return gatewayapp.NewModelKeyEntry(mg, proxy, db, clk, logger)
}

func ServeCredentials(cfg *config.Gateway, db *store.Store, ca *pki.CA, clk clock.Clock, logger *slog.Logger, extra ...net.Listener) (func(), <-chan error, error) {
	return gatewayapp.ServeCredentials(cfg, db, ca, clk, logger, extra...)
}

func ServeHub(hub *tunnel.Hub, ca *pki.CA, serverName, addr string, logger *slog.Logger, extra ...net.Listener) (func(), <-chan error, error) {
	return gatewayapp.ServeHub(hub, ca, serverName, addr, logger, extra...)
}

func ServeNodeControl(nodes tunnel.NodeControl, ca *pki.CA, serverName, addr string, logger *slog.Logger) (func(), <-chan error, error) {
	return gatewayapp.ServeNodeControl(nodes, ca, serverName, addr, logger)
}

func SignRelay(ctx context.Context, cfg *config.Server, name string, csrPEM []byte, ttl time.Duration) (RelaySigned, error) {
	return gatewayapp.SignRelay(ctx, cfg, name, csrPEM, ttl)
}

func RegisterNode(ctx context.Context, r NodeRegistration, logger *slog.Logger) (string, error) {
	return nodeapp.RegisterNode(ctx, r, logger)
}

func RunNode(ctx context.Context, opts NodeOptions, logger *slog.Logger) error {
	return nodeapp.RunNode(ctx, opts, logger)
}

func RunOperator(ctx context.Context, opts config.OperatorEntrypoint, logger *slog.Logger) error {
	return operatorapp.RunOperator(ctx, opts, logger)
}

func RunOperatorWithConfig(ctx context.Context, cfg *rest.Config, opts config.OperatorEntrypoint, logger *slog.Logger) error {
	return operatorapp.RunOperatorWithConfig(ctx, cfg, opts, logger)
}

func RunEgress(ctx context.Context, cfg EgressConfig, logger *slog.Logger) error {
	return egressapp.RunEgress(ctx, cfg, logger)
}

func RunRelay(ctx context.Context, cfg *config.Relay, logger *slog.Logger) error {
	return relayapp.RunRelay(ctx, cfg, logger)
}
