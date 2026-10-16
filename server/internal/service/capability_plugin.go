package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// PluginSecretRef 是插件需要的环境变量与选择的平台密钥。
type PluginSecretRef struct {
	EnvName  string `json:"env_name"`
	SecretID string `json:"secret_id"`
}

// PluginView 是 Agent 插件与其下发方式、已发布的版本号、密钥选择。
type PluginView struct {
	sqlc.AgentPlugin
	Mode           string
	CurrentVersion int32
	SecretRefs     []PluginSecretRef
}

// PluginVersionView 是插件版本与解析出的审查摘要。
type PluginVersionView struct {
	sqlc.ListAgentPluginVersionsRow
	Manifest capability.Manifest
	// UncoveredDomains 是该版本需要但尚未放行的域名（S3）。
	UncoveredDomains []string
}

func pluginEntry(r sqlc.AgentPlugin) domain.CapabilityEntry {
	return domain.CapabilityEntry{Type: domain.CapabilityPlugin, Scope: "tenant", Status: r.Status, Published: r.CurrentVersionID.Valid}
}

func pluginViews(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, rows []sqlc.AgentPlugin) ([]PluginView, error) {
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	versions, err := pluginVersionMap(q.PluginVersionNumbers(ctx, tenantID))
	if err != nil {
		return nil, err
	}
	out := make([]PluginView, 0, len(rows))
	for _, r := range rows {
		refs := []PluginSecretRef{}
		if err := json.Unmarshal(r.SecretRefs, &refs); err != nil {
			return nil, fmt.Errorf("decode secret refs of %s: %w", r.ID, err)
		}
		out = append(out, PluginView{
			AgentPlugin: r, Mode: ownMode(pluginEntry(r), projectID, modes[capKey(domain.CapabilityPlugin, r.ID)]),
			CurrentVersion: versions[r.ID], SecretRefs: refs,
		})
	}
	return out, nil
}

// ListAgentPlugins 返回插件：租户管理员看到全部；其他成员只看到已发布且启用的插件。
func (s *CapabilityService) ListAgentPlugins(ctx context.Context, projectID string) ([]PluginView, error) {
	var out []PluginView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		rows, err := q.ListAgentPlugins(ctx, a.tenantID)
		if err != nil {
			return err
		}
		projectModes, err := loadMemberProjectModes(ctx, q, a, projectID)
		if err != nil {
			return err
		}
		var keep []sqlc.AgentPlugin
		for _, r := range rows {
			if pluginVisible(a, r) && a.capabilityVisible(pluginEntry(r), r.ID, projectID, projectModes) {
				keep = append(keep, r)
			}
		}
		out, err = pluginViews(ctx, q, a.tenantID, projectID, keep)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list agent plugins: %w", err)
	}
	return out, nil
}

func pluginVisible(a capAccess, r sqlc.AgentPlugin) bool {
	return a.tenantAdmin || (r.Status == domain.CapabilityActive && r.CurrentVersionID.Valid)
}

// PluginInput 是新建或修改插件的参数。
type PluginInput struct {
	Name, Agent, Mode string
	Description       *string
	Status            *string
	SecretRefs        *[]PluginSecretRef
}

// CreateAgentPlugin 新建插件（租户管理员；插件只有租户公用一级）。
func (s *CapabilityService) CreateAgentPlugin(ctx context.Context, in PluginInput) (PluginView, error) {
	mode, err := validMode(in.Mode)
	if err != nil {
		return PluginView{}, err
	}
	if !slices.Contains(domain.PluginAgents, in.Agent) {
		return PluginView{}, invalidArgument("agent", errors.New("must be claude-code or codex"))
	}
	var out PluginView
	err = s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if err := newEntryChecks(ctx, q, a, "tenant", "", in.Name, deref(in.Description)); err != nil {
			return err
		}
		r, err := q.CreateAgentPlugin(ctx, sqlc.CreateAgentPluginParams{
			ID: ids.New(ids.AgentPlugin), TenantID: a.tenantID, Name: in.Name, Description: deref(in.Description), Agent: in.Agent,
			CreatedBy: text(a.p.UserID),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a plugin with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if err := setOwnMode(ctx, q, a.tenantID, domain.CapabilityPlugin, r.ID, "", mode); err != nil {
			return err
		}
		views, err := pluginViews(ctx, q, a.tenantID, "", []sqlc.AgentPlugin{r})
		if err != nil {
			return err
		}
		out = views[0]
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createAgentPlugin", ResourceType: "agent_plugin", ResourceID: r.ID,
			Params: map[string]any{"name": r.Name, "agent": r.Agent, "mode": out.Mode},
		})
	})
	if err != nil {
		return PluginView{}, fmt.Errorf("create agent plugin: %w", err)
	}
	return out, nil
}

// loadPlugin 读取插件：manage 时要求租户管理员并加行锁；其他人只能看到已发布且启用的插件。
func loadPlugin(ctx context.Context, q *sqlc.Queries, a capAccess, id string, manage bool) (sqlc.AgentPlugin, error) {
	var r sqlc.AgentPlugin
	var err error
	if manage {
		r, err = q.GetAgentPluginForUpdate(ctx, sqlc.GetAgentPluginForUpdateParams{TenantID: a.tenantID, ID: id})
	} else {
		r, err = q.GetAgentPlugin(ctx, sqlc.GetAgentPluginParams{TenantID: a.tenantID, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errs.NotFound("agent plugin")
	}
	if err != nil {
		return r, err
	}
	if !pluginVisible(a, r) {
		return r, errs.NotFound("agent plugin")
	}
	if manage {
		return r, authz.CanTenant(a.p, authz.CapabilityManage)
	}
	projectModes, err := loadMemberProjectModes(ctx, q, a, "")
	if err != nil {
		return r, err
	}
	if !a.capabilityVisible(pluginEntry(r), r.ID, "", projectModes) {
		return r, errs.NotFound("agent plugin")
	}
	return r, nil
}

// GetAgentPlugin 返回插件。
func (s *CapabilityService) GetAgentPlugin(ctx context.Context, id string) (PluginView, error) {
	var out PluginView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := loadPlugin(ctx, q, a, id, false)
		if err != nil {
			return err
		}
		views, err := pluginViews(ctx, q, a.tenantID, "", []sqlc.AgentPlugin{r})
		if err == nil {
			out = views[0]
		}
		return err
	})
	if err != nil {
		return PluginView{}, fmt.Errorf("get agent plugin: %w", err)
	}
	return out, nil
}

// checkPluginSecrets 校验插件的密钥选择：环境变量名合法且不重复，密钥是对全部项目开放的租户级 env / file 密钥。
func checkPluginSecrets(ctx context.Context, q *sqlc.Queries, tenantID string, refs []PluginSecretRef) ([]string, error) {
	seen := map[string]bool{}
	var secretIDs []string
	for _, r := range refs {
		if err := domain.ValidEnvName(r.EnvName); err != nil || seen[r.EnvName] {
			return nil, invalidArgument("secret_refs", fmt.Errorf("invalid or duplicate env_name %q", r.EnvName))
		}
		seen[r.EnvName] = true
		if !slices.Contains(secretIDs, r.SecretID) {
			secretIDs = append(secretIDs, r.SecretID)
		}
	}
	// 与密钥范围更新共用锁，并固定多密钥的加锁顺序。
	slices.Sort(secretIDs)
	for _, secretID := range secretIDs {
		if _, err := q.GetSecretForUpdate(ctx, sqlc.GetSecretForUpdateParams{TenantID: tenantID, ID: secretID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, invalidArgument("secret_id", fmt.Errorf("secret %s cannot be used here", secretID))
			}
			return nil, err
		}
		if _, err := referencedSecret(ctx, q, tenantID, "tenant", "", secretID); err != nil {
			return nil, err
		}
	}
	if secretIDs == nil {
		secretIDs = []string{}
	}
	return secretIDs, nil
}

// UpdateAgentPlugin 修改插件的描述、状态与密钥选择（租户管理员）。
func (s *CapabilityService) UpdateAgentPlugin(ctx context.Context, id string, in PluginInput) (PluginView, error) {
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 500 {
		return PluginView{}, invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	var out PluginView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadPlugin(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := statusChange(a, cur.Status, in.Status); err != nil {
			return err
		}
		arg := sqlc.UpdateAgentPluginParams{TenantID: a.tenantID, ID: id}
		changed := map[string]any{}
		if in.Description != nil {
			arg.Description, changed["description"] = text(*in.Description), true
		}
		if in.Status != nil {
			arg.Status, changed["status"] = text(*in.Status), *in.Status
		}
		if in.SecretRefs != nil {
			secretIDs, err := checkPluginSecrets(ctx, q, a.tenantID, *in.SecretRefs)
			if err != nil {
				return err
			}
			if cur.CurrentVersionID.Valid {
				version, err := q.GetAgentPluginVersion(ctx, sqlc.GetAgentPluginVersionParams{TenantID: a.tenantID, PluginID: id, ID: cur.CurrentVersionID.String})
				if err != nil {
					return err
				}
				v, err := pluginVersionView(sqlc.ListAgentPluginVersionsRow(version))
				if err != nil {
					return err
				}
				if err := checkRequiredPluginSecrets(v.Manifest.Env, *in.SecretRefs); err != nil {
					return err
				}
			}
			refs := *in.SecretRefs
			if refs == nil {
				refs = []PluginSecretRef{}
			}
			if arg.SecretRefs, err = json.Marshal(refs); err != nil {
				return err
			}
			arg.SecretIds, changed["secret_refs"] = secretIDs, refs
		}
		r, err := q.UpdateAgentPlugin(ctx, arg)
		if err != nil {
			return err
		}
		views, err := pluginViews(ctx, q, a.tenantID, "", []sqlc.AgentPlugin{r})
		if err != nil {
			return err
		}
		out = views[0]
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateAgentPlugin", ResourceType: "agent_plugin", ResourceID: id, Params: changed})
	})
	if err != nil {
		return PluginView{}, fmt.Errorf("update agent plugin: %w", err)
	}
	return out, nil
}

// DeleteAgentPlugin 删除插件及其版本、下发方式与实例开关（租户管理员）。
func (s *CapabilityService) DeleteAgentPlugin(ctx context.Context, id string) error {
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadPlugin(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := q.DeleteCapabilityReferences(ctx, sqlc.DeleteCapabilityReferencesParams{TenantID: a.tenantID, CapabilityType: domain.CapabilityPlugin, CapabilityID: id}); err != nil {
			return err
		}
		if _, err := q.DeleteAgentPlugin(ctx, sqlc.DeleteAgentPluginParams{TenantID: a.tenantID, ID: id}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteAgentPlugin", ResourceType: "agent_plugin", ResourceID: id,
			Params: map[string]any{"name": cur.Name, "agent": cur.Agent},
		})
	})
	if err != nil {
		return fmt.Errorf("delete agent plugin: %w", err)
	}
	return nil
}

func pluginVersionView(r sqlc.ListAgentPluginVersionsRow) (PluginVersionView, error) {
	v := PluginVersionView{ListAgentPluginVersionsRow: r}
	if err := json.Unmarshal(r.Manifest, &v.Manifest); err != nil {
		return v, fmt.Errorf("decode manifest of %s: %w", r.ID, err)
	}
	return v, nil
}

// ListAgentPluginVersions 返回插件的版本与审查摘要（租户管理员）。
func (s *CapabilityService) ListAgentPluginVersions(ctx context.Context, id string) ([]PluginVersionView, error) {
	var out []PluginVersionView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if _, err := loadPlugin(ctx, q, a, id, true); err != nil {
			return err
		}
		rows, err := q.ListAgentPluginVersions(ctx, sqlc.ListAgentPluginVersionsParams{TenantID: a.tenantID, PluginID: id})
		if err != nil {
			return err
		}
		for _, r := range rows {
			v, err := pluginVersionView(r)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list agent plugin versions: %w", err)
	}
	for i := range out {
		out[i].UncoveredDomains = s.uncovered(ctx, "", manifestTargets(out[i].Manifest))
	}
	return out, nil
}

// CreateAgentPluginVersion 登记新版本：读取包、按插件格式解析审查摘要；确认之前不会下发。
func (s *CapabilityService) CreateAgentPluginVersion(ctx context.Context, id string, in PackageInput) (PluginVersionView, error) {
	var token, agent string
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadPlugin(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		agent = cur.Agent
		if in.Git != nil {
			token, err = s.gitToken(ctx, q, a, "tenant", "", in.Git.SecretID)
		}
		return err
	}); err != nil {
		return PluginVersionView{}, fmt.Errorf("create agent plugin version: %w", err)
	}
	dir, _ := capability.ManifestDir(agent)
	files, src, commit, err := s.loadPackage(ctx, in, token, agent, dir+"/plugin.json")
	if err != nil {
		return PluginVersionView{}, err
	}
	manifest, err := capability.ParsePlugin(files, agent)
	if err != nil {
		return PluginVersionView{}, packageErr(err)
	}
	content, sum, err := files.Zip()
	if err != nil {
		return PluginVersionView{}, packageErr(err)
	}
	srcJSON, _ := json.Marshal(src)
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return PluginVersionView{}, err
	}
	var out PluginVersionView
	err = s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if _, err := loadPlugin(ctx, q, a, id, true); err != nil {
			return err
		}
		next, err := q.NextAgentPluginVersion(ctx, sqlc.NextAgentPluginVersionParams{TenantID: a.tenantID, PluginID: id})
		if err != nil {
			return err
		}
		r, err := q.CreateAgentPluginVersion(ctx, sqlc.CreateAgentPluginVersionParams{
			ID: ids.New(ids.AgentPluginVersion), TenantID: a.tenantID, PluginID: id, Version: next, Sha256: sum,
			SizeBytes: int64(len(content)), Source: srcJSON, GitCommit: commit, Manifest: manifestJSON, Content: content,
			CreatedBy: text(a.p.UserID),
		})
		if err != nil {
			return err
		}
		out = PluginVersionView{ListAgentPluginVersionsRow: sqlc.ListAgentPluginVersionsRow(r), Manifest: manifest}
		params := map[string]any{
			"version": next, "sha256": sum, "source": src, "git_commit": commit,
			"hooks": len(manifest.Hooks), "mcp_servers": len(manifest.MCPServers), "env": manifest.Env, "domains": manifest.Domains,
		}
		if in.Git != nil && in.Git.SecretID != "" {
			params["secret_id"] = in.Git.SecretID
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "createAgentPluginVersion", ResourceType: "agent_plugin", ResourceID: id, Params: params})
	})
	if err != nil {
		return PluginVersionView{}, fmt.Errorf("create agent plugin version: %w", err)
	}
	out.UncoveredDomains = s.uncovered(ctx, "", manifestTargets(out.Manifest))
	return out, nil
}

// ApproveAgentPluginVersion 确认审查摘要并发布版本（租户管理员）：摘要中需要的环境变量必须都选择了密钥；
// 被拉黑的插件不能发布。
func (s *CapabilityService) ApproveAgentPluginVersion(ctx context.Context, pluginID, versionID string, allowDomains []string) (PluginView, error) {
	if len(allowDomains) > 0 {
		if err := s.egressReady(); err != nil {
			return PluginView{}, err
		}
	}
	var out PluginView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadPlugin(ctx, q, a, pluginID, true)
		if err != nil {
			return err
		}
		if cur.Status == domain.CapabilityBlocked {
			return errs.New(errs.CodeInvalidState, "a blocked plugin cannot be published")
		}
		row, err := q.GetAgentPluginVersion(ctx, sqlc.GetAgentPluginVersionParams{TenantID: a.tenantID, PluginID: pluginID, ID: versionID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("agent plugin version")
		}
		if err != nil {
			return err
		}
		v, err := pluginVersionView(sqlc.ListAgentPluginVersionsRow(row))
		if err != nil {
			return err
		}
		targets, err := selectTargets(manifestTargets(v.Manifest), allowDomains)
		if err != nil {
			return err // 在发布前校验要一并放行的域名
		}
		var refs []PluginSecretRef
		if err := json.Unmarshal(cur.SecretRefs, &refs); err != nil {
			return err
		}
		if _, err := checkPluginSecrets(ctx, q, a.tenantID, refs); err != nil {
			return err
		}
		if err := checkRequiredPluginSecrets(v.Manifest.Env, refs); err != nil {
			return err
		}
		if err := q.ApproveAgentPluginVersion(ctx, sqlc.ApproveAgentPluginVersionParams{TenantID: a.tenantID, ID: versionID, ApprovedBy: text(a.p.UserID)}); err != nil {
			return err
		}
		r, err := q.UpdateAgentPlugin(ctx, sqlc.UpdateAgentPluginParams{TenantID: a.tenantID, ID: pluginID, CurrentVersionID: text(versionID)})
		if err != nil {
			return err
		}
		views, err := pluginViews(ctx, q, a.tenantID, "", []sqlc.AgentPlugin{r})
		if err != nil {
			return err
		}
		out = views[0]
		if len(allowDomains) > 0 {
			if err := s.egress.AllowCapabilityEgressTx(ctx, q, a.tx, a.tenantID, a.p.UserID, AllowEgressInput{
				Targets: targets, Description: "Agent plugin " + cur.Name,
				Action: "allowAgentPluginEgress", ResourceType: "agent_plugin", ResourceID: cur.ID,
			}); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "approveAgentPluginVersion", ResourceType: "agent_plugin", ResourceID: pluginID,
			Params: map[string]any{
				"version_id": versionID, "version": v.Version, "sha256": v.Sha256, "hooks": len(v.Manifest.Hooks),
				"domains": v.Manifest.Domains,
			},
		})
	})
	if err != nil {
		return PluginView{}, fmt.Errorf("approve agent plugin version: %w", err)
	}
	return out, nil
}

func checkRequiredPluginSecrets(required []string, refs []PluginSecretRef) error {
	var missing []string
	for _, env := range required {
		if !slices.ContainsFunc(refs, func(r PluginSecretRef) bool { return r.EnvName == env }) {
			missing = append(missing, env)
		}
	}
	if len(missing) > 0 {
		return errs.New(errs.CodeInvalidState, "choose a secret for every environment variable the plugin needs").
			WithDetails(map[string]any{"missing_env": missing})
	}
	return nil
}
