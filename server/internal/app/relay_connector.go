package app

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/relay"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// 中继证书签发的审计动作（平台范围，D-080）。
const (
	auditSignRelayCertificate  = "signRelayCertificate"
	auditRenewRelayCertificate = "renewRelayCertificate"
)

// relayListeners 是 Gateway 交给中继连接器的进程内 listener（D-080）：Hub 与代换端点的现有 TLS 服务同时在它们上面
// Accept。未启用中继时都为 nil。
type relayListeners struct {
	hub, credential *relay.Listener
}

func newRelayListeners(cfg *config.Gateway) relayListeners {
	if !cfg.Relay.Enabled() {
		return relayListeners{}
	}
	l := relayListeners{hub: relay.NewListener("hub")}
	if cfg.Tunnel.CredentialListenAddr != "" {
		l.credential = relay.NewListener("credential")
	}
	return l
}

// extra 把可能为 nil 的 listener 转成 ServeHub / ServeCredentials 的附加 listener 参数（避免类型化的 nil 接口）。
func extra(l *relay.Listener) []net.Listener {
	if l == nil {
		return nil
	}
	return []net.Listener{l}
}

// startRelayConnector 启动 Gateway 内的中继连接器：就地签发 relay-connector 证书、向外连接每个中继，续期中继证书时写审计。
// 返回的函数让连接器排空（最多 5 秒）并等待其退出。
func startRelayConnector(ctx context.Context, cfg *config.Gateway, ca *pki.CA, db *store.Store, ls relayListeners, logger *slog.Logger) (func(), error) {
	rc := cfg.Relay
	peers := make([]relay.Peer, 0, len(rc.Peers))
	for _, p := range rc.Peers {
		peers = append(peers, relay.Peer{Name: p.Name, Addr: p.Addr, SPKISHA256: p.SPKISHA256})
	}
	replica := rc.Replica
	if replica == "" {
		replica, _ = os.Hostname()
	}
	clk := clock.Real{}
	reg := prometheus.NewRegistry()
	log := logger.With("component", "relay-connector")
	var authorize func(context.Context, relay.RenewalRequest) error
	if db != nil {
		// 中继设置 cert_renewal=manual 时续期需要超级管理员批准（确认事项 49）；每次请求时读取设置，修改即时生效。
		authorize = service.NewRelayRenewalGate(db, clk, replica, log).Authorize
	}
	conn, err := relay.NewConnector(relay.ConnectorConfig{
		Peers: peers, ConnectionsPerPeer: rc.ConnectionsPerPeer, MaxStreams: rc.MaxStreams, Replica: replica,
		CA: ca, RelayCertTTL: rc.CertTTL, Hub: ls.hub, Credential: ls.credential, EnrollUpstream: rc.EnrollUpstream,
		AuthorizeRenewal: authorize,
		OnRenewed: func(ctx context.Context, c relay.CertificateIssued) error {
			return recordRelayCertificate(ctx, db, clk, auditRenewRelayCertificate, "gateway:"+replica, c)
		},
		Registerer: reg, Logger: log, Clock: clk,
	})
	if err != nil {
		return nil, err
	}
	var metricsSrv *http.Server
	if rc.MetricsListenAddr != "" {
		lis, err := net.Listen("tcp", rc.MetricsListenAddr)
		if err != nil {
			return nil, fmt.Errorf("listen %s: %w", rc.MetricsListenAddr, err)
		}
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
		metricsSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := metricsSrv.Serve(lis); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Warn("relay connector metrics listener stopped", "error", err)
			}
		}()
	}
	// 停止函数自己取消：RunGateway 在 ctx 结束之前因错误返回时也不会卡住。
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.Run(cctx)
	}()
	return func() {
		cancel()
		<-done
		if metricsSrv != nil {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := shutdownHTTP(sctx, metricsSrv); err != nil {
				log.Warn("relay metrics shutdown incomplete", "error", err)
			}
		}
	}, nil
}

// recordRelayCertificate 以平台范围写一条中继证书签发的审计（不含证书内容），并结束该中继未结束的续期申请（确认事项 49）。
func recordRelayCertificate(ctx context.Context, db *store.Store, clk clock.Clock, action, actor string, c relay.CertificateIssued) error {
	if db == nil {
		return errors.New("no database for the audit log")
	}
	return db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CloseRelayCertRenewals(ctx, sqlc.CloseRelayCertRenewalsParams{
			RelayName: c.Name, IssuedSerial: c.Serial, IssuedNotAfter: pgtype.Timestamptz{Time: c.NotAfter.UTC(), Valid: true},
		}); err != nil {
			return err
		}
		return audit.NewRecorder(clk).Record(ctx, q, audit.Entry{
			ActorType: audit.ActorSystem, ActorID: actor, Action: action, ResourceType: "relay", ResourceID: c.Name,
			Params: map[string]any{"spki_sha256": c.SPKISHA256, "serial": c.Serial, "not_after": c.NotAfter.UTC().Format(time.RFC3339)},
		})
	})
}

// RelaySigned 是 opengent-server relay sign 的结果。
type RelaySigned struct {
	CertPEM       []byte
	CAPEM         []byte
	CAFingerprint string
	Issued        relay.CertificateIssued
}

// signRelayCSR 用平台 CA 为中继签发证书：只有 URI SAN opengent://relay/<name>，身份只取 name，忽略 CSR 的主题。
func signRelayCSR(ca *pki.CA, name string, csrPEM []byte, ttl time.Duration) (RelaySigned, error) {
	if !pki.ValidRelayName(name) {
		return RelaySigned{}, fmt.Errorf("invalid relay name %q: use lowercase letters, digits and '-' (at most 63)", name)
	}
	b, _ := pem.Decode(csrPEM)
	if b == nil || b.Type != "CERTIFICATE REQUEST" {
		return RelaySigned{}, errors.New("input is not a PEM certificate request (opengent-relay init output)")
	}
	csr, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		return RelaySigned{}, fmt.Errorf("parse CSR: %w", err)
	}
	spki, err := pki.PublicKeySPKIFingerprint(csr.PublicKey)
	if err != nil {
		return RelaySigned{}, err
	}
	cert, err := ca.SignRelay(b.Bytes, name, ttl)
	if err != nil {
		return RelaySigned{}, err
	}
	return RelaySigned{
		CertPEM:       pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}),
		CAPEM:         pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate().Raw}),
		CAFingerprint: tunnel.CertificateFingerprint(ca.Certificate()),
		Issued:        relay.CertificateIssued{Name: name, SPKISHA256: spki, Serial: cert.SerialNumber.Text(16), NotAfter: cert.NotAfter},
	}, nil
}

// SignRelay 实现 opengent-server relay sign（只能在控制面容器内运行，需要平台 CA 私钥）：签发中继证书并写平台范围审计。
// 审计写不进去时不输出证书。
func SignRelay(ctx context.Context, cfg *config.Server, name string, csrPEM []byte, ttl time.Duration) (RelaySigned, error) {
	if ttl <= 0 {
		ttl = relay.DefaultRelayCertTTL
	}
	ca, err := loadCAFiles(cfg.Tunnel, false, slog.New(slog.DiscardHandler))
	if err != nil {
		return RelaySigned{}, err
	}
	if ca == nil {
		return RelaySigned{}, errors.New("the platform CA is not configured (tunnel.ca_cert_file / tunnel.ca_key_file)")
	}
	signed, err := signRelayCSR(ca, name, csrPEM, ttl)
	if err != nil {
		return RelaySigned{}, err
	}
	db, err := store.Open(ctx, cfg.Database.URL, 2, cfg.Database.AppRole)
	if err != nil {
		return RelaySigned{}, fmt.Errorf("open database for the audit log: %w", err)
	}
	defer db.Close()
	if err := recordRelayCertificate(ctx, db, clock.Real{}, auditSignRelayCertificate, "cli", signed.Issued); err != nil {
		return RelaySigned{}, err
	}
	return signed, nil
}
