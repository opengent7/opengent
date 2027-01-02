//go:build integration

package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type pgRTTProxy struct {
	ln       net.Listener
	target   string
	rtt      time.Duration
	enabled  atomic.Bool
	rtts     atomic.Int64
	rxBytes  atomic.Int64
	txBytes  atomic.Int64
	wg       sync.WaitGroup
	stopOnce sync.Once
}

func startPGRTTProxy(tb testing.TB, rawURL string, rtt time.Duration) (*pgRTTProxy, string) {
	tb.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		tb.Fatalf("parse db url: %v", err)
	}
	target := parsed.Host
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "5432")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("listen proxy: %v", err)
	}
	p := &pgRTTProxy{ln: ln, target: target, rtt: rtt}
	p.wg.Add(1)
	go p.acceptLoop()
	tb.Cleanup(p.Close)
	proxied := *parsed
	proxied.Host = ln.Addr().String()
	return p, proxied.String()
}

func (p *pgRTTProxy) acceptLoop() {
	defer p.wg.Done()
	for {
		client, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.wg.Add(1)
		go func(c net.Conn) {
			defer p.wg.Done()
			p.handleConn(c)
		}(client)
	}
}

func (p *pgRTTProxy) handleConn(client net.Conn) {
	defer func() { _ = client.Close() }()
	upstream, err := net.Dial("tcp", p.target)
	if err != nil {
		return
	}
	defer func() { _ = upstream.Close() }()

	var lastDir atomic.Int32
	done := make(chan struct{}, 2)

	copyDir := func(dst, src net.Conn, dir int32, countBytes *atomic.Int64, countRTT bool) {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 64*1024)
		for {
			n, rerr := src.Read(buf)
			if n > 0 {
				if p.enabled.Load() {
					countBytes.Add(int64(n))
					if lastDir.Swap(dir) != dir {
						if countRTT {
							p.rtts.Add(1)
						}
						if p.rtt > 0 {
							time.Sleep(p.rtt / 2)
						}
					}
				}
				if _, werr := dst.Write(buf[:n]); werr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}

	go copyDir(upstream, client, 1, &p.txBytes, true)
	go copyDir(client, upstream, 2, &p.rxBytes, false)
	<-done
	_ = client.Close()
	_ = upstream.Close()
	<-done
}

func (p *pgRTTProxy) Reset() {
	p.rtts.Store(0)
	p.rxBytes.Store(0)
	p.txBytes.Store(0)
}

func (p *pgRTTProxy) Close() {
	p.stopOnce.Do(func() {
		_ = p.ln.Close()
		p.wg.Wait()
	})
}

func openProxiedServicePG(b *testing.B, rtt time.Duration) (direct *store.Store, proxied *store.Store, proxy *pgRTTProxy, logger *slog.Logger) {
	b.Helper()
	ctx := context.Background()
	logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	rawURL := sharedPGPool.FreshMigratedDB(b)
	direct, err := store.Open(ctx, rawURL, 4, "opengent_app")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(direct.Close)
	proxy, proxiedURL := startPGRTTProxy(b, rawURL, rtt)
	proxied, err = store.Open(ctx, proxiedURL, 4, "opengent_app")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(proxied.Close)
	return direct, proxied, proxy, logger
}

func seedBenchBaseFixture(b *testing.B, db *store.Store) (tenantID, projectID, ownerID, shareUserID, adminUserID, rtID string) {
	b.Helper()
	ctx := context.Background()
	planID := ids.New(ids.Plan)
	tenantID = ids.New(ids.Tenant)
	projectID = ids.New(ids.Project)
	ownerID = ids.New(ids.User)
	shareUserID = ids.New(ids.User)
	adminUserID = ids.New(ids.User)
	rtID = ids.New(ids.RuntimeVersion)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id, security_policy) VALUES ($1, $2, 'T1', $3, '{"allow_mcp_endpoint":true,"instance_model_gateway":true,"model_gateway_restart_changes":"warn"}')`, []any{tenantID, "t1-" + tenantID[4:10], planID}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner')`, []any{ownerID, "o-" + ownerID[4:10] + "@example.com"}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'ShareUser')`, []any{shareUserID, "s-" + shareUserID[4:10] + "@example.com"}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'AdminUser')`, []any{adminUserID, "a-" + adminUserID[4:10] + "@example.com"}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantID, ownerID}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantID, shareUserID}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'tenant_admin', 'active')`, []any{tenantID, adminUserID}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'Proj 1')`, []any{projectID, tenantID, "prj-" + projectID[4:10]}},
			{`INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, []any{tenantID, projectID, ownerID}},
			{`INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, 'project_member')`, []any{tenantID, projectID, shareUserID}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, min_client_version, installed_clis, installed_clis_known, is_default) VALUES ($1, $2, 'ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '1.0.0', 'published', '1.0.0', '{"claude-code":"2.1.5","codex":"0.50.0"}', true, true)`, []any{rtID, "v-" + rtID[4:10]}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed bench fixture: %v", err)
	}
	return tenantID, projectID, ownerID, shareUserID, adminUserID, rtID
}

func Benchmark10WHB6_InstanceAccess(b *testing.B) {
	direct, proxied, proxy, _ := openProxiedServicePG(b, 5*time.Millisecond)
	tenantID, projectID, ownerID, shareUserID, adminUserID, rtID := seedBenchBaseFixture(b, direct)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	instID := ids.New(ids.Instance)
	ownerSessID := ids.New(ids.Session)
	shareSessID := ids.New(ids.Session)
	adminSessID := ids.New(ids.Session)
	apiTokenRaw := APITokenPrefix + "bench10whb6token0123456789abcdef"
	apiTokenID := ids.New(ids.APIToken)
	shareGrantID := ids.New(ids.BreakGlassGrant)
	bgGrantID := ids.New(ids.BreakGlassGrant)
	runOpID := ids.New(ids.Operation)

	if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID, Name: "access-bench",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime:test", SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', runtime_run_op_id = $1, policy_generation = 1, runtime_version_mutation_seq = 1 WHERE tenant_id = $2 AND id = $3`, runOpID, tenantID, instID); err != nil {
			return err
		}
		for _, s := range []struct {
			id, uid string
		}{
			{ownerSessID, ownerID},
			{shareSessID, shareUserID},
			{adminSessID, adminUserID},
		} {
			if _, err := q.CreateAuthSession(ctx, sqlc.CreateAuthSessionParams{
				ID: s.id, FamilyID: s.id, UserID: s.uid, RefreshTokenHash: auth.HashToken("rt_" + s.id),
				ExpiresAt: ts(now.Add(24 * time.Hour)),
			}); err != nil {
				return err
			}
		}
		if _, err := q.CreateApiToken(ctx, sqlc.CreateApiTokenParams{
			ID: apiTokenID, UserID: ownerID, Name: "bench", TokenHash: auth.HashToken(apiTokenRaw),
			Prefix: "og_tok", Last4: "cdef", Scopes: []string{ScopeRead, ScopeWrite},
			ExpiresAt: ts(now.Add(24 * time.Hour)),
		}); err != nil {
			return err
		}
		if _, err := q.CreateBreakGlassGrant(ctx, sqlc.CreateBreakGlassGrantParams{
			ID: shareGrantID, TenantID: tenantID, ProjectID: projectID, InstanceID: instID,
			OwnerID: ownerID, RequesterID: shareUserID, Reason: "bench share", DurationMinutes: 60,
			ApprovalMode: "owner_approval", Status: domain.BreakGlassActive, ActivatedAt: ts(now), ExpiresAt: ts(now.Add(time.Hour)),
			Kind: domain.GrantKindShare,
		}); err != nil {
			return err
		}
		if _, err := q.CreateBreakGlassGrant(ctx, sqlc.CreateBreakGlassGrantParams{
			ID: bgGrantID, TenantID: tenantID, ProjectID: projectID, InstanceID: instID,
			OwnerID: ownerID, RequesterID: adminUserID, Reason: "bench break glass", DurationMinutes: 60,
			ApprovalMode: "notify", Status: domain.BreakGlassActive, ActivatedAt: ts(now), ExpiresAt: ts(now.Add(time.Hour)),
			Kind: domain.GrantKindBreakGlass,
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		b.Fatalf("seed access bench: %v", err)
	}

	svc := NewInstanceAccessService(proxied, nil, fixedClock(now), nil)
	versionCtx := WithClientVersion(ctx, "2.0.0")
	mcpCtx := WithClientVersion(withMCPRequestContext(b, "/mcp", 0), "2.0.0")

	if _, err := svc.AuthorizeSession(versionCtx, ownerID, ownerSessID, instID, false); err != nil {
		b.Fatalf("warmup AuthorizeSession owner: %v", err)
	}
	if _, err := svc.AuthorizeAPIToken(mcpCtx, apiTokenRaw, instID); err != nil {
		b.Fatalf("warmup AuthorizeAPIToken MCP: %v", err)
	}
	if _, err := svc.AuthorizeSession(versionCtx, shareUserID, shareSessID, instID, false); err != nil {
		b.Fatalf("warmup AuthorizeSession share: %v", err)
	}
	if _, err := svc.AuthorizeSession(versionCtx, adminUserID, adminSessID, instID, false); err != nil {
		b.Fatalf("warmup AuthorizeSession break_glass: %v", err)
	}

	runSub := func(name string, fn func() error) {
		b.Run(name, func(b *testing.B) {
			proxy.Reset()
			proxy.enabled.Store(true)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if err := fn(); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			proxy.enabled.Store(false)
			if n > 0 {
				b.ReportMetric(float64(proxy.rtts.Load())/float64(n), "rtts/op")
				b.ReportMetric(float64(proxy.rxBytes.Load())/float64(n), "rx_bytes/op")
			}
		})
	}

	runSub("AuthorizeSession_Owner", func() error {
		_, err := svc.AuthorizeSession(versionCtx, ownerID, ownerSessID, instID, false)
		return err
	})
	runSub("AuthorizeAPIToken_MCP", func() error {
		_, err := svc.AuthorizeAPIToken(mcpCtx, apiTokenRaw, instID)
		return err
	})
	runSub("AuthorizeSession_Share", func() error {
		_, err := svc.AuthorizeSession(versionCtx, shareUserID, shareSessID, instID, false)
		return err
	})
	runSub("AuthorizeSession_BreakGlass", func() error {
		_, err := svc.AuthorizeSession(versionCtx, adminUserID, adminSessID, instID, false)
		return err
	})

	b.Run("AuthorizeTicket", func(b *testing.B) {
		b.ReportAllocs()
		var totalRTTs, totalRx int64
		var n int64
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			ticketRaw := GatewayTicketPrefix + ids.New(ids.GatewayTicket)
			verEvidence := domain.ParseClientVersionEvidence("2.0.0")
			verParts, _ := json.Marshal(verEvidence.Parts)
			if err := direct.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
				return q.CreateGatewayTicket(ctx, sqlc.CreateGatewayTicketParams{
					ID: ids.New(ids.GatewayTicket), TenantID: tenantID, InstanceID: instID,
					UserID: ownerID, SessionID: ownerSessID, TokenHash: auth.HashToken(ticketRaw),
					Purpose: GatewayTicketPurposeInstance, Port: 0, ExpiresAt: ts(now.Add(time.Minute)),
					AccessKind: text("owner"), AccessScopes: oginit.MemberScopes,
					ClientVersionState: text(verEvidence.State), ClientVersionParts: verParts,
					RunOpID: text(runOpID), RuntimeID: text(rtID),
					MutationSeq: pgtype.Int8{Int64: 1, Valid: true}, PolicyGeneration: pgtype.Int8{Int64: 1, Valid: true},
				})
			}); err != nil {
				b.Fatalf("seed ticket: %v", err)
			}
			proxy.Reset()
			proxy.enabled.Store(true)
			b.StartTimer()
			if _, err := svc.AuthorizeTicket(versionCtx, ticketRaw, instID, false); err != nil {
				b.Fatalf("AuthorizeTicket: %v", err)
			}
			b.StopTimer()
			proxy.enabled.Store(false)
			totalRTTs += proxy.rtts.Load()
			totalRx += proxy.rxBytes.Load()
			n++
		}
		if n > 0 {
			b.ReportMetric(float64(totalRTTs)/float64(n), "rtts/op")
			b.ReportMetric(float64(totalRx)/float64(n), "rx_bytes/op")
		}
	})
}

func makeBenchZip(tb testing.TB, filename string, payloadBytes int) ([]byte, string) {
	tb.Helper()
	raw := make([]byte, payloadBytes)
	if _, err := rand.Read(raw); err != nil {
		tb.Fatal(err)
	}
	files := capability.Files{
		filename: {Data: raw},
	}
	zipBytes, sum, err := files.Zip()
	if err != nil {
		tb.Fatalf("make zip: %v", err)
	}
	actual := sha256.Sum256(zipBytes)
	if hex.EncodeToString(actual[:]) != sum {
		tb.Fatalf("zip sha mismatch")
	}
	return zipBytes, sum
}

func Benchmark10WHB6_CapabilityDelivery(b *testing.B) {
	direct, proxied, proxy, logger := openProxiedServicePG(b, 2*time.Millisecond)
	tenantID, projectID, ownerID, _, _, rtID := seedBenchBaseFixture(b, direct)
	ctx := context.Background()
	box, err := secret.New(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		b.Fatal(err)
	}

	instID := ids.New(ids.Instance)
	var inst sqlc.AgentInstance

	const (
		numSkills  = 10
		numPlugins = 5
		zipSize    = 2 * 1024 * 1024
	)

	if err := direct.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID, Name: "cap-bench",
			InstanceClass: "standard-2c4g", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime:test", SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		var err error
		inst, err = q.AllocateInstanceT3MigrationConfigSeq(ctx, sqlc.AllocateInstanceT3MigrationConfigSeqParams{
			TenantID: tenantID, ID: instID, EnableProjection: true, UnverifiedRuntimeID: rtID,
		})
		if err != nil {
			return err
		}
		for i := range numSkills {
			skillID := ids.New(ids.Skill)
			verID := ids.New(ids.SkillVersion)
			zipBytes, sum := makeBenchZip(b, fmt.Sprintf("SKILL-%02d.bin", i), zipSize)
			if _, err := q.CreateSkill(ctx, sqlc.CreateSkillParams{
				ID: skillID, TenantID: tenantID, Scope: "tenant", ProjectID: "",
				Name: fmt.Sprintf("bench-skill-%02d", i), Description: "bench",
				ApplicableAgents: []string{"claude-code", "codex"}, CreatedBy: text(ownerID),
			}); err != nil {
				return err
			}
			if _, err := q.CreateSkillVersion(ctx, sqlc.CreateSkillVersionParams{
				ID: verID, TenantID: tenantID, SkillID: skillID, Version: 1, Sha256: sum,
				SizeBytes: int64(len(zipBytes)), Source: []byte(`{"type":"upload"}`),
				Content: zipBytes, ScanStatus: skillscan.StatusClean, ScanReport: []byte(`{}`), CreatedBy: text(ownerID),
			}); err != nil {
				return err
			}
			if _, err := q.UpdateSkill(ctx, sqlc.UpdateSkillParams{
				TenantID: tenantID, ID: skillID, CurrentVersionID: text(verID),
			}); err != nil {
				return err
			}
		}
		manifestRaw, _ := json.Marshal(capability.Manifest{Version: "1.0.0"})
		for i := range numPlugins {
			pluginID := ids.New(ids.AgentPlugin)
			verID := ids.New(ids.AgentPluginVersion)
			zipBytes, sum := makeBenchZip(b, fmt.Sprintf("PLUGIN-%02d.bin", i), zipSize)
			if _, err := q.CreateAgentPlugin(ctx, sqlc.CreateAgentPluginParams{
				ID: pluginID, TenantID: tenantID, Name: fmt.Sprintf("bench-plugin-%02d", i),
				Description: "bench", Agent: "claude-code", CreatedBy: text(ownerID),
			}); err != nil {
				return err
			}
			if _, err := q.CreateAgentPluginVersion(ctx, sqlc.CreateAgentPluginVersionParams{
				ID: verID, TenantID: tenantID, PluginID: pluginID, Version: 1, Sha256: sum,
				SizeBytes: int64(len(zipBytes)), Source: []byte(`{"type":"upload"}`),
				Manifest: manifestRaw, Content: zipBytes, CreatedBy: text(ownerID),
			}); err != nil {
				return err
			}
			if _, err := q.UpdateAgentPlugin(ctx, sqlc.UpdateAgentPluginParams{
				TenantID: tenantID, ID: pluginID, CurrentVersionID: text(verID),
			}); err != nil {
				return err
			}
			if err := q.UpsertInstanceCapability(ctx, sqlc.UpsertInstanceCapabilityParams{
				TenantID: tenantID, InstanceID: instID, CapabilityType: domain.CapabilityPlugin,
				CapabilityID: pluginID, Enabled: true,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed cap bench: %v", err)
	}

	readiness := domain.SecretDeliveryReadiness{UserIsolation: true, SecretInjectionReady: true}
	initSvc := NewCapabilityService(direct, audit.NewRecorder(clock.Real{}), box, nil, logger)
	if _, err := initSvc.InstancePayloadWithReadiness(ctx, inst, true, readiness); err != nil {
		b.Fatalf("init desired revision: %v", err)
	}
	if err := direct.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instID})
		return err
	}); err != nil {
		b.Fatalf("reload inst: %v", err)
	}

	b.Run("100Calls_30MB_2msRTT", func(b *testing.B) {
		const callsPerOp = 100
		b.ReportAllocs()
		var totalRTTs, totalRx int64
		var n int64
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			svc := NewCapabilityService(proxied, audit.NewRecorder(clock.Real{}), box, nil, logger)
			proxy.Reset()
			proxy.enabled.Store(true)
			b.StartTimer()
			for range callsPerOp {
				caps, err := svc.InstancePayloadWithReadiness(ctx, inst, true, readiness)
				if err != nil {
					b.Fatalf("InstancePayloadWithReadiness: %v", err)
				}
				if len(caps.Skills) != numSkills || len(caps.Plugins) != numPlugins {
					b.Fatalf("unexpected payload skills=%d plugins=%d", len(caps.Skills), len(caps.Plugins))
				}
			}
			b.StopTimer()
			proxy.enabled.Store(false)
			totalRTTs += proxy.rtts.Load()
			totalRx += proxy.rxBytes.Load()
			n++
		}
		if n > 0 {
			b.ReportMetric(float64(totalRTTs)/float64(n*callsPerOp), "rtts/call")
			b.ReportMetric(float64(totalRx)/(float64(n*callsPerOp)*1024*1024), "rx_MiB/call")
		}
	})
}

func Benchmark10WHB6_ModelProvider(b *testing.B) {
	direct, proxied, proxy, _ := openProxiedServicePG(b, 2*time.Millisecond)
	tenantID, projectID, ownerID, _, _, rtID := seedBenchBaseFixture(b, direct)
	ctx := context.Background()
	box, err := secret.New(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		b.Fatal(err)
	}

	const numRunning = 250
	var sampleInst sqlc.AgentInstance
	providerID := ids.New(ids.ModelProvider)
	gwProvID := ids.New(ids.ModelGatewayProvider)
	rgID := ids.New(ids.ModelRouteGroup)
	secretID := ids.New(ids.Secret)

	if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		for i := range numRunning {
			id := ids.New(ids.Instance)
			created, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID,
				Name: fmt.Sprintf("mp-bench-%03d", i), InstanceClass: "standard-2c4g",
				CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 10 << 30,
				RuntimeVersionID: rtID, Image: "ghcr.io/opengent/runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				SandboxLevel: "standard",
			})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running' WHERE tenant_id = $1 AND id = $2`, tenantID, id); err != nil {
				return err
			}
			if i == 0 {
				created.State = string(domain.StateRunning)
				sampleInst = created
			}
		}
		enc, err := box.Seal([]byte("sk-bench-secret"), secretPurpose(tenantID, secretID))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, project_id, owner_id, type, name, env_name, value_enc, last4, purpose, created_by) VALUES ($1, $2, 'tenant', '', '', 'env', 'bench-env', 'BENCH_ENV_KEY', $3, 'cret', 'general', $4)`, secretID, tenantID, enc, ownerID); err != nil {
			return err
		}
		if err := q.AddInstanceSecretBindings(ctx, sqlc.AddInstanceSecretBindingsParams{
			TenantID: tenantID, InstanceID: sampleInst.ID, SecretIds: []string{secretID},
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_gateway_providers (id, tenant_id, plugin_key, provider_kind, name, upstream_provider, status) VALUES ($1, $2, 'opengent', 'native', 'bench-gw', 'anthropic', 'active')`, gwProvID, tenantID); err != nil {
			return err
		}
		gwSecID := ids.New(ids.Secret)
		if _, err := tx.Exec(ctx, `INSERT INTO secrets (id, tenant_id, scope, name, type, value_enc, last4) VALUES ($1, $2, 'tenant', 'gw_bench_anth', 'api_key', '\x01'::bytea, '0000')`, gwSecID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_gateway_accounts (id, tenant_id, provider_id, secret_id, account_label, auth_kind, status) VALUES ($1, $2, $3, $4, 'bench acct', 'api_key', 'active')`, ids.New(ids.ModelGatewayAccount), tenantID, gwProvID, gwSecID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_catalog_entries (id, tenant_id, provider_id, backend_model, model_slug, display_name, protocols, enabled) VALUES ($1, $2, $3, 'claude-sonnet-4-5', 'claude-sonnet-4-5', 'Sonnet', ARRAY['anthropic','responses','chat']::text[], true)`, ids.New(ids.ModelCatalogEntry), tenantID, gwProvID); err != nil {
			return err
		}
		membersJSON, _ := json.Marshal([]domain.RouteMember{
			{ProviderID: gwProvID, Protocol: adapter.GatewayAnthropic, BackendModel: "claude-sonnet-4-5", Weight: 1},
		})
		revID := ids.New(ids.ModelRouteRevision)
		if _, err := tx.Exec(ctx, `INSERT INTO model_route_groups (id, tenant_id, name, model_slug, strategy, status, allowed_project_ids) VALUES ($1, $2, 'Sonnet', 'claude-sonnet-4-5', 'order', 'draft', '{}')`, rgID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO model_route_revisions (id, tenant_id, route_group_id, revision_no, strategy_snapshot, members_snapshot, published_at) VALUES ($1, $2, $3, 1, '{"strategy":"order"}'::jsonb, $4, now())`, revID, tenantID, rgID, membersJSON); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE model_route_groups SET status = 'published', published_revision_id = $1, published_at = now() WHERE id = $2`, revID, rgID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		b.Fatalf("seed model provider bench: %v", err)
	}

	adminCtx := auth.WithIdentity(ctx, auth.Identity{UserID: ownerID, SessionID: "ses_1"})
	adminCtx = tenant.With(adminCtx, tenant.Scope{TenantID: tenantID, Role: authz.TenantAdmin, Status: "active"})
	directSvc := NewModelProviderService(direct, audit.NewRecorder(clock.Real{}), box).WithModelGateway(true)
	proxiedSvc := NewModelProviderService(proxied, audit.NewRecorder(clock.Real{}), box).WithModelGateway(true)

	name := "bench-openai"
	apiKey := "sk-bench-1234567890"
	createdMP, err := directSvc.Create(adminCtx, ModelProviderInput{
		Type: "openai", Name: &name, APIKey: &apiKey,
		Models: []domain.ProviderModel{{Slug: "gpt-5", Name: "GPT-5"}},
	})
	if err != nil {
		b.Fatalf("create provider: %v", err)
	}
	providerID = createdMP.ID

	b.Run("MarkRestartRequired_250Instances_Warn", func(b *testing.B) {
		if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE tenants SET security_policy = '{"allow_mcp_endpoint":true,"instance_model_gateway":false,"model_gateway_restart_changes":"warn"}' WHERE id = $1`, tenantID)
			return err
		}); err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() {
			_ = direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE tenants SET security_policy = '{"allow_mcp_endpoint":true,"instance_model_gateway":true,"model_gateway_restart_changes":"warn"}' WHERE id = $1`, tenantID)
				return err
			})
		})
		b.ReportAllocs()
		var totalRTTs int64
		var n int64
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			if err := direct.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `UPDATE agent_instances SET model_restart_required_at = NULL WHERE tenant_id = $1`, tenantID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `DELETE FROM instance_events WHERE tenant_id = $1`, tenantID)
				return err
			}); err != nil {
				b.Fatal(err)
			}
			slug := fmt.Sprintf("gpt-5-%d", n)
			proxy.Reset()
			proxy.enabled.Store(true)
			b.StartTimer()
			if _, err := proxiedSvc.Update(adminCtx, providerID, ModelProviderInput{
				Models: []domain.ProviderModel{{Slug: slug, Name: slug}},
			}); err != nil {
				b.Fatalf("Update provider: %v", err)
			}
			b.StopTimer()
			proxy.enabled.Store(false)
			var evCount int
			if err := direct.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FROM instance_events WHERE tenant_id = $1 AND type = 'instance.warning'`, tenantID).Scan(&evCount)
			}); err != nil {
				b.Fatal(err)
			}
			if evCount != numRunning {
				b.Fatalf("emitted warnings = %d, want %d", evCount, numRunning)
			}
			totalRTTs += proxy.rtts.Load()
			n++
		}
		if n > 0 {
			b.ReportMetric(float64(totalRTTs)/float64(n), "rtts/op")
		}
	})

	opts := lifecycle.ConfigOptions{
		Substitute: true, ModelGateway: true, UserIsolation: true,
		SecretInjectionReady: true, T3EphemeralReady: true,
	}
	if _, err := proxiedSvc.InstanceConfig(ctx, sampleInst, opts); err != nil {
		b.Fatalf("warmup InstanceConfig: %v", err)
	}
	if _, _, err := proxiedSvc.InstanceGatewayModels(ctx, sampleInst, opts); err != nil {
		b.Fatalf("warmup InstanceGatewayModels: %v", err)
	}

	b.Run("InstanceConfig_GatewayWithSecrets", func(b *testing.B) {
		proxy.Reset()
		proxy.enabled.Store(true)
		b.ReportAllocs()
		b.ResetTimer()
		var n int64
		for b.Loop() {
			n++
			if _, err := proxiedSvc.InstanceConfig(ctx, sampleInst, opts); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		proxy.enabled.Store(false)
		if n > 0 {
			b.ReportMetric(float64(proxy.rtts.Load())/float64(n), "rtts/op")
		}
	})

	b.Run("InstanceGatewayModels", func(b *testing.B) {
		proxy.Reset()
		proxy.enabled.Store(true)
		b.ReportAllocs()
		b.ResetTimer()
		var n int64
		for b.Loop() {
			n++
			if _, ok, err := proxiedSvc.InstanceGatewayModels(ctx, sampleInst, opts); err != nil || !ok {
				b.Fatalf("InstanceGatewayModels ok=%v err=%v", ok, err)
			}
		}
		b.StopTimer()
		proxy.enabled.Store(false)
		if n > 0 {
			b.ReportMetric(float64(proxy.rtts.Load())/float64(n), "rtts/op")
		}
	})
}

type benchRolloutActivity struct {
	latency time.Duration
	calls   atomic.Int64
}

func (a *benchRolloutActivity) Activity(_ context.Context, _ sqlc.AgentInstance) (runtimeagent.Activity, error) {
	a.calls.Add(1)
	if a.latency > 0 {
		time.Sleep(a.latency)
	}
	return runtimeagent.Activity{Known: true}, nil
}

type benchRolloutDrainer struct {
	direct       *store.Store
	latency      time.Duration
	seq          atomic.Int64
	acquireCalls atomic.Int64
	releaseCalls atomic.Int64
}

func (d *benchRolloutDrainer) AcquireIdleDrain(ctx context.Context, inst sqlc.AgentInstance) (lifecycle.IdleDrainResult, error) {
	return d.AcquireIdleRestartDrain(ctx, inst, "idle")
}

func (d *benchRolloutDrainer) AcquireIdleRestartDrain(ctx context.Context, inst sqlc.AgentInstance, _ string) (lifecycle.IdleDrainResult, error) {
	d.acquireCalls.Add(1)
	if d.latency > 0 {
		time.Sleep(d.latency)
	}
	holder := fmt.Sprintf("hld_%s_%d", inst.ID, d.seq.Add(1))
	if d.direct != nil {
		if err := d.direct.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
			return q.InsertCapabilityDrainHolder(ctx, sqlc.InsertCapabilityDrainHolderParams{
				Holder: holder, TenantID: inst.TenantID, InstanceID: inst.ID, RunOpID: inst.RuntimeRunOpID.String,
			})
		}); err != nil {
			return lifecycle.IdleDrainResult{}, err
		}
	}
	return lifecycle.IdleDrainResult{Drained: true, Holder: holder, RunOpID: inst.RuntimeRunOpID.String, Activity: runtimeagent.Activity{Known: true}}, nil
}

func (d *benchRolloutDrainer) ReleaseIdleDrain(_ context.Context, _ sqlc.AgentInstance, _, _, _ string, _ error) error {
	d.releaseCalls.Add(1)
	if d.latency > 0 {
		time.Sleep(d.latency)
	}
	return nil
}

func Benchmark10WHB6_RuntimeRollout(b *testing.B) {
	direct, proxied, proxy, logger := openProxiedServicePG(b, 2*time.Millisecond)
	ctx := context.Background()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	planID := ids.New(ids.Plan)
	tenantClosed := ids.New(ids.Tenant)
	tenantOpen := ids.New(ids.Tenant)
	projClosed := ids.New(ids.Project)
	projOpen := ids.New(ids.Project)
	ownerID := ids.New(ids.User)
	rtOld := ids.New(ids.RuntimeVersion)
	rtNew := ids.New(ids.RuntimeVersion)
	rtBlocked := ids.New(ids.RuntimeVersion)

	closedWindow, _ := json.Marshal(domain.MaintenanceWindow{Days: []int{0}, Start: "02:00", DurationMinutes: 60})
	openWindow, _ := json.Marshal(domain.MaintenanceWindow{Days: []int{0, 1, 2, 3, 4, 5, 6}, Start: "06:00", DurationMinutes: 720})

	if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		stmts := []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO plans (id, key, name) VALUES ($1, $2, 'Plan')`, []any{planID, "p-" + planID[4:10]}},
			{`INSERT INTO tenants (id, slug, name, plan_id, maintenance_window, default_timezone) VALUES ($1, $2, 'Closed', $3, $4, 'UTC')`, []any{tenantClosed, "tc-" + tenantClosed[4:10], planID, closedWindow}},
			{`INSERT INTO tenants (id, slug, name, plan_id, maintenance_window, default_timezone) VALUES ($1, $2, 'Open', $3, $4, 'UTC')`, []any{tenantOpen, "to-" + tenantOpen[4:10], planID, openWindow}},
			{`INSERT INTO users (id, email, name) VALUES ($1, $2, 'Owner')`, []any{ownerID, "ro-" + ownerID[4:10] + "@example.com"}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantClosed, ownerID}},
			{`INSERT INTO memberships (tenant_id, user_id, role, status) VALUES ($1, $2, 'member', 'active')`, []any{tenantOpen, ownerID}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'PClosed')`, []any{projClosed, tenantClosed, "pc-" + projClosed[4:10]}},
			{`INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'POpen')`, []any{projOpen, tenantOpen, "po-" + projOpen[4:10]}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default) VALUES ($1, 'v1.0.0', 'ghcr.io/opengent/rt@sha256:1111111111111111111111111111111111111111111111111111111111111111', '1.0.0', 'published', false)`, []any{rtOld}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default) VALUES ($1, 'v2.0.0', 'ghcr.io/opengent/rt@sha256:2222222222222222222222222222222222222222222222222222222222222222', '1.0.0', 'published', true)`, []any{rtNew}},
			{`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default) VALUES ($1, 'v0.9.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000000', '1.0.0', 'blocked', false)`, []any{rtBlocked}},
		}
		for _, s := range stmts {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("seed rollout bench base: %v", err)
	}

	b.Run("SweepForward_500_450PendingClosedWindow_50Eligible", func(b *testing.B) {
		rolloutID := ids.New(ids.RuntimeRollout)
		idleAt := now.Add(-2 * time.Hour)
		var openInstIDs []string

		if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, status, created_by, metadata_revision) VALUES ($1, $2, 'scheduled', 100, 20, 'active', $3, 0)`, rolloutID, rtNew, ownerID); err != nil {
				return err
			}
			for i := range 450 {
				id := fmt.Sprintf("ins_f_closed_%04d", i)
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, pending_runtime_version_id, last_runtime_rollout_id, runtime_version_mutation_seq, image, sandbox_level, state_changed_at, last_active_at) VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $6, $7, $8, 1, 'ghcr.io/opengent/rt:v1', 'standard', $9, $9)`, id, tenantClosed, projClosed, ownerID, id, rtOld, rtNew, rolloutID, idleAt); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, previous_runtime_version_id, previous_image, applied_mutation_seq) VALUES ($1, $2, $3, 'pending', $4, 'ghcr.io/opengent/rt:v1', 1)`, tenantClosed, rolloutID, id, rtOld); err != nil {
					return err
				}
			}
			for i := range 50 {
				id := fmt.Sprintf("ins_f_open_%04d", i)
				openInstIDs = append(openInstIDs, id)
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, state_changed_at, last_active_at) VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $6, 'ghcr.io/opengent/rt:v1', 'standard', $7, $7)`, id, tenantOpen, projOpen, ownerID, id, rtOld, idleAt); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			b.Fatalf("seed forward bench: %v", err)
		}
		b.Cleanup(func() {
			_ = direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, _ = tx.Exec(ctx, `DELETE FROM runtime_rollout_instances WHERE rollout_id = $1`, rolloutID)
				_, _ = tx.Exec(ctx, `DELETE FROM runtime_rollouts WHERE id = $1`, rolloutID)
				_, _ = tx.Exec(ctx, `DELETE FROM operations WHERE instance_id LIKE 'ins_f_%'`)
				_, _ = tx.Exec(ctx, `DELETE FROM agent_instances WHERE id LIKE 'ins_f_%'`)
				return nil
			})
		})

		queue, err := lifecycle.NewInsertOnlyQueue(proxied.Pool(), logger)
		if err != nil {
			b.Fatalf("new insert-only queue: %v", err)
		}
		act := &benchRolloutActivity{latency: 5 * time.Millisecond}
		drainer := &benchRolloutDrainer{direct: direct, latency: 5 * time.Millisecond}
		svc := NewRuntimeRolloutService(proxied, queue, nil, audit.NewRecorder(fixedClock(now)), logger)
		svc.SetActivity(act)
		svc.SetIdleDrainer(drainer)

		b.ReportAllocs()
		var totalRTTs, totalAct, totalDrain, totalRelease int64
		var n int64
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `DELETE FROM runtime_rollout_instances WHERE rollout_id = $1 AND tenant_id = $2`, rolloutID, tenantOpen); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `DELETE FROM operations WHERE tenant_id = $1`, tenantOpen); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', pending_runtime_version_id = NULL, last_runtime_rollout_id = '', runtime_version_mutation_seq = 0 WHERE tenant_id = $1 AND id = ANY($2)`, tenantOpen, openInstIDs); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id IN ($1, $2)`, tenantClosed, tenantOpen)
				return err
			}); err != nil {
				b.Fatal(err)
			}
			act.calls.Store(0)
			drainer.acquireCalls.Store(0)
			drainer.releaseCalls.Store(0)
			proxy.Reset()
			proxy.enabled.Store(true)
			b.StartTimer()
			if err := svc.sweepForward(ctx, now); err != nil {
				b.Fatalf("sweepForward: %v", err)
			}
			b.StopTimer()
			proxy.enabled.Store(false)
			var upgraded int
			if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FROM runtime_rollout_instances WHERE rollout_id = $1 AND tenant_id = $2 AND status = 'upgrading'`, rolloutID, tenantOpen).Scan(&upgraded)
			}); err != nil {
				b.Fatal(err)
			}
			if upgraded != 50 {
				b.Fatalf("sweepForward upgraded = %d, want 50", upgraded)
			}
			totalRTTs += proxy.rtts.Load()
			totalAct += act.calls.Load()
			totalDrain += drainer.acquireCalls.Load()
			totalRelease += drainer.releaseCalls.Load()
			n++
		}
		if n > 0 {
			b.ReportMetric(float64(totalRTTs)/float64(n), "rtts/op")
			b.ReportMetric(float64(totalAct)/float64(n), "activity_rpcs/op")
			b.ReportMetric(float64(totalDrain)/float64(n), "drain_rpcs/op")
			b.ReportMetric(float64(totalRelease)/float64(n), "undrain_rpcs/op")
		}
	})

	b.Run("SweepBlocked_500_450NoticedActiveOp_50Eligible", func(b *testing.B) {
		idleAt := now.Add(-2 * time.Hour)
		var eligibleIDs []string
		if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			for i := range 450 {
				id := fmt.Sprintf("ins_b_busy_%04d", i)
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, state_changed_at, last_active_at) VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $6, 'ghcr.io/opengent/rt:v0', 'standard', $7, $7)`, id, tenantClosed, projClosed, ownerID, id, rtBlocked, idleAt); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO runtime_blocked_notices (tenant_id, instance_id, runtime_version_id) VALUES ($1, $2, $3)`, tenantClosed, id, rtBlocked); err != nil {
					return err
				}
				opID := "op_b_" + strconv.Itoa(i)
				if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'snapshot', 'running', 'await_ensure', 'system')`, opID, tenantClosed, projClosed, id); err != nil {
					return err
				}
			}
			for i := range 50 {
				id := fmt.Sprintf("ins_b_elig_%04d", i)
				eligibleIDs = append(eligibleIDs, id)
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, state_changed_at, last_active_at) VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $6, 'ghcr.io/opengent/rt:v0', 'standard', $7, $7)`, id, tenantOpen, projOpen, ownerID, id, rtBlocked, idleAt); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			b.Fatalf("seed blocked bench: %v", err)
		}
		b.Cleanup(func() {
			_ = direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, _ = tx.Exec(ctx, `DELETE FROM runtime_blocked_notices WHERE instance_id LIKE 'ins_b_%'`)
				_, _ = tx.Exec(ctx, `DELETE FROM operations WHERE instance_id LIKE 'ins_b_%'`)
				_, _ = tx.Exec(ctx, `DELETE FROM agent_instances WHERE id LIKE 'ins_b_%'`)
				return nil
			})
		})

		queue, err := lifecycle.NewInsertOnlyQueue(proxied.Pool(), logger)
		if err != nil {
			b.Fatalf("new insert-only queue: %v", err)
		}
		act := &benchRolloutActivity{latency: 5 * time.Millisecond}
		drainer := &benchRolloutDrainer{direct: direct, latency: 5 * time.Millisecond}
		svc := NewRuntimeRolloutService(proxied, queue, nil, audit.NewRecorder(fixedClock(now)), logger)
		svc.SetActivity(act)
		svc.SetIdleDrainer(drainer)

		b.ReportAllocs()
		var totalRTTs, totalAct, totalDrain, totalRelease int64
		var n int64
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `DELETE FROM runtime_blocked_notices WHERE tenant_id = $1`, tenantOpen); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `DELETE FROM operations WHERE tenant_id = $1`, tenantOpen); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', pending_runtime_version_id = NULL WHERE tenant_id = $1 AND id = ANY($2)`, tenantOpen, eligibleIDs); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `DELETE FROM capability_drain_holders WHERE tenant_id IN ($1, $2)`, tenantClosed, tenantOpen)
				return err
			}); err != nil {
				b.Fatal(err)
			}
			act.calls.Store(0)
			drainer.acquireCalls.Store(0)
			drainer.releaseCalls.Store(0)
			proxy.Reset()
			proxy.enabled.Store(true)
			b.StartTimer()
			if err := svc.sweepBlocked(ctx, now); err != nil {
				b.Fatalf("sweepBlocked: %v", err)
			}
			b.StopTimer()
			proxy.enabled.Store(false)
			var restarted int
			if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FROM agent_instances WHERE tenant_id = $1 AND pending_runtime_version_id = $2`, tenantOpen, rtNew).Scan(&restarted)
			}); err != nil {
				b.Fatal(err)
			}
			if restarted != 50 {
				b.Fatalf("sweepBlocked restarted = %d, want 50", restarted)
			}
			totalRTTs += proxy.rtts.Load()
			totalAct += act.calls.Load()
			totalDrain += drainer.acquireCalls.Load()
			totalRelease += drainer.releaseCalls.Load()
			n++
		}
		if n > 0 {
			b.ReportMetric(float64(totalRTTs)/float64(n), "rtts/op")
			b.ReportMetric(float64(totalAct)/float64(n), "activity_rpcs/op")
			b.ReportMetric(float64(totalDrain)/float64(n), "drain_rpcs/op")
			b.ReportMetric(float64(totalRelease)/float64(n), "undrain_rpcs/op")
		}
	})

	b.Run("SweepRollbacks_500_450Terminal_50WaitingActiveOp", func(b *testing.B) {
		rolloutID := ids.New(ids.RuntimeRollout)
		if err := direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, status, rollback_status, rolled_back_at, created_by, metadata_revision) VALUES ($1, $2, 'when_idle', 100, 20, 'cancelled', 'rolling_back', $3, $4, 0)`, rolloutID, rtNew, now, ownerID); err != nil {
				return err
			}
			for i := range 450 {
				id := fmt.Sprintf("ins_rb_term_%04d", i)
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, last_runtime_rollout_id, runtime_version_mutation_seq, image, sandbox_level) VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $6, $7, 1, 'ghcr.io/opengent/rt:v1', 'standard')`, id, tenantClosed, projClosed, ownerID, id, rtOld, rolloutID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, previous_runtime_version_id, previous_image, applied_mutation_seq, rollback_state, rollback_reason) VALUES ($1, $2, $3, 'applied', $4, 'ghcr.io/opengent/rt:v1', 1, 'rolled_back', 'verified_after_restart')`, tenantClosed, rolloutID, id, rtOld); err != nil {
					return err
				}
			}
			for i := range 50 {
				id := fmt.Sprintf("ins_rb_wait_%04d", i)
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, last_runtime_rollout_id, runtime_version_mutation_seq, image, sandbox_level) VALUES ($1, $2, $3, $4, $5, 'running', 'running', 'standard-2c4g', 2000, 4294967296, 10737418240, $6, $7, 1, 'ghcr.io/opengent/rt:v2', 'standard')`, id, tenantOpen, projOpen, ownerID, id, rtNew, rolloutID); err != nil {
					return err
				}
				opID := "op_rb_wait_" + strconv.Itoa(i)
				if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type) VALUES ($1, $2, $3, $4, 'snapshot', 'running', 'await_ensure', 'system')`, opID, tenantOpen, projOpen, id); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, previous_runtime_version_id, previous_image, applied_mutation_seq, rollback_state, rollback_reason) VALUES ($1, $2, $3, 'applied', $4, 'ghcr.io/opengent/rt:v1', 1, 'waiting_active_op', 'active_operation')`, tenantOpen, rolloutID, id, rtOld); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			b.Fatalf("seed rollback bench: %v", err)
		}
		b.Cleanup(func() {
			_ = direct.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, _ = tx.Exec(ctx, `DELETE FROM runtime_rollout_instances WHERE rollout_id = $1`, rolloutID)
				_, _ = tx.Exec(ctx, `DELETE FROM runtime_rollouts WHERE id = $1`, rolloutID)
				_, _ = tx.Exec(ctx, `DELETE FROM operations WHERE instance_id LIKE 'ins_rb_%'`)
				_, _ = tx.Exec(ctx, `DELETE FROM agent_instances WHERE id LIKE 'ins_rb_%'`)
				return nil
			})
		})

		svc := NewRuntimeRolloutService(proxied, nil, nil, audit.NewRecorder(fixedClock(now)), logger)
		b.ReportAllocs()
		var totalRTTs, totalRx int64
		var n int64
		b.ResetTimer()
		for b.Loop() {
			proxy.Reset()
			proxy.enabled.Store(true)
			if err := svc.sweepRollbacks(ctx, now); err != nil {
				b.Fatalf("sweepRollbacks: %v", err)
			}
			proxy.enabled.Store(false)
			totalRTTs += proxy.rtts.Load()
			totalRx += proxy.rxBytes.Load()
			n++
		}
		if n > 0 {
			b.ReportMetric(float64(totalRTTs)/float64(n), "rtts/op")
			b.ReportMetric(float64(totalRx)/float64(n), "rx_bytes/op")
		}
	})
}

var _ = bytes.Equal
