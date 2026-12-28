//go:build integration

package test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func newNodeClient(t *testing.T) (*client, *app.Server) {
	t.Helper()
	return newNodeClientWith(t, nil)
}

func newNodeClientWith(t *testing.T, mutate func(*config.Server), extensions ...sandbox.Registration) (*client, *app.Server) {
	t.Helper()
	return newNodeClientWithDB(t, db, mutate, extensions...)
}

func newNodeClientWithDB(t *testing.T, targetDB *store.Store, mutate func(*config.Server), extensions ...sandbox.Registration) (*client, *app.Server) {
	t.Helper()
	dir := t.TempDir()
	_, certPEM, keyPEM, err := pki.GenerateCA("Test Platform CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca-key.pem")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	if targetDB != db {
		cfg.Bootstrap.InitialPasswordFile = filepath.Join(dir, "initial-admin-password")
	}
	cfg.HTTP.PublicURL = "https://opengent.test"
	cfg.Tunnel = config.Tunnel{
		EnrollPublicAddr: "opengent.test:8443", HubPublicAddr: "opengent.test:8444", ServerName: "localhost",
		CACertFile: certFile, CAKeyFile: keyFile, NodeCertTTL: 720 * time.Hour, RegistrationTokenTTL: 24 * time.Hour,
	}
	if mutate != nil {
		mutate(cfg)
	}
	var logs syncBuffer
	built, err := app.BuildServer(context.Background(), cfg, targetDB, fastArgon, newTestLogger(&logs), extensions...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { checkAuditLogs(t, &logs) })
	return &client{t: t, h: built.Handler}, built
}

type nodePlatform struct {
	t          *testing.T
	built      *app.Server
	hub        *tunnel.Hub
	enrollAddr string
	hubAddr    string
	hubSrv     *grpc.Server
}

func startNodePlatform(t *testing.T, built *app.Server) *nodePlatform {
	t.Helper()
	return startNodePlatformWith(t, built, built.Nodes)
}

func startNodePlatformWith(t *testing.T, built *app.Server, handler tunnel.NodeHandler) *nodePlatform {
	t.Helper()
	return startNodePlatformListen(t, built, handler, "127.0.0.1:0")
}

func startNodePlatformListen(t *testing.T, built *app.Server, handler tunnel.NodeHandler, enrollListen string) *nodePlatform {
	t.Helper()
	np := &nodePlatform{t: t, built: built}
	cert, err := built.CA.IssueServer(testServerNames(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	enroll := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}})))
	tunnelv1.RegisterEnrollmentServiceServer(enroll, &tunnel.EnrollmentServer{
		CA: built.CA, Redeemer: built.Nodes, Instances: built.InstanceTunnels, CertTTL: 720 * time.Hour, Logger: discard,
	})
	lis, err := net.Listen("tcp", enrollListen)
	if err != nil {
		t.Fatal(err)
	}
	enrollAddr := lis.Addr().(*net.TCPAddr)
	if enrollAddr.IP.IsUnspecified() {
		enrollAddr = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: enrollAddr.Port}
	}
	np.enrollAddr = enrollAddr.String()
	go func() { _ = enroll.Serve(lis) }()
	t.Cleanup(enroll.Stop)

	np.hub = tunnel.NewHub(tunnel.HubConfig{
		Logger: discard, Handler: handler, Instances: built.InstanceTunnels, CA: built.CA, HeartbeatInterval: time.Second,
	})
	np.serveHub("127.0.0.1:0")
	t.Cleanup(func() { np.hubSrv.Stop() })
	return np
}

func (np *nodePlatform) serveHub(addr string) {
	np.t.Helper()
	cert, err := np.built.CA.IssueServer(testServerNames(), time.Hour)
	if err != nil {
		np.t.Fatal(err)
	}
	var lis net.Listener
	for range 50 {
		if lis, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		np.t.Fatal(err)
	}
	np.hubAddr = lis.Addr().String()
	np.hubSrv = grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(cert, np.built.CA))...)
	np.hub.Register(np.hubSrv)
	go func() { _ = np.hubSrv.Serve(lis) }()
}

func (np *nodePlatform) runNode(token string) (string, func()) {
	np.t.Helper()
	fp := tunnel.CertificateFingerprint(np.built.CA.Certificate())
	info := &tunnelv1.NodeInfo{
		Hostname: "build-host-1", AgentVersion: "0.1.0-test", Os: "linux", Arch: "amd64", Kernel: "6.8.0",
		FormFactor: "kvm-vm", Kvm: true, SandboxRuntimes: []string{"runc", "runsc"}, CgroupVersion: "2",
		Capacity: &tunnelv1.Resources{CpuMillis: 8000, MemoryBytes: 16 << 30, DiskBytes: 200 << 30},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e, err := tunnel.Enroll(ctx, np.enrollAddr, "localhost", fp, token, info)
	if err != nil {
		np.t.Fatalf("enroll: %v", err)
	}
	agent := tunnel.NewAgent(tunnel.AgentConfig{
		Address: np.hubAddr, ServerName: "localhost", CA: e.CA, Certs: tunnel.NewMemoryCertStore(e.Cert),
		Node: func() *tunnelv1.NodeInfo { return info },
		Heartbeat: func() *tunnelv1.Heartbeat {
			return &tunnelv1.Heartbeat{Used: &tunnelv1.Resources{CpuMillis: 1200}, RunningInstances: 2}
		},
		Dial:    func(context.Context, string, uint32) (net.Conn, error) { return nil, os.ErrNotExist },
		Backoff: tunnel.Backoff{Initial: 50 * time.Millisecond, Max: 300 * time.Millisecond},
		Logger:  discard,
	})
	actx, acancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = agent.Run(actx); close(done) }()
	stop := func() { acancel(); <-done }
	np.t.Cleanup(stop)
	return e.NodeID, stop
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func targetIDs(r response) []string {
	var out []string
	for _, it := range r.body["items"].([]any) {
		out = append(out, it.(map[string]any)["id"].(string))
	}
	return out
}

func TestTargetsAndVisibility(t *testing.T) {
	c, _ := newNodeClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	create := func(token string, body map[string]any) response {
		return c.do(http.MethodPost, "/targets", body, bearer(token), h)
	}

	r := create(w.adminA, map[string]any{"name": "host-a", "type": "docker", "labels": map[string]any{"region": "cn-north"}})
	expect(t, r, http.StatusCreated, "")
	hostA := r.str("id")
	if r.str("status") != "pending" || r.str("visibility") != "tenant" || r.str("min_sandbox_level") != "standard" {
		t.Fatalf("created target: %v", r.body)
	}
	expect(t, create(w.memberA, map[string]any{"name": "x", "type": "docker"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{"name": "x", "type": "docker"}, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, create(w.adminA, map[string]any{"name": "ssh", "type": "ssh", "min_sandbox_level": "gvisor"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.adminA, map[string]any{"name": "lambda", "type": "lambda"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.adminA, map[string]any{"name": "host-a", "type": "docker"}), http.StatusConflict, "CONFLICT")
	hostB := create(w.adminA, map[string]any{"name": "host-b", "type": "docker"}).str("id")

	list := func(token, query string) response {
		return c.do(http.MethodGet, "/targets"+query, nil, bearer(token), h)
	}
	if ids := targetIDs(list(w.memberA, "")); !sameSet(ids, hostA, hostB) {
		t.Fatalf("tenant-shared targets are visible to members: %v", ids)
	}

	vis := func(token, target string, body map[string]any) response {
		return c.do(http.MethodPut, "/targets/"+target+"/visibility", body, bearer(token), h)
	}
	expect(t, vis(w.memberA, hostB, map[string]any{"mode": "projects", "project_ids": []string{w.p3}}), http.StatusForbidden, "PERMISSION_DENIED")
	r = vis(w.adminA, hostB, map[string]any{"mode": "projects", "project_ids": []string{w.p3}})
	expect(t, r, http.StatusOK, "")
	if r.str("visibility") != "projects" || len(r.body["project_ids"].([]any)) != 1 {
		t.Fatalf("visibility: %v", r.body)
	}
	if ids := targetIDs(list(w.memberA, "")); !sameSet(ids, hostA) {
		t.Fatalf("member must not see a target assigned to another project: %v", ids)
	}
	if ids := targetIDs(list(w.adminA, "")); !sameSet(ids, hostA, hostB) {
		t.Fatalf("admin sees all targets: %v", ids)
	}
	expect(t, c.do(http.MethodGet, "/targets/"+hostB, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	if ids := targetIDs(list(w.adminA, "?project_id="+w.p3)); !sameSet(ids, hostA, hostB) {
		t.Fatalf("targets available to p3: %v", ids)
	}
	if ids := targetIDs(list(w.adminA, "?project_id="+w.p1)); !sameSet(ids, hostA) {
		t.Fatalf("targets available to p1: %v", ids)
	}
	expect(t, list(w.memberA, "?project_id="+w.p3), http.StatusNotFound, "NOT_FOUND")
	effective := func(token, project, target string) response {
		return c.do(http.MethodGet, "/lifecycle-policies:effective?project_id="+project+"&target_id="+target, nil, bearer(token), h)
	}
	expect(t, effective(w.memberA, w.p1, hostB), http.StatusNotFound, "NOT_FOUND")
	expect(t, effective(w.adminA, w.p1, hostB), http.StatusNotFound, "NOT_FOUND")
	if hidden, missing := effective(w.memberA, w.p1, hostB), effective(w.memberA, w.p1, ids.New(ids.Target)); errorSignature(hidden) != errorSignature(missing) {
		t.Fatalf("a hidden target must look missing: %s vs %s", hidden.raw(), missing.raw())
	}
	expect(t, effective(w.adminA, w.p3, hostB), http.StatusOK, "")
	expect(t, effective(w.memberA, w.p1, hostA), http.StatusOK, "")

	expect(t, vis(w.adminA, hostB, map[string]any{"mode": "projects", "project_ids": []string{w.p1, w.p3}}), http.StatusOK, "")
	projectsOf := func(r response) []any {
		t.Helper()
		expect(t, r, http.StatusOK, "")
		got, _ := r.body["project_ids"].([]any)
		return got
	}
	if got := projectsOf(c.do(http.MethodGet, "/targets/"+hostB, nil, bearer(w.memberA), h)); len(got) != 1 || got[0] != w.p1 {
		t.Fatalf("a member must only see their own projects on a target: %v", got)
	}
	for _, it := range list(w.memberA, "").body["items"].([]any) {
		if m := it.(map[string]any); m["id"] == hostB && len(m["project_ids"].([]any)) != 1 {
			t.Fatalf("a member must only see their own projects in the target list: %v", m["project_ids"])
		}
	}
	if got := projectsOf(c.do(http.MethodGet, "/targets/"+hostB, nil, bearer(w.adminA), h)); len(got) != 2 {
		t.Fatalf("an admin sees all assigned projects: %v", got)
	}

	expect(t, vis(w.adminA, hostB, map[string]any{"mode": "projects", "project_ids": []string{w.p1}}), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/targets/"+hostB, nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, vis(w.adminA, hostB, map[string]any{"mode": "projects", "project_ids": []string{w.pB}}), http.StatusNotFound, "NOT_FOUND")
	expect(t, vis(w.adminA, hostB, map[string]any{"mode": "projects"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, vis(w.adminA, hostB, map[string]any{"mode": "tenant"}), http.StatusOK, "")

	r = c.do(http.MethodPatch, "/targets/"+hostA, map[string]any{"name": "host-a2", "min_sandbox_level": "gvisor"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("name") != "host-a2" || r.str("min_sandbox_level") != "gvisor" {
		t.Fatalf("update: %v", r.body)
	}
	expect(t, c.do(http.MethodDelete, "/targets/"+hostB, nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/targets/"+hostB, nil, bearer(w.adminA), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/targets/"+hostB, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/targets/"+hostB, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	for action, id := range map[string]string{"createTarget": hostA, "updateTarget": hostA, "deleteTarget": hostB} {
		if n := auditCount(t, action, id, "success"); n != 1 {
			t.Errorf("%s audits: %d", action, n)
		}
	}
	if n := auditCount(t, "setTargetVisibility", hostB, "success"); n != 4 {
		t.Errorf("setTargetVisibility audits: %d", n)
	}

	r = create(w.adminA, map[string]any{"name": "k8s", "type": "kubernetes"})
	expect(t, r, http.StatusCreated, "")
	k8sTarget := r.str("id")
	rt := c.do(http.MethodPost, "/targets/"+k8sTarget+"/registration-tokens", nil, bearer(w.adminA), h)
	expect(t, rt, http.StatusCreated, "")
	if cmd := rt.str("install_command"); !strings.Contains(cmd, "helm upgrade --install opengent-operator") ||
		!strings.Contains(cmd, "--namespace opengent-system") || !strings.Contains(cmd, "--set-file registration.token=") {
		t.Fatalf("kubernetes install command: %s", strings.ReplaceAll(cmd, rt.str("token"), "<token>"))
	}
	expect(t, c.do(http.MethodDelete, "/targets/"+k8sTarget, nil, bearer(w.adminA), h), http.StatusNoContent, "")
}

func TestMemberTargetsBeyondProjectPageLimit(t *testing.T) {
	c, _ := newNodeClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	targetID := ids.New(ids.Target)
	lastProjectID := ""
	var memberID string
	ctx := context.Background()
	if err := db.DB().QueryRowContext(ctx, `SELECT id FROM users WHERE lower(email) = lower($1)`, "member-"+w.slugA+"@example.com").Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		for i := 0; i < 1001; i++ {
			projectID := ids.New(ids.Project)
			lastProjectID = projectID
			if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
				ID: projectID, TenantID: w.tenantA, Name: fmt.Sprintf("bulk-%d", i), Slug: fmt.Sprintf("bulk-%d", i),
			}); err != nil {
				return err
			}
			if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
				ProjectID: projectID, TenantID: w.tenantA, UserID: memberID, Role: "project_member",
			}); err != nil {
				return err
			}
		}
		if _, err := q.CreateTarget(ctx, sqlc.CreateTargetParams{
			ID: targetID, TenantID: w.tenantA, Name: "bulk-target", Type: "docker", MinSandboxLevel: "standard", Labels: []byte(`{}`),
		}); err != nil {
			return err
		}
		if err := q.SetTargetVisibility(ctx, sqlc.SetTargetVisibilityParams{TenantID: w.tenantA, ID: targetID, Visibility: "projects"}); err != nil {
			return err
		}
		return q.AddTargetAssignment(ctx, sqlc.AddTargetAssignmentParams{TargetID: targetID, ProjectID: lastProjectID, TenantID: w.tenantA})
	})
	if err != nil {
		t.Fatal(err)
	}
	list := c.do(http.MethodGet, "/targets", nil, bearer(w.memberA), h)
	expect(t, list, http.StatusOK, "")
	if !containsID(targetIDs(list), targetID) {
		t.Fatalf("member cannot see target assigned to project 1001: %v", targetIDs(list))
	}
	expect(t, c.do(http.MethodGet, "/targets/"+targetID, nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/targets/"+targetID, nil, bearer(w.memberA), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func TestTargetDeleteWaitsForNodeRegistration(t *testing.T) {
	c, _ := newNodeClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	targetID := c.do(http.MethodPost, "/targets", map[string]any{"name": "locked-target", "type": "docker"}, bearer(w.adminA), h).str("id")

	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	nodeID := ids.New(ids.Node)
	if _, err := tx.ExecContext(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id) VALUES ($1, $2, $3)`, nodeID, w.tenantA, targetID); err != nil {
		t.Fatal(err)
	}

	deleteDone := make(chan response, 1)
	go func() {
		deleteDone <- c.do(http.MethodDelete, "/targets/"+targetID, nil, bearer(w.adminA), h)
	}()
	select {
	case r := <-deleteDone:
		t.Fatalf("delete completed before registration committed: %v", r.body)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	r := <-deleteDone
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.GetNodeByID(ctx, nodeID)
		return err
	}); err != nil {
		t.Fatalf("registered node %q disappeared: %v", nodeID, err)
	}
}

func TestNodeEnrollmentAndHeartbeat(t *testing.T) {
	c, built := newNodeClient(t)
	w := setupWorld(t, c)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	h := tenantHeader(w.slugA)
	np := startNodePlatform(t, built)
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "host", "type": "docker"}, bearer(w.adminA), h).str("id")

	expect(t, c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	rt := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h)
	expect(t, rt, http.StatusCreated, "")
	token, cmd := rt.str("token"), rt.str("install_command")
	fp := tunnel.CertificateFingerprint(built.CA.Certificate())
	if !strings.HasPrefix(token, "ogn_") || strings.Contains(cmd, "--token ") || !strings.Contains(cmd, "--token-file \"$og_token_file\"") ||
		!strings.Contains(cmd, "--ca-fingerprint '"+fp+"'") || !strings.Contains(cmd, "--mode 'docker'") ||
		!strings.Contains(cmd, "--url 'https://opengent.test'") || !strings.Contains(cmd, "--proto '=https' --proto-redir '=https'") {
		t.Fatal("install command must use a token file, pinned CA, and HTTPS")
	}

	nodeID, stopNode := np.runNode(token)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := tunnel.Enroll(ctx, np.enrollAddr, "localhost", fp, token, &tunnelv1.NodeInfo{}); err == nil {
		t.Fatal("registration token must be single-use")
	}

	nodes := func() []any {
		return c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
	}
	var node map[string]any
	eventually(t, "node ready with a heartbeat", func() bool {
		items := nodes()
		if len(items) != 1 {
			return false
		}
		node = items[0].(map[string]any)
		return node["status"] == "ready" && node["running_instances"] == float64(2)
	})
	if node["id"] != nodeID || node["hostname"] != "build-host-1" || node["form_factor"] != "kvm-vm" || node["kvm"] != true ||
		len(node["sandbox_runtimes"].([]any)) != 2 || node["capacity"].(map[string]any)["cpu_millis"] != float64(8000) ||
		node["used"].(map[string]any)["cpu_millis"] != float64(1200) {
		t.Fatalf("node capabilities: %v", node)
	}
	if ts, _ := node["last_heartbeat_at"].(string); !strings.HasSuffix(ts, "Z") {
		t.Fatalf("API timestamps must be UTC (RFC 3339 with Z), got %q", ts)
	}
	tg := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h)
	if tg.str("status") != "ready" || tg.body["nodes_ready"] != float64(1) {
		t.Fatalf("target: %v", tg.body)
	}
	expect(t, c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.memberA), h), http.StatusOK, "")

	op := func(token, name string) response {
		return c.do(http.MethodPost, "/targets/"+target+"/nodes/"+nodeID+":"+name, nil, bearer(token), h)
	}
	expect(t, op(w.memberA, "cordon"), http.StatusForbidden, "PERMISSION_DENIED")
	if r := op(w.adminA, "cordon"); r.body["cordoned"] != true {
		t.Fatalf("cordon: %v", r.body)
	}
	if s := c.do(http.MethodGet, "/targets/"+target, nil, bearer(w.adminA), h).str("status"); s != "not_ready" {
		t.Fatalf("target with only a cordoned node must not be schedulable, got %s", s)
	}
	expect(t, op(w.adminA, "uncordon"), http.StatusOK, "")
	dbCtx := context.Background()
	if err := db.WithScopeTx(dbCtx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(dbCtx, `
		INSERT INTO agent_instances
		    (id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, instance_class,
		     cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level)
		SELECT v.id, $1, $2, $3, v.name, v.state, v.desired_state, $4, $5, 'standard-2c4g',
		       2000, 4294967296, 21474836480, r.id, r.image_ref, 'standard'
		FROM (VALUES
		    ('ins_drain_running', 'drain-running', 'running', 'running'),
		    ('ins_drain_starting', 'drain-starting', 'starting', 'running'),
		    ('ins_drain_stopping', 'drain-stopping', 'stopping', 'stopped')
		) v(id, name, state, desired_state)
		CROSS JOIN LATERAL (SELECT id, image_ref FROM runtime_versions WHERE is_default LIMIT 1) r`,
			w.tenantA, w.p1, mustUserID(t, c, w.memberA), target, nodeID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(dbCtx, `
		INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, actor_type, requested_by)
		VALUES ('op_drain_starting', $1, $2, 'ins_drain_starting', 'start', 'running', 'system', NULL),
		       ('op_drain_stopping', $1, $2, 'ins_drain_stopping', 'stop', 'running', 'system', NULL)`, w.tenantA, w.p1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := op(w.adminA, "drain"); r.body["cordoned"] != true || r.body["draining"] != true {
		t.Fatalf("drain: %v", r.body)
	}
	expect(t, op(w.adminA, "drain"), http.StatusOK, "")
	var runningState, runningDesired, startingDesired, stoppingDesired string
	var hibernateOps, stoppingHibernateOps int
	if err := db.WithScopeTx(dbCtx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(dbCtx, `
		SELECT r.state, r.desired_state, s.desired_state, x.desired_state,
		       (SELECT count(*) FROM operations WHERE tenant_id = $1 AND instance_id = r.id AND type = 'hibernate'),
		       (SELECT count(*) FROM operations WHERE tenant_id = $1 AND instance_id = x.id AND type = 'hibernate')
		FROM agent_instances r
		JOIN agent_instances s ON s.tenant_id = r.tenant_id AND s.id = 'ins_drain_starting'
		JOIN agent_instances x ON x.tenant_id = r.tenant_id AND x.id = 'ins_drain_stopping'
		WHERE r.tenant_id = $1 AND r.id = 'ins_drain_running'`, w.tenantA).Scan(
			&runningState, &runningDesired, &startingDesired, &stoppingDesired, &hibernateOps, &stoppingHibernateOps)
	}); err != nil {
		t.Fatal(err)
	}
	if runningState != "hibernating" || runningDesired != "hibernated" || startingDesired != "hibernated" || hibernateOps != 1 ||
		stoppingDesired != "stopped" || stoppingHibernateOps != 0 {
		t.Fatalf("drain states: running=%s/%s starting=%s stopping=%s hibernate_ops=%d/%d",
			runningState, runningDesired, startingDesired, stoppingDesired, hibernateOps, stoppingHibernateOps)
	}
	if err := db.WithScopeTx(dbCtx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(dbCtx, `
		INSERT INTO agent_instances
		    (id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, instance_class,
		     cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level)
		SELECT v.id, $1, $2, $3, v.name, v.state, v.desired_state, $4, $5, 'standard-2c4g',
		       2000, 4294967296, 21474836480, r.id, r.image_ref, 'standard'
		FROM (VALUES
		    ('ins_drain_hibernated', 'drain-hibernated', 'hibernated', 'hibernated'),
		    ('ins_drain_stopped', 'drain-stopped', 'stopped', 'stopped')
		) v(id, name, state, desired_state)
		CROSS JOIN LATERAL (SELECT id, image_ref FROM runtime_versions WHERE is_default LIMIT 1) r`,
			w.tenantA, w.p1, mustUserID(t, c, w.memberA), target, nodeID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for id, action := range map[string]string{"ins_drain_hibernated": "wake", "ins_drain_stopped": "start"} {
		r := c.do(http.MethodPost, "/instances/"+id+":"+action, nil, bearer(w.memberA), h)
		expect(t, r, http.StatusConflict, "INVALID_STATE")
		details, _ := r.body["error"].(map[string]any)["details"].(map[string]any)
		if details["node_status"] != "draining" || details["node_id"] != nodeID {
			t.Fatalf("%s on a draining node: %v", action, r.body)
		}
	}
	expect(t, c.do(http.MethodPost, "/targets/"+target+"/nodes/nod_01m4mc4g1cr0jdvt99tx5k8mtn:cordon", nil, bearer(w.adminA), h),
		http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodDelete, "/targets/"+target, nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")

	tok2 := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h).str("token")
	liveID, stopLive := np.runNode(tok2)
	eventually(t, "second node connected", func() bool { return np.hub.Connected(liveID) })
	expect(t, c.do(http.MethodDelete, "/targets/"+target+"/nodes/"+liveID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	eventually(t, "removed node disconnected", func() bool { return !np.hub.Connected(liveID) })
	time.Sleep(time.Second)
	if np.hub.Connected(liveID) {
		t.Fatal("a removed node must not reconnect")
	}
	stopLive()

	if err := db.WithScopeTx(dbCtx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(dbCtx, `
		INSERT INTO agent_instances
		    (id, tenant_id, project_id, owner_id, name, state, target_id, node_id, instance_class,
		     cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level)
		SELECT 'ins_node_delete_guard', $1, $2, $3, 'node-delete-guard', 'stopped', $4, $5,
		       'standard-2c4g', 2000, 4294967296, 21474836480, id, image_ref, 'standard'
		FROM runtime_versions WHERE is_default LIMIT 1`, w.tenantA, w.p1, mustUserID(t, c, w.memberA), target, nodeID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodDelete, "/targets/"+target+"/nodes/"+nodeID, nil, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")
	if err := db.WithScopeTx(dbCtx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(dbCtx, `UPDATE agent_instances SET state = 'purged' WHERE id IN ('ins_node_delete_guard', 'ins_drain_running', 'ins_drain_starting', 'ins_drain_stopping', 'ins_drain_hibernated', 'ins_drain_stopped')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	stopNode()
	execPlatform(t, `UPDATE target_nodes SET last_heartbeat_at = now() - interval '3 minutes' WHERE id = $1`, nodeID)
	if s := nodes()[0].(map[string]any)["status"]; s != "not_ready" {
		t.Fatalf("stale node status: %v", s)
	}

	expect(t, c.do(http.MethodDelete, "/targets/"+target+"/nodes/"+nodeID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	if len(nodes()) != 0 {
		t.Fatal("node must be removed")
	}
	if _, err := built.Nodes.NodeConnected(context.Background(), nodeID, "", &tunnelv1.Hello{Node: &tunnelv1.NodeInfo{}}); err == nil {
		t.Fatal("a removed node must be rejected when it reconnects")
	}
	expect(t, c.do(http.MethodDelete, "/targets/"+target, nil, bearer(w.adminA), h), http.StatusNoContent, "")

	if n := auditCount(t, "registerNode", nodeID, "success"); n != 1 {
		t.Errorf("registerNode audits: %d", n)
	}
	for action, want := range map[string]int{"cordonNode": 1, "drainNode": 2, "deleteTargetNode": 1} {
		if n := auditCount(t, action, nodeID, "success"); n != want {
			t.Errorf("%s audits: %d, want %d", action, n, want)
		}
	}
}

func TestNodeCapabilitiesRefresh(t *testing.T) {
	c, built := newNodeClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	np := startNodePlatform(t, built)
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "host", "type": "docker"}, bearer(w.adminA), h).str("id")
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h).str("token")
	nodeID, _ := np.runNode(token)
	node := func() map[string]any {
		items, _ := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		if len(items) != 1 {
			return nil
		}
		return items[0].(map[string]any)
	}
	eventually(t, "node ready", func() bool { n := node(); return n != nil && n["status"] == "ready" })

	update := func(info *tunnelv1.NodeInfo) error {
		return built.Nodes.NodeMessage(context.Background(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_NodeInfo{NodeInfo: info}})
	}
	info := &tunnelv1.NodeInfo{
		Hostname: "build-host-1", AgentVersion: "0.1.0-test", Os: "linux", Arch: "amd64", Kernel: "6.8.0",
		FormFactor: "kvm-vm", Kvm: true, SandboxRuntimes: []string{"runc", "kata"}, CgroupVersion: "2",
		Capacity: &tunnelv1.Resources{CpuMillis: 4000, MemoryBytes: 8 << 30, DiskBytes: 100 << 30},
	}
	if err := update(info); err != nil {
		t.Fatal(err)
	}
	n := node()
	if rt := n["sandbox_runtimes"].([]any); len(rt) != 2 || rt[1] != "kata" || n["capacity"].(map[string]any)["cpu_millis"] != float64(4000) ||
		n["status"] != "ready" {
		t.Fatalf("refreshed capabilities: %v", n)
	}
	tooMany := make([]string, 65)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("rt-%d", i)
	}
	if err := update(&tunnelv1.NodeInfo{SandboxRuntimes: tooMany}); err == nil {
		t.Fatal("an update with too many runtimes must be rejected")
	}
	if rt := node()["sandbox_runtimes"].([]any); len(rt) != 2 {
		t.Fatalf("a rejected update must not change the node: %v", rt)
	}
	expect(t, c.do(http.MethodDelete, "/targets/"+target+"/nodes/"+nodeID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	if err := update(info); !errors.Is(err, tunnel.ErrNodeRemoved) {
		t.Fatalf("update from a removed node: %v", err)
	}
}

func TestRegistrationTokenExpiry(t *testing.T) {
	c, built := newNodeClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	np := startNodePlatform(t, built)
	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "host", "type": "docker"}, bearer(w.adminA), h).str("id")
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h).str("token")
	execPlatform(t, `UPDATE registration_tokens SET expires_at = now() - interval '1 minute' WHERE target_id = $1`, target)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := tunnel.Enroll(ctx, np.enrollAddr, "localhost", tunnel.CertificateFingerprint(built.CA.Certificate()), token, &tunnelv1.NodeInfo{}); err == nil {
		t.Fatal("expired registration token must be rejected")
	}
}

func TestSSHTargetInstallCommand(t *testing.T) {
	c, _ := newNodeClient(t)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "vps-1", "type": "ssh"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	rt := c.do(http.MethodPost, "/targets/"+r.str("id")+"/registration-tokens", nil, bearer(w.adminA), h)
	expect(t, rt, http.StatusCreated, "")
	if cmd := rt.str("install_command"); !strings.Contains(cmd, "/install/node.sh") || !strings.Contains(cmd, "--mode 'ssh'") {
		t.Fatalf("install command: %s", cmd)
	}
}
