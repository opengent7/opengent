package lifecycle

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/node"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type benchAgentServer struct {
	addr          string
	tlsHandshakes atomic.Int64
	requests      atomic.Int64
}

func startBenchAgentServer(tb testing.TB, ca *pki.CA) *benchAgentServer {
	tb.Helper()
	serverCert, err := pki.NewRuntimeServerCert(clock.Real{})
	if err != nil {
		tb.Fatal(err)
	}
	bs := &benchAgentServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/status", func(w http.ResponseWriter, _ *http.Request) {
		bs.requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: true, ConfigApplied: true})
	})
	mux.HandleFunc("/v1/activity", func(w http.ResponseWriter, _ *http.Request) {
		bs.requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true})
	})
	mux.HandleFunc("/v1/snapshot", func(w http.ResponseWriter, r *http.Request) {
		bs.requests.Add(1)
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"accepted":true}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runtimeagent.JobStatus{State: runtimeagent.JobRunning})
	})
	rawLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  ca.Pool(),
		GetCertificate: func(chi *tls.ClientHelloInfo) (*tls.Certificate, error) {
			bs.tlsHandshakes.Add(1)
			return serverCert.GetCertificate(chi)
		},
	}
	tlsLis := tls.NewListener(rawLis, tlsCfg)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(tlsLis) }()
	tb.Cleanup(func() {
		_ = srv.Close()
		_ = tlsLis.Close()
	})
	bs.addr = rawLis.Addr().String()
	return bs
}

type benchDialProvider struct {
	addr  string
	rtt   time.Duration
	dials atomic.Int64
}

func (p *benchDialProvider) Ensure(context.Context, provider.EnsureRequest) error { return nil }

func (p *benchDialProvider) Stop(context.Context, provider.StopRequest) error { return nil }

func (p *benchDialProvider) Delete(context.Context, provider.DeleteRequest) error { return nil }
func (p *benchDialProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Nodes: true, Access: provider.AccessNodeTunnel}
}

func (p *benchDialProvider) Dial(ctx context.Context, _ provider.Instance, _ uint32) (net.Conn, error) {
	p.dials.Add(1)
	if p.rtt > 0 {
		timer := time.NewTimer(p.rtt)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", p.addr)
}

type countingNodeControl struct {
	base      tunnel.NodeControl
	openCount atomic.Int64
}

func (c *countingNodeControl) Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	return c.base.Send(ctx, nodeID, msg)
}

func (c *countingNodeControl) OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	c.openCount.Add(1)
	return c.base.OpenStream(ctx, nodeID, instanceID, port)
}

type benchNodeHandler struct {
	connected chan string
}

func (h *benchNodeHandler) NodeConnected(_ context.Context, nodeID, _ string, _ *tunnelv1.Hello) (time.Time, error) {
	select {
	case h.connected <- nodeID:
	default:
	}
	return time.Now(), nil
}

func (*benchNodeHandler) NodeMessage(context.Context, string, *tunnelv1.AgentMessage) error {
	return nil
}

func (*benchNodeHandler) NodeDisconnected(context.Context, string, time.Time) {}

type benchNoopControlHandler struct{}

func (benchNoopControlHandler) HandleControl(context.Context, *tunnelv1.ControlMessage) {}

func runTwentyControlRPCs(ctx context.Context, tb testing.TB, ctrl *Controller, inst sqlc.AgentInstance) {
	tb.Helper()
	for i := range 20 {
		switch i % 4 {
		case 0:
			if _, err := ctrl.agent(inst).Status(ctx); err != nil {
				tb.Fatalf("Status rpc %d: %v", i, err)
			}
		case 1:
			if _, err := ctrl.agent(inst).Activity(ctx); err != nil {
				tb.Fatalf("Activity rpc %d: %v", i, err)
			}
		case 2:
			if _, err := ctrl.agent(inst).SnapshotStatus(ctx); err != nil {
				tb.Fatalf("SnapshotStatus rpc %d: %v", i, err)
			}
		case 3:
			if err := ctrl.agent(inst).StartSnapshot(ctx, runtimeagent.SnapshotRequest{}); err != nil {
				tb.Fatalf("StartSnapshot rpc %d: %v", i, err)
			}
		}
	}
}

func BenchmarkControllerAgent20RPCs(b *testing.B) {
	ca, _, _, err := pki.GenerateCA("Bench CA", clock.Real{})
	if err != nil {
		b.Fatal(err)
	}
	clientCert, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	inst := sqlc.AgentInstance{
		ID:               "ins_bench_1",
		TenantID:         "tnt_bench_1",
		TargetID:         pgtype.Text{String: "tgt_bench_1", Valid: true},
		NodeID:           pgtype.Text{String: "nod_bench_1", Valid: true},
		LastEnsureOpID:   pgtype.Text{String: "op_ens_1", Valid: true},
		RuntimeRunOpID:   pgtype.Text{String: "op_run_1", Valid: true},
		TunnelCertSerial: "ser_bench_1",
	}

	for _, tc := range []struct {
		name string
		rtt  time.Duration
	}{
		{name: "Loopback_0ms", rtt: 0},
		{name: "WAN_25ms", rtt: 25 * time.Millisecond},
		{name: "SlowWAN_50ms", rtt: 50 * time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			srv := startBenchAgentServer(b, ca)
			prov := &benchDialProvider{addr: srv.addr, rtt: tc.rtt}
			ctrl := NewController(Options{
				Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
				PlatformCert: clientCert,
				ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
			})
			b.Cleanup(ctrl.Close)
			ctx := context.Background()

			runTwentyControlRPCs(ctx, b, ctrl, inst)
			prov.dials.Store(0)
			srv.tlsHandshakes.Store(0)

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				runTwentyControlRPCs(ctx, b, ctrl, inst)
			}
			b.StopTimer()

			b.ReportMetric(float64(prov.dials.Load())/float64(b.N), "dials/op")
			b.ReportMetric(float64(srv.tlsHandshakes.Load())/float64(b.N), "tls_handshakes/op")
		})
	}

	b.Run("Cold20RPCs_WAN_25ms", func(b *testing.B) {
		srv := startBenchAgentServer(b, ca)
		prov := &benchDialProvider{addr: srv.addr, rtt: 25 * time.Millisecond}
		ctx := context.Background()

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			ctrl := NewController(Options{
				Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
				PlatformCert: clientCert,
				ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
			})
			b.Cleanup(ctrl.Close)
			runTwentyControlRPCs(ctx, b, ctrl, inst)
			ctrl.Close()
		}
		b.StopTimer()

		b.ReportMetric(float64(prov.dials.Load())/float64(b.N), "dials/op")
		b.ReportMetric(float64(srv.tlsHandshakes.Load())/float64(b.N), "tls_handshakes/op")
	})

	b.Run("TunnelHub_Loopback", func(b *testing.B) {
		srv := startBenchAgentServer(b, ca)
		quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
		handler := &benchNodeHandler{connected: make(chan string, 4)}
		hub := tunnel.NewHub(tunnel.HubConfig{
			Logger:            quiet,
			Handler:           handler,
			CA:                ca,
			HeartbeatInterval: time.Hour,
		})
		hubCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
		if err != nil {
			b.Fatal(err)
		}
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			b.Fatal(err)
		}
		grpcSrv := grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(hubCert, ca))...)
		hub.Register(grpcSrv)
		go func() { _ = grpcSrv.Serve(lis) }()
		b.Cleanup(grpcSrv.Stop)

		nodeID := ids.New(ids.Node)
		instTunnel := inst
		instTunnel.NodeID = pgtype.Text{String: nodeID, Valid: true}
		nodeKey, nodeCSR, err := pki.NewKeyAndCSR(nodeID)
		if err != nil {
			b.Fatal(err)
		}
		nodeLeaf, err := ca.SignNode(nodeCSR, nodeID, time.Hour)
		if err != nil {
			b.Fatal(err)
		}
		nodeCert := tls.Certificate{Certificate: [][]byte{nodeLeaf.Raw}, PrivateKey: nodeKey, Leaf: nodeLeaf}
		agent := tunnel.NewAgent(tunnel.AgentConfig{
			Address:    lis.Addr().String(),
			ServerName: "localhost",
			CA:         ca.Certificate(),
			Certs:      tunnel.NewMemoryCertStore(nodeCert),
			Node:       func() *tunnelv1.NodeInfo { return &tunnelv1.NodeInfo{Hostname: "bench-node"} },
			Handler:    benchNoopControlHandler{},
			Dial: func(ctx context.Context, _ string, _ uint32) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", srv.addr)
			},
			Logger: quiet,
		})
		agentCtx, agentCancel := context.WithCancel(context.Background())
		agentDone := make(chan struct{})
		go func() {
			_ = agent.Run(agentCtx)
			close(agentDone)
		}()
		b.Cleanup(func() {
			agentCancel()
			<-agentDone
		})
		select {
		case <-handler.connected:
		case <-time.After(5 * time.Second):
			b.Fatal("tunnel node did not connect")
		}
		for !hub.Connected(nodeID) {
			time.Sleep(5 * time.Millisecond)
		}

		countingNodes := &countingNodeControl{base: hub}
		nodeProv := node.New(countingNodes)
		ctrl := NewController(Options{
			Logger:       quiet,
			Nodes:        countingNodes,
			PlatformCert: clientCert,
			ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return nodeProv },
		})
		b.Cleanup(ctrl.Close)
		ctx := context.Background()

		runTwentyControlRPCs(ctx, b, ctrl, instTunnel)
		countingNodes.openCount.Store(0)
		srv.tlsHandshakes.Store(0)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			runTwentyControlRPCs(ctx, b, ctrl, instTunnel)
		}
		b.StopTimer()

		b.ReportMetric(float64(countingNodes.openCount.Load())/float64(b.N), "open_streams/op")
		b.ReportMetric(float64(srv.tlsHandshakes.Load())/float64(b.N), "tls_handshakes/op")
	})
}
