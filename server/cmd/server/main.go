// Command server：控制面 API 与生命周期控制器。
//
//	opengent-server [--config FILE]                          运行控制面
//	opengent-server relay sign --name NAME [--csr-file FILE] 为公网中继签发证书（D-080，需要平台 CA 私钥）
//	opengent-server rollout environment-id complete|pending  切换环境 ID 发布闸门（幂等，写审计）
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
	if len(os.Args) > 1 && os.Args[1] == "relay" {
		os.Exit(relayCommand(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "rollout" {
		os.Exit(rolloutCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	configFile := flag.String("config", "", "optional YAML config file; environment variables take precedence")
	flag.Parse()

	cfg, err := config.LoadServer(*configFile)
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(2)
	}
	logger := logx.New(os.Stdout, cfg.Log.Format, cfg.Log.Level)
	logger.Info("starting", "component", "server", "version", version.Version, "commit", version.Commit)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.RunServer(ctx, cfg, logger); err != nil {
		logger.Error("server exited", "error", err)
		os.Exit(1)
	}
}
