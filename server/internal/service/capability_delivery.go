package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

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
	EnqueueCapabilitySync(ctx context.Context, tx pgx.Tx, tenantID, instanceID string) error
}

// SetSyncer 设置变更推送（应用组装时注入；为 nil 时只在实例启动时下发）。
func (s *CapabilityService) SetSyncer(syncer CapabilitySyncer) { s.sync = syncer }

// withChange 原子提交业务变更和推送任务；入队失败时回滚变更。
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

// InstancePayload 生成实例启用的 Skill、MCP 与插件（默认假定 Runtime 支持 mcp_gateway；控制器应调用 InstancePayloadWithOptions 按实际能力裁剪）。
func (s *CapabilityService) InstancePayload(ctx context.Context, inst sqlc.AgentInstance) (*runtimeagent.Capabilities, error) {
	return s.InstancePayloadWithOptions(ctx, inst, true)
}

// InstancePayloadWithOptions 按实例 Runtime 声明的能力生成 Skill、MCP 与插件（实例启动时随配置下发，变更时推送；需求文档 §9.8，D-034，D-126）：
// 读取当前版本的包，解密 MCP 与插件引用的密钥（仍对实例所在项目可用的才下发），写 useCapabilitySecrets 审计。
// 当 mcpGatewaySupported 为 false（旧版 Runtime 未声明 mcp_gateway 能力）时，省略所有 delivery_mode=gateway 的远程 MCP
// 并在返回体的 SkippedGatewayMCPs 中记录条目名（既不回退直连泄露密钥，也不下发残缺的空 URL 条目）。
func (s *CapabilityService) InstancePayloadWithOptions(ctx context.Context, inst sqlc.AgentInstance, mcpGatewaySupported bool) (*runtimeagent.Capabilities, error) {
	out := &runtimeagent.Capabilities{Skills: []capsync.Skill{}, MCP: []runtimeagent.MCPPayload{}, Plugins: []runtimeagent.PluginPayload{}}
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		// 在读取配置前分配跨进程单调序号，实例端拒绝晚到的旧计划。
		revision, err := q.NextCapabilitySyncRevision(ctx)
		if err != nil {
			return err
		}
		out.Revision = revision
		if out.ManagedOnly, err = instanceManagedOnly(ctx, q, inst); err != nil {
			return err
		}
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
		d := delivery{s: s, q: q, inst: inst, mcpGateway: mcpGatewaySupported}
		if err := d.skills(ctx, enabled, out); err != nil {
			return err
		}
		if err := d.mcpServers(ctx, enabled, out); err != nil {
			return err
		}
		if err := d.plugins(ctx, enabled, out); err != nil {
			return err
		}
		out.SkippedGatewayMCPs = d.skippedGatewayMCPs
		if len(d.secretIDs) == 0 && len(d.skippedPlugins) == 0 {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "useCapabilitySecrets",
			ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{
				"secret_ids": d.secretIDs, "skipped_secret_ids": d.skipped, "skipped_plugin_ids": d.skippedPlugins,
			},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("instance %s capabilities: %w", inst.ID, err)
	}
	return out, nil
}

// instanceManagedOnly 计算实例是否只保留平台托管条目：同步计划与实例条目列表共用，保证成员客户端看到的与 Runtime Agent
// 执行的一致（domain.SecurityPolicy.CapabilitiesManagedOnly）。
func instanceManagedOnly(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
	if err != nil {
		return false, fmt.Errorf("load security policy: %w", err)
	}
	policy, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return false, err
	}
	return policy.CapabilitiesManagedOnly(), nil
}

type delivery struct {
	s                  *CapabilityService
	q                  *sqlc.Queries
	inst               sqlc.AgentInstance
	mcpGateway         bool
	secretIDs          []string
	skipped            []string
	skippedPlugins     []string
	skippedGatewayMCPs []string
}

func (d *delivery) skills(ctx context.Context, enabled map[string]bool, out *runtimeagent.Capabilities) error {
	rows, err := d.q.ListSkills(ctx, d.inst.TenantID)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(r sqlc.Skill) bool {
		return !enabled[capKey(domain.CapabilitySkill, r.ID)] || !r.CurrentVersionID.Valid
	})
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.CurrentVersionID.String
	}
	pkgRows, err := d.q.ListSkillPackages(ctx, sqlc.ListSkillPackagesParams{TenantID: d.inst.TenantID, Ids: ids})
	if err != nil {
		return fmt.Errorf("load skill packages: %w", err)
	}
	pkgs := make(map[string]sqlc.ListSkillPackagesRow, len(pkgRows))
	for _, p := range pkgRows {
		pkgs[p.ID] = p
	}
	for _, r := range rows {
		pkg, ok := pkgs[r.CurrentVersionID.String]
		if !ok {
			return fmt.Errorf("load skill %s package: %w", r.ID, pgx.ErrNoRows)
		}
		out.Skills = append(out.Skills, capsync.Skill{ID: r.ID, Name: r.Name, Agents: r.ApplicableAgents, Tag: pkg.Sha256, Zip: pkg.Content})
	}
	return nil
}

// secretValue 解密条目引用的密钥：密钥必须仍对实例所在项目可用（租户级密钥的项目范围可能已经收窄）。
// 同时返回非敏感的元数据引用（secret_id@updated_at），用于控制面跟踪直连密钥头的变更与移除。
func (d *delivery) secretValue(ctx context.Context, secretID string) (string, string, bool, error) {
	sec, err := d.q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: d.inst.TenantID, ID: secretID})
	if errors.Is(err, pgx.ErrNoRows) {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil // 密钥已删除：跳过该值，实例照常启动。
	}
	if err != nil {
		return "", "", false, fmt.Errorf("load capability secret %s: %w", secretID, err)
	}
	usable := sec.Type != domain.SecretTypeAPIKey &&
		(sec.Scope == domain.SecretScopeTenant && domain.ProjectAllowed(sec.AllowedProjectIds, d.inst.ProjectID) ||
			sec.Scope == domain.SecretScopeProject && sec.ProjectID == d.inst.ProjectID)
	if !usable {
		d.skipped = append(d.skipped, secretID)
		return "", "", false, nil
	}
	v, err := d.s.box.Open(sec.ValueEnc, secretPurpose(sec.TenantID, sec.ID))
	if err != nil {
		return "", "", false, fmt.Errorf("decrypt secret %s: %w", sec.ID, err)
	}
	d.secretIDs = append(d.secretIDs, sec.ID)
	ref := fmt.Sprintf("%s@%d", sec.ID, sec.UpdatedAt.Time.UTC().UnixNano())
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
		m := runtimeagent.MCPPayload{
			ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID,
			Name: r.Name, Agents: r.ApplicableAgents, Kind: r.Kind, Version: r.ConfigVersion,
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
					// 旧版 Runtime 不支持 mcp_gateway：跳过该条目（不下发残缺空 URL，也不回退明文直连），由控制器向所有者报告升级提示（D-126）。
					d.skippedGatewayMCPs = append(d.skippedGatewayMCPs, r.Name)
					continue
				}
				// 零密钥入沙箱（D-126）：真实上游地址、请求头与密钥只在 Gateway 内存中使用，绝不下发到实例。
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
		// 旧版本留下的无效引用或已收窄的密钥权限不能继续下发不完整插件。
		if err := checkRequiredPluginSecrets(manifest.Env, available); err != nil {
			d.skippedPlugins = append(d.skippedPlugins, r.ID)
			continue
		}
		out.Plugins = append(out.Plugins, p)
	}
	return nil
}
