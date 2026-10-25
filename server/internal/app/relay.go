package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/relay"
	"github.com/opengent7/opengent/server/internal/version"
	relayv1 "github.com/opengent7/opengent/server/proto/gen/relay/v1"
)

// relayShutdownGrace 是中继退出时等待连接器会话结束的上限。
const relayShutdownGrace = 5 * time.Second

// RunRelay 运行公网中继 opengent-relay（D-080）：三个服务端口、连接器端口（gRPC，mTLS）与指标端口，直到 ctx 结束。
func RunRelay(ctx context.Context, cfg *config.Relay, logger *slog.Logger) error {
	clk := clock.Real{}
	ca, err := relay.LoadPlatformCA(cfg.PlatformCAFile, cfg.PlatformCAFingerprint)
	if err != nil {
		return err
	}
	certs, err := relay.LoadCertStore(cfg.CertFile, cfg.KeyFile, ca, clk.Now())
	if err != nil {
		return err
	}
	srv := relay.NewServer(relay.Config{
		ServerName: cfg.ServerName, Certs: certs, AllowCIDRs: cfg.AllowedPrefixes(), Logger: logger, Clock: clk,
		Version: version.Version,
		Limits: relay.Limits{
			HelloTimeout: cfg.Limits.HelloTimeout, MaxHelloBytes: cfg.Limits.MaxHelloBytes,
			PerIPRate: cfg.Limits.PerIPRate, PerIPBurst: cfg.Limits.PerIPBurst, PerIPConcurrent: cfg.Limits.PerIPConcurrent,
			MaxConcurrent: cfg.Limits.MaxConcurrent, OpenTimeout: cfg.Limits.OpenTimeout, IdleTimeout: cfg.Limits.IdleTimeout,
			DefaultMaxStreams: cfg.Limits.DefaultMaxStreams,
		},
	})

	// 先打开全部监听，任一端口失败时整体退出，不留半启动状态。
	var lc net.ListenConfig
	listeners := map[string]net.Listener{}
	defer func() {
		for _, ln := range listeners {
			_ = ln.Close()
		}
	}()
	for name, addr := range map[string]string{
		"enroll": cfg.Listen.Enroll, "hub": cfg.Listen.Hub, "credential": cfg.Listen.Credential,
		"connector": cfg.Listen.Connector, "metrics": cfg.Listen.Metrics,
	} {
		ln, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			return fmt.Errorf("listen %s on %s: %w", name, addr, err)
		}
		listeners[name] = ln
	}

	gs := grpc.NewServer(srv.GRPCServerOptions()...)
	srv.Register(gs)
	metricsSrv := &http.Server{Handler: srv.HTTPHandler(), ReadHeaderTimeout: 10 * time.Second}

	logger.InfoContext(ctx, "relay started", "relay_name", certs.Name(), "server_name", cfg.ServerName,
		"certificate_expires_at", certs.Leaf().NotAfter, "enroll", cfg.Listen.Enroll, "hub", cfg.Listen.Hub,
		"credential", cfg.Listen.Credential, "connector", cfg.Listen.Connector, "metrics", cfg.Listen.Metrics)

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { srv.Run(gctx); return nil })
	for name, svc := range map[string]relayv1.Service{
		"enroll": relayv1.Service_SERVICE_ENROLL, "hub": relayv1.Service_SERVICE_HUB, "credential": relayv1.Service_SERVICE_CREDENTIAL,
	} {
		ln := listeners[name]
		g.Go(func() error { return srv.Serve(gctx, svc, ln) })
	}
	connectorLn, metricsLn := listeners["connector"], listeners["metrics"]
	g.Go(func() error {
		if err := gs.Serve(connectorLn); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			return fmt.Errorf("connector listener: %w", err)
		}
		return nil
	})
	g.Go(func() error {
		if err := metricsSrv.Serve(metricsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("metrics listener: %w", err)
		}
		return nil
	})
	g.Go(func() error {
		<-gctx.Done()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(gctx), relayShutdownGrace)
		defer cancel()
		if err := shutdownHTTP(sctx, metricsSrv); err != nil {
			logger.Warn("relay metrics shutdown incomplete", "error", err)
		}
		stopped := make(chan struct{})
		go func() { gs.GracefulStop(); close(stopped) }()
		select {
		case <-stopped:
		case <-sctx.Done():
			gs.Stop()
		}
		return nil
	})
	err = g.Wait()
	logger.Info("relay stopped")
	return err
}
