package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/app/relayapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/pkg/memlimit"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		configFile := fs.String("config", "", "optional YAML config file; OPENGENT_RELAY_* environment variables take precedence")
		_ = fs.Parse(os.Args[2:])
		cfg, err := config.LoadRelay(*configFile)
		if err != nil {
			slog.Error("invalid configuration", "error", err)
			os.Exit(2)
		}
		logger := logx.New(os.Stdout, cfg.Log.Format, cfg.Log.Level)
		memlimit.Apply(logger, config.HasExplicitGOMEMLIMIT())
		logger.Info("starting", "component", "relay", "version", version.Version, "commit", version.Commit)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := relayapp.RunRelay(ctx, cfg, logger); err != nil {
			logger.Error("relay exited", "error", err)
			os.Exit(1)
		}
	case "init":
		fs := flag.NewFlagSet("init", flag.ExitOnError)
		name := fs.String("name", "", "relay name (lowercase letters, digits and '-'), e.g. hk-1")
		keyFile := fs.String("key-file", "/var/lib/opengent-relay/relay-key.pem", "private key file; reused when it already exists")
		csrFile := fs.String("csr-file", "-", "where to write the CSR (PEM); - for stdout")
		_ = fs.Parse(os.Args[2:])
		if err := runInit(*name, *keyFile, *csrFile, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "init:", err)
			os.Exit(1)
		}
	case "health":
		fs := flag.NewFlagSet("health", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:9464", "listen.metrics address reachable from this host")
		timeout := fs.Duration("timeout", 3*time.Second, "request timeout")
		_ = fs.Parse(os.Args[2:])
		if err := runHealth(context.Background(), *addr, *timeout); err != nil {
			fmt.Fprintln(os.Stderr, "health:", err)
			os.Exit(1)
		}
	case "version":
		fmt.Println(version.Version, version.Commit)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: opengent-relay serve [--config FILE] | init --name NAME [--key-file FILE] [--csr-file FILE|-] | health [--addr ADDR] | version")
	os.Exit(2)
}

func runInit(name, keyFile, csrFile string, stdout, stderr io.Writer) error {
	res, err := initRelay(name, keyFile)
	if err != nil {
		return err
	}
	if csrFile == "-" {
		if _, err := stdout.Write(res.csrPEM); err != nil {
			return err
		}
	} else if err := os.WriteFile(csrFile, res.csrPEM, 0o644); err != nil { //nolint:gosec // CSR 是公开内容
		return fmt.Errorf("write CSR: %w", err)
	}
	state := "generated"
	if res.reused {
		state = "reused"
	}
	_, err = fmt.Fprintf(stderr, "relay %s: private key %s (%s); spki_sha256=%s\n", name, keyFile, state, res.spki)
	return err
}
