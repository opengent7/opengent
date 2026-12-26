package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/pkg/memlimit"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "relay" {
		os.Exit(relayCommand(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "rollout" {
		os.Exit(rolloutCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "health" {
		os.Exit(healthCommand(os.Args[2:], "http://127.0.0.1:8081/api/v1/healthz"))
	}
	configFile := flag.String("config", "", "optional YAML config file; environment variables take precedence")
	flag.Parse()

	cfg, err := config.LoadServer(*configFile)
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(2)
	}
	logger := logx.New(os.Stdout, cfg.Log.Format, cfg.Log.Level)
	memlimit.Apply(logger, config.HasExplicitGOMEMLIMIT())
	logger.Info("starting", "component", "server", "version", version.Version, "commit", version.Commit)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.RunServer(ctx, cfg, logger); err != nil {
		logger.Error("server exited", "error", err)
		os.Exit(1)
	}
}

func healthCommand(args []string, defaultURL string) int {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	target := fs.String("url", defaultURL, "health endpoint URL")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *target, nil)
	if err != nil {
		return 1
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 1
	}
	return 0
}
