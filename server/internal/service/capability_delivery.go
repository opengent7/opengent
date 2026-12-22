package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type CapabilitySyncer interface {
	EnqueueCapabilitySync(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error
}

func (s *CapabilityService) SetSyncer(syncer CapabilitySyncer) { s.sync = syncer }

func (s *CapabilityService) withChange(ctx context.Context, instanceID string, fn func(*sqlc.Queries, capAccess) error) error {
	return s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if err := fn(q, a); err != nil {
			return err
		}
		if s.sync != nil {
			return s.sync.EnqueueCapabilitySync(ctx, a.tx, a.tenantID, instanceID)
		}
		return nil
	})
}

func (s *CapabilityService) InstancePayload(ctx context.Context, inst sqlc.AgentInstance) (*runtimeagent.Capabilities, error) {
	return s.InstancePayloadWithReadiness(ctx, inst, true, domain.SecretDeliveryReadiness{})
}

func (s *CapabilityService) InstancePayloadWithOptions(ctx context.Context, inst sqlc.AgentInstance, mcpGatewaySupported bool) (*runtimeagent.Capabilities, error) {
	return s.InstancePayloadWithReadiness(ctx, inst, mcpGatewaySupported, domain.SecretDeliveryReadiness{})
}

func (s *CapabilityService) InstancePayloadWithReadiness(ctx context.Context, inst sqlc.AgentInstance, mcpGatewaySupported bool, readiness domain.SecretDeliveryReadiness) (*runtimeagent.Capabilities, error) {
	out := &runtimeagent.Capabilities{
		Skills:             []capsync.Skill{},
		ManagedSkillStates: []capsync.ManagedSkillState{},
		MCP:                []runtimeagent.MCPPayload{},
		Plugins:            []runtimeagent.PluginPayload{},
		Instructions:       []capsync.Instruction{},
		Subagents:          []capsync.Subagent{},
	}
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		revision, err := q.NextCapabilitySyncRevision(ctx)
		if err != nil {
			return err
		}
		out.Revision = revision
		secPol, err := instanceSecurityPolicy(ctx, q, inst)
		if err != nil {
			return err
		}
		out.ManagedOnly = secPol.CapabilitiesManagedOnly()
		items, err := instanceCapabilities(ctx, q, inst)
		if err != nil {
			return err
		}
		skillWinners := selectWinningSkills(items)
		policyMCPs, err := synthesizeInstanceManagedMCPs(ctx, q, inst, secPol.BlocksHighRiskStdioMCP())
		if err != nil {
			return err
		}
		out.PolicyMCPs = policyMCPs
		enabled := map[string]bool{}
		for _, it := range items {
			if it.Enabled {
				enabled[capKey(it.Type, it.ID)] = true
			}
		}
		if len(enabled) == 0 && len(skillWinners) == 0 {
			return nil
		}
		gwSecrets, err := gatewayMcpSecretSet(ctx, q, inst.TenantID)
		if err != nil {
			return err
		}
		d := delivery{
			s:                     s,
			q:                     q,
			inst:                  inst,
			mcpGateway:            mcpGatewaySupported,
			readiness:             readiness,
			blockHighRiskSkills:   secPol.BlocksHighRiskSkills(),
			blockHighRiskStdioMCP: secPol.BlocksHighRiskStdioMCP(),
			gwSecrets:             gwSecrets,
		}
		if err := d.skills(ctx, skillWinners, out); err != nil {
			return err
		}
		if err := d.mcpServers(ctx, enabled, out); err != nil {
			return err
		}
		if err := d.plugins(ctx, enabled, out); err != nil {
			return err
		}
		if err := d.instructions(ctx, enabled, out); err != nil {
			return err
		}
		if err := d.subagents(ctx, enabled, out); err != nil {
			return err
		}
		out.SkippedGatewayMCPs = d.skippedGatewayMCPs
		if len(d.secretIDs) == 0 && len(d.skippedPlugins) == 0 && len(d.skippedHighRiskSkills) == 0 && len(d.skippedHighRiskMCPs) == 0 {
			return nil
		}
		params := map[string]any{
			"secret_ids": d.secretIDs, "skipped_secret_ids": d.skipped, "skipped_plugin_ids": d.skippedPlugins,
		}
		if len(d.skippedHighRiskSkills) > 0 {
			params["skipped_high_risk_skill_ids"] = d.skippedHighRiskSkills
		}
		if len(d.skippedHighRiskMCPs) > 0 {
			params["skipped_high_risk_mcp_ids"] = d.skippedHighRiskMCPs
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useCapabilitySecrets",
			ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("instance %s capabilities: %w", inst.ID, err)
	}
	return out, nil
}

func instanceManagedOnly(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	policy, err := instanceSecurityPolicy(ctx, q, inst)
	if err != nil {
		return false, err
	}
	return policy.CapabilitiesManagedOnly(), nil
}

func instanceSecurityPolicy(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (domain.SecurityPolicy, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
	if err != nil {
		return domain.SecurityPolicy{}, fmt.Errorf("load security policy: %w", err)
	}
	policy, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return domain.SecurityPolicy{}, err
	}
	return policy, nil
}

type delivery struct {
	s                     *CapabilityService
	q                     *sqlc.Queries
	inst                  sqlc.AgentInstance
	mcpGateway            bool
	readiness             domain.SecretDeliveryReadiness
	blockHighRiskSkills   bool
	blockHighRiskStdioMCP bool
	gwSecrets             map[string]bool
	secretIDs             []string
	skipped               []string
	skippedPlugins        []string
	skippedGatewayMCPs    []string
	skippedHighRiskSkills []string
	skippedHighRiskMCPs   []string
}

func selectWinningSkills(items []InstanceCapability) []InstanceCapability {
	winners := map[string]InstanceCapability{}
	for _, it := range items {
		if it.Type != domain.CapabilitySkill {
			continue
		}
		if it.Mode != domain.ModeDefault && it.Mode != domain.ModeOptional {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(it.Name))
		if key == "" {
			continue
		}
		cur, exists := winners[key]
		if !exists || skillWinnerBeats(it, cur) {
			winners[key] = it
		}
	}
	if len(winners) == 0 {
		return nil
	}
	keys := make([]string, 0, len(winners))
	for k := range winners {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]InstanceCapability, 0, len(keys))
	for _, k := range keys {
		out = append(out, winners[k])
	}
	return out
}

func skillWinnerBeats(candidate, current InstanceCapability) bool {
	candProj := candidate.Source == "project"
	curProj := current.Source == "project"
	if candProj != curProj {
		return candProj
	}
	return candidate.ID < current.ID
}

func (d *delivery) skills(ctx context.Context, winners []InstanceCapability, out *runtimeagent.Capabilities) error {
	if len(winners) == 0 {
		return nil
	}
	rows, err := d.q.ListSkills(ctx, d.inst.TenantID)
	if err != nil {
		return err
	}
	winnerIDs := make(map[string]bool, len(winners))
	for _, w := range winners {
		winnerIDs[w.ID] = true
	}
	rowByID := make(map[string]sqlc.Skill, len(winners))
	for _, r := range rows {
		if winnerIDs[r.ID] && r.CurrentVersionID.Valid {
			rowByID[r.ID] = r
		}
	}
	if len(rowByID) == 0 {
		return nil
	}
	ids := make([]string, 0, len(rowByID))
	for _, w := range winners {
		if r, ok := rowByID[w.ID]; ok {
			ids = append(ids, r.CurrentVersionID.String)
		}
	}
	pkgRows, err := d.q.ListSkillPackages(ctx, sqlc.ListSkillPackagesParams{TenantID: d.inst.TenantID, Ids: ids})
	if err != nil {
		return fmt.Errorf("load skill packages: %w", err)
	}
	pkgs := make(map[string]sqlc.ListSkillPackagesRow, len(pkgRows))
	for _, p := range pkgRows {
		pkgs[p.ID] = p
	}
	for _, w := range winners {
		r, ok := rowByID[w.ID]
		if !ok {
			continue
		}
		pkg, ok := pkgs[r.CurrentVersionID.String]
		if !ok {
			return fmt.Errorf("load skill %s package: %w", r.ID, pgx.ErrNoRows)
		}
		if d.blockHighRiskSkills {
			blocked := pkg.ScanStatus == skillscan.StatusHigh
			if !blocked && (pkg.ScanStatus == "" || pkg.ScanStatus == skillscan.StatusPending) {
				files, zerr := capability.FromZip(pkg.Content)
				if zerr != nil || skillscan.Scan(files).Status == skillscan.StatusHigh {
					blocked = true
				}
			}
			if blocked {
				d.skippedHighRiskSkills = append(d.skippedHighRiskSkills, r.ID)
				continue
			}
		}
		out.Skills = append(out.Skills, capsync.Skill{ID: r.ID, Name: r.Name, Agents: r.ApplicableAgents, Tag: pkg.Sha256, Zip: pkg.Content})
		out.ManagedSkillStates = append(out.ManagedSkillStates, capsync.ManagedSkillState{
			WinningCapabilityID: w.ID,
			SkillName:           r.Name,
			EffectiveMode:       w.Mode,
			MemberSet:           w.MemberSet,
			Enabled:             w.Enabled,
		})
	}
	return nil
}

func (d *delivery) secretValue(ctx context.Context, secretID string) (string, string, bool, error) {
	if !d.readiness.CanDeliverDirectMCPSecrets() {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil
	}
	if d.gwSecrets[secretID] {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil
	}
	sec, err := d.q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: d.inst.TenantID, ID: secretID})
	if errors.Is(err, pgx.ErrNoRows) {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("load capability secret %s: %w", secretID, err)
	}
	usable := domain.SecretSelectable(sec.Purpose) && sec.Type != domain.SecretTypeAPIKey &&
		(sec.Scope == domain.SecretScopeTenant && domain.ProjectAllowed(sec.AllowedProjectIds, d.inst.ProjectID) ||
			sec.Scope == domain.SecretScopeProject && sec.ProjectID == d.inst.ProjectID)
	if !usable {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil
	}
	v, err := openSecretValue(d.s.box, sec.TenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
	if err != nil {
		return "", "", false, fmt.Errorf("decrypt secret %s: %w", sec.ID, err)
	}
	defer clear(v)
	d.secretIDs = append(d.secretIDs, sec.ID)
	ref := fmt.Sprintf("%s@%d", sec.ID, sec.ValueVersion)
	return string(v), ref, true, nil
}

func (d *delivery) values(ctx context.Context, vals []domain.MCPValue) ([]runtimeagent.MCPValue, error) {
	out := make([]runtimeagent.MCPValue, 0, len(vals))
	for _, v := range vals {
		if v.SecretID == "" {
			out = append(out, runtimeagent.MCPValue{Name: v.Name, Value: v.Value})
			continue
		}
		secret, ref, ok, err := d.secretValue(ctx, v.SecretID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, runtimeagent.MCPValue{Name: v.Name, Value: v.Prefix + secret, Secret: true, SecretRef: ref})
		}
	}
	return out, nil
}

func (d *delivery) mcpServers(ctx context.Context, enabled map[string]bool, out *runtimeagent.Capabilities) error {
	rows, err := d.q.ListMcpServers(ctx, d.inst.TenantID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !enabled[capKey(domain.CapabilityMCP, r.ID)] {
			continue
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return fmt.Errorf("decode mcp %s: %w", r.ID, err)
		}
		if r.Kind == "stdio" && d.blockHighRiskStdioMCP {
			blocked := r.ScanStatus == skillscan.StatusHigh
			if !blocked && (r.ScanStatus == "" || r.ScanStatus == skillscan.StatusPending) && cfg.Stdio != nil {
				if scanMcpStdioConfig(cfg.Stdio).Status == skillscan.StatusHigh {
					blocked = true
				}
			}
			if blocked {
				d.skippedHighRiskMCPs = append(d.skippedHighRiskMCPs, r.ID)
				continue
			}
		}
		m := runtimeagent.MCPPayload{
			ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID,
			Name: r.Name, Agents: r.ApplicableAgents, Kind: r.Kind, Version: r.ConfigVersion,
			DisabledTools: slices.Clone(cfg.DisabledTools),
		}
		if st := cfg.Stdio; st != nil {
			m.Command, m.Args = st.Command, st.Args
			if m.Env, err = d.values(ctx, st.Env); err != nil {
				return err
			}
		}
		if rm := cfg.Remote; rm != nil {
			if rm.IsGatewayProxied() {
				if !d.mcpGateway {
					d.skippedGatewayMCPs = append(d.skippedGatewayMCPs, r.Name)
					continue
				}
				m.Transport = rm.Transport
				m.GatewayProxy = true
			} else {
				m.URL, m.Transport = rm.URL, rm.Transport
				if m.Headers, err = d.values(ctx, rm.Headers); err != nil {
					return err
				}
			}
		}
		out.MCP = append(out.MCP, m)
	}
	return nil
}

func (d *delivery) plugins(ctx context.Context, enabled map[string]bool, out *runtimeagent.Capabilities) error {
	rows, err := d.q.ListAgentPlugins(ctx, d.inst.TenantID)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(r sqlc.AgentPlugin) bool {
		return !enabled[capKey(domain.CapabilityPlugin, r.ID)] || !r.CurrentVersionID.Valid
	})
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.CurrentVersionID.String
	}
	pkgRows, err := d.q.ListAgentPluginPackages(ctx, sqlc.ListAgentPluginPackagesParams{TenantID: d.inst.TenantID, Ids: ids})
	if err != nil {
		return fmt.Errorf("load plugin packages: %w", err)
	}
	pkgs := make(map[string]sqlc.ListAgentPluginPackagesRow, len(pkgRows))
	for _, p := range pkgRows {
		pkgs[p.ID] = p
	}
	for _, r := range rows {
		pkg, ok := pkgs[r.CurrentVersionID.String]
		if !ok {
			return fmt.Errorf("load plugin %s package: %w", r.ID, pgx.ErrNoRows)
		}
		var manifest capability.Manifest
		if err := json.Unmarshal(pkg.Manifest, &manifest); err != nil {
			return fmt.Errorf("decode plugin %s manifest: %w", r.ID, err)
		}
		var refs []PluginSecretRef
		if err := json.Unmarshal(r.SecretRefs, &refs); err != nil {
			return fmt.Errorf("decode plugin %s secret refs: %w", r.ID, err)
		}
		p := runtimeagent.PluginPayload{Plugin: capsync.Plugin{
			ID: r.ID, Name: r.Name, Agent: r.Agent, Tag: capsync.PluginTag(manifest.Version, pkg.Version), Zip: pkg.Content,
		}}
		var available []PluginSecretRef
		for _, ref := range refs {
			v, _, ok, err := d.secretValue(ctx, ref.SecretID)
			if err != nil {
				return err
			}
			if ok {
				available = append(available, ref)
				if p.Env == nil {
					p.Env = map[string]string{}
				}
				p.Env[ref.EnvName] = v
			}
		}
		if err := checkRequiredPluginSecrets(manifest.Env, available); err != nil {
			d.skippedPlugins = append(d.skippedPlugins, r.ID)
			continue
		}
		out.Plugins = append(out.Plugins, p)
	}
	return nil
}

func (d *delivery) instructions(ctx context.Context, enabled map[string]bool, out *runtimeagent.Capabilities) error {
	rows, err := d.q.ListInstructions(ctx, d.inst.TenantID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !enabled[capKey(domain.CapabilityInstruction, r.ID)] {
			continue
		}
		out.Instructions = append(out.Instructions, capsync.Instruction{
			ID:      r.ID,
			Name:    r.Name,
			Agents:  r.ApplicableAgents,
			Content: r.Content,
		})
	}
	return nil
}

func (d *delivery) subagents(ctx context.Context, enabled map[string]bool, out *runtimeagent.Capabilities) error {
	rows, err := d.q.ListSubagents(ctx, d.inst.TenantID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !enabled[capKey(domain.CapabilitySubagent, r.ID)] {
			continue
		}
		out.Subagents = append(out.Subagents, capsync.Subagent{
			ID:          r.ID,
			Name:        r.Name,
			Description: r.Description,
			Model:       r.Model,
			Effort:      r.Effort,
			Tools:       r.Tools,
			Prompt:      r.Prompt,
			Agents:      r.ApplicableAgents,
		})
	}
	return nil
}
