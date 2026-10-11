package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"google.golang.org/grpc"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// RunGateway 启动 Gateway。M1a 中 Gateway 承载 Tunnel Hub（D-019）：节点经 mTLS 连上，节点事件经
// NodeService 写库；控制面经 NodeControlService 向节点下发指令（D-021）。平台入口与实例代理在任务 C1–C2 接入。
// 阻塞直到 ctx 取消。
func RunGateway(ctx context.Context, cfg *config.Gateway, logger *slog.Logger) error {
	if cfg.Tunnel.HubListenAddr == "" {
		return errors.New("nothing to serve: tunnel.hub_listen_addr is not set")
	}
	// 数据库由控制面迁移；Gateway 只以应用角色连接。
	db, err := store.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns, cfg.Database.AppRole)
	if err != nil {
		return err
	}
	defer db.Close()
	ca, err := loadCAFiles(cfg.Tunnel, false, logger)
	if err != nil {
		return err
	}
	clk := clock.Real{}
	hub := tunnel.NewHub(tunnel.HubConfig{
		Logger: logger, Handler: service.NewNodeService(db, audit.NewRecorder(clk), clk, logger),
		CA: ca, CertTTL: cfg.Tunnel.NodeCertTTL,
	})
	stop, errc, err := ServeHub(hub, ca, cfg.Tunnel.ServerName, cfg.Tunnel.HubListenAddr, logger)
	if err != nil {
		return err
	}
	defer stop()
	var controlErr <-chan error
	if cfg.Tunnel.ControlListenAddr != "" {
		stopControl, errc, err := ServeNodeControl(hub, ca, cfg.Tunnel.ServerName, cfg.Tunnel.ControlListenAddr, logger)
		if err != nil {
			return err
		}
		defer stopControl()
		controlErr = errc
	}
	select {
	case err := <-errc:
		return fmt.Errorf("tunnel hub: %w", err)
	case err := <-controlErr:
		return fmt.Errorf("node control: %w", err)
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	return nil
}

// ServeHub 在 addr 上启动 Tunnel Hub（服务端证书由平台 CA 签发，要求节点客户端证书），
// 返回停止函数与错误通道（Hub 非正常退出时收到错误）。
func ServeHub(hub *tunnel.Hub, ca *pki.CA, serverName, addr string, logger *slog.Logger) (func(), <-chan error, error) {
	if ca == nil {
		return nil, nil, errors.New("tunnel hub requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	cert, err := ca.IssueServer([]string{serverName}, 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	gs := grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(cert, ca))...)
	hub.Register(gs)
	stop, errc := serveGRPC(gs, lis, "tunnel hub", logger)
	return stop, errc, nil
}

// ServeNodeControl 在 addr 上启动 NodeControlService：控制面经它向本 Gateway 上的节点下发指令、打开到实例端口的
// 数据流（D-021）。要求 mTLS，只接受平台组件证书。
func ServeNodeControl(hub *tunnel.Hub, ca *pki.CA, serverName, addr string, logger *slog.Logger) (func(), <-chan error, error) {
	if ca == nil {
		return nil, nil, errors.New("node control requires the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	cert, err := ca.IssueServer([]string{serverName}, 90*24*time.Hour)
	if err != nil {
		return nil, nil, err
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	gs := grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(cert, ca))...)
	(&tunnel.ControlServer{Hub: hub, Logger: logger}).Register(gs)
	stop, errc := serveGRPC(gs, lis, "node control", logger)
	return stop, errc, nil
}
