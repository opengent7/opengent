// Command operator：K8s / K3s Operator（模式 A，需求文档 §8.3；M2 K2）。配置来自环境变量（Helm Chart 注入）。
//
//	opengent-operator run
//	opengent-operator build-step prepare|publish [flags]   （K8s 构建 Pod 中的受信步骤，自定义镜像 CI7a）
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
	"github.com/opengent7/opengent/server/internal/imagebuild"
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
		cfg, err := config.LoadOperatorEnv()
		if err != nil {
			fmt.Fprintln(os.Stderr, "opengent-operator:", err)
			os.Exit(2)
		}
		logger := logx.New(os.Stdout, "json", cfg.LogLevel).With("component", "operator")
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		logger.Info("starting", "version", version.Version, "commit", version.Commit)
		if err := app.RunOperator(ctx, cfg, logger); err != nil {
			logger.Error("operator exited", "error", err)
			os.Exit(1)
		}
	case "build-step":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		code := imagebuild.RunStep(ctx, os.Args[2:], os.Stdout)
		stop()
		os.Exit(code)
	case "version":
		fmt.Println(version.Version, version.Commit)
	default:
		fmt.Fprintln(os.Stderr, "usage: opengent-operator run|build-step|version")
		os.Exit(2)
	}
}
