// Command node：Node Agent（Docker 模式，需求文档 §8.4；M1a 任务 B3）。
//
//	opengent-node register --enroll HOST:PORT --hub HOST:PORT --server-name NAME --ca-fingerprint HEX --token TOKEN
//	opengent-node run
//	opengent-node version
package main

import (
	"context"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/version"
)

const defaultStateDir = "/var/lib/opengent-node"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	logger := logx.New(os.Stdout, "json", envOr("OPENGENT_NODE_LOG_LEVEL", "info"))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch os.Args[1] {
	case "register":
		fs := flag.NewFlagSet("register", flag.ExitOnError)
		r := app.NodeRegistration{}
		fs.StringVar(&r.EnrollAddr, "enroll", "", "registration service host:port")
		fs.StringVar(&r.HubAddr, "hub", "", "tunnel hub host:port")
		fs.StringVar(&r.ServerName, "server-name", "", "TLS server name of the platform")
		fs.StringVar(&r.CAFingerprint, "ca-fingerprint", "", "SHA-256 fingerprint of the platform CA")
		fs.StringVar(&r.Token, "token", "", "one-time registration token")
		fs.StringVar(&r.StateDir, "state-dir", defaultStateDir, "directory for the node identity and certificates")
		_ = fs.Parse(os.Args[2:])
		if r.EnrollAddr == "" || r.HubAddr == "" || r.ServerName == "" || r.CAFingerprint == "" || r.Token == "" {
			fmt.Fprintln(os.Stderr, "register: --enroll, --hub, --server-name, --ca-fingerprint and --token are required")
			os.Exit(2)
		}
		rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		nodeID, err := app.RegisterNode(rctx, r, logger)
		if err != nil {
			logger.Error("registration failed", "error", err)
			os.Exit(1)
		}
		logger.Info("node registered", "node_id", nodeID, "state_dir", r.StateDir)
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		stateDir := fs.String("state-dir", defaultStateDir, "directory for the node identity and certificates")
		pool := fs.String("subnet-pool", "", "address pool for tenant networks, e.g. 10.213.0.0/16 (default: Docker's pools; 10.213.0.0/16 with the egress proxy)")
		egress := fs.String("egress", envOr("OPENGENT_NODE_EGRESS", "proxy"), "egress mode: proxy (default) or open (local development only)")
		egressImage := fs.String("egress-image", envOr("OPENGENT_NODE_EGRESS_IMAGE", "opengent/egress:"+version.Version), "egress proxy image")
		egressDir := fs.String("egress-dir", envOr("OPENGENT_NODE_EGRESS_DIR", "/var/lib/opengent-egress"), "directory for the egress policy file")
		hostFirewall := fs.String("host-firewall", envOr("OPENGENT_NODE_HOST_FIREWALL", "nftables"), "host-side default deny for instance networks in egress proxy mode: nftables or off")
		egressVolume := fs.String("egress-volume", envOr("OPENGENT_NODE_EGRESS_VOLUME", ""), "Docker volume mounted at --egress-dir and shared with the egress proxy (when the node agent runs in a container)")
		_ = fs.Parse(os.Args[2:])
		opts := app.NodeOptions{
			StateDir: *stateDir, Egress: *egress, EgressImage: *egressImage, EgressDir: *egressDir, EgressVolume: *egressVolume,
			HostFirewall: *hostFirewall,
			Development:  os.Getenv("OPENGENT_NODE_DEV") == "1",
		}
		if *pool != "" {
			p, err := netip.ParsePrefix(*pool)
			if err != nil {
				fmt.Fprintln(os.Stderr, "run: invalid --subnet-pool:", err)
				os.Exit(2)
			}
			opts.SubnetPool = p
		}
		if err := app.RunNode(ctx, opts, logger); err != nil {
			logger.Error("node agent exited", "error", err)
			os.Exit(1)
		}
	case "version":
		fmt.Println(version.Version, version.Commit)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: opengent-node register|run|version [flags]")
	os.Exit(2)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
