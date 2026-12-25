package app

import (
	"context"
	"log/slog"
	"net"
	"net/http"

	"k8s.io/client-go/rest"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/app/nodeapp"
	"github.com/opengent7/opengent/server/internal/app/operatorapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/store"
)

const EgressOpen = nodeapp.EgressOpen

type (
	GatewayDeps      = gatewayapp.GatewayDeps
	NodeRegistration = nodeapp.NodeRegistration
	NodeOptions      = nodeapp.NodeOptions
)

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

func RegisterNode(ctx context.Context, r NodeRegistration, logger *slog.Logger) (string, error) {
	return nodeapp.RegisterNode(ctx, r, logger)
}

func RunNode(ctx context.Context, opts NodeOptions, logger *slog.Logger) error {
	return nodeapp.RunNode(ctx, opts, logger)
}

func RunOperatorWithConfig(ctx context.Context, cfg *rest.Config, opts config.OperatorEntrypoint, logger *slog.Logger) error {
	return operatorapp.RunOperatorWithConfig(ctx, cfg, opts, logger)
}
