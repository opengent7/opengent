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

type PluginSecretRef struct {
	EnvName  string `json:"env_name"`
	SecretID string `json:"secret_id"`
}

func pluginEntry(r sqlc.AgentPlugin) domain.CapabilityEntry {
	return domain.CapabilityEntry{Type: domain.CapabilityPlugin, Scope: "tenant", Status: r.Status, Published: r.CurrentVersionID.Valid}
}

func buildPluginViews(projectID string, rows []sqlc.AgentPlugin, modes capModes, verRows []sqlc.PluginVersionNumbersRow) ([]PluginView, error) {
	versions, _ := pluginVersionMap(verRows, nil)
	return mapRowsErr(rows, func(r sqlc.AgentPlugin) (PluginView, error) {
		return newPluginView(r, ownMode(pluginEntry(r), projectID, modes[capKey(domain.CapabilityPlugin, r.ID)]), versions[r.ID])
	})
}

func pluginViews(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, rows []sqlc.AgentPlugin) ([]PluginView, error) {
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	verRows, err := q.PluginVersionNumbers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return buildPluginViews(projectID, rows, modes, verRows)
}

func (s *CapabilityService) ListAgentPlugins(ctx context.Context, projectID string) ([]PluginView, error) {
	return listCapabilitiesBatched[sqlc.AgentPlugin, []sqlc.PluginVersionNumbersRow, PluginView](
		ctx, s, projectID, "list agent plugins",
		func(q *sqlc.Queries, tid string) ([]sqlc.AgentPlugin, error) { return q.ListAgentPlugins(ctx, tid) },
		func(q *sqlc.Queries, tid string) ([]sqlc.PluginVersionNumbersRow, error) {
			return q.PluginVersionNumbers(ctx, tid)
		},
		func(a capAccess, r sqlc.AgentPlugin, pm capProjectModes) bool {
			return pluginVisible(a, r) && a.capabilityVisible(pluginEntry(r), r.ID, projectID, pm)
		},
		func(_ capAccess, rows []sqlc.AgentPlugin, modes capModes, verRows []sqlc.PluginVersionNumbersRow) ([]PluginView, error) {
			return buildPluginViews(projectID, rows, modes, verRows)
		},
	)
}

func pluginVisible(a capAccess, r sqlc.AgentPlugin) bool {
	return a.tenantAdmin || (r.Status == domain.CapabilityActive && r.CurrentVersionID.Valid)
}

type PluginInput struct {
	Name, Agent, Mode string
	Description       *string
	Status            *string
	SecretRefs        *[]PluginSecretRef
}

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
		r, err := createAgentPluginRow(ctx, q, a, in, mode)
		if err != nil {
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

type preparedPluginPackage struct {
	src          packageSource
	commit       string
	manifest     capability.Manifest
	content      []byte
	sum          string
	srcJSON      []byte
	manifestJSON []byte
}

func (s *CapabilityService) prepareAgentPluginPackage(ctx context.Context, in PackageInput, token, agent string) (preparedPluginPackage, error) {
	dir, _ := capability.ManifestDir(agent)
	files, src, commit, err := s.loadPackage(ctx, in, token, agent, dir+"/plugin.json")
	if err != nil {
		return preparedPluginPackage{}, err
	}
	manifest, err := capability.ParsePlugin(files, agent)
	if err != nil {
		return preparedPluginPackage{}, packageErr(err)
	}
	content, sum, err := files.Zip()
	if err != nil {
		return preparedPluginPackage{}, packageErr(err)
	}
	srcJSON, _ := json.Marshal(src)
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return preparedPluginPackage{}, err
	}
	return preparedPluginPackage{
		src: src, commit: commit, manifest: manifest,
		content: content, sum: sum, srcJSON: srcJSON, manifestJSON: manifestJSON,
	}, nil
}

func (s *CapabilityService) buildPluginVersionView(ctx context.Context, row sqlc.CreateAgentPluginVersionRow, manifest capability.Manifest) (PluginVersionView, error) {
	out, err := newPluginVersionView(sqlc.ListAgentPluginVersionsRow(row))
	if err != nil {
		return PluginVersionView{}, err
	}
	out.Manifest = manifest
	out.UncoveredDomains = s.uncovered(ctx, "", manifestTargets(out.Manifest))
	return out, nil
}

func createAgentPluginRow(ctx context.Context, q *sqlc.Queries, a capAccess, in PluginInput, mode string) (sqlc.AgentPlugin, error) {
	if err := newEntryChecks(ctx, q, a, "tenant", "", in.Name, deref(in.Description)); err != nil {
		return sqlc.AgentPlugin{}, err
	}
	r, err := q.CreateAgentPlugin(ctx, sqlc.CreateAgentPluginParams{
		ID: ids.New(ids.AgentPlugin), TenantID: a.tenantID, Name: in.Name, Description: deref(in.Description), Agent: in.Agent,
		CreatedBy: text(a.p.UserID),
	})
	if err != nil {
		return sqlc.AgentPlugin{}, conflictOr(err, "a plugin with this name already exists", "name")
	}
	if err := setOwnMode(ctx, q, a.tenantID, domain.CapabilityPlugin, r.ID, "", mode); err != nil {
		return sqlc.AgentPlugin{}, err
	}
	return r, nil
}

func (s *CapabilityService) createAgentPluginWithPackage(
	ctx context.Context,
	in PluginInput,
	pkg PackageInput,
	auditAction string,
	extraAudit map[string]any,
) (PluginView, PluginVersionView, error) {
	mode, err := validMode(in.Mode)
	if err != nil {
		return PluginView{}, PluginVersionView{}, err
	}
	if !slices.Contains(domain.PluginAgents, in.Agent) {
		return PluginView{}, PluginVersionView{}, invalidArgument("agent", errors.New("must be claude-code or codex"))
	}
	var token, tenantID string
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if err := newEntryChecks(ctx, q, a, "tenant", "", in.Name, deref(in.Description)); err != nil {
			return err
		}
		tenantID = a.tenantID
		if pkg.Git != nil {
			var gerr error
			token, gerr = s.gitToken(ctx, q, a, "tenant", "", pkg.Git.SecretID)
			return gerr
		}
		return nil
	}); err != nil {
		return PluginView{}, PluginVersionView{}, err
	}
	if pkg.Git != nil {
		if err := s.allowSkillProbe(ctx, tenantID); err != nil {
			return PluginView{}, PluginVersionView{}, err
		}
	}
	prep, err := s.prepareAgentPluginPackage(ctx, pkg, token, in.Agent)
	if err != nil {
		return PluginView{}, PluginVersionView{}, err
	}
	if auditAction == "" {
		auditAction = "createAgentPlugin"
	}

	var pluginOut PluginView
	var verRow sqlc.CreateAgentPluginVersionRow
	err = s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := createAgentPluginRow(ctx, q, a, in, mode)
		if err != nil {
			return err
		}
		verRow, err = q.CreateAgentPluginVersion(ctx, sqlc.CreateAgentPluginVersionParams{
			ID: ids.New(ids.AgentPluginVersion), TenantID: a.tenantID, PluginID: r.ID, Version: 1, Sha256: prep.sum,
			SizeBytes: int64(len(prep.content)), Source: prep.srcJSON, GitCommit: prep.commit, Manifest: prep.manifestJSON, Content: prep.content,
			CreatedBy: text(a.p.UserID),
		})
		if err != nil {
			return err
		}
		views, err := pluginViews(ctx, q, a.tenantID, "", []sqlc.AgentPlugin{r})
		if err != nil {
			return err
		}
		pluginOut = views[0]
		params := map[string]any{
			"name": r.Name, "agent": r.Agent, "mode": pluginOut.Mode,
			"version": int32(1), "version_id": verRow.ID, "sha256": prep.sum, "source": prep.src, "git_commit": prep.commit,
			"hooks": len(prep.manifest.Hooks), "mcp_servers": len(prep.manifest.MCPServers), "env": prep.manifest.Env, "domains": prep.manifest.Domains,
		}
		for k, v := range extraAudit {
			params[k] = v
		}
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: auditAction, ResourceType: "agent_plugin", ResourceID: r.ID, Params: params,
		})
	})
	if err != nil {
		return PluginView{}, PluginVersionView{}, err
	}
	verOut, err := s.buildPluginVersionView(ctx, verRow, prep.manifest)
	if err != nil {
		return PluginView{}, PluginVersionView{}, err
	}
	return pluginOut, verOut, nil
}

func loadPlugin(ctx context.Context, q *sqlc.Queries, a capAccess, id string, manage bool) (sqlc.AgentPlugin, error) {
	var r sqlc.AgentPlugin
	var err error
	if manage {
		r, err = q.GetAgentPluginForUpdate(ctx, sqlc.GetAgentPluginForUpdateParams{TenantID: a.tenantID, ID: id})
	} else {
		r, err = q.GetAgentPlugin(ctx, sqlc.GetAgentPluginParams{TenantID: a.tenantID, ID: id})
	}
	if err != nil {
		return r, notFoundOr(err, "agent plugin")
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

func (s *CapabilityService) GetAgentPlugin(ctx context.Context, id string) (PluginView, error) {
	return getCapabilityBatched[sqlc.AgentPlugin, []sqlc.PluginVersionNumbersRow, PluginView](
		ctx, s, "agent plugin", "get agent plugin",
		func(q *sqlc.Queries, tid string) (sqlc.AgentPlugin, error) {
			return q.GetAgentPlugin(ctx, sqlc.GetAgentPluginParams{TenantID: tid, ID: id})
		},
		func(r sqlc.AgentPlugin) (domain.CapabilityEntry, string) { return pluginEntry(r), r.ID },
		pluginVisible,
		func(q *sqlc.Queries, tid string) ([]sqlc.PluginVersionNumbersRow, error) {
			return q.PluginVersionNumbers(ctx, tid)
		},
		func(_ capAccess, r sqlc.AgentPlugin, modes capModes, verRows []sqlc.PluginVersionNumbersRow) (PluginView, error) {
			views, err := buildPluginViews("", []sqlc.AgentPlugin{r}, modes, verRows)
			if err != nil {
				return PluginView{}, err
			}
			return views[0], nil
		},
	)
}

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
	if len(secretIDs) > 0 {
		gwSecrets, err := gatewayMcpSecretSet(ctx, q, tenantID)
		if err != nil {
			return nil, err
		}
		for _, secretID := range secretIDs {
			if gwSecrets[secretID] {
				return nil, errs.New(errs.CodeConflict, fmt.Sprintf("secret %s is reserved for a gateway-proxied MCP server and cannot be used by an agent plugin", secretID))
			}
		}
	}
	if secretIDs == nil {
		secretIDs = []string{}
	}
	return secretIDs, nil
}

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
		refsRevoked := false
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
				manifest, err := parsePluginManifest(version.ID, version.Manifest)
				if err != nil {
					return err
				}
				if err := checkRequiredPluginSecrets(manifest.Env, *in.SecretRefs); err != nil {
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
			var previous []PluginSecretRef
			if err := json.Unmarshal(cur.SecretRefs, &previous); err != nil {
				return err
			}
			refsRevoked = losesCapabilityItems(previous, refs)
			arg.SecretIds, changed["secret_refs"] = secretIDs, refs
		}
		r, err := q.UpdateAgentPlugin(ctx, arg)
		if err != nil {
			return err
		}
		if cur.Status == domain.CapabilityActive && cur.CurrentVersionID.Valid && (r.Status != domain.CapabilityActive || refsRevoked) {
			if err := revokeUpdatedCapability(ctx, q, a, "", domain.CapabilityPlugin, id); err != nil {
				return err
			}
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

func (s *CapabilityService) DeleteAgentPlugin(ctx context.Context, id string) error {
	return deleteCapability(ctx, s, id, domain.CapabilityPlugin, "deleteAgentPlugin", "agent_plugin", "delete agent plugin",
		func(q *sqlc.Queries, a capAccess) (sqlc.AgentPlugin, error) { return loadPlugin(ctx, q, a, id, true) },
		func(q *sqlc.Queries, tid string) error {
			_, err := q.DeleteAgentPlugin(ctx, sqlc.DeleteAgentPluginParams{TenantID: tid, ID: id})
			return err
		},
		func(cur sqlc.AgentPlugin) map[string]any { return map[string]any{"name": cur.Name, "agent": cur.Agent} },
	)
}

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
		out, err = mapRowsErr(rows, newPluginVersionView)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list agent plugin versions: %w", err)
	}
	perVersion := make([][]domain.EgressTarget, len(out))
	for i := range out {
		perVersion[i] = manifestTargets(out[i].Manifest)
	}
	uncovered := s.uncoveredBatch(ctx, "", perVersion)
	for i := range out {
		out[i].UncoveredDomains = uncovered[i]
	}
	return out, nil
}

func (s *CapabilityService) CreateAgentPluginVersion(ctx context.Context, id string, in PackageInput) (PluginVersionView, error) {
	var token, agent, tenantID string
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadPlugin(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		agent = cur.Agent
		tenantID = a.tenantID
		if in.Git != nil {
			token, err = s.gitToken(ctx, q, a, "tenant", "", in.Git.SecretID)
		}
		return err
	}); err != nil {
		return PluginVersionView{}, fmt.Errorf("create agent plugin version: %w", err)
	}
	if in.Git != nil {
		if err := s.allowSkillProbe(ctx, tenantID); err != nil {
			return PluginVersionView{}, err
		}
	}
	prep, err := s.prepareAgentPluginPackage(ctx, in, token, agent)
	if err != nil {
		return PluginVersionView{}, err
	}
	var row sqlc.CreateAgentPluginVersionRow
	err = s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if _, err := loadPlugin(ctx, q, a, id, true); err != nil {
			return err
		}
		next, err := q.NextAgentPluginVersion(ctx, sqlc.NextAgentPluginVersionParams{TenantID: a.tenantID, PluginID: id})
		if err != nil {
			return err
		}
		row, err = q.CreateAgentPluginVersion(ctx, sqlc.CreateAgentPluginVersionParams{
			ID: ids.New(ids.AgentPluginVersion), TenantID: a.tenantID, PluginID: id, Version: next, Sha256: prep.sum,
			SizeBytes: int64(len(prep.content)), Source: prep.srcJSON, GitCommit: prep.commit, Manifest: prep.manifestJSON, Content: prep.content,
			CreatedBy: text(a.p.UserID),
		})
		if err != nil {
			return err
		}
		params := map[string]any{
			"version": next, "sha256": prep.sum, "source": prep.src, "git_commit": prep.commit,
			"hooks": len(prep.manifest.Hooks), "mcp_servers": len(prep.manifest.MCPServers), "env": prep.manifest.Env, "domains": prep.manifest.Domains,
		}
		if in.Git != nil && in.Git.SecretID != "" {
			params["secret_id"] = in.Git.SecretID
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "createAgentPluginVersion", ResourceType: "agent_plugin", ResourceID: id, Params: params})
	})
	if err != nil {
		return PluginVersionView{}, fmt.Errorf("create agent plugin version: %w", err)
	}
	return s.buildPluginVersionView(ctx, row, prep.manifest)
}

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
		if err != nil {
			return notFoundOr(err, "agent plugin version")
		}
		manifest, err := parsePluginManifest(row.ID, row.Manifest)
		if err != nil {
			return err
		}
		targets, err := selectTargets(manifestTargets(manifest), allowDomains)
		if err != nil {
			return err
		}
		var refs []PluginSecretRef
		if err := json.Unmarshal(cur.SecretRefs, &refs); err != nil {
			return err
		}
		if _, err := checkPluginSecrets(ctx, q, a.tenantID, refs); err != nil {
			return err
		}
		if err := checkRequiredPluginSecrets(manifest.Env, refs); err != nil {
			return err
		}
		if err := q.ApproveAgentPluginVersion(ctx, sqlc.ApproveAgentPluginVersionParams{TenantID: a.tenantID, ID: versionID, ApprovedBy: text(a.p.UserID)}); err != nil {
			return err
		}
		r, err := q.UpdateAgentPlugin(ctx, sqlc.UpdateAgentPluginParams{TenantID: a.tenantID, ID: pluginID, CurrentVersionID: text(versionID)})
		if err != nil {
			return err
		}
		if cur.Status == domain.CapabilityActive && cur.CurrentVersionID.Valid && cur.CurrentVersionID != r.CurrentVersionID {
			if err := revokeUpdatedCapability(ctx, q, a, "", domain.CapabilityPlugin, pluginID); err != nil {
				return err
			}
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
				"version_id": versionID, "version": row.Version, "sha256": row.Sha256, "hooks": len(manifest.Hooks),
				"domains": manifest.Domains,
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
