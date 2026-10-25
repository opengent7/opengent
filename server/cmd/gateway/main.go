// Command gateway：平台 HTTP 入口、实例代理与 Tunnel Hub；按配置启用模型凭据代换和公网中继连接器。
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	configFile := flag.String("config", "", "optional YAML config file; environment variables take precedence")
	flag.Parse()
	cfg, err := config.LoadGateway(*configFile)
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(2)
	}
	logger := logx.New(os.Stdout, cfg.Log.Format, cfg.Log.Level)
	logger.Info("starting", "component", "gateway", "version", version.Version, "commit", version.Commit)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.RunGateway(ctx, cfg, logger); err != nil {
		logger.Error("gateway exited", "error", err)
		os.Exit(1)
	}
}
