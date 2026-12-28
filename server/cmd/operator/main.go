package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/opengent7/opengent/server/internal/app/operatorapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/imagebuild"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/pkg/memlimit"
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
		memlimit.Apply(logger, config.HasExplicitGOMEMLIMIT())
		logger.Info("starting", "version", version.Version, "commit", version.Commit)
		if err := operatorapp.RunOperator(ctx, cfg, logger); err != nil {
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
