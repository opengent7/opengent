package lifecycle

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type trackedAgentServer struct {
	addr            string
	tlsHandshakes   atomic.Int64
	activeConns     atomic.Int64
	totalClosed     atomic.Int64
	lastClientSerMu sync.Mutex
	lastClientSer   string
	connsMu         sync.Mutex
	conns           map[net.Conn]struct{}
}

func startTrackedAgentServer(t *testing.T, ca *pki.CA) *trackedAgentServer {
	t.Helper()
	serverCert, err := pki.NewRuntimeServerCert(clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	ts := &trackedAgentServer{conns: make(map[net.Conn]struct{})}
	mux := http.NewServeMux()
	recordClient := func(r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			ts.lastClientSerMu.Lock()
			ts.lastClientSer = r.TLS.PeerCertificates[0].SerialNumber.Text(16)
			ts.lastClientSerMu.Unlock()
		}
	}
	mux.HandleFunc("/v1/status", func(w http.ResponseWriter, r *http.Request) {
		recordClient(r)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: true, ConfigApplied: true})
	})
	mux.HandleFunc("/v1/activity", func(w http.ResponseWriter, r *http.Request) {
		recordClient(r)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true})
	})
	mux.HandleFunc("/v1/snapshot", func(w http.ResponseWriter, r *http.Request) {
		recordClient(r)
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
		t.Fatal(err)
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  ca.Pool(),
		GetCertificate: func(chi *tls.ClientHelloInfo) (*tls.Certificate, error) {
			ts.tlsHandshakes.Add(1)
			return serverCert.GetCertificate(chi)
		},
	}
	tlsLis := tls.NewListener(rawLis, tlsCfg)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ConnState: func(conn net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				ts.activeConns.Add(1)
				ts.connsMu.Lock()
				ts.conns[conn] = struct{}{}
				ts.connsMu.Unlock()
			case http.StateClosed, http.StateHijacked:
				ts.connsMu.Lock()
				if _, ok := ts.conns[conn]; ok {
					delete(ts.conns, conn)
					ts.connsMu.Unlock()
					ts.activeConns.Add(-1)
					ts.totalClosed.Add(1)
				} else {
					ts.connsMu.Unlock()
				}
			}
		},
	}
	go func() { _ = srv.Serve(tlsLis) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = tlsLis.Close()
	})
	ts.addr = rawLis.Addr().String()
	return ts
}

func (ts *trackedAgentServer) dropAllConns() {
	ts.connsMu.Lock()
	conns := make([]net.Conn, 0, len(ts.conns))
	for c := range ts.conns {
		conns = append(conns, c)
	}
	ts.connsMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (ts *trackedAgentServer) waitActiveConns(t *testing.T, want int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ts.activeConns.Load() == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("activeConns = %d, want %d", ts.activeConns.Load(), want)
}

func (ts *trackedAgentServer) lastClientSerial() string {
	ts.lastClientSerMu.Lock()
	defer ts.lastClientSerMu.Unlock()
	return ts.lastClientSer
}

type switchableDialProvider struct {
	mu    sync.Mutex
	addr  string
	dials atomic.Int64
}

func (p *switchableDialProvider) setAddr(addr string) {
	p.mu.Lock()
	p.addr = addr
	p.mu.Unlock()
}

func (p *switchableDialProvider) Ensure(context.Context, provider.EnsureRequest) error { return nil }

func (p *switchableDialProvider) Stop(context.Context, provider.StopRequest) error { return nil }

func (p *switchableDialProvider) Delete(context.Context, provider.DeleteRequest) error { return nil }

func (p *switchableDialProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Nodes: true, Access: provider.AccessNodeTunnel}
}

func (p *switchableDialProvider) Dial(ctx context.Context, _ provider.Instance, _ uint32) (net.Conn, error) {
	p.dials.Add(1)
	p.mu.Lock()
	addr := p.addr
	p.mu.Unlock()
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

func newAgentPoolTestCA(t *testing.T) (*pki.CA, tls.Certificate) {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("Pool Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return ca, cert
}

func basePoolTestInstance() sqlc.AgentInstance {
	return sqlc.AgentInstance{
		ID:                   "ins_pool_1",
		TenantID:             "tnt_pool_1",
		ProjectID:            "prj_pool_1",
		TargetID:             pgtype.Text{String: "tgt_pool_1", Valid: true},
		NodeID:               pgtype.Text{String: "nod_pool_1", Valid: true},
		DataClass:            "persistent",
		LastEnsureOpID:       pgtype.Text{String: "op_ens_1", Valid: true},
		RuntimeRunOpID:       pgtype.Text{String: "op_run_1", Valid: true},
		TunnelCertSerial:     "ser_1",
		TunnelCertV1Serial:   "ser_v1_1",
		DataGeneration:       1,
		T3MigrationBootEpoch: "ogb_1",
		SandboxImage:         pgtype.Text{String: "img:1", Valid: true},
		SandboxRuntime:       "runc",
		SnapshotKey:          []byte("secret-snapshot-key-material"),
	}
}

func TestControllerAgentPoolKeepAliveReuseAndZeroValueController(t *testing.T) {
	ca, cert := newAgentPoolTestCA(t)
	srv := startTrackedAgentServer(t, ca)
	prov := &switchableDialProvider{addr: srv.addr}
	ctrl := &Controller{
		o: Options{
			Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
			PlatformCert: cert,
			ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
		},
	}
	t.Cleanup(ctrl.Close)

	inst := basePoolTestInstance()
	runTwentyControlRPCs(context.Background(), t, ctrl, inst)

	if got := prov.dials.Load(); got != 1 {
		t.Fatalf("dials = %d, want 1", got)
	}
	if got := srv.tlsHandshakes.Load(); got != 1 {
		t.Fatalf("tlsHandshakes = %d, want 1", got)
	}

	emptyIDInst := inst
	emptyIDInst.ID = ""
	c1 := ctrl.agent(emptyIDInst)
	c2 := ctrl.agent(emptyIDInst)
	if c1 == c2 || c1.ReuseConnections || c2.ReuseConnections {
		t.Fatal("empty instance ID must bypass pool and disable keep-alives")
	}
}

func TestControllerAgentPoolIncarnationBoundaryMatrix(t *testing.T) {
	ca, cert := newAgentPoolTestCA(t)
	base := basePoolTestInstance()

	mutators := []struct {
		name      string
		mutate    func(*sqlc.AgentInstance, *Controller)
		wantEvict bool
	}{
		{
			name:      "same_incarnation_reuses",
			mutate:    func(*sqlc.AgentInstance, *Controller) {},
			wantEvict: false,
		},
		{
			name: "non_incarnation_fields_reuse",
			mutate: func(inst *sqlc.AgentInstance, _ *Controller) {
				inst.State = "running"
				inst.ActualState = "running"
				inst.Revision++
				inst.PolicyGeneration++
				inst.CapabilitySyncRevision++
				inst.T3MigrationMaxSeenBootID++
				inst.SnapshotKey = []byte("other-key")
			},
			wantEvict: false,
		},
		{
			name:      "tenant_id_changed",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.TenantID = "tnt_pool_2" },
			wantEvict: true,
		},
		{
			name:      "project_id_changed",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.ProjectID = "prj_pool_2" },
			wantEvict: true,
		},
		{
			name: "target_id_changed",
			mutate: func(inst *sqlc.AgentInstance, _ *Controller) {
				inst.TargetID = pgtype.Text{String: "tgt_pool_2", Valid: true}
			},
			wantEvict: true,
		},
		{
			name:      "target_id_cleared",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.TargetID = pgtype.Text{} },
			wantEvict: true,
		},
		{
			name: "node_id_changed",
			mutate: func(inst *sqlc.AgentInstance, _ *Controller) {
				inst.NodeID = pgtype.Text{String: "nod_pool_2", Valid: true}
			},
			wantEvict: true,
		},
		{
			name:      "node_id_cleared",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.NodeID = pgtype.Text{} },
			wantEvict: true,
		},
		{
			name:      "data_class_changed",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.DataClass = "ephemeral" },
			wantEvict: true,
		},
		{
			name: "last_ensure_op_changed",
			mutate: func(inst *sqlc.AgentInstance, _ *Controller) {
				inst.LastEnsureOpID = pgtype.Text{String: "op_ens_2", Valid: true}
			},
			wantEvict: true,
		},
		{
			name: "runtime_run_op_changed",
			mutate: func(inst *sqlc.AgentInstance, _ *Controller) {
				inst.RuntimeRunOpID = pgtype.Text{String: "op_run_2", Valid: true}
			},
			wantEvict: true,
		},
		{
			name:      "tunnel_cert_serial_changed",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.TunnelCertSerial = "ser_2" },
			wantEvict: true,
		},
		{
			name:      "tunnel_cert_v1_serial_changed",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.TunnelCertV1Serial = "ser_v1_2" },
			wantEvict: true,
		},
		{
			name:      "data_generation_changed",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.DataGeneration = 2 },
			wantEvict: true,
		},
		{
			name:      "boot_epoch_changed",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.T3MigrationBootEpoch = "ogb_2" },
			wantEvict: true,
		},
		{
			name: "sandbox_image_changed",
			mutate: func(inst *sqlc.AgentInstance, _ *Controller) {
				inst.SandboxImage = pgtype.Text{String: "img:2", Valid: true}
			},
			wantEvict: true,
		},
		{
			name:      "sandbox_runtime_changed",
			mutate:    func(inst *sqlc.AgentInstance, _ *Controller) { inst.SandboxRuntime = "runsc" },
			wantEvict: true,
		},
		{
			name:      "platform_ca_flag_changed",
			mutate:    func(_ *sqlc.AgentInstance, c *Controller) { c.o.PlatformCAPEM = "pem" },
			wantEvict: true,
		},
	}

	for _, tc := range mutators {
		t.Run(tc.name, func(t *testing.T) {
			srv1 := startTrackedAgentServer(t, ca)
			srv2 := startTrackedAgentServer(t, ca)
			prov := &switchableDialProvider{addr: srv1.addr}
			ctrl := NewController(Options{
				Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
				PlatformCert: cert,
				ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
			})
			t.Cleanup(ctrl.Close)

			inst1 := base
			c1 := ctrl.agent(inst1)
			if _, err := c1.Status(context.Background()); err != nil {
				t.Fatalf("first Status: %v", err)
			}
			srv1.waitActiveConns(t, 1)

			inst2 := base
			tc.mutate(&inst2, ctrl)
			if tc.wantEvict {
				prov.setAddr(srv2.addr)
			}
			c2 := ctrl.agent(inst2)
			if tc.wantEvict {
				if c1 == c2 {
					t.Fatalf("expected new client for %s, got reused client", tc.name)
				}
				srv1.waitActiveConns(t, 0)
				if _, err := c2.Status(context.Background()); err != nil {
					t.Fatalf("second Status against fresh incarnation SPKI: %v", err)
				}
				if srv2.tlsHandshakes.Load() != 1 {
					t.Fatalf("new incarnation tlsHandshakes = %d, want 1", srv2.tlsHandshakes.Load())
				}
			} else {
				if c1 != c2 {
					t.Fatalf("expected pooled client reuse for %s, got new client", tc.name)
				}
				if _, err := c2.Status(context.Background()); err != nil {
					t.Fatalf("second Status: %v", err)
				}
				if prov.dials.Load() != 1 {
					t.Fatalf("dials = %d, want 1", prov.dials.Load())
				}
			}
		})
	}
}

func TestControllerAgentPoolMidIncarnationSPKISwapFailsClosed(t *testing.T) {
	ca, cert := newAgentPoolTestCA(t)
	srv1 := startTrackedAgentServer(t, ca)
	srv2 := startTrackedAgentServer(t, ca)
	prov := &switchableDialProvider{addr: srv1.addr}
	ctrl := NewController(Options{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		PlatformCert: cert,
		ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
	})
	t.Cleanup(ctrl.Close)

	inst := basePoolTestInstance()
	if _, err := ctrl.agent(inst).Status(context.Background()); err != nil {
		t.Fatalf("initial Status: %v", err)
	}

	prov.setAddr(srv2.addr)
	srv1.dropAllConns()
	srv1.waitActiveConns(t, 0)

	for attempt := range 2 {
		_, err := ctrl.agent(inst).Status(context.Background())
		if err == nil || !strings.Contains(err.Error(), "runtime server key changed") {
			t.Fatalf("attempt %d: expected SPKI pin failure, got %v", attempt, err)
		}
	}

	inst.LastEnsureOpID = pgtype.Text{String: "op_ens_restarted", Valid: true}
	if _, err := ctrl.agent(inst).Status(context.Background()); err != nil {
		t.Fatalf("restarted incarnation Status: %v", err)
	}
}

func TestControllerAgentPoolDynamicClientCertRotation(t *testing.T) {
	ca, certA := newAgentPoolTestCA(t)
	certB, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	srv := startTrackedAgentServer(t, ca)
	prov := &switchableDialProvider{addr: srv.addr}

	var curCert atomic.Pointer[tls.Certificate]
	curCert.Store(&certA)
	var failCert atomic.Bool

	ctrl := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		GetPlatformClientCert: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			if failCert.Load() {
				return nil, errors.New("cert store unavailable")
			}
			return curCert.Load(), nil
		},
		ProviderFor: func(context.Context, sqlc.AgentInstance) Provider { return prov },
	})
	t.Cleanup(ctrl.Close)

	inst := basePoolTestInstance()
	cA := ctrl.agent(inst)
	if _, err := cA.Status(context.Background()); err != nil {
		t.Fatalf("Status with certA: %v", err)
	}
	if got, want := srv.lastClientSerial(), certA.Leaf.SerialNumber.Text(16); got != want {
		t.Fatalf("server saw serial %s, want certA %s", got, want)
	}
	srv.waitActiveConns(t, 1)

	curCert.Store(&certB)
	cB := ctrl.agent(inst)
	if cA == cB {
		t.Fatal("client cert rotation must evict stale pooled client")
	}
	srv.waitActiveConns(t, 0)
	if _, err := cB.Status(context.Background()); err != nil {
		t.Fatalf("Status with certB: %v", err)
	}
	if got, want := srv.lastClientSerial(), certB.Leaf.SerialNumber.Text(16); got != want {
		t.Fatalf("server saw serial %s, want certB %s", got, want)
	}

	failCert.Store(true)
	cErr := ctrl.agent(inst)
	if cErr == cB || cErr.ReuseConnections {
		t.Fatal("cert loader error must evict cached client and bypass pool")
	}
	srv.waitActiveConns(t, 0)
	if _, err := cErr.Status(context.Background()); err == nil {
		t.Fatal("expected Status failure when client cert loader fails")
	}
}

func TestControllerAgentPoolDroppedConnectionRecovery(t *testing.T) {
	ca, cert := newAgentPoolTestCA(t)
	srv := startTrackedAgentServer(t, ca)
	prov := &switchableDialProvider{addr: srv.addr}
	ctrl := NewController(Options{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		PlatformCert: cert,
		ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
	})
	t.Cleanup(ctrl.Close)

	inst := basePoolTestInstance()
	c1 := ctrl.agent(inst)
	if _, err := c1.Status(context.Background()); err != nil {
		t.Fatalf("initial Status: %v", err)
	}
	if prov.dials.Load() != 1 {
		t.Fatalf("dials = %d, want 1", prov.dials.Load())
	}

	srv.dropAllConns()
	srv.waitActiveConns(t, 0)

	c2 := ctrl.agent(inst)
	if c1 != c2 {
		t.Fatal("same incarnation should keep pooled client for SPKI pin")
	}
	if _, err := c2.Status(context.Background()); err != nil {
		t.Fatalf("Status after dropped keep-alive conn: %v", err)
	}
	if prov.dials.Load() != 2 {
		t.Fatalf("dials after recovery = %d, want 2", prov.dials.Load())
	}
	if _, err := ctrl.agent(inst).Activity(context.Background()); err != nil {
		t.Fatalf("Activity on recovered conn: %v", err)
	}
	if prov.dials.Load() != 2 {
		t.Fatalf("dials after reuse = %d, want 2", prov.dials.Load())
	}
}

func TestControllerAgentPoolTTLLRUAndEvictAndClose(t *testing.T) {
	origNow := timeNow
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	timeNow = func() time.Time { return now }
	t.Cleanup(func() { timeNow = origNow })

	ca, cert := newAgentPoolTestCA(t)
	srv1 := startTrackedAgentServer(t, ca)
	srv2 := startTrackedAgentServer(t, ca)
	srv3 := startTrackedAgentServer(t, ca)
	srv4 := startTrackedAgentServer(t, ca)

	addrs := map[string]string{
		"ins_1": srv1.addr,
		"ins_2": srv2.addr,
		"ins_3": srv3.addr,
		"ins_4": srv4.addr,
	}
	ctrl := NewController(Options{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		PlatformCert: cert,
		ProviderFor: func(_ context.Context, inst sqlc.AgentInstance) Provider {
			return &switchableDialProvider{addr: addrs[inst.ID]}
		},
	})
	ctrl.agentClients.maxEntries = 3
	ctrl.agentClients.idleTTL = 30 * time.Second
	t.Cleanup(ctrl.Close)

	makeInst := func(id string) sqlc.AgentInstance {
		inst := basePoolTestInstance()
		inst.ID = id
		return inst
	}

	c1 := ctrl.agent(makeInst("ins_1"))
	if _, err := c1.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	c2 := ctrl.agent(makeInst("ins_2"))
	if _, err := c2.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	c3 := ctrl.agent(makeInst("ins_3"))
	if _, err := c3.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if got := ctrl.agent(makeInst("ins_1")); got != c1 {
		t.Fatal("expected ins_1 cache hit to promote LRU")
	}

	now = now.Add(time.Second)
	c4 := ctrl.agent(makeInst("ins_4"))
	if _, err := c4.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv2.waitActiveConns(t, 0)
	if srv1.activeConns.Load() != 1 || srv3.activeConns.Load() != 1 || srv4.activeConns.Load() != 1 {
		t.Fatalf("expected ins_2 evicted by LRU and others retained: active=(%d,%d,%d,%d)",
			srv1.activeConns.Load(), srv2.activeConns.Load(), srv3.activeConns.Load(), srv4.activeConns.Load())
	}

	now = now.Add(20 * time.Second)
	if got := ctrl.agent(makeInst("ins_4")); got != c4 {
		t.Fatal("ins_4 should still be warm before TTL")
	}
	now = now.Add(15 * time.Second)
	if got := ctrl.agent(makeInst("ins_4")); got != c4 {
		t.Fatal("ins_4 should still be warm after recent touch")
	}
	srv1.waitActiveConns(t, 0)
	srv3.waitActiveConns(t, 0)

	now = now.Add(31 * time.Second)
	c4Fresh := ctrl.agent(makeInst("ins_4"))
	if c4Fresh == c4 {
		t.Fatal("expired ins_4 must allocate fresh client")
	}
	srv4.waitActiveConns(t, 0)
	if _, err := c4Fresh.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv4.waitActiveConns(t, 1)

	ctrl.evictAgentClient("ins_4")
	srv4.waitActiveConns(t, 0)

	c1Again := ctrl.agent(makeInst("ins_1"))
	if _, err := c1Again.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv1.waitActiveConns(t, 1)
	ctrl.Close()
	srv1.waitActiveConns(t, 0)
}

func TestControllerAgentPoolEvictsOnLifecycleTransitions(t *testing.T) {
	ca, cert := newAgentPoolTestCA(t)
	srv := startTrackedAgentServer(t, ca)
	prov := &switchableDialProvider{addr: srv.addr}

	ctrl, _, _ := drainController(t, nil)
	ctrl.o.PlatformCert = cert
	ctrl.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return prov }
	t.Cleanup(ctrl.Close)

	inst := basePoolTestInstance()
	c1 := ctrl.agent(inst)
	if _, err := c1.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv.waitActiveConns(t, 1)

	op := sqlc.Operation{ID: "op_ens_test", TenantID: inst.TenantID, InstanceID: inst.ID, Type: OpStart}
	if _, err := ctrl.ensured(context.Background(), op, inst); err != nil {
		t.Fatalf("ensured: %v", err)
	}
	srv.waitActiveConns(t, 0)
	if c2 := ctrl.agent(inst); c2 == c1 {
		t.Fatal("ensured must evict pooled agent client")
	}

	c2 := ctrl.agent(inst)
	if _, err := c2.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv.waitActiveConns(t, 1)
	if _, err := ctrl.sendDelete(context.Background(), sqlc.Operation{ID: "op_del_test", TenantID: inst.TenantID, InstanceID: inst.ID, Type: OpDelete}, inst); err != nil {
		t.Fatalf("sendDelete: %v", err)
	}
	srv.waitActiveConns(t, 0)
	if c3 := ctrl.agent(inst); c3 == c2 {
		t.Fatal("sendDelete must evict pooled agent client")
	}
}

func TestControllerAgentPoolConcurrentStressRace(t *testing.T) {
	ca, cert := newAgentPoolTestCA(t)
	srv := startTrackedAgentServer(t, ca)
	prov := &switchableDialProvider{addr: srv.addr}
	ctrl := NewController(Options{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		PlatformCert: cert,
		ProviderFor:  func(context.Context, sqlc.AgentInstance) Provider { return prov },
	})
	ctrl.agentClients.maxEntries = 4
	t.Cleanup(ctrl.Close)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 25 {
				inst := basePoolTestInstance()
				inst.ID = "ins_race_" + string(rune('a'+(worker+i)%6))
				if i%7 == 0 {
					inst.LastEnsureOpID = pgtype.Text{String: "op_r_" + string(rune('0'+(i%3))), Valid: true}
				}
				if _, err := ctrl.agent(inst).Status(context.Background()); err != nil {
					t.Errorf("worker %d iter %d Status: %v", worker, i, err)
					return
				}
				if i%11 == 0 {
					ctrl.evictAgentClient(inst.ID)
				}
			}
		}(g)
	}
	wg.Wait()
	ctrl.Close()
	srv.waitActiveConns(t, 0)
}
