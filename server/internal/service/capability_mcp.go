package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func mcpEntry(r sqlc.McpServer) domain.CapabilityEntry {
	return domain.CapabilityEntry{Type: domain.CapabilityMCP, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: true}
}

func buildMcpViews(projectID string, rows []sqlc.McpServer, modes capModes) ([]McpView, error) {
	return mapRowsErr(rows, func(r sqlc.McpServer) (McpView, error) {
		return newMcpView(r, ownMode(mcpEntry(r), projectID, modes[capKey(domain.CapabilityMCP, r.ID)]))
	})
}

func mcpViews(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, rows []sqlc.McpServer) ([]McpView, error) {
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	return buildMcpViews(projectID, rows, modes)
}

func mcpFieldErr(err error) error {
	if fe, ok := domain.IsMCPFieldError(err); ok {
		return invalidArgument(fe.Field, errors.New(fe.Msg))
	}
	return err
}

func remoteOrigin(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return scheme + "://" + host + ":" + port, true
}

func sameRemoteOrigin(a, b string) bool {
	oa, oka := remoteOrigin(a)
	ob, okb := remoteOrigin(b)
	return oka && okb && oa == ob
}

type mcpGatewaySecretInfo struct {
	count     int
	hasTenant bool
	origins   map[string]bool
}

func mcpSecretOrigins(cfg domain.MCPConfig) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	if cfg.Remote == nil {
		return out
	}
	add := func(sid, rawURL string) {
		if sid == "" {
			return
		}
		origin, ok := remoteOrigin(rawURL)
		if !ok || origin == "" {
			return
		}
		if out[sid] == nil {
			out[sid] = map[string]bool{}
		}
		out[sid][origin] = true
	}
	for _, h := range cfg.Remote.Headers {
		add(h.SecretID, cfg.Remote.URL)
	}
	if cfg.Remote.BuiltinWebSearch != nil {
		add(cfg.Remote.BuiltinWebSearch.SecretID, cfg.Remote.URL)
	}
	if cfg.Remote.OAuth != nil {
		add(cfg.Remote.OAuth.ClientSecretID, cfg.Remote.OAuth.TokenURL)
	}
	return out
}

func loadMCPSecretUsage(ctx context.Context, q *sqlc.Queries, tenantID, excludeMCPID string) (gateway map[string]mcpGatewaySecretInfo, direct map[string]bool, err error) {
	rows, err := q.ListMcpServers(ctx, tenantID)
	if err != nil {
		return nil, nil, err
	}
	return loadMCPSecretUsageFromRows(rows, excludeMCPID)
}

func loadMCPSecretUsageFromRows(rows []sqlc.McpServer, excludeMCPID string) (gateway map[string]mcpGatewaySecretInfo, direct map[string]bool, err error) {
	gateway = map[string]mcpGatewaySecretInfo{}
	direct = map[string]bool{}
	for _, r := range rows {
		if r.ID == excludeMCPID || len(r.SecretIds) == 0 {
			continue
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return nil, nil, fmt.Errorf("decode mcp %s: %w", r.ID, err)
		}
		if r.Kind == "remote" && cfg.Remote != nil && cfg.Remote.IsGatewayProxied() {
			bySecret := mcpSecretOrigins(cfg)
			fallbackOrigin, _ := remoteOrigin(cfg.Remote.URL)
			for _, sid := range r.SecretIds {
				info := gateway[sid]
				info.count++
				if r.Scope == "tenant" {
					info.hasTenant = true
				}
				origins := bySecret[sid]
				if len(origins) == 0 && fallbackOrigin != "" {
					origins = map[string]bool{fallbackOrigin: true}
				}
				if len(origins) > 0 {
					if info.origins == nil {
						info.origins = map[string]bool{}
					}
					for o := range origins {
						info.origins[o] = true
					}
				}
				gateway[sid] = info
			}
			continue
		}
		for _, sid := range r.SecretIds {
			direct[sid] = true
		}
	}
	return gateway, direct, nil
}

func gatewayMcpSecretSet(ctx context.Context, q *sqlc.Queries, tenantID string) (map[string]bool, error) {
	rows, err := q.ListMcpServers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return gatewayMcpSecretSetFromRows(rows)
}

func gatewayMcpSecretSetFromRows(rows []sqlc.McpServer) (map[string]bool, error) {
	gw, _, err := loadMCPSecretUsageFromRows(rows, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(gw))
	for id := range gw {
		out[id] = true
	}
	return out, nil
}

func checkMCPSecrets(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID, excludeMCPID string, cfg domain.MCPConfig) ([]string, error) {
	secretIDs := slices.Clone(cfg.SecretIDs())
	slices.Sort(secretIDs)
	secretIDs = slices.Compact(secretIDs)
	if len(secretIDs) == 0 {
		return []string{}, nil
	}
	for _, id := range secretIDs {
		if _, err := q.GetSecretForUpdate(ctx, sqlc.GetSecretForUpdateParams{TenantID: tenantID, ID: id}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, invalidArgument("secret_id", fmt.Errorf("secret %s cannot be used here", id))
			}
			return nil, err
		}
		if _, err := referencedSecret(ctx, q, tenantID, scope, projectID, id); err != nil {
			return nil, err
		}
	}
	gwUsage, directUsage, err := loadMCPSecretUsage(ctx, q, tenantID, excludeMCPID)
	if err != nil {
		return nil, err
	}
	isGateway := cfg.Remote != nil && cfg.Remote.IsGatewayProxied()
	targetOriginsBySecret := mcpSecretOrigins(cfg)
	for _, id := range secretIDs {
		if isGateway {
			bound, err := q.SecretHasBindings(ctx, sqlc.SecretHasBindingsParams{TenantID: tenantID, SecretID: id})
			if err != nil {
				return nil, err
			}
			if bound {
				return nil, errs.New(errs.CodeConflict, fmt.Sprintf("secret %s is bound to an instance and cannot be used by a gateway-proxied MCP server", id))
			}
			usedByPlugin, err := q.SecretUsedByAgentPlugin(ctx, sqlc.SecretUsedByAgentPluginParams{TenantID: tenantID, SecretID: id})
			if err != nil {
				return nil, err
			}
			if usedByPlugin {
				return nil, errs.New(errs.CodeConflict, fmt.Sprintf("secret %s is used by an agent plugin and cannot be used by a gateway-proxied MCP server", id))
			}
			if directUsage[id] {
				return nil, errs.New(errs.CodeConflict, fmt.Sprintf("secret %s is used by a direct MCP server and cannot be shared with a gateway-proxied MCP server", id))
			}
			targetOrigins := targetOriginsBySecret[id]
			if len(targetOrigins) > 1 {
				return nil, errs.New(errs.CodeConflict, fmt.Sprintf("secret %s cannot be sent to multiple distinct origins within one MCP server configuration", id))
			}
			if info := gwUsage[id]; info.count > 0 {
				if scope == "project" && info.hasTenant {
					return nil, errs.New(errs.CodeConflict, fmt.Sprintf("secret %s is reserved for a tenant gateway-proxied MCP server", id))
				}
				if len(info.origins) > 0 {
					for o := range targetOrigins {
						if !info.origins[o] {
							return nil, errs.New(errs.CodeConflict, fmt.Sprintf("secret %s is already bound to a gateway-proxied MCP server with a different origin", id))
						}
					}
				}
			}
			continue
		}
		if gwUsage[id].count > 0 {
			return nil, errs.New(errs.CodeConflict, fmt.Sprintf("secret %s is reserved for a gateway-proxied MCP server and cannot enter a sandbox", id))
		}
	}
	return secretIDs, nil
}

func checkGatewayMCPRemoteEgress(ctx context.Context, q *sqlc.Queries, a capAccess, projectID string, remote *domain.MCPRemote) error {
	if remote == nil {
		return nil
	}
	if err := checkGatewayMCPEgress(ctx, q, a, projectID, remote.URL); err != nil {
		return err
	}
	if remote.OAuth != nil {
		if err := checkGatewayMCPEgress(ctx, q, a, projectID, remote.OAuth.TokenURL); err != nil {
			return err
		}
		if remote.OAuth.IssuerURL != "" {
			if err := checkGatewayMCPEgress(ctx, q, a, projectID, remote.OAuth.IssuerURL); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkGatewayMCPEgress(ctx context.Context, q *sqlc.Queries, a capAccess, projectID, rawURL string) error {
	if authz.CanTenant(a.p, authz.EgressManage) == nil {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return invalidArgument("remote.url", errors.New("must be a valid URL"))
	}
	port := uint16(443)
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return invalidArgument("remote.url", errors.New("has an invalid port"))
		}
		port = uint16(n)
	} else if strings.EqualFold(u.Scheme, "http") {
		port = 80
	}
	projects := []string{}
	if projectID != "" {
		projects = append(projects, projectID)
	}
	rows, err := q.ListEgressRulesForProjects(ctx, sqlc.ListEgressRulesForProjectsParams{
		TenantID: a.tenantID, ProjectIds: projects,
	})
	if err != nil {
		return err
	}
	rules := make([]domain.EgressRule, 0, len(rows))
	for _, r := range rows {
		if !r.ProjectID.Valid || r.ProjectID.String == projectID {
			rules = append(rules, ruleFromRow(r))
		}
	}
	presetSettings, err := q.ListEgressPresetSettings(ctx, a.tenantID)
	if err != nil {
		return err
	}
	presetEnabled := map[string]bool{}
	for _, st := range presetSettings {
		presetEnabled[st.Preset] = st.Enabled
	}
	var presetDomains []string
	for _, preset := range domain.EgressPresets {
		enabled := true
		if v, ok := presetEnabled[preset.Key]; ok {
			enabled = v
		}
		if enabled {
			presetDomains = append(presetDomains, preset.Domains...)
		}
	}
	now := time.Now()
	policy := domain.BuildEgressPolicy(rules, presetDomains, now)
	host := strings.ToLower(u.Hostname())
	allowed := false
	if addr, err := netip.ParseAddr(host); err == nil {
		allowed = policy.AddressAllowed(addr, port, false, now)
	} else {
		allowed = policy.DomainAllowed(host, port, now)
	}
	if !allowed {
		return errs.New(errs.CodeEgressApprovalRequired, "gateway-proxied MCP server URL requires an approved egress allow rule from a tenant admin").
			WithDetails(map[string]any{"domain": host, "port": port})
	}
	return nil
}

func (s *CapabilityService) ListMcpServers(ctx context.Context, projectID string) ([]McpView, error) {
	return listCapabilitiesBatched[sqlc.McpServer, struct{}, McpView](
		ctx, s, projectID, "list mcp servers",
		func(q *sqlc.Queries, tid string) ([]sqlc.McpServer, error) { return q.ListMcpServers(ctx, tid) },
		nil,
		func(a capAccess, r sqlc.McpServer, pm capProjectModes) bool {
			return a.capabilityVisible(mcpEntry(r), r.ID, projectID, pm) && (projectID == "" || r.Scope == "tenant" || r.ProjectID == projectID)
		},
		func(a capAccess, rows []sqlc.McpServer, modes capModes, _ struct{}) ([]McpView, error) {
			views, err := buildMcpViews(projectID, rows, modes)
			if err != nil {
				return nil, err
			}
			for i := range views {
				if a.canManage(views[i].Scope, views[i].ProjectID) != nil {
					views[i].Config = domain.RedactMCPConfigForViewer(views[i].Config)
				}
			}
			return views, nil
		},
	)
}

type McpInput struct {
	Scope, ProjectID, Name, Kind, Mode string
	Description                        *string
	Agents                             *[]string
	Status                             *string
	Stdio                              *domain.MCPStdio
	Remote                             *domain.MCPRemote
	DisabledTools                      *[]string
	ExpectedConfigVersion              *int32
	DeliveryMode                       *string
}

func rejectNewPlaintextCredentialHeaders(cur *domain.MCPRemote, next *domain.MCPRemote) error {
	if next == nil {
		return nil
	}
	existingLiterals := map[string]string{}
	if cur != nil && sameRemoteOrigin(cur.URL, next.URL) {
		for _, h := range cur.Headers {
			if h.SecretID == "" && h.Value != "" {
				existingLiterals[strings.ToLower(strings.TrimSpace(h.Name))] = h.Value
			}
		}
	}
	for _, h := range next.Headers {
		if h.SecretID != "" || h.Value == "" {
			continue
		}
		if !domain.IsCredentialMCPHeader(h.Name) {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(h.Name))
		if prev, ok := existingLiterals[lk]; ok && prev == h.Value {
			continue
		}
		return invalidArgument("remote.headers", fmt.Errorf("header %s is a credential header and must reference a platform secret (secret_id) instead of a plaintext value", h.Name))
	}
	return nil
}

func rejectNewPlaintextCredentialEnv(cur *domain.MCPStdio, next *domain.MCPStdio) error {
	if next == nil {
		return nil
	}
	existingLiterals := map[string]string{}
	if cur != nil {
		for _, e := range cur.Env {
			if e.SecretID == "" && e.Value != "" {
				existingLiterals[strings.ToUpper(strings.TrimSpace(e.Name))] = e.Value
			}
		}
	}
	for _, e := range next.Env {
		if e.SecretID != "" || e.Value == "" {
			continue
		}
		if !domain.IsCredentialMCPEnv(e.Name, e.Value) {
			continue
		}
		uk := strings.ToUpper(strings.TrimSpace(e.Name))
		if prev, ok := existingLiterals[uk]; ok && prev == e.Value {
			continue
		}
		return invalidArgument("stdio.env", fmt.Errorf("env %s looks like a credential and must reference a platform secret (secret_id) instead of a plaintext value", e.Name))
	}
	return nil
}

func (s *CapabilityService) CreateMcpServer(ctx context.Context, in McpInput) (McpView, error) {
	return s.createDirectMcpServer(ctx, in, "createMcpServer", nil)
}

func (s *CapabilityService) createDirectMcpServer(ctx context.Context, in McpInput, auditAction string, extraAudit map[string]any) (McpView, error) {
	if err := validateDirectOnlyDeliveryMode(in, "use /api/v1/mcp-proxy/servers to create a gateway-proxied MCP server"); err != nil {
		return McpView{}, err
	}
	if in.DeliveryMode != nil && in.Kind != "remote" {
		return McpView{}, invalidArgument("delivery_mode", errors.New("delivery_mode is only supported for remote MCP servers"))
	}
	return s.createMcpServer(ctx, in, auditAction, extraAudit)
}

func (s *CapabilityService) CreateGatewayMcpServer(ctx context.Context, in McpInput) (McpView, error) {
	return s.createGatewayMcpServerWithAudit(ctx, in, "createGatewayMcpServer", nil)
}

func (s *CapabilityService) createGatewayMcpServerWithAudit(ctx context.Context, in McpInput, auditAction string, extraAudit map[string]any) (McpView, error) {
	if in.Remote == nil {
		return McpView{}, invalidArgument("remote", errors.New("remote config is required"))
	}
	if in.Remote.DeliveryMode != "" && in.Remote.DeliveryMode != domain.MCPDeliveryGateway {
		return McpView{}, invalidArgument("remote.delivery_mode", errors.New("gateway endpoint requires delivery_mode=gateway"))
	}
	rm := *in.Remote
	rm.DeliveryMode = domain.MCPDeliveryGateway
	in.Kind = "remote"
	in.Stdio = nil
	in.Remote = &rm
	return s.createMcpServer(ctx, in, auditAction, extraAudit)
}

func normalizeBuiltinWebSearchRemote(rm *domain.MCPRemote) {
	if rm == nil || rm.BuiltinWebSearch == nil {
		return
	}
	if strings.TrimSpace(rm.Transport) == "" {
		rm.Transport = "streamable_http"
	}
	if strings.TrimSpace(rm.URL) == "" {
		rm.URL = domain.BuiltinWebSearchCanonicalURL(rm.BuiltinWebSearch.Provider, rm.BuiltinWebSearch.BaseURL)
	}
}

func scanMcpStdioConfig(st *domain.MCPStdio) skillscan.Report {
	if st == nil {
		return skillscan.Report{Status: skillscan.StatusClean, Findings: []skillscan.Finding{}}
	}
	envs := make([]skillscan.MCPStdioEnv, 0, len(st.Env))
	for _, e := range st.Env {
		envs = append(envs, skillscan.MCPStdioEnv{Name: e.Name, Value: e.Value, SecretID: e.SecretID})
	}
	return skillscan.ScanMCPStdio(st.Command, st.Args, envs)
}

func scanMcpConfig(kind string, cfg domain.MCPConfig) (string, []byte, skillscan.Report) {
	if kind != "stdio" || cfg.Stdio == nil {
		rep := skillscan.Report{Status: skillscan.StatusClean, Findings: []skillscan.Finding{}}
		return skillscan.StatusClean, []byte("{}"), rep
	}
	rep := scanMcpStdioConfig(cfg.Stdio)
	raw, err := json.Marshal(rep)
	if err != nil {
		raw = []byte("{}")
	}
	return rep.Status, raw, rep
}

func checkMcpScanBlock(ctx context.Context, q *sqlc.Queries, tenantID string, rep skillscan.Report) error {
	if rep.Status != skillscan.StatusHigh {
		return nil
	}
	pol, err := loadSecurityPolicy(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if !pol.BlocksHighRiskStdioMCP() {
		return nil
	}
	return errs.New(errs.CodeMCPScanBlocked, "stdio MCP security scan detected high-risk findings and tenant policy blocks saving high-risk stdio MCP servers").
		WithDetails(map[string]any{
			"field":          "stdio",
			"scan_status":    rep.Status,
			"score":          rep.Score,
			"findings_count": len(rep.Findings),
		})
}

func (s *CapabilityService) createMcpServer(ctx context.Context, in McpInput, auditAction string, extraAudit map[string]any) (McpView, error) {
	mode, err := validMode(in.Mode)
	if err != nil {
		return McpView{}, err
	}
	agents, err := normalizeAgents(in.Agents)
	if err != nil {
		return McpView{}, err
	}
	normalizeBuiltinWebSearchRemote(in.Remote)
	var disabledTools []string
	if in.DisabledTools != nil {
		disabledTools, err = domain.NormalizeMCPDisabledTools(*in.DisabledTools)
		if err != nil {
			return McpView{}, mcpFieldErr(err)
		}
	}
	cfg := domain.MCPConfig{Stdio: in.Stdio, Remote: in.Remote, DisabledTools: disabledTools}
	if err := cfg.Validate(in.Kind); err != nil {
		return McpView{}, mcpFieldErr(err)
	}
	if err := rejectNewPlaintextCredentialHeaders(nil, cfg.Remote); err != nil {
		return McpView{}, err
	}
	if err := rejectNewPlaintextCredentialEnv(nil, cfg.Stdio); err != nil {
		return McpView{}, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return McpView{}, err
	}
	scanStatus, scanReportJSON, scanRep := scanMcpConfig(in.Kind, cfg)
	var out McpView
	err = s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		if err := newEntryChecks(ctx, q, a, in.Scope, in.ProjectID, in.Name, deref(in.Description)); err != nil {
			return err
		}
		if err := checkMcpScanBlock(ctx, q, a.tenantID, scanRep); err != nil {
			return err
		}
		if in.Kind == "remote" && cfg.Remote != nil && cfg.Remote.IsGatewayProxied() {
			if err := checkGatewayMCPRemoteEgress(ctx, q, a, in.ProjectID, cfg.Remote); err != nil {
				return err
			}
		}
		secretIDs, err := checkMCPSecrets(ctx, q, a.tenantID, in.Scope, in.ProjectID, "", cfg)
		if err != nil {
			return err
		}
		r, err := q.CreateMcpServer(ctx, sqlc.CreateMcpServerParams{
			ID: ids.New(ids.MCPServer), TenantID: a.tenantID, Scope: in.Scope, ProjectID: in.ProjectID, Name: in.Name,
			Description: deref(in.Description), Kind: in.Kind, Config: raw, SecretIds: secretIDs, ApplicableAgents: agents,
			ScanStatus: scanStatus, ScanReport: scanReportJSON, CreatedBy: text(a.p.UserID),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an MCP server with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if isMCPGatewayWriteFrozen(err) {
			return errs.New(errs.CodeUnavailable, "gateway-proxied MCP server writes are frozen for rollback")
		}
		if err != nil {
			return err
		}
		if err := setOwnMode(ctx, q, a.tenantID, domain.CapabilityMCP, r.ID, r.ProjectID, mode); err != nil {
			return err
		}
		if err := revokeShadowedMCP(ctx, q, a, r); err != nil {
			return err
		}
		views, err := mcpViews(ctx, q, a.tenantID, "", []sqlc.McpServer{r})
		if err != nil {
			return err
		}
		out = views[0]
		params := map[string]any{"scope": r.Scope, "project_id": r.ProjectID, "name": r.Name, "kind": r.Kind, "secret_ids": secretIDs, "mode": out.Mode}
		if r.Kind == "stdio" {
			params["scan_status"] = scanStatus
		}
		for k, v := range extraAudit {
			params[k] = v
		}
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: auditAction, ResourceType: "mcp_server", ResourceID: r.ID,
			Params: params,
		})
	})
	if err != nil {
		return McpView{}, fmt.Errorf("create mcp server: %w", err)
	}
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.row))
	return out, nil
}

func revokeShadowedMCP(ctx context.Context, q *sqlc.Queries, a capAccess, row sqlc.McpServer) error {
	if err := q.LockMcpName(ctx, sqlc.LockMcpNameParams{TenantID: a.tenantID, Name: row.Name}); err != nil {
		return err
	}
	if row.Scope != "project" {
		return nil
	}
	id, err := q.GetShadowedTenantMcp(ctx, sqlc.GetShadowedTenantMcpParams{TenantID: a.tenantID, Name: row.Name})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return revokeUpdatedCapability(ctx, q, a, row.ProjectID, domain.CapabilityMCP, id)
}

func loadMcp(ctx context.Context, q *sqlc.Queries, a capAccess, id string, manage bool) (sqlc.McpServer, error) {
	return loadScopedCapability(ctx, q, a, "mcp server", manage, func() (sqlc.McpServer, error) {
		if manage {
			return q.GetMcpServerForUpdate(ctx, sqlc.GetMcpServerForUpdateParams{TenantID: a.tenantID, ID: id})
		}
		return q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: a.tenantID, ID: id})
	}, func(r sqlc.McpServer) (domain.CapabilityEntry, string) { return mcpEntry(r), r.ID })
}

func (s *CapabilityService) GetMcpServer(ctx context.Context, id string) (McpView, error) {
	out, err := getCapabilityBatched[sqlc.McpServer, struct{}, McpView](
		ctx, s, "mcp server", "get mcp server",
		func(q *sqlc.Queries, tid string) (sqlc.McpServer, error) {
			return q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: tid, ID: id})
		},
		func(r sqlc.McpServer) (domain.CapabilityEntry, string) { return mcpEntry(r), r.ID },
		func(a capAccess, r sqlc.McpServer) bool {
			e := mcpEntry(r)
			return a.visible(e.Scope, e.ProjectID, e.Status)
		},
		nil,
		func(a capAccess, r sqlc.McpServer, modes capModes, _ struct{}) (McpView, error) {
			view, err := newMcpView(r, ownMode(mcpEntry(r), "", modes[capKey(domain.CapabilityMCP, r.ID)]))
			if err != nil {
				return McpView{}, err
			}
			if a.canManage(r.Scope, r.ProjectID) != nil {
				view.Config = domain.RedactMCPConfigForViewer(view.Config)
			}
			return view, nil
		},
	)
	if err != nil {
		return McpView{}, err
	}
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.row))
	return out, nil
}

func validateDirectOnlyDeliveryMode(in McpInput, gatewayHint string) error {
	if in.DeliveryMode != nil {
		switch *in.DeliveryMode {
		case domain.MCPDeliveryDirect:
		case domain.MCPDeliveryGateway:
			return invalidArgument("delivery_mode", errors.New(gatewayHint))
		default:
			return invalidArgument("delivery_mode", errors.New("must be direct"))
		}
	}
	if in.Remote != nil && in.Remote.DeliveryMode == domain.MCPDeliveryGateway {
		return invalidArgument("delivery_mode", errors.New(gatewayHint))
	}
	return nil
}

func (s *CapabilityService) UpdateMcpServer(ctx context.Context, id string, in McpInput) (McpView, error) {
	if err := validateDirectOnlyDeliveryMode(in, "use /api/v1/mcp-proxy/servers/{mcp_server} to switch to or update a gateway-proxied MCP server"); err != nil {
		return McpView{}, err
	}
	return s.updateMcpServer(ctx, id, in, false, "updateMcpServer")
}

func (s *CapabilityService) UpdateMcpServerConfig(ctx context.Context, id string, in McpInput) (McpView, error) {
	if in.ExpectedConfigVersion == nil || *in.ExpectedConfigVersion < 1 {
		return McpView{}, invalidArgument("expected_config_version", errors.New("is required and must be at least 1"))
	}
	if err := validateDirectOnlyDeliveryMode(in, "use /api/v1/mcp-proxy/servers/{mcp_server} to switch to or update a gateway-proxied MCP server"); err != nil {
		return McpView{}, err
	}
	return s.updateMcpServer(ctx, id, in, false, "updateMcpServerConfig")
}

func (s *CapabilityService) UpdateGatewayMcpServer(ctx context.Context, id string, in McpInput) (McpView, error) {
	if in.Remote == nil {
		return McpView{}, invalidArgument("remote", errors.New("remote config is required"))
	}
	if in.Remote.DeliveryMode != "" && in.Remote.DeliveryMode != domain.MCPDeliveryGateway {
		return McpView{}, invalidArgument("remote.delivery_mode", errors.New("gateway endpoint requires delivery_mode=gateway"))
	}
	rm := *in.Remote
	rm.DeliveryMode = domain.MCPDeliveryGateway
	in.Stdio = nil
	in.Remote = &rm
	return s.updateMcpServer(ctx, id, in, true, "updateGatewayMcpServer")
}

func (s *CapabilityService) updateMcpServer(ctx context.Context, id string, in McpInput, requireRemote bool, auditAction string) (McpView, error) {
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 500 {
		return McpView{}, invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	if in.ExpectedConfigVersion != nil && *in.ExpectedConfigVersion < 1 {
		return McpView{}, invalidArgument("expected_config_version", errors.New("must be at least 1"))
	}
	var out McpView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadMcp(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if in.ExpectedConfigVersion != nil && *in.ExpectedConfigVersion != cur.ConfigVersion {
			return errs.New(errs.CodeConflict, "mcp server configuration was modified concurrently; refresh and retry").
				WithDetails(map[string]any{"expected_config_version": *in.ExpectedConfigVersion, "current_config_version": cur.ConfigVersion})
		}
		if requireRemote && cur.Kind != "remote" {
			return invalidArgument("kind", errors.New("gateway proxy is only supported for remote MCP servers"))
		}
		if err := statusChange(a, cur.Status, in.Status); err != nil {
			return err
		}
		arg := sqlc.UpdateMcpServerParams{TenantID: a.tenantID, ID: id}
		changed := map[string]any{}
		if in.Description != nil {
			arg.Description, changed["description"] = text(*in.Description), true
		}
		if in.Agents != nil {
			agents, err := normalizeAgents(in.Agents)
			if err != nil {
				return err
			}
			arg.ApplicableAgents, changed["applicable_agents"] = agents, agents
		}
		if in.Status != nil {
			arg.Status, changed["status"] = text(*in.Status), *in.Status
		}
		explicitGatewayDowngrade := false
		configRevokes := false
		credentialCleanup := false
		requestedMode := ""
		if in.DeliveryMode != nil {
			requestedMode = *in.DeliveryMode
		}
		if requestedMode != "" && cur.Kind != "remote" {
			return invalidArgument("delivery_mode", errors.New("delivery_mode is only supported for remote MCP servers"))
		}
		if in.Stdio != nil || in.Remote != nil || requestedMode != "" || in.DisabledTools != nil {
			var curCfg domain.MCPConfig
			if err := json.Unmarshal(cur.Config, &curCfg); err != nil {
				return fmt.Errorf("decode existing mcp %s: %w", cur.ID, err)
			}
			stdioIn := in.Stdio
			remoteIn := in.Remote
			if stdioIn == nil && remoteIn == nil && requestedMode == "" {
				stdioIn = curCfg.Stdio
				remoteIn = curCfg.Remote
			}
			if cur.Kind == "remote" && (remoteIn != nil || requestedMode != "") {
				if remoteIn == nil && curCfg.Remote != nil {
					rm := *curCfg.Remote
					remoteIn = &rm
				}
				if remoteIn != nil {
					rm := *remoteIn
					if requestedMode != "" {
						rm.DeliveryMode = requestedMode
					}
					switch {
					case rm.DeliveryMode == "" && curCfg.Remote != nil:
						rm.DeliveryMode = curCfg.Remote.EffectiveDeliveryMode()
					case rm.DeliveryMode == domain.MCPDeliveryDirect && curCfg.Remote.IsGatewayProxied():
						explicitGatewayDowngrade = true
					}
					normalizeBuiltinWebSearchRemote(&rm)
					remoteIn = &rm
				}
			}
			disabledTools := curCfg.DisabledTools
			if in.DisabledTools != nil {
				disabledTools, err = domain.NormalizeMCPDisabledTools(*in.DisabledTools)
				if err != nil {
					return mcpFieldErr(err)
				}
				changed["disabled_tools"] = disabledTools
			}
			cfg := domain.MCPConfig{Stdio: stdioIn, Remote: remoteIn, DisabledTools: disabledTools}
			if err := cfg.Validate(cur.Kind); err != nil {
				return mcpFieldErr(err)
			}
			if cur.Kind == "remote" {
				if err := rejectNewPlaintextCredentialHeaders(curCfg.Remote, cfg.Remote); err != nil {
					return err
				}
			}
			if cur.Kind == "stdio" {
				if err := rejectNewPlaintextCredentialEnv(curCfg.Stdio, cfg.Stdio); err != nil {
					return err
				}
			}
			if cur.Kind == "remote" && cfg.Remote != nil && cfg.Remote.IsGatewayProxied() {
				wasGateway := curCfg.Remote != nil && curCfg.Remote.IsGatewayProxied()
				if !wasGateway || curCfg.Remote.URL != cfg.Remote.URL {
					if err := checkGatewayMCPEgress(ctx, q, a, cur.ProjectID, cfg.Remote.URL); err != nil {
						return err
					}
				}
				if cfg.Remote.OAuth != nil {
					oldTokenURL, oldIssuerURL := "", ""
					if curCfg.Remote != nil && curCfg.Remote.OAuth != nil {
						oldTokenURL, oldIssuerURL = curCfg.Remote.OAuth.TokenURL, curCfg.Remote.OAuth.IssuerURL
					}
					if !wasGateway || oldTokenURL != cfg.Remote.OAuth.TokenURL {
						if err := checkGatewayMCPEgress(ctx, q, a, cur.ProjectID, cfg.Remote.OAuth.TokenURL); err != nil {
							return err
						}
					}
					if cfg.Remote.OAuth.IssuerURL != "" && (!wasGateway || oldIssuerURL != cfg.Remote.OAuth.IssuerURL) {
						if err := checkGatewayMCPEgress(ctx, q, a, cur.ProjectID, cfg.Remote.OAuth.IssuerURL); err != nil {
							return err
						}
					}
				}
			}
			secretIDs, err := checkMCPSecrets(ctx, q, a.tenantID, cur.Scope, cur.ProjectID, cur.ID, cfg)
			if err != nil {
				return err
			}
			if cur.Kind == "remote" && curCfg.Remote != nil && cfg.Remote != nil {
				oldOrigins := mcpSecretOrigins(curCfg)
				newOrigins := mcpSecretOrigins(cfg)
				for _, sid := range secretIDs {
					if !slices.Contains(cur.SecretIds, sid) {
						continue
					}
					for o := range newOrigins[sid] {
						if !oldOrigins[sid][o] {
							return errs.New(errs.CodeConflict, "changing the remote MCP or OAuth token_url origin requires rotating or replacing referenced secrets")
						}
					}
				}
			}
			if cur.Kind == "remote" && curCfg.Remote != nil && curCfg.Remote.OAuth != nil {
				oldFP := domain.MCPOAuthConfigFingerprint(curCfg.Remote.URL, curCfg.Remote.OAuth)
				newFP := ""
				if cfg.Remote != nil && cfg.Remote.OAuth != nil {
					newFP = domain.MCPOAuthConfigFingerprint(cfg.Remote.URL, cfg.Remote.OAuth)
				}
				if oldFP != newFP {
					if err := q.DeleteAllMCPOAuthTokensForServer(ctx, sqlc.DeleteAllMCPOAuthTokensForServerParams{
						TenantID:    a.tenantID,
						McpServerID: cur.ID,
					}); err != nil {
						return err
					}
					changed["oauth_tokens_revoked"] = true
				}
			}
			if arg.Config, err = json.Marshal(cfg); err != nil {
				return err
			}
			configRevokes = mcpConfigRevokes(curCfg, cfg)
			credentialCleanup = nativeCredentialCleanup(curCfg, cfg)
			scanStatus, scanReportJSON, scanRep := scanMcpConfig(cur.Kind, cfg)
			targetStatus := cur.Status
			if in.Status != nil {
				targetStatus = *in.Status
			}
			if cur.Kind == "stdio" && targetStatus == "active" {
				if err := checkMcpScanBlock(ctx, q, a.tenantID, scanRep); err != nil {
					return err
				}
			}
			arg.ScanStatus, arg.ScanReport = text(scanStatus), scanReportJSON
			arg.SecretIds, changed["config"], changed["secret_ids"] = secretIDs, true, secretIDs
			if cur.Kind == "stdio" {
				changed["scan_status"] = scanStatus
			}
		} else if cur.Kind == "stdio" && in.Status != nil && *in.Status == "active" && cur.Status != "active" {
			var curCfg domain.MCPConfig
			if err := json.Unmarshal(cur.Config, &curCfg); err != nil {
				return fmt.Errorf("decode existing mcp %s: %w", cur.ID, err)
			}
			scanStatus, scanReportJSON, scanRep := scanMcpConfig(cur.Kind, curCfg)
			if err := checkMcpScanBlock(ctx, q, a.tenantID, scanRep); err != nil {
				return err
			}
			if cur.ScanStatus == "" || cur.ScanStatus == skillscan.StatusPending {
				arg.ScanStatus, arg.ScanReport = text(scanStatus), scanReportJSON
			}
		}
		if explicitGatewayDowngrade {
			if err := q.AllowMcpGatewayDowngrade(ctx); err != nil {
				return err
			}
		}
		r, err := q.UpdateMcpServer(ctx, arg)
		if isMCPGatewayWriteFrozen(err) {
			return errs.New(errs.CodeUnavailable, "gateway-proxied MCP server writes are frozen for rollback")
		}
		if err != nil {
			return err
		}
		accessRevoked := r.Status != domain.CapabilityActive || mcpAgentsNarrowed(cur.ApplicableAgents, r.ApplicableAgents)
		if cur.Status == domain.CapabilityActive && (accessRevoked || configRevokes) {
			if err := revokeCapabilityGrants(ctx, q, sqlc.RevokeCapabilityGrantsParams{
				TenantID: a.tenantID, ProjectID: cur.ProjectID, Keys: []string{capKey(domain.CapabilityMCP, id)},
				AllowNativeSync: credentialCleanup && !accessRevoked,
			}); err != nil {
				return err
			}
		}
		if cur.Status != domain.CapabilityActive && r.Status == domain.CapabilityActive {
			if err := revokeShadowedMCP(ctx, q, a, r); err != nil {
				return err
			}
		}
		views, err := mcpViews(ctx, q, a.tenantID, "", []sqlc.McpServer{r})
		if err != nil {
			return err
		}
		out = views[0]
		return s.audit.Record(ctx, q, audit.Entry{Action: auditAction, ResourceType: "mcp_server", ResourceID: id, Params: changed})
	})
	if err != nil {
		return McpView{}, fmt.Errorf("update mcp server: %w", err)
	}
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.row))
	return out, nil
}

func (s *CapabilityService) DeleteMcpServer(ctx context.Context, id string) error {
	return deleteCapability(ctx, s, id, domain.CapabilityMCP, "deleteMcpServer", "mcp_server", "delete mcp server",
		func(q *sqlc.Queries, a capAccess) (sqlc.McpServer, error) { return loadMcp(ctx, q, a, id, true) },
		func(q *sqlc.Queries, tid string) error {
			_, err := q.DeleteMcpServer(ctx, sqlc.DeleteMcpServerParams{TenantID: tid, ID: id})
			return err
		},
		func(cur sqlc.McpServer) map[string]any {
			return map[string]any{"scope": cur.Scope, "project_id": cur.ProjectID, "name": cur.Name}
		},
	)
}

func isMCPGatewayWriteFrozen(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514" && strings.Contains(pgErr.Message, "gateway-proxied mcp_server writes are frozen")
}
