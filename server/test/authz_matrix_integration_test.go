//go:build integration

package test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type matrixOp struct {
	id, method, path   string
	public             bool
	header, tenantPath bool
	hasBody            bool
	example            any
}

func matrixOps(t *testing.T) []matrixOp {
	t.Helper()
	spec, err := gen.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	var out []matrixOp
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			o := matrixOp{
				id: strings.ToLower(op.OperationID[:1]) + op.OperationID[1:], method: method, path: path,
				public: op.Security != nil && len(*op.Security) == 0, hasBody: op.RequestBody != nil,
			}
			if o.hasBody && op.RequestBody.Value != nil {
				if mt := op.RequestBody.Value.Content.Get("application/json"); mt != nil {
					o.example = mt.Example
					if o.example == nil {
						for _, ex := range mt.Examples {
							if ex.Value != nil && ex.Value.Value != nil {
								o.example = ex.Value.Value
								break
							}
						}
					}
				}
			}
			for _, p := range append(append(openapi3.Parameters{}, item.Parameters...), op.Parameters...) {
				switch {
				case p.Value.In == openapi3.ParameterInHeader && strings.EqualFold(p.Value.Name, "X-OpenGent-Tenant"):
					o.header = true
				case p.Value.In == openapi3.ParameterInPath && p.Value.Name == "tenant":
					o.tenantPath = true
				}
			}
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

type matrixFixture struct {
	w                      world
	adminB, peer, outsider string
	peerID, outsiderID     string
	targetB, instanceB     string
	real                   map[string]string
	tokens                 map[string]string
	plaintexts             []string
}

var pathParam = regexp.MustCompile(`\{(\w+)\}`)

func paramKey(path, name string) string {
	switch name {
	case "provider":
		if strings.HasPrefix(path, "/model-gateway/") {
			return "gw_provider"
		}
		return "model_provider"
	case "plugin":
		if strings.HasPrefix(path, "/agent-plugins") {
			return "agent_plugin"
		}
		return "gw_plugin"
	case "key":
		switch {
		case strings.HasPrefix(path, "/service-accounts"):
			return "sa_key"
		case strings.HasPrefix(path, "/me/model-keys"):
			return "my_model_key"
		}
		return "virtual_key"
	case "operation":
		if strings.HasPrefix(path, "/model-gateway/") {
			return "gw_operation"
		}
		return "operation"
	case "version":
		if strings.HasPrefix(path, "/agent-plugins") {
			return "plugin_version"
		}
		return "agent_version"
	case "revision":
		if strings.HasPrefix(path, "/custom-images") {
			return "image_revision"
		}
		return "route_revision"
	}
	return name
}

func randomLike(key, existing string) string {
	switch key {
	case "image_revision":
		return "999"
	case "level", "tenant", "platform":
		return existing
	}
	if i := strings.IndexByte(existing, '_'); i > 0 && i <= 5 && len(existing) > 20 {
		return ids.New(ids.Kind(existing[:i]))
	}
	return "no-such-" + strings.ReplaceAll(key, "_", "-")
}

func (f *matrixFixture) fill(t *testing.T, o matrixOp, random bool) string {
	t.Helper()
	return pathParam.ReplaceAllStringFunc(o.path, func(m string) string {
		name := m[1 : len(m)-1]
		key := paramKey(o.path, name)
		v, ok := f.real[key]
		if !ok {
			t.Fatalf("%s: no fixture for path parameter %s (%s)", o.id, name, key)
		}
		if random {
			return randomLike(key, v)
		}
		return v
	})
}

func (o matrixOp) hasIDParam() bool {
	for _, m := range pathParam.FindAllStringSubmatch(o.path, -1) {
		if m[1] != "tenant" && m[1] != "level" && m[1] != "tenant_slug" {
			return true
		}
	}
	return false
}

func (f *matrixFixture) body(o matrixOp) any {
	if !o.hasBody {
		return nil
	}
	switch o.id {
	case "addProjectMember":
		return map[string]any{"user_id": f.outsiderID, "role": "project_member"}
	case "transferInstance":
		return map[string]any{"owner_id": f.peerID}
	case "createInstanceShare":
		return map[string]any{"grantee_id": f.peerID, "duration_minutes": 60}
	case "setInstanceSecretBindings":
		return map[string]any{"secret_ids": []string{f.real["secret"]}}
	case "updateInstanceClass":
		return map[string]any{"key": "matrix-4c8g", "name": "Renamed", "cpu_millis": 4000, "memory_bytes": 8 << 30, "disk_bytes": 50 << 30}
	case "rejectEgressRuleRequest", "rejectCustomImageRevision", "waiveCustomImageBuildScan", "archiveInstance":
		return map[string]any{"reason": "matrix probe"}
	case "createSSHInstall":
		// TEST-NET-1：即使越权通过也不会连到真实主机。
		return map[string]any{"host": "192.0.2.10", "port": 22, "username": "root", "password": "matrix-password"}
	}
	if o.example != nil {
		return o.example
	}
	return map[string]any{}
}

type matrixResponse struct {
	response
	raw string
}

// 附带单请求超时，防止认证通过后的事件流阻塞探测。
func matrixDo(c *client, method, path string, body any, opts ...opt) matrixResponse {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequestWithContext(ctx, method, "/api/v1"+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "integration-test")
	for _, o := range opts {
		o(req)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	out := matrixResponse{response: response{status: rec.Code, header: rec.Header()}, raw: rec.Body.String()}
	if rec.Body.Len() > 0 && strings.Contains(rec.Header().Get("Content-Type"), "json") {
		_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	}
	return out
}

type outcome struct {
	status  int
	code    string
	details string
}

func outcomeOf(r response) outcome {
	o := outcome{status: r.status, code: r.code()}
	if e, ok := r.body["error"].(map[string]any); ok && e["details"] != nil {
		b, _ := json.Marshal(e["details"])
		o.details = string(b)
	}
	return o
}

func (o outcome) String() string {
	if o.details != "" {
		return fmt.Sprintf("%d %s %s", o.status, o.code, o.details)
	}
	return fmt.Sprintf("%d %s", o.status, o.code)
}

func newMatrixFixture(t *testing.T) (*client, *matrixFixture) {
	t.Helper()
	c := newClient(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = gatewayMasterKey
		cfg.ModelGateway.Enabled, cfg.ModelGateway.PublicURL = true, "https://llm.opengent.test"
	})
	w := setupWorld(t, c)
	f := &matrixFixture{w: w, real: map[string]string{}, tokens: map[string]string{}}
	ctx := context.Background()
	hA := tenantHeader(w.slugA)

	const pw = "authz-password-1"
	mail := func(name string) string { return name + "-matrix-" + w.slugA + "@example.com" }
	adminB, peer, outsider := createUser(t, mail("adminb"), pw), createUser(t, mail("peer"), pw), createUser(t, mail("outsider"), pw)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		for _, m := range []struct{ tenant, user, role string }{
			{w.tenantB, adminB, "tenant_admin"}, {w.tenantA, peer, "member"}, {w.tenantA, outsider, "member"},
		} {
			if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: m.tenant, UserID: m.user, Role: m.role}); err != nil {
				return err
			}
		}
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{ProjectID: w.p1, TenantID: w.tenantA, UserID: peer, Role: "project_member"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	login := func(name string) string {
		r := c.login(mail(name), pw)
		expect(t, r, http.StatusOK, "")
		return r.str("access_token")
	}
	f.adminB, f.peer, f.outsider = login("adminb"), login("peer"), login("outsider")
	f.peerID, f.outsiderID = peer, outsider
	memberA := mustUserID(t, c, w.memberA)
	adminA := mustUserID(t, c, w.adminA)

	create := func(key, path string, body any, tok string, opts ...opt) string {
		t.Helper()
		r := c.do(http.MethodPost, path, body, append([]opt{bearer(tok)}, opts...)...)
		if r.status != http.StatusCreated && r.status != http.StatusOK && r.status != http.StatusAccepted {
			t.Fatalf("seed %s: POST %s: %d %v", key, path, r.status, r.body)
		}
		id := r.str("id")
		if inv, ok := r.body["invitation"].(map[string]any); ok && id == "" {
			id, _ = inv["id"].(string)
		}
		if id == "" {
			t.Fatalf("seed %s: no id in %v", key, r.body)
		}
		if tok := r.str("token"); tok != "" {
			f.tokens[key] = tok
		}
		for _, field := range []string{"token", "key", "secret", "api_key"} {
			if v := r.str(field); len(v) >= 16 {
				f.plaintexts = append(f.plaintexts, v)
			}
		}
		f.real[key] = id
		return id
	}

	f.plaintexts = append(f.plaintexts, "s3cr3t-value", "sk-matrix-0001", "sk-ant-matrix", "matrix-oidc-secret-5678")
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/sso", map[string]any{ //nolint:gosec // test fixture value
		"issuer": "https://login.matrix.example", "client_id": "opengent", "client_secret": "matrix-oidc-secret-5678",
		"role_mappings": []any{}, "enabled": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	f.real["tenant"] = w.slugA
	f.real["project"] = w.p1
	f.real["user"] = memberA
	f.real["level"] = "project"
	f.real["scope_id"] = w.p1

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f.real["runtime_version"] = rv
	f.real["agent"] = "claude-code"
	f.real["agent_version"] = ids.New(ids.AgentVersion)
	f.real["platform"] = "linux-x64"
	f.real["plan"] = "pln_default"
	f.real["gw_plugin"] = domain.GatewayPluginIDs["cliproxyapi"]
	f.real["rollout"] = ids.New(ids.RuntimeRollout)
	f.real["signup_request"] = ids.New(ids.SignupRequest)
	f.real["pool_grant"] = ids.New(ids.PoolGrant)
	f.real["renewal"] = ids.New(ids.RelayCertRenewal)
	f.real["channel"] = "stable"
	f.real["asset"] = ids.New(ids.BrandAsset)
	f.real["preset"] = "agent-artifacts"
	f.real["tenant_slug"] = w.slugA
	f.real["driver"] = "claudeAgent"
	f.real["provider_request"] = ids.New(ids.ProviderRequest)
	f.real["instruction"] = ids.New(ids.Instruction)
	f.real["subagent"] = ids.New(ids.Subagent)
	f.real["request_id"] = ids.New(ids.ModelRequest)
	f.real["override"] = ids.New(ids.CLIOverride)
	f.real["exporter"] = ids.New(ids.OTLPExporter)

	target := createTargetOfType(t, w.tenantA, "docker")
	f.real["target"] = target
	node, install := ids.New(ids.Node), ids.New(ids.SSHInstall)
	f.real["node"], f.real["install"] = node, install
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		if err := q.CreateTargetNode(ctx, sqlc.CreateTargetNodeParams{
			ID: node, TenantID: w.tenantA, TargetID: target, Hostname: "node-a", AgentVersion: "test", Arch: "amd64",
		}); err != nil {
			return err
		}
		_, err := q.CreateSSHInstall(ctx, sqlc.CreateSSHInstallParams{
			ID: install, TenantID: w.tenantA, TargetID: target, Host: "10.0.0.10", Port: 22, Username: "root",
			AuthMethod: "password", HostKeyFingerprint: "SHA256:test",
		})
		return err
	}); err != nil {
		t.Fatalf("seed target: %v", err)
	}

	inst := ids.New(ids.Instance)
	f.real["instance"] = inst
	op, snap, grant := ids.New(ids.Operation), ids.New(ids.Snapshot), ids.New(ids.BreakGlassGrant)
	f.real["operation"], f.real["snapshot"], f.real["grant"] = op, snap, grant
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberA, Name: "matrix", InstanceClass: "standard-2c4g",
			TargetID: pgtype.Text{String: target, Valid: true}, CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running', node_id = $2 WHERE id = $1`, inst, node); err != nil {
			return err
		}
		if _, err := q.CreateOperation(ctx, sqlc.CreateOperationParams{
			ID: op, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, Type: "start", Status: "succeeded", ActorType: "user",
			RequestedBy: pgtype.Text{String: memberA, Valid: true},
		}); err != nil {
			return err
		}
		if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
			ID: snap, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: memberA, Type: "manual",
			ObjectKey: "snapshots/" + snap, RuntimeVersionID: pgtype.Text{String: rv, Valid: true},
		}); err != nil {
			return err
		}
		_, err := q.CreateBreakGlassGrant(ctx, sqlc.CreateBreakGlassGrantParams{
			ID: grant, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: memberA, RequesterID: adminA,
			Reason: "matrix probe", DurationMinutes: 30, ApprovalMode: "owner_approval", Status: "pending", Kind: "break_glass",
			ApprovalDeadline: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
		})
		return err
	}); err != nil {
		t.Fatalf("seed instance: %v", err)
	}

	create("secret", "/secrets", map[string]any{"scope": "tenant", "name": "matrix", "type": "env", "env_name": "MATRIX_TOKEN", "value": "s3cr3t-value"}, w.adminA, hA)
	create("model_provider", "/model-providers", map[string]any{
		"type": "openai", "name": "matrix", "api_key": "sk-matrix-0001", "base_url": "https://llm.example.com/v1",
		"models": []map[string]any{{"slug": "matrix-model"}},
	}, w.adminA, hA)
	create("class", "/instance-classes", map[string]any{
		"key": "matrix-4c8g", "name": "Matrix", "cpu_millis": 4000, "memory_bytes": 8 << 30, "disk_bytes": 50 << 30,
	}, w.adminA, hA)
	create("rule", "/egress-rules", map[string]any{"domain": "matrix.example.org", "action": "allow"}, w.adminA, hA)
	create("egress_request", "/egress-rule-requests", map[string]any{"project_id": w.p2, "domain": "req.example.org", "reason": "matrix"}, w.memberA, hA)
	sa := create("service_account", "/service-accounts", map[string]any{"name": "matrix", "role": "project_member", "project_ids": []string{w.p1}, "scopes": []string{"read", "write"}}, w.adminA, hA)
	create("sa_key", "/service-accounts/"+sa+"/keys", map[string]any{"name": "key", "expires_in_days": 1}, w.adminA, hA)
	create("skill", "/skills", map[string]any{"scope": "tenant", "name": "matrix-skill", "applicable_agents": []string{"claude-code"}}, w.adminA, hA)
	create("mcp_server", "/mcp-servers", map[string]any{
		"scope": "tenant", "name": "matrix-mcp", "kind": "remote",
		"remote": map[string]any{"url": "https://mcp.example.org/matrix", "transport": "streamable_http"},
	}, w.adminA, hA)
	create("agent_plugin", "/agent-plugins", map[string]any{"name": "matrix-plugin", "agent": "claude-code"}, w.adminA, hA)
	f.real["plugin_version"] = ids.New(ids.AgentPluginVersion)
	create("id", "/tenant-domains", map[string]any{"domain": "matrix-" + w.slugA + ".example.com"}, w.adminA, hA)
	create("invitation", "/tenants/"+w.slugA+"/members", map[string]any{"email": "invitee-" + w.slugA + "@example.com", "role": "member"}, w.adminA)

	gw := create("gw_provider", "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "matrix-native", "upstream_provider": "anthropic", "upstream_base_url": "https://upstream.example.com",
	}, w.adminA, hA)
	create("account", "/model-gateway/providers/"+gw+"/accounts", map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-ant-matrix"}, w.adminA, hA)
	create("model", "/model-gateway/providers/"+gw+"/models", map[string]any{
		"backend_model": "claude-matrix", "model_slug": "matrix-slug", "protocols": []string{"anthropic"},
	}, w.adminA, hA)
	create("model_unused", "/model-gateway/providers/"+gw+"/models", map[string]any{
		"backend_model": "claude-unused", "model_slug": "unused-slug", "protocols": []string{"anthropic"},
	}, w.adminA, hA)
	rg := create("route_group", "/model-route-groups", map[string]any{
		"name": "matrix", "model_slug": "matrix-slug",
		"members": []any{map[string]any{"provider_id": gw, "backend_model": "claude-matrix", "protocol": "anthropic"}},
	}, w.adminA, hA)
	_ = create("policy", "/model-gateway/policies", map[string]any{
		"name": "matrix-policy", "priority": 100, "mode": "audit_only",
		"actions": map[string]any{"cap_max_tokens": 4096},
	}, w.adminA, hA)
	pub := c.do(http.MethodPost, "/model-route-groups/"+rg+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), hA)
	expect(t, pub, http.StatusOK, "")
	revs := c.do(http.MethodGet, "/model-route-groups/"+rg+"/revisions", nil, bearer(w.adminA), hA)
	expect(t, revs, http.StatusOK, "")
	if it := items(revs); len(it) > 0 {
		f.real["route_revision"], _ = it[0]["id"].(string)
	}
	if f.real["route_revision"] == "" {
		t.Fatalf("no route revision: %v", revs.body)
	}
	gwOp := ids.New(ids.Operation)
	f.real["gw_operation"] = gwOp
	gwSignin := ids.New(ids.ModelGatewaySignin)
	f.real["signin"] = gwSignin
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		if _, err := q.CreateModelGatewayOperation(ctx, sqlc.CreateModelGatewayOperationParams{
			ID: gwOp, TenantID: w.tenantA, ProviderID: gw, Type: "rotate_inference_key",
		}); err != nil {
			return err
		}
		_, err := q.CreateModelGatewaySubscriptionSignin(ctx, sqlc.CreateModelGatewaySubscriptionSigninParams{
			ID: gwSignin, TenantID: w.tenantA, ProviderID: gw, UpstreamProvider: "copilot", FlowKind: "device_code",
			AccountLabel: "matrix-sub", UserCode: "ABCD-1234", VerificationUri: "https://github.com/login/device",
			PollIntervalSec: 5,
			TosAcceptedBy:   pgtype.Text{String: adminA, Valid: true},
			TosAcceptedAt:   pgtype.Timestamptz{Time: time.Now(), Valid: true},
			ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
			CreatedBy:       pgtype.Text{String: adminA, Valid: true},
		})
		return err
	}); err != nil {
		t.Fatalf("seed gateway operation/signin: %v", err)
	}

	img := create("custom_image", "/custom-images", map[string]any{
		"key": "matrix", "name": "Matrix", "spec": map[string]any{"version": 1, "apt": []string{"jq"}},
	}, w.adminA, hA)
	f.real["image_revision"] = "1"
	build := ids.New(ids.CustomImageBuild)
	f.real["build"] = build
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		_, err := q.CreateCustomImageBuild(ctx, sqlc.CreateCustomImageBuildParams{
			ID: build, TenantID: w.tenantA, CustomImageID: img, Revision: 1, RuntimeVersionID: rv, BaseImageRef: fakeDigestImage(),
			Platform: "linux/amd64", Trigger: "manual",
		})
		return err
	}); err != nil {
		t.Fatalf("seed build: %v", err)
	}

	f.real["session"] = sessionIDOf(t, w.memberA, memberA)
	create("token", "/me/api-tokens", map[string]any{"name": "matrix", "scopes": []string{"read"}, "expires_in_days": 1}, w.memberA)
	create("token_rw", "/me/api-tokens", map[string]any{"name": "matrix-rw", "scopes": []string{"read", "write"}, "expires_in_days": 1}, w.memberA)
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_model_virtual_keys": true,
	}, bearer(w.adminA)), http.StatusOK, "")
	mk := create("my_model_key", "/me/model-keys", map[string]any{"project_id": w.p1, "name": "matrix"}, w.memberA, hA)
	f.real["virtual_key"] = mk
	ntf := ids.New(ids.Notification)
	f.real["notification"] = ntf
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA, UserID: memberA}, func(q *sqlc.Queries) error {
		return q.CreateNotification(ctx, sqlc.CreateNotificationParams{
			ID: ntf, UserID: memberA, TenantID: pgtype.Text{String: w.tenantA, Valid: true}, Type: "test", Title: "t", Body: "b", Data: []byte(`{}`),
			CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		})
	}); err != nil {
		t.Fatalf("seed notification: %v", err)
	}

	// Trial claims provision an ephemeral sandbox owned by the claiming admin, who must be a project member.
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{ProjectID: w.p1, TenantID: w.tenantA, UserID: adminA, Role: "project_member"})
		return err
	}); err != nil {
		t.Fatalf("add admin to project: %v", err)
	}
	evSuite := create("suite", "/eval/suites", map[string]any{
		"project_id": w.p1, "name": "matrix-eval-suite", "description": "authz matrix eval fixture",
		"seed_kind": "git_ref", "seed_ref": "https://example.com/repo.git@v1", "seed_digest": "sha256:matrixseed0001",
	}, w.adminA, hA)
	evRun := create("run", "/eval/suites/"+evSuite+"/runs", map[string]any{
		"verdict_mode": "advisory",
		"arms":         []any{map[string]any{"arm_key": "control", "route_group_id": rg, "max_concurrency": 1}},
	}, w.adminA, hA)
	evTrial := create("trial", "/eval/runs/"+evRun+"/trials", map[string]any{
		"arm": map[string]any{"arm_key": "control", "route_group_id": rg, "max_concurrency": 1}, "target_id": target,
	}, w.adminA, hA)
	evFixture := ids.New(ids.EvalRecordedFixture)
	f.real["fixture"] = evFixture
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA, UserID: adminA}, func(q *sqlc.Queries) error {
		_, err := q.CreateEvalRecordedFixture(ctx, sqlc.CreateEvalRecordedFixtureParams{
			ID:                 evFixture,
			TenantID:           w.tenantA,
			SuiteID:            evSuite,
			SourceTrialID:      evTrial,
			SourceKind:         "eval_trial",
			Name:               "matrix-fixture",
			SecretScanStatus:   "clean",
			SecretScanFindings: []byte(`[]`),
			FixtureDigest:      "sha256:matrixfixture0001",
			EncryptedFixture:   []byte(`enc`),
			CreatedBy:          adminA,
		})
		return err
	}); err != nil {
		t.Fatalf("seed eval fixture: %v", err)
	}

	f.targetB = createTargetOfType(t, w.tenantB, "docker")
	f.instanceB = ids.New(ids.Instance)
	memberB := mustUserID(t, c, w.memberB)
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: f.instanceB, TenantID: w.tenantB, ProjectID: w.pB, OwnerID: memberB, Name: "matrix-b", InstanceClass: "standard-2c4g",
			TargetID: pgtype.Text{String: f.targetB, Valid: true}, CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, f.instanceB)
		return err
	}); err != nil {
		t.Fatalf("seed tenant B instance: %v", err)
	}
	return c, f
}

var userScopedOps = map[string]bool{
	"getAgent": true, "listAgents": true, "listAgentVersions": true, "listRuntimes": true,
	"createNativeAuthorization": true, "listProviderDefinitions": true,
}

// 路径参数为平台目录键而非租户资源 ID，租户 B 访问同键成功属预期。
var platformKeyed = map[string]bool{
	"enableModelGatewayPlugin": true, "disableModelGatewayPlugin": true, "updateTenantAgent": true, "upgradeTenantAgentInstances": true, "updateTenantProvider": true, "setEgressPreset": true,
}

var memberReadable = map[string]bool{
	"getTenant": true, "listProjects": true, "listTenantMembers": true, "listInstances": true, "listTargets": true,
	"listSecrets": true, "listSkills": true, "listMcpServers": true, "listAgentPlugins": true, "listCustomImages": true,
	"listEgressBlocks": true, "listEgressPresets": true, "listBreakGlassGrants": true, "listMyModelKeys": true,
	"getMyLlmUsage": true, "listMyLlmUsageRequests": true, "streamEvents": true,
	"getTarget": true, "listTargetNodes": true,
	"listCapabilityMarketplace": true, "listInstructions": true, "listProviderRequests": true, "listSubagents": true, "previewDeleteInstances": true,
}

var projectMemberReadable = map[string]bool{
	"getProject": true, "listProjectMembers": true, "listProjectImages": true, "getProjectQuota": true, "getProjectLlmBudget": true, "getLifecyclePolicy": true,
	"getSecret": true, "getSkill": true, "listSkillVersions": true, "getMcpServer": true,
}

var auditorReadable = map[string]bool{
	"listAuditLogs": true, "getLlmUsageOverview": true, "getLlmUsageReport": true, "exportLlmUsageReport": true, "listLlmUsageRequests": true,
	"listMcpProxyRequests": true, "listMcpServerRequests": true,
	"listModelGatewayPolicies": true, "getModelGatewayPolicy": true, "evaluateModelGatewayPolicies": true, "simulateModelGatewayRouting": true,
}

// 可见条目无维护权返 403，不可见调用者须同随机 ID 返 404（防泄露存在性）。
var capabilityEntryOps = map[string]bool{
	"updateSkill": true, "deleteSkill": true, "createSkillVersion": true,
	"updateMcpServer": true, "updateMcpServerConfig": true, "updateGatewayMcpServer": true, "deleteMcpServer": true,
	"getMcpServerEgress": true, "allowMcpServerEgress": true, "testMcpServer": true, "listMcpServerRequests": true,
	"discoverMcpServerOAuth": true, "getMcpServerOAuthStatus": true, "revokeMcpServerOAuthToken": true,
}

// 成员可见资源缺权限返 403（随机 ID 返 404）；deleteEgressRule 不可列但删仍返 403。
var tenantScoped403 = map[string]bool{
	"deleteEgressRule": true, "getTarget": true, "listTargetNodes": true,
	"updateProject": true, "archiveProject": true, "unarchiveProject": true, "deleteProject": true, "removeProjectMember": true,
	"addProjectMember": true, "updateProjectMember": true, "setLifecyclePolicy": true, "deleteLifecyclePolicy": true,
	"updateSecret": true, "deleteSecret": true, "setProjectQuota": true, "updateProjectLlmBudget": true,
}

var platformKeys = []string{"runtime_version", "agent_version", "gw_plugin", "rollout", "signup_request", "pool_grant", "renewal", "asset", "plan"}

// 未启用能力时先返 503，真/随机 ID 响应一致不泄露存在性。
var configBeforeLookup = map[string]bool{
	"createRegistrationToken": true, "createSSHInstall": true, "openInstanceIde": true, "openInstancePreview": true,
	"listModelGatewayProviderUpstreamModels": true, "syncModelGatewayProviderModels": true, "testModelGatewayProvider": true,
	"authorizeMcpServerOAuth": true,
}

// D-129 平台开关关闭时在资源查找前统一返 403，真/随机 ID 响应一致不泄露存在性。
var switchBeforeLookup = map[string]bool{
	"startModelGatewayDeviceSignin": true, "completeModelGatewayDeviceSigninCallback": true, "refreshModelGatewayAccountUsage": true,
}

var adminEntry = []string{"connectInstance", "openInstanceIde", "createGatewayTicket", "openInstancePreview", "createMcpConnection"}

func is2xx(status int) bool { return status >= 200 && status < 300 }

func prefixedIDs(m map[string]string, keys ...string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if len(keys) > 0 {
			found := false
			for _, want := range keys {
				found = found || want == k
			}
			if !found {
				continue
			}
		}
		if i := strings.IndexByte(v, '_'); i > 0 && i <= 5 && len(v) > 20 {
			out[k] = v
		}
	}
	return out
}

func leaked(raw, path string, body any, idsByKey map[string]string) []string {
	b, _ := json.Marshal(body)
	req := path + string(b)
	var out []string
	for k, v := range idsByKey {
		if strings.Contains(raw, v) && !strings.Contains(req, v) {
			out = append(out, k+"="+v)
		}
	}
	sort.Strings(out)
	return out
}

func TestAuthzMatrix(t *testing.T) {
	c, f := newMatrixFixture(t)
	w := f.w
	ops := matrixOps(t)
	tenantAIDs := prefixedIDs(f.real)
	for _, k := range platformKeys {
		delete(tenantAIDs, k)
	}
	private := prefixedIDs(f.real, "instance", "operation", "snapshot", "grant", "session", "token", "token_rw", "my_model_key", "notification", "sa_key", "install")
	var violations []string
	fail := func(format string, args ...any) { violations = append(violations, fmt.Sprintf(format, args...)) }
	type call struct {
		token  string
		tenant string
	}
	do := func(o matrixOp, cl call, random bool) (string, any, matrixResponse) {
		t.Helper()
		path := f.fill(t, o, random)
		if o.tenantPath && cl.tenant != "" && cl.tenant != w.slugA {
			path = strings.Replace(path, "/tenants/"+w.slugA, "/tenants/"+cl.tenant, 1)
		}
		var opts []opt
		if cl.token != "" {
			opts = append(opts, bearer(cl.token))
		}
		if o.header && cl.tenant != "" {
			opts = append(opts, tenantHeader(cl.tenant))
		}
		body := f.body(o)
		r := matrixDo(c, o.method, path, body, opts...)
		for _, p := range f.plaintexts {
			if strings.Contains(r.raw, p) {
				fail("%s %s: response contains a secret value", o.id, path)
			}
		}
		return path, body, r
	}
	byID := map[string]matrixOp{}
	for _, o := range ops {
		byID[o.id] = o
	}
	counts := map[string]int{}

	// 必须在带 ID 探测之前执行：后续跨租户探测的失败审计会合法记录请求过的 ID，导致审计列表误报泄露。
	for _, o := range ops {
		if o.public || !o.header || o.hasIDParam() {
			continue
		}
		if path, body, r := do(o, call{token: f.adminB, tenant: w.slugB}, false); len(leaked(r.raw, path, body, tenantAIDs)) > 0 {
			fail("%s as tenant B admin leaks %v", o.id, leaked(r.raw, path, body, tenantAIDs))
		}
		counts["crossTenantList"]++
	}

	for _, o := range ops {
		if o.public {
			continue
		}
		if _, _, r := do(o, call{tenant: w.slugA}, false); r.status != http.StatusUnauthorized || r.code() != "UNAUTHENTICATED" {
			fail("%s unauthenticated: %s", o.id, outcomeOf(r.response))
		}
		counts["401"]++

		if !o.header && !o.tenantPath {
			if strings.HasPrefix(o.path, "/me") || userScopedOps[o.id] {
				continue
			}
			if _, _, r := do(o, call{token: w.adminA}, false); r.status != http.StatusForbidden || r.code() != "PERMISSION_DENIED" {
				fail("%s as tenant admin (platform only): %s", o.id, outcomeOf(r.response))
			}
			counts["platform403"]++
			continue
		}

		if path, body, r := do(o, call{token: f.adminB, tenant: w.slugA}, false); r.status != http.StatusNotFound || r.code() != "NOT_FOUND" {
			fail("%s as tenant B admin in tenant A: %s", o.id, outcomeOf(r.response))
		} else if l := leaked(r.raw, path, body, tenantAIDs); len(l) > 0 {
			fail("%s as tenant B admin in tenant A leaks %v", o.id, l)
		}
		counts["crossTenantRef404"]++

		if o.header && o.hasIDParam() && !platformKeyed[o.id] {
			path, body, got := do(o, call{token: f.adminB, tenant: w.slugB}, false)
			_, _, random := do(o, call{token: f.adminB, tenant: w.slugB}, true)
			switch {
			case outcomeOf(got.response) != outcomeOf(random.response):
				fail("%s with tenant A ids from tenant B: real %s, random %s (existence leak)", o.id, outcomeOf(got.response), outcomeOf(random.response))
			case is2xx(got.status):
				fail("%s with tenant A ids from tenant B succeeded: %s", o.id, outcomeOf(got.response))
			case got.status != http.StatusNotFound &&
				(!configBeforeLookup[o.id] || got.status != http.StatusServiceUnavailable) &&
				(!switchBeforeLookup[o.id] || got.status != http.StatusForbidden):
				fail("%s with tenant A ids from tenant B: %s, want 404", o.id, outcomeOf(got.response))
			}
			if l := leaked(got.raw, path, body, tenantAIDs); len(l) > 0 {
				fail("%s with tenant A ids from tenant B leaks %v", o.id, l)
			}
			counts["crossTenantID404"]++
		}

		for _, who := range []struct {
			name, token string
			readable    map[string]bool
			inP1        bool
		}{
			{"outsider", f.outsider, memberReadable, false},
			{"peer", f.peer, mergeSets(memberReadable, projectMemberReadable), true},
			{"auditor", w.auditorA, mergeSets(memberReadable, auditorReadable), false},
			{"service account", f.tokens["sa_key"], mergeSets(memberReadable, projectMemberReadable), true},
		} {
			path, body, got := do(o, call{token: who.token, tenant: w.slugA}, false)
			if l := leaked(got.raw, path, body, private); len(l) > 0 && (who.name != "auditor" || !auditorReadable[o.id]) {
				fail("%s as %s leaks private resources %v", o.id, who.name, l)
			}
			if is2xx(got.status) && !who.readable[o.id] {
				fail("%s as %s succeeded: %s", o.id, who.name, outcomeOf(got.response))
			}
			if !is2xx(got.status) && got.status != http.StatusForbidden && got.status != http.StatusNotFound &&
				got.status != http.StatusBadRequest && got.status != http.StatusServiceUnavailable {
				fail("%s as %s: %s, want 403 or 404", o.id, who.name, outcomeOf(got.response))
			}
			if o.hasIDParam() && !tenantScoped403[o.id] && (!who.inP1 || !capabilityEntryOps[o.id]) {
				_, _, random := do(o, call{token: who.token, tenant: w.slugA}, true)
				if !is2xx(got.status) && outcomeOf(got.response) != outcomeOf(random.response) {
					fail("%s as %s: real %s, random %s (existence leak)", o.id, who.name, outcomeOf(got.response), outcomeOf(random.response))
				}
			}
			counts["lowPrivilege"]++
		}
	}

	for _, o := range ops {
		if o.public || o.method == http.MethodGet {
			continue
		}
		if _, _, r := do(o, call{token: f.tokens["token"], tenant: w.slugA}, false); r.status != http.StatusForbidden || r.code() != "PERMISSION_DENIED" {
			fail("%s with a read-only API token: %s", o.id, outcomeOf(r.response))
		}
		counts["readOnlyToken403"]++
	}

	for _, o := range ops {
		if !strings.HasPrefix(o.path, "/me/") || !o.hasIDParam() {
			continue
		}
		for _, who := range []call{{token: f.peer, tenant: w.slugA}, {token: w.memberB, tenant: w.slugB}} {
			_, _, got := do(o, who, false)
			_, _, random := do(o, who, true)
			if outcomeOf(got.response) != outcomeOf(random.response) || got.status != http.StatusNotFound {
				fail("%s on another user's resource: real %s, random %s", o.id, outcomeOf(got.response), outcomeOf(random.response))
			}
		}
		counts["crossUser404"]++
	}

	for _, id := range adminEntry {
		o := byID[id]
		if _, _, r := do(o, call{token: w.adminA, tenant: w.slugA}, false); is2xx(r.status) {
			fail("%s by tenant admin on a member's instance succeeded", id)
		} else if id == "connectInstance" && (r.status != http.StatusForbidden || r.code() != "PERMISSION_DENIED") {
			fail("connectInstance by tenant admin: %s, want 403", outcomeOf(r.response))
		}
		counts["adminEntry"]++
	}

	for _, id := range adminEntry {
		if _, _, r := do(byID[id], call{token: f.tokens["token_rw"], tenant: w.slugA}, false); r.status != http.StatusForbidden || r.code() != "PERMISSION_DENIED" {
			fail("%s with the owner's API token: %s, want 403 PERMISSION_DENIED", id, outcomeOf(r.response))
		}
		counts["tokenEntry403"]++
	}

	hB := tenantHeader(w.slugB)
	type refProbe struct {
		name, method string
		path         func(id string) string
		body         func(id string) any
		token        string
		key          string
		allow2xx     bool
	}
	same := func(p string) func(string) string { return func(string) string { return p } }
	probes := []refProbe{
		{
			name: "createInstance project_id", method: http.MethodPost, path: same("/instances"), key: "project", token: f.adminB,
			body: func(id string) any { return map[string]any{"name": "x", "project_id": id} },
		},
		{
			name: "createInstance target_id", method: http.MethodPost, path: same("/instances"), key: "target", token: f.adminB,
			body: func(id string) any { return map[string]any{"name": "x", "project_id": w.pB, "target_id": id} },
		},
		{
			name: "createInstance custom_image_id", method: http.MethodPost, path: same("/instances"), key: "custom_image", token: f.adminB,
			body: func(id string) any { return map[string]any{"name": "x", "project_id": w.pB, "custom_image_id": id} },
		},
		{
			name: "createInstance secret_ids", method: http.MethodPost, path: same("/instances"), key: "secret", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"name": "x", "project_id": w.pB, "secret_ids": []string{id}}
			},
		},
		{
			name: "setInstanceSecretBindings secret_ids", method: http.MethodPut, path: same("/instances/" + f.instanceB + "/secret-bindings"), key: "secret", token: f.adminB,
			body: func(id string) any { return map[string]any{"secret_ids": []string{id}} },
		},
		{
			name: "addProjectMember user_id", method: http.MethodPost, path: same("/projects/" + w.pB + "/members"), key: "user", token: f.adminB,
			body: func(id string) any { return map[string]any{"user_id": id, "role": "project_member"} },
		},
		{
			name: "transferInstance owner_id", method: http.MethodPost, path: same("/instances/" + f.instanceB + ":transfer"), key: "user", token: f.adminB,
			body: func(id string) any { return map[string]any{"owner_id": id} },
		},
		{
			name: "createInstanceShare grantee_id", method: http.MethodPost, path: same("/instances/" + f.instanceB + "/shares"), key: "user", token: w.memberB,
			body: func(id string) any { return map[string]any{"grantee_id": id, "duration_minutes": 60} },
		},
		{
			name: "createEgressRuleRequest project_id", method: http.MethodPost, path: same("/egress-rule-requests"), key: "project", token: f.adminB,
			body: func(id string) any { return map[string]any{"project_id": id, "domain": "x.example.org", "reason": "x"} },
		},
		{
			name: "createServiceAccount project_ids", method: http.MethodPost, path: same("/service-accounts"), key: "project", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"name": "x", "role": "project_member", "project_ids": []string{id}, "scopes": []string{"read"}}
			},
		},
		{
			name: "setTargetVisibility project_ids", method: http.MethodPut, path: same("/targets/" + f.targetB + "/visibility"), key: "project", token: f.adminB,
			body: func(id string) any { return map[string]any{"mode": "projects", "project_ids": []string{id}} },
		},
		{
			name: "createInstanceClass allowed_project_ids", method: http.MethodPost, path: same("/instance-classes"), key: "project", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"key": "x-1c1g", "name": "X", "cpu_millis": 1000, "memory_bytes": 1 << 30, "disk_bytes": 10 << 30, "allowed_project_ids": []string{id}}
			},
		},
		{
			name: "createModelRouteGroup provider_id", method: http.MethodPost, path: same("/model-route-groups"), key: "gw_provider", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"name": "x", "model_slug": "matrix-slug", "members": []any{map[string]any{"provider_id": id, "backend_model": "claude-matrix", "protocol": "anthropic"}}}
			},
		},
		{
			name: "createModelGatewayPolicy project_ids", method: http.MethodPost, path: same("/model-gateway/policies"), key: "project", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"name": "x-prj", "conditions": map[string]any{"project_ids": []string{id}}, "actions": map[string]any{"deny": true}}
			},
		},
		{
			name: "createModelGatewayPolicy route_group_ids", method: http.MethodPost, path: same("/model-gateway/policies"), key: "route_group", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"name": "x-rg", "conditions": map[string]any{"route_group_ids": []string{id}}, "actions": map[string]any{"deny": true}}
			},
		},
		{
			name: "createModelGatewayPolicy prefer_provider_ids", method: http.MethodPost, path: same("/model-gateway/policies"), key: "gw_provider", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"name": "x-prov", "actions": map[string]any{"prefer_provider_ids": []string{id}}}
			},
		},
		{
			name: "setCapabilityAssignment capability_id", method: http.MethodPut, path: same("/capability-assignments"), key: "skill", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"capability_type": "skill", "capability_id": id, "mode": "default"}
			},
		},
		{
			name: "setCapabilityAssignment project_id", method: http.MethodPut, path: same("/capability-assignments"), key: "project", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"project_id": id, "capability_type": "skill", "capability_id": ids.New(ids.Skill), "mode": "default"}
			},
		},
		{
			name: "createSkill project_id", method: http.MethodPost, path: same("/skills"), key: "project", token: f.adminB,
			body: func(id string) any { return map[string]any{"scope": "project", "project_id": id, "name": "x"} },
		},
		{
			name: "createMcpServer secret_id", method: http.MethodPost, path: same("/mcp-servers"), key: "secret", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"scope": "tenant", "name": "x", "kind": "remote", "remote": map[string]any{
					"url": "https://mcp.example.org/x", "transport": "streamable_http",
					"headers": []map[string]any{{"name": "Authorization", "secret_id": id, "prefix": "Bearer "}},
				}}
			},
		},
		{
			name: "createCustomImage project_id", method: http.MethodPost, path: same("/custom-images"), key: "project", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"key": "x", "name": "X", "project_id": id, "spec": map[string]any{"version": 1, "apt": []string{"jq"}}}
			},
		},
		{
			name: "createMyModelKey project_id", method: http.MethodPost, path: same("/me/model-keys"), key: "project", token: w.memberB,
			body: func(id string) any { return map[string]any{"project_id": id} },
		},
		{name: "listInstances project_id", method: http.MethodGet, path: func(id string) string { return "/instances?project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
		{name: "listSecrets project_id", method: http.MethodGet, path: func(id string) string { return "/secrets?project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
		{name: "listSkills project_id", method: http.MethodGet, path: func(id string) string { return "/skills?project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
		{name: "listInstanceClasses project_id", method: http.MethodGet, path: func(id string) string { return "/instance-classes?project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
		{name: "listCapabilityAssignments project_id", method: http.MethodGet, path: func(id string) string { return "/capability-assignments?project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
		{name: "getEffectiveLifecyclePolicy project_id", method: http.MethodGet, path: func(id string) string { return "/lifecycle-policies:effective?project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
		{name: "listBreakGlassGrants instance_id", method: http.MethodGet, path: func(id string) string { return "/break-glass-grants?instance_id=" + id }, key: "instance", token: f.adminB, allow2xx: true},
		{name: "listAuditLogs resource_id", method: http.MethodGet, path: func(id string) string { return "/audit-logs?resource_id=" + id }, key: "instance", token: f.adminB, allow2xx: true},
		{name: "getUsageReport project_id", method: http.MethodGet, path: func(id string) string { return "/usage/report?group_by=project&project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
		{name: "listLlmUsageRequests project_id", method: http.MethodGet, path: func(id string) string { return "/usage/llm/requests?project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
		{
			name: "createEvalSuite project_id", method: http.MethodPost, path: same("/eval/suites"), key: "project", token: f.adminB,
			body: func(id string) any {
				return map[string]any{"project_id": id, "name": "x-eval", "seed_kind": "git_ref", "seed_ref": "https://example.com/repo.git@v1", "seed_digest": "sha256:x"}
			},
		},
		{name: "listEvalSuites project_id", method: http.MethodGet, path: func(id string) string { return "/eval/suites?project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
		{name: "listEgressBlocks project_id", method: http.MethodGet, path: func(id string) string { return "/egress-blocks?project_id=" + id }, key: "project", token: f.adminB, allow2xx: true},
	}
	for _, p := range probes {
		realID := f.real[p.key]
		randomID := randomLike(p.key, realID)
		run := func(id string) (string, any, matrixResponse) {
			var body any
			if p.body != nil {
				body = p.body(id)
			}
			path := p.path(id)
			return path, body, matrixDo(c, p.method, path, body, bearer(p.token), hB)
		}
		path, body, got := run(realID)
		_, _, random := run(randomID)
		if l := leaked(got.raw, path, body, tenantAIDs); len(l) > 0 {
			fail("%s referencing tenant A leaks %v", p.name, l)
		}
		if is2xx(got.status) && !p.allow2xx {
			fail("%s referencing tenant A succeeded: %s", p.name, outcomeOf(got.response))
		}
		if !is2xx(got.status) && outcomeOf(got.response) != outcomeOf(random.response) {
			fail("%s referencing tenant A: real %s, random %s (existence leak)", p.name, outcomeOf(got.response), outcomeOf(random.response))
		}
		counts["bodyReference"]++
	}

	for _, check := range []struct{ path, token string }{
		{"/instances/" + f.real["instance"], w.adminA},
		{"/secrets/" + f.real["secret"], w.adminA},
		{"/targets/" + f.real["target"], w.adminA},
		{"/projects/" + w.p1, w.adminA},
		{"/model-gateway/providers/" + f.real["gw_provider"], w.adminA},
		{"/model-gateway/policies/" + f.real["policy"], w.adminA},
		{"/model-route-groups/" + f.real["route_group"], w.adminA},
		{"/custom-images/" + f.real["custom_image"], w.adminA},
		{"/skills/" + f.real["skill"], w.adminA},
		{"/mcp-servers/" + f.real["mcp_server"], w.adminA},
		{"/agent-plugins/" + f.real["agent_plugin"], w.adminA},
		{"/service-accounts/" + f.real["service_account"], w.adminA},
		{"/model-providers/" + f.real["model_provider"], w.adminA},
		{"/break-glass-grants/" + f.real["grant"], w.adminA},
		{"/eval/suites/" + f.real["suite"], w.adminA},
		{"/eval/runs/" + f.real["run"], w.adminA},
		{"/instances/" + f.real["instance"] + "/snapshots/" + f.real["snapshot"], w.memberA},
		{"/operations/" + f.real["operation"], w.memberA},
	} {
		if r := matrixDo(c, http.MethodGet, check.path, nil, bearer(check.token), tenantHeader(w.slugA)); r.status != http.StatusOK {
			fail("tenant A resource %s changed by the probes: %s", check.path, outcomeOf(r.response))
		}
	}
	if r := matrixDo(c, http.MethodGet, "/me/api-tokens", nil, bearer(w.memberA)); !strings.Contains(r.raw, f.real["token"]) {
		fail("memberA's API token was revoked by another user: %s", r.raw)
	}
	if r := matrixDo(c, http.MethodGet, "/me/model-keys", nil, bearer(w.memberA), tenantHeader(w.slugA)); !strings.Contains(r.raw, f.real["my_model_key"]) ||
		strings.Contains(r.raw, `"revoked_at":"`) {
		fail("memberA's model key was changed by another user: %s", r.raw)
	}
	if r := matrixDo(c, http.MethodGet, "/me", nil, bearer(w.memberA)); r.status != http.StatusOK {
		fail("memberA's session was revoked by another user: %s", outcomeOf(r.response))
	}

	// 删除类放最后，避免破坏前面接口复用的夹具。
	hA := tenantHeader(w.slugA)
	for _, sc := range []struct {
		method, path, token string
		body                any
		want                int
	}{
		{http.MethodGet, "/service-accounts", w.adminA, nil, http.StatusOK},
		{http.MethodGet, "/service-accounts/" + f.real["service_account"], w.adminA, nil, http.StatusOK},
		{http.MethodGet, "/model-route-groups", w.adminA, nil, http.StatusOK},
		{http.MethodGet, "/model-route-groups/" + f.real["route_group"], w.adminA, nil, http.StatusOK},
		{http.MethodGet, "/model-gateway/providers/" + f.real["gw_provider"] + "/accounts/" + f.real["account"], w.adminA, nil, http.StatusOK},
		{http.MethodGet, "/agent-plugins/" + f.real["agent_plugin"] + "/versions", w.adminA, nil, http.StatusOK},
		{http.MethodGet, "/tenants/" + w.slugA + "/sso", w.adminA, nil, http.StatusOK},
		{http.MethodPost, "/break-glass-grants/" + f.real["grant"] + ":deny", w.memberA, nil, http.StatusOK},
		{http.MethodDelete, "/model-gateway/providers/" + f.real["gw_provider"] + "/models/" + f.real["model_unused"], w.adminA, nil, http.StatusNoContent},
		{http.MethodDelete, "/mcp-servers/" + f.real["mcp_server"], w.adminA, nil, http.StatusNoContent},
		{http.MethodDelete, "/skills/" + f.real["skill"], w.adminA, nil, http.StatusNoContent},
	} {
		if r := matrixDo(c, sc.method, sc.path, sc.body, bearer(sc.token), hA); r.status != sc.want {
			fail("%s %s: %s, want %d", sc.method, sc.path, outcomeOf(r.response), sc.want)
		}
		counts["success"]++
	}

	for _, v := range violations {
		t.Error(v)
	}
	t.Logf("authz matrix probes: %v", counts)
}

func mergeSets(sets ...map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, s := range sets {
		for k, v := range s {
			out[k] = v
		}
	}
	return out
}
