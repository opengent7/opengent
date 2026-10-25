// Command node：Node Agent，支持 Docker 容器与 SSH 主机上的 systemd 实例（需求文档 §8.4；D-065）。
//
//	opengent-node register --enroll HOST:PORT --hub HOST:PORT --server-name NAME --ca-fingerprint HEX --token-stdin
//	opengent-node run
//	opengent-node version
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cfg, err := config.LoadNodeEnv(version.Image("egress"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	logger := logx.New(os.Stdout, "json", cfg.LogLevel)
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
		legacyToken := fs.String("token", "", "one-time registration token (deprecated: use --token-file or --token-stdin)")
		tokenFile := fs.String("token-file", "", "0600 file containing the one-time registration token")
		tokenStdin := fs.Bool("token-stdin", false, "read the one-time registration token from stdin")
		fs.StringVar(&r.StateDir, "state-dir", cfg.StateDir, "directory for the node identity and certificates")
		fs.StringVar(&r.Mode, "mode", cfg.Mode, "instance implementation: docker or ssh (systemd units on hosts without Docker)")
		fs.StringVar(&r.DataDir, "data-dir", cfg.DataDir, "ssh mode: directory for runtime images and instance data")
		_ = fs.Parse(os.Args[2:])
		token, err := registrationToken(*legacyToken, *tokenFile, *tokenStdin, os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, "register:", err)
			os.Exit(2)
		}
		r.Token = token
		if r.EnrollAddr == "" || r.HubAddr == "" || r.ServerName == "" || r.CAFingerprint == "" || r.Token == "" {
			fmt.Fprintln(os.Stderr, "register: --enroll, --hub, --server-name, --ca-fingerprint and a registration token source are required")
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
		stateDir := fs.String("state-dir", cfg.StateDir, "directory for the node identity and certificates")
		pool := fs.String("subnet-pool", cfg.SubnetPool, "address pool for tenant networks, e.g. 10.213.0.0/16 (default: Docker's pools; 10.213.0.0/16 with the egress proxy)")
		egress := fs.String("egress", cfg.Egress, "egress mode: proxy (default) or open (local development only)")
		egressImage := fs.String("egress-image", cfg.EgressImage, "egress proxy image")
		egressDir := fs.String("egress-dir", cfg.EgressDir, "directory for the egress policy file")
		hostFirewall := fs.String("host-firewall", cfg.HostFirewall, "host-side default deny for instance networks in egress proxy mode: nftables or off")
		egressVolume := fs.String("egress-volume", cfg.EgressVolume, "Docker volume mounted at --egress-dir and shared with the egress proxy (when the node agent runs in a container)")
		mode := fs.String("mode", cfg.Mode, "instance implementation: docker or ssh (systemd units on hosts without Docker)")
		dataDir := fs.String("data-dir", cfg.DataDir, "ssh mode: directory for runtime images and instance data")
		buildkit := fs.String("buildkit-image", cfg.BuildKitImage, "build machines: rootless BuildKit image for custom image builds (default: the pinned release)")
		trivy := fs.String("trivy-image", cfg.TrivyImage, "build machines: Trivy image for custom image vulnerability scans (default: the pinned release)")
		scope := fs.String("scope", cfg.Scope, "docker mode: label (opengent.scope) on this node's instances, networks and egress proxy, so deployments that share the host don't take over each other's resources")
		pkgDir := fs.String("agent-package-dir", cfg.AgentPackageDir, "docker mode: node cache for agent packages (default: <state-dir>/agent-packages)")
		pkgVolume := fs.String("agent-package-volume", cfg.AgentPackageVolume, "docker mode: Docker volume mounted at --agent-package-dir (when the node agent runs in a container); instances mount packages from it by subpath")
		pkgConnect := fs.Duration("agent-package-connect-timeout", cfg.AgentPackageConnectTimeout, "limit for connecting (TCP and TLS) to object storage when downloading agent packages")
		pkgHeader := fs.Duration("agent-package-header-timeout", cfg.AgentPackageHeaderTimeout, "limit for waiting for response headers when downloading agent packages (the download itself is bounded by the 3-minute start wait)")
		pkgReverify := fs.Bool("agent-package-reverify", cfg.AgentPackageReverify, "re-verify a cached agent package against the digest recorded at download before each reuse; download it again on mismatch")
		insecure := fs.String("insecure-registries", cfg.InsecureRegistries, "ssh mode: comma-separated registries pulled over plain HTTP (loopback and private addresses always are)")
		_ = fs.Parse(os.Args[2:])
		opts := app.NodeOptions{
			StateDir: *stateDir, Egress: *egress, EgressImage: *egressImage, EgressDir: *egressDir, EgressVolume: *egressVolume,
			HostFirewall: *hostFirewall,
			Development:  cfg.Development,
			Mode:         *mode, DataDir: *dataDir, BuildKitImage: *buildkit, TrivyImage: *trivy,
			Scope:           *scope,
			AgentPackageDir: *pkgDir, AgentPackageVolume: *pkgVolume,
			AgentPackageConnectTimeout: *pkgConnect, AgentPackageHeaderTimeout: *pkgHeader,
			AgentPackageReverify: *pkgReverify,
		}
		for _, r := range strings.Split(*insecure, ",") {
			if r = strings.TrimSpace(r); r != "" {
				opts.InsecureRegistries = append(opts.InsecureRegistries, r)
			}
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

func registrationToken(direct, path string, stdin bool, in io.Reader) (string, error) {
	sources := 0
	for _, set := range []bool{direct != "", path != "", stdin} {
		if set {
			sources++
		}
	}
	if sources != 1 {
		return "", fmt.Errorf("exactly one of --token, --token-file or --token-stdin is required")
	}
	if direct != "" {
		return direct, nil
	}
	var raw []byte
	var err error
	if stdin {
		raw, err = io.ReadAll(io.LimitReader(in, 4097))
	} else {
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return "", fmt.Errorf("read token file: %w", statErr)
		}
		if !info.Mode().IsRegular() || info.Mode()&0o077 != 0 {
			return "", fmt.Errorf("--token-file must be a regular file readable only by its owner")
		}
		raw, err = os.ReadFile(path) //nolint:gosec // path is an explicit CLI argument with permissions checked above
	}
	if err != nil {
		return "", fmt.Errorf("read registration token: %w", err)
	}
	if len(raw) > 4096 {
		return "", fmt.Errorf("registration token is too long")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("registration token is empty")
	}
	return token, nil
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: opengent-node register|run|version [flags]")
	os.Exit(2)
}
