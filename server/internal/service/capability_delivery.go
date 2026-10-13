package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// CapabilitySyncer 把条目的变更推送到运行中的实例（*lifecycle.Queue 满足）。
type CapabilitySyncer interface {
	EnqueueCapabilitySync(ctx context.Context, tenantID, instanceID string) error
}

// SetSyncer 设置变更推送（应用组装时注入；为 nil 时只在实例启动时下发）。
func (s *CapabilityService) SetSyncer(syncer CapabilitySyncer) { s.sync = syncer }

// changed 在条目变更提交后推送到运行中的实例（instanceID 为空表示租户内全部）。推送失败只影响运行中的实例，
// 它们在下次启动时得到完整配置，因此只记录日志。
func (s *CapabilityService) changed(ctx context.Context, instanceID string) {
	if s.sync == nil {
		return
	}
	sc, _, err := scopeAndPrincipal(ctx)
	if err != nil {
		return
	}
	if err := s.sync.EnqueueCapabilitySync(ctx, sc.TenantID, instanceID); err != nil && s.logger != nil {
		s.logger.WarnContext(ctx, "enqueue capability sync", "error", err)
	}
}

// InstancePayload 生成实例启用的 Skill、MCP 与插件（实例启动时随配置下发，变更时推送；需求文档 §9.8，D-034）：
// 读取当前版本的包，解密 MCP 与插件引用的密钥（仍对实例所在项目可用的才下发），写 useCapabilitySecrets 审计。
func (s *CapabilityService) InstancePayload(ctx context.Context, inst sqlc.AgentInstance) (*runtimeagent.Capabilities, error) {
	out := &runtimeagent.Capabilities{Skills: []capsync.Skill{}, MCP: []runtimeagent.MCPPayload{}, Plugins: []runtimeagent.PluginPayload{}}
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		items, err := instanceCapabilities(ctx, q, inst)
		if err != nil {
			return err
		}
		enabled := map[string]bool{}
		for _, it := range items {
			if it.Enabled {
				enabled[capKey(it.Type, it.ID)] = true
			}
		}
		if len(enabled) == 0 {
			return nil
		}
		d := delivery{s: s, q: q, inst: inst}
		if err := d.skills(ctx, enabled, out); err != nil {
			return err
		}
		if err := d.mcpServers(ctx, enabled, out); err != nil {
			return err
		}
		if err := d.plugins(ctx, enabled, out); err != nil {
			return err
		}
		if len(d.secretIDs) == 0 {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useCapabilitySecrets",
			ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"secret_ids": d.secretIDs, "skipped_secret_ids": d.skipped},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("instance %s capabilities: %w", inst.ID, err)
	}
	return out, nil
}

type delivery struct {
	s         *CapabilityService
	q         *sqlc.Queries
	inst      sqlc.AgentInstance
	secretIDs []string
	skipped   []string
}

func (d *delivery) skills(ctx context.Context, enabled map[string]bool, out *runtimeagent.Capabilities) error {
	rows, err := d.q.ListSkills(ctx, d.inst.TenantID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !enabled[capKey(domain.CapabilitySkill, r.ID)] || !r.CurrentVersionID.Valid {
			continue
		}
		pkg, err := d.q.GetSkillPackage(ctx, sqlc.GetSkillPackageParams{TenantID: r.TenantID, ID: r.CurrentVersionID.String})
		if err != nil {
			return fmt.Errorf("load skill %s package: %w", r.ID, err)
		}
		out.Skills = append(out.Skills, capsync.Skill{ID: r.ID, Name: r.Name, Agents: r.ApplicableAgents, Tag: pkg.Sha256, Zip: pkg.Content})
	}
	return nil
}

// secretValue 解密条目引用的密钥：密钥必须仍对实例所在项目可用（租户级密钥的项目范围可能已经收窄）。
func (d *delivery) secretValue(ctx context.Context, secretID string) (string, bool, error) {
	sec, err := d.q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: d.inst.TenantID, ID: secretID})
	if err != nil {
		d.skipped = append(d.skipped, secretID)
		return "", false, nil //nolint:nilerr // 密钥已删除：跳过该值，实例照常启动
	}
	usable := sec.Type != domain.SecretTypeAPIKey &&
		(sec.Scope == domain.SecretScopeTenant && domain.ProjectAllowed(sec.AllowedProjectIds, d.inst.ProjectID) ||
			sec.Scope == domain.SecretScopeProject && sec.ProjectID == d.inst.ProjectID)
	if !usable {
		d.skipped = append(d.skipped, secretID)
		return "", false, nil
	}
	v, err := d.s.box.Open(sec.ValueEnc, secretPurpose(sec.TenantID, sec.ID))
	if err != nil {
		return "", false, fmt.Errorf("decrypt secret %s: %w", sec.ID, err)
	}
	d.secretIDs = append(d.secretIDs, sec.ID)
	return string(v), true, nil
}

func (d *delivery) values(ctx context.Context, vals []domain.MCPValue) ([]runtimeagent.MCPValue, error) {
	out := make([]runtimeagent.MCPValue, 0, len(vals))
	for _, v := range vals {
		if v.SecretID == "" {
			out = append(out, runtimeagent.MCPValue{Name: v.Name, Value: v.Value})
			continue
		}
		secret, ok, err := d.secretValue(ctx, v.SecretID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, runtimeagent.MCPValue{Name: v.Name, Value: v.Prefix + secret, Secret: true})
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
		m := runtimeagent.MCPPayload{ID: r.ID, Name: r.Name, Agents: r.ApplicableAgents, Kind: r.Kind, Version: r.ConfigVersion}
		if st := cfg.Stdio; st != nil {
			m.Command, m.Args = st.Command, st.Args
			if m.Env, err = d.values(ctx, st.Env); err != nil {
				return err
			}
		}
		if rm := cfg.Remote; rm != nil {
			m.URL, m.Transport = rm.URL, rm.Transport
			if m.Headers, err = d.values(ctx, rm.Headers); err != nil {
				return err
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
	for _, r := range rows {
		if !enabled[capKey(domain.CapabilityPlugin, r.ID)] || !r.CurrentVersionID.Valid {
			continue
		}
		pkg, err := d.q.GetAgentPluginPackage(ctx, sqlc.GetAgentPluginPackageParams{TenantID: r.TenantID, ID: r.CurrentVersionID.String})
		if err != nil {
			return fmt.Errorf("load plugin %s package: %w", r.ID, err)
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
		for _, ref := range refs {
			v, ok, err := d.secretValue(ctx, ref.SecretID)
			if err != nil {
				return err
			}
			if ok {
				if p.Env == nil {
					p.Env = map[string]string{}
				}
				p.Env[ref.EnvName] = v
			}
		}
		out.Plugins = append(out.Plugins, p)
	}
	return nil
}
