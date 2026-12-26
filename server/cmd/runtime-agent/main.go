package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/logx"
	"github.com/opengent7/opengent/server/internal/pkg/memlimit"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/version"
)

const (
	identityNeedsTokenFile = ".needs-token"
	identityPollInitial    = 25 * time.Millisecond
	identityPollMax        = 2 * time.Second
	identityWatchInterval  = 5 * time.Second
)

func main() {
	cfg, err := config.LoadRuntimeAgentEnv()
	logger := logx.New(os.Stdout, "json", cfg.LogLevel).With("component", "runtime-agent")
	if err != nil {
		logger.Error("invalid runtime agent configuration", "error", err)
		os.Exit(2)
	}
	ca, err := parseCA(cfg.PlatformCA)
	if err != nil {
		logger.Error("invalid OPENGENT_PLATFORM_CA", "error", err)
		os.Exit(2)
	}
	memlimit.Apply(logger, config.HasExplicitGOMEMLIMIT())
	agent, err := runtimeagent.New(runtimeagent.Config{
		ForwardAddr: cfg.ForwardAddr,
		ControlAddr: cfg.ControlAddr,
		RuntimeAddr: cfg.RuntimeAddr,
		CA:          ca,
		Init:        &runtimeagent.SocketInit{Path: cfg.InitSocket},
		Version:     version.Version,
		Logger:      logger,
		AgentUID:    cfg.AgentUID,
		EgressProxy: cfg.EgressProxy,
		ObjectProxy: connectEntryProxy(cfg.InstanceTunnel, cfg.EgressProxy),
		AgentProxy:  agentProxy(cfg),
		ModelAddr:   cfg.ModelAddr, CredentialEndpoint: cfg.CredentialEndpoint, CredentialServerName: cfg.TunnelServerName,
		ManifestPath: domain.RuntimeManifestPath,
	})
	if err == nil {
		err = agent.Listen()
	}
	if err != nil {
		logger.Error("start runtime agent", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if shouldRunIdentity(cfg) {
		ic, err := identityConfig(cfg)
		if err != nil {
			logger.Error("invalid instance identity configuration", "error", err)
			os.Exit(2)
		}
		ic.Logger = logger.With("component", "instance-identity")
		runner := &identityLifecycleRunner{
			cfg:          cfg,
			ic:           ic,
			logger:       logger,
			stop:         stop,
			setIdentity:  agent.SetIdentity,
			loadOrEnroll: runtimeagent.LoadOrEnrollIdentity,
			renewLoop: func(rctx context.Context, id *runtimeagent.Identity) {
				id.RenewLoop(rctx, cfg.CredentialEndpoint, cfg.TunnelServerName, cfg.EgressProxy, logger.With("component", "instance-identity"))
			},
			runTunnel:     runInstanceTunnelWithSignals,
			pollInitial:   identityPollInitial,
			pollMax:       identityPollMax,
			watchInterval: identityWatchInterval,
		}
		go runner.run(ctx)
	}
	if err := agent.Serve(ctx); err != nil {
		logger.Error("runtime agent exited", "error", err)
		os.Exit(1)
	}
}

func shouldRunIdentity(cfg config.RuntimeAgentEntrypoint) bool {
	return cfg.TunnelToken != "" || cfg.InstanceTunnel || cfg.TunnelEnroll != ""
}

func isFileTokenDelivery(cfg config.RuntimeAgentEntrypoint) bool {
	if strings.EqualFold(strings.TrimSpace(cfg.TunnelTokenDelivery), "file") {
		return true
	}
	return cfg.TunnelToken == "" && cfg.TunnelEnroll != ""
}

type identityLifecycleRunner struct {
	cfg           config.RuntimeAgentEntrypoint
	ic            runtimeagent.IdentityConfig
	logger        *slog.Logger
	stop          context.CancelFunc
	setIdentity   func(*runtimeagent.Identity)
	loadOrEnroll  func(context.Context, runtimeagent.IdentityConfig) (*runtimeagent.Identity, error)
	renewLoop     func(context.Context, *runtimeagent.Identity)
	runTunnel     func(context.Context, config.RuntimeAgentEntrypoint, *runtimeagent.Identity, *slog.Logger) error
	now           func() time.Time
	pollInitial   time.Duration
	pollMax       time.Duration
	watchInterval time.Duration
}

func (r *identityLifecycleRunner) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *identityLifecycleRunner) run(ctx context.Context) {
	fileMode := isFileTokenDelivery(r.cfg)
	pollInitial := r.pollInitial
	if pollInitial <= 0 {
		pollInitial = identityPollInitial
	}
	pollMax := r.pollMax
	if pollMax <= 0 {
		pollMax = identityPollMax
	}
	watchInterval := r.watchInterval
	if watchInterval <= 0 {
		watchInterval = identityWatchInterval
	}
	backoff := pollInitial
	for {
		if ctx.Err() != nil {
			return
		}
		id, err := r.loadOrEnroll(ctx, r.ic)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if !fileMode {
				r.logger.Error("instance certificate unavailable", "error", err)
				if r.cfg.InstanceTunnel && r.stop != nil {
					r.stop()
				}
				return
			}
			r.markNeedsToken(err)
			r.logger.Warn("waiting for instance bootstrap token", "error", err, "retry_in", backoff)
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(backoff*2, pollMax)
			continue
		}
		backoff = pollInitial
		removeNeedsToken(r.cfg.IdentityDir)
		if r.setIdentity != nil {
			r.setIdentity(id)
		}
		if !r.cfg.InstanceTunnel {
			if !r.watchDirectIdentity(ctx, id, fileMode, watchInterval) {
				return
			}
			continue
		}
		if err := r.runTunnel(ctx, r.cfg, id, r.logger); err != nil && ctx.Err() == nil {
			if fileMode && (identityExpired(id, r.currentTime()) || needsTokenPresent(r.cfg.IdentityDir)) {
				r.clearExpiredIdentity(id)
				r.logger.Warn("instance tunnel exited with missing or expired identity; polling for new bootstrap token", "error", err)
				continue
			}
			r.logger.Error("instance tunnel stopped", "error", err)
			if r.stop != nil {
				r.stop()
			}
			return
		}
		return
	}
}

func (r *identityLifecycleRunner) watchDirectIdentity(ctx context.Context, id *runtimeagent.Identity, fileMode bool, watchInterval time.Duration) bool {
	if !fileMode {
		if r.cfg.CredentialEndpoint != "" && r.renewLoop != nil {
			r.renewLoop(ctx, id)
		}
		return false
	}
	renewCtx, renewCancel := context.WithCancel(ctx)
	var renewDone chan struct{}
	if r.cfg.CredentialEndpoint != "" && r.renewLoop != nil {
		renewDone = make(chan struct{})
		go func() {
			defer close(renewDone)
			r.renewLoop(renewCtx, id)
		}()
	}
	defer func() {
		renewCancel()
		if renewDone != nil {
			<-renewDone
		}
	}()
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-renewDone:
			renewDone = nil
			if ctx.Err() != nil {
				return false
			}
			r.clearExpiredIdentity(id)
			return true
		case <-ticker.C:
			if identityExpired(id, r.currentTime()) || needsTokenPresent(r.cfg.IdentityDir) {
				r.clearExpiredIdentity(id)
				return true
			}
		}
	}
}

func (r *identityLifecycleRunner) clearExpiredIdentity(id *runtimeagent.Identity) {
	if r.setIdentity != nil {
		r.setIdentity(nil)
	}
	if r.cfg.IdentityDir != "" && identityExpired(id, r.currentTime()) {
		for _, name := range []string{"instance.pem", "instance-key.pem", "ca.pem"} {
			_ = os.Remove(filepath.Join(r.cfg.IdentityDir, name))
		}
	}
	ensureNeedsToken(r.cfg.IdentityDir)
}

func (r *identityLifecycleRunner) markNeedsToken(enrollErr error) {
	if r.cfg.IdentityDir == "" {
		return
	}
	if enrollErr != nil && strings.Contains(enrollErr.Error(), "bootstrap token rejected") {
		_ = os.Remove(filepath.Join(r.cfg.IdentityDir, runtimeagent.BootstrapTokenFile+".pending"))
	}
	ensureNeedsToken(r.cfg.IdentityDir)
}

func ensureNeedsToken(dir string) {
	if dir == "" {
		return
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return
		}
	} else if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	path := filepath.Join(dir, identityNeedsTokenFile)
	if _, err := os.Lstat(path); err == nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".needs-token-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	_ = tmp.Chmod(0o600)
	_ = tmp.Close()
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
	}
}

func removeNeedsToken(dir string) {
	if dir == "" {
		return
	}
	_ = os.Remove(filepath.Join(dir, identityNeedsTokenFile))
}

func needsTokenPresent(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, identityNeedsTokenFile))
	return err == nil
}

func identityExpired(id *runtimeagent.Identity, now time.Time) bool {
	if id == nil {
		return true
	}
	crt, err := id.Certificate()
	if err != nil || crt == nil || crt.Leaf == nil {
		return true
	}
	return !now.Before(crt.Leaf.NotAfter)
}

func runInstanceTunnelWithSignals(ctx context.Context, cfg config.RuntimeAgentEntrypoint, id *runtimeagent.Identity, logger *slog.Logger) error {
	tc, err := tunnelConfig(cfg, id)
	if err != nil {
		return fmt.Errorf("invalid instance tunnel configuration: %w", err)
	}
	reconnectCh := make(chan struct{}, 1)
	hupCh := make(chan os.Signal, 1)
	signal.Notify(hupCh, syscall.SIGHUP)
	defer signal.Stop(hupCh)
	go func() {
		for {
			select {
			case <-hupCh:
				select {
				case reconnectCh <- struct{}{}:
				default:
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	if cfg.IdentityDir != "" {
		kickPath := filepath.Join(cfg.IdentityDir, runtimeagent.TunnelKickFile)
		if werr := os.WriteFile(kickPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); werr == nil {
			defer func() { _ = os.Remove(kickPath) }()
		}
	}
	tc.Reconnect = reconnectCh
	tc.Logger = logger.With("component", "instance-tunnel")
	return runtimeagent.RunInstanceTunnel(ctx, tc)
}

func identityConfig(cfg config.RuntimeAgentEntrypoint) (runtimeagent.IdentityConfig, error) {
	if cfg.InstanceID == "" || cfg.TunnelEnroll == "" || cfg.TunnelServerName == "" || cfg.TunnelCAFingerprint == "" {
		return runtimeagent.IdentityConfig{}, errors.New("OPENGENT_INSTANCE_ID and OPENGENT_TUNNEL_{ENROLL,SERVER_NAME,CA_FINGERPRINT} are required with OPENGENT_TUNNEL_TOKEN")
	}
	ic := runtimeagent.IdentityConfig{
		InstanceID: cfg.InstanceID, EnrollAddr: cfg.TunnelEnroll, ServerName: cfg.TunnelServerName,
		CAFingerprint: cfg.TunnelCAFingerprint, Token: cfg.TunnelToken, Dir: cfg.IdentityDir, Version: version.Version,
		WaitForTokenFile: isFileTokenDelivery(cfg),
	}
	if !cfg.InstanceTunnel {
		ic.EgressProxy = cfg.EgressProxy
	}
	return ic, nil
}

func tunnelConfig(cfg config.RuntimeAgentEntrypoint, id *runtimeagent.Identity) (runtimeagent.TunnelConfig, error) {
	if cfg.TunnelHub == "" {
		return runtimeagent.TunnelConfig{}, errors.New("OPENGENT_TUNNEL_HUB is required with OPENGENT_INSTANCE_TUNNEL=1")
	}
	targets := map[uint32]string{}
	for _, addr := range []string{cfg.ForwardAddr, cfg.ControlAddr} {
		_, p, err := net.SplitHostPort(addr)
		if err != nil {
			return runtimeagent.TunnelConfig{}, err
		}
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return runtimeagent.TunnelConfig{}, err
		}
		targets[uint32(n)] = net.JoinHostPort("127.0.0.1", p)
	}
	return runtimeagent.TunnelConfig{
		InstanceID: cfg.InstanceID, HubAddr: cfg.TunnelHub, ServerName: cfg.TunnelServerName, Identity: id,
		Version: version.Version, Targets: targets,
		Egress: &runtimeagent.EgressEntryConfig{ConnectOnly: platformEgress(cfg)},
	}, nil
}

func parseCA(s string) (*x509.Certificate, error) {
	b, _ := pem.Decode([]byte(s))
	if b == nil {
		return nil, errors.New("no PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}

func platformEgress(cfg config.RuntimeAgentEntrypoint) bool {
	return cfg.InstanceTunnel && cfg.EgressMode == "platform"
}

func agentProxy(cfg config.RuntimeAgentEntrypoint) string {
	if platformEgress(cfg) {
		return ""
	}
	return connectEntryProxy(cfg.InstanceTunnel, cfg.EgressProxy)
}

func connectEntryProxy(instanceTunnel bool, egressProxy string) string {
	if instanceTunnel && egressProxy == "" {
		return "http://" + runtimeagent.DefaultConnectAddr
	}
	return ""
}
