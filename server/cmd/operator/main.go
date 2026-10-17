// Command operator：K8s / K3s Operator（模式 A，需求文档 §8.3；M2 K2）。配置来自环境变量（Helm Chart 注入）。
//
//	opengent-operator run
//	opengent-operator version
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	cmd := "run"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "run":
		cfg := config.LoadOperatorEnv()
		logger := logx.New(os.Stdout, "json", cfg.LogLevel).With("component", "operator")
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		logger.Info("starting", "version", version.Version, "commit", version.Commit)
		if err := app.RunOperator(ctx, cfg, logger); err != nil {
			logger.Error("operator exited", "error", err)
			os.Exit(1)
		}
	case "version":
		fmt.Println(version.Version, version.Commit)
	default:
		fmt.Fprintln(os.Stderr, "usage: opengent-operator run|version")
		os.Exit(2)
	}
}
