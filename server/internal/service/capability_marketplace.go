package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/magpiemarket"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	defaultMarketplacePageSize = 24
	maxMarketplacePageSize     = pagination.MaxPageSize
)

type ListMarketplaceInput struct {
	Kind      string
	Category  string
	Query     string
	ProjectID string
	PageSize  int
	PageToken string
}

type MarketplaceItemView struct {
	Item        magpiemarket.Item
	Installed   bool
	InstalledID string
}

type MarketplaceListView struct {
	Items         []MarketplaceItemView
	NextPageToken string
	Categories    []string
	Total         int
	MCPCount      int
	SkillCount    int
	PluginCount   int
	Custom        *magpiemarket.CustomMCP
	Degraded      bool
	Source        string
}

type MarketplaceBindingInput struct {
	Name     string
	SecretID string
	Value    string
}

type InstallMarketplaceInput struct {
	ID               string
	Scope            string
	ProjectID        string
	Name             string
	Mode             string
	MCPTransport     string
	DeliveryMode     string
	ApplicableAgents *[]string
	Bindings         []MarketplaceBindingInput
}

type InstallMarketplaceResult struct {
	Kind             string
	ResourceID       string
	Name             string
	Status           string
	VersionID        string
	UncoveredDomains []string
}

func encodeMarketplaceCursor(id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte("mp1:" + id))
}

func decodeMarketplaceCursor(tok string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		return "", errors.New("invalid page_token")
	}
	id, ok := strings.CutPrefix(string(raw), "mp1:")
	if !ok || id == "" {
		return "", errors.New("invalid page_token")
	}
	return id, nil
}

func (s *CapabilityService) ListMarketplace(ctx context.Context, in ListMarketplaceInput) (MarketplaceListView, error) {
	kind := strings.TrimSpace(in.Kind)
	if kind != "" && kind != magpiemarket.KindMCP && kind != magpiemarket.KindSkill && kind != magpiemarket.KindPlugin {
		return MarketplaceListView{}, invalidArgument("kind", errors.New("must be mcp, skill or plugin"))
	}
	pageSize := in.PageSize
	if pageSize <= 0 {
		pageSize = defaultMarketplacePageSize
	}
	if pageSize > maxMarketplacePageSize {
		pageSize = maxMarketplacePageSize
	}
	var afterID string
	if tok := strings.TrimSpace(in.PageToken); tok != "" {
		var err error
		afterID, err = decodeMarketplaceCursor(tok)
		if err != nil {
			return MarketplaceListView{}, invalidArgument("page_token", err)
		}
	}

	a, readScope, err := capabilityReadAccess(ctx)
	if err != nil {
		return MarketplaceListView{}, fmt.Errorf("list capability marketplace: %w", err)
	}

	var (
		assignRows []sqlc.CapabilityAssignment
		mcpRows    []sqlc.McpServer
		skillRows  []sqlc.Skill
		pluginRows []sqlc.AgentPlugin
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 7)
	steps = appendCapabilityReadAuthSteps(ctx, steps, &a, in.ProjectID)
	if !a.tenantAdmin && in.ProjectID != "" {
		projectIDs := []string{in.ProjectID}
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListCapabilityAssignmentsForProjects(ctx, sqlc.ListCapabilityAssignmentsForProjectsParams{
				TenantID: a.tenantID, ProjectIds: projectIDs,
			})
			if err != nil {
				return err
			}
			assignRows = r
			return nil
		})
	}
	if kind == "" || kind == magpiemarket.KindMCP {
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListMcpServers(ctx, a.tenantID)
			if err != nil {
				return err
			}
			mcpRows = r
			return nil
		})
	}
	if kind == "" || kind == magpiemarket.KindSkill {
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListSkills(ctx, a.tenantID)
			if err != nil {
				return err
			}
			skillRows = r
			return nil
		})
	}
	if kind == "" || kind == magpiemarket.KindPlugin {
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListAgentPlugins(ctx, a.tenantID)
			if err != nil {
				return err
			}
			pluginRows = r
			return nil
		})
	}
	if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
		return MarketplaceListView{}, fmt.Errorf("list capability marketplace: %w", err)
	}

	projectModes := newEmptyCapProjectModes()
	if !a.tenantAdmin {
		if in.ProjectID != "" {
			projectModes = buildProjectModes(assignRows, []string{in.ProjectID})
		} else if memberProjects := sortedRoleProjectIDs(a.roles); len(memberProjects) > 0 {
			var memberAssignRows []sqlc.CapabilityAssignment
			if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
				r, err := q.ListCapabilityAssignmentsForProjects(ctx, sqlc.ListCapabilityAssignmentsForProjectsParams{
					TenantID: a.tenantID, ProjectIds: memberProjects,
				})
				if err != nil {
					return err
				}
				memberAssignRows = r
				return nil
			}); err != nil {
				return MarketplaceListView{}, fmt.Errorf("list capability marketplace: %w", err)
			}
			projectModes = buildProjectModes(memberAssignRows, memberProjects)
		}
	}

	tenantID := a.tenantID
	installed := map[string]string{}
	for _, r := range mcpRows {
		if !a.capabilityVisible(mcpEntry(r), r.ID, in.ProjectID, projectModes) {
			continue
		}
		if in.ProjectID == "" || r.Scope == "tenant" || r.ProjectID == in.ProjectID {
			installed[magpiemarket.KindMCP+":"+r.Name] = r.ID
		}
	}
	for _, r := range skillRows {
		if !a.capabilityVisible(skillEntry(r), r.ID, in.ProjectID, projectModes) {
			continue
		}
		if in.ProjectID == "" || r.Scope == "tenant" || r.ProjectID == in.ProjectID {
			installed[magpiemarket.KindSkill+":"+r.Name] = r.ID
		}
	}
	for _, r := range pluginRows {
		if !a.capabilityVisible(pluginEntry(r), r.ID, in.ProjectID, projectModes) {
			continue
		}
		installed[magpiemarket.KindPlugin+":"+r.Name] = r.ID
	}

	onlineClient := s.onlineMarketplace
	rateDegraded := false
	if onlineClient != nil && strings.TrimSpace(in.Query) != "" && !s.allowOnlineMarket(ctx, tenantID) {
		onlineClient = nil
		rateDegraded = true
	}
	searchRes := magpiemarket.Search(ctx, kind, in.Category, in.Query, onlineClient)
	if rateDegraded {
		searchRes.Degraded = true
	}
	all := searchRes.Items
	total := len(all)

	startIdx := 0
	if afterID != "" {
		found := false
		for i, it := range all {
			if it.ID == afterID {
				startIdx = i + 1
				found = true
				break
			}
		}
		if !found {
			startIdx = total
		}
	}

	endIdx := min(startIdx+pageSize, total)
	slice := all[startIdx:endIdx]
	views := make([]MarketplaceItemView, len(slice))
	for i, it := range slice {
		instID := installed[it.Kind+":"+it.SuggestedName]
		views[i] = MarketplaceItemView{
			Item:        it,
			Installed:   instID != "",
			InstalledID: instID,
		}
	}

	nextToken := ""
	if endIdx < total && len(slice) > 0 {
		nextToken = encodeMarketplaceCursor(slice[len(slice)-1].ID)
	}

	mcpCount, skillCount, pluginCount := magpiemarket.Counts()
	categories := magpiemarket.Categories(kind)
	if categories == nil {
		categories = []string{}
	}
	return MarketplaceListView{
		Items:         views,
		NextPageToken: nextToken,
		Categories:    categories,
		Total:         total,
		MCPCount:      mcpCount,
		SkillCount:    skillCount,
		PluginCount:   pluginCount,
		Custom:        searchRes.Custom,
		Degraded:      searchRes.Degraded,
		Source:        searchRes.Source,
	}, nil
}

func buildMarketplaceMCPValues(specs []magpiemarket.ParamSpec, bindings []MarketplaceBindingInput, isHeader bool) ([]domain.MCPValue, error) {
	byName := make(map[string]MarketplaceBindingInput, len(bindings))
	for _, b := range bindings {
		k := strings.TrimSpace(b.Name)
		if k == "" {
			return nil, invalidArgument("bindings", errors.New("binding name is required"))
		}
		lk := strings.ToLower(k)
		if _, dup := byName[lk]; dup {
			return nil, invalidArgument("bindings", fmt.Errorf("duplicate binding for %q", k))
		}
		byName[lk] = MarketplaceBindingInput{
			Name:     k,
			SecretID: strings.TrimSpace(b.SecretID),
			Value:    strings.TrimSpace(b.Value),
		}
	}

	consumed := map[string]bool{}
	var out []domain.MCPValue
	for _, spec := range specs {
		if isHeader && domain.IsForbiddenMCPHeader(spec.Name) {
			continue
		}
		lk := strings.ToLower(spec.Name)
		b, provided := byName[lk]
		consumed[lk] = true

		if spec.Secret {
			if provided && b.Value != "" {
				return nil, invalidArgument("bindings", fmt.Errorf("%s is a secret parameter and must reference a secret_id, not a literal value", spec.Name))
			}
			if !provided || b.SecretID == "" {
				if spec.Required {
					return nil, invalidArgument("bindings", fmt.Errorf("secret_id is required for %s", spec.Name))
				}
				continue
			}
			out = append(out, domain.MCPValue{
				Name:     spec.Name,
				SecretID: b.SecretID,
				Prefix:   spec.Prefix,
			})
			continue
		}

		if provided && b.SecretID != "" && b.Value != "" {
			return nil, invalidArgument("bindings", fmt.Errorf("%s cannot set both secret_id and value", spec.Name))
		}
		if provided && b.SecretID != "" {
			out = append(out, domain.MCPValue{
				Name:     spec.Name,
				SecretID: b.SecretID,
				Prefix:   spec.Prefix,
			})
			continue
		}
		val := spec.Default
		if provided && b.Value != "" {
			val = b.Value
		}
		if val == "" {
			if spec.Required {
				return nil, invalidArgument("bindings", fmt.Errorf("value is required for %s", spec.Name))
			}
			continue
		}
		out = append(out, domain.MCPValue{
			Name:  spec.Name,
			Value: val,
		})
	}

	for _, b := range bindings {
		k := strings.TrimSpace(b.Name)
		lk := strings.ToLower(k)
		if consumed[lk] {
			continue
		}
		sid := strings.TrimSpace(b.SecretID)
		val := strings.TrimSpace(b.Value)
		if sid == "" && val == "" {
			continue
		}
		if sid != "" && val != "" {
			return nil, invalidArgument("bindings", fmt.Errorf("%s cannot set both secret_id and value", k))
		}
		out = append(out, domain.MCPValue{
			Name:     k,
			SecretID: sid,
			Value:    val,
		})
	}
	return out, nil
}

func (s *CapabilityService) InstallMarketplaceItem(ctx context.Context, in InstallMarketplaceInput) (InstallMarketplaceResult, error) {
	scope := strings.TrimSpace(in.Scope)
	if scope == "" {
		scope = "tenant"
	}
	projectID := strings.TrimSpace(in.ProjectID)
	if scope != "tenant" && scope != "project" {
		return InstallMarketplaceResult{}, invalidArgument("scope", errors.New("must be tenant or project"))
	}
	if scope == "project" && projectID == "" {
		return InstallMarketplaceResult{}, invalidArgument("project_id", errors.New("project_id is required for project scope"))
	}
	if scope == "tenant" && projectID != "" {
		return InstallMarketplaceResult{}, invalidArgument("project_id", errors.New("project_id must be empty for tenant scope"))
	}

	var tenantID string
	if err := s.withAccess(ctx, func(_ *sqlc.Queries, a capAccess) error {
		if err := a.canManage(scope, projectID); err != nil {
			return err
		}
		tenantID = a.tenantID
		return nil
	}); err != nil {
		return InstallMarketplaceResult{}, err
	}

	item, ok := magpiemarket.Get(in.ID)
	if !ok {
		if magpiemarket.IsOnlineID(in.ID) {
			if s.onlineMarketplace == nil {
				return InstallMarketplaceResult{}, errs.New(errs.CodeInvalidState, "online capability marketplace is disabled on this platform")
			}
			if !s.allowOnlineMarket(ctx, tenantID) {
				return InstallMarketplaceResult{}, errs.New(errs.CodeRateLimited, "too many online capability marketplace requests; please retry shortly").
					WithDetails(map[string]any{"retry_after_seconds": 10})
			}
			resolved, rerr := s.onlineMarketplace.Resolve(ctx, in.ID)
			if rerr != nil {
				if errors.Is(rerr, magpiemarket.ErrInvalidOnlineItem) {
					return InstallMarketplaceResult{}, invalidArgument("id", rerr)
				}
				return InstallMarketplaceResult{}, errs.Wrap(errs.CodeUnavailable, "could not resolve online marketplace item", rerr)
			}
			item = resolved
		} else {
			return InstallMarketplaceResult{}, errs.NotFound("marketplace item")
		}
	}

	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = item.SuggestedName
	}
	if !domain.ValidCapabilityName(name) {
		return InstallMarketplaceResult{}, invalidArgument("name", errors.New("must be 1-64 lowercase letters, digits or hyphens"))
	}

	desc := item.Description
	if len([]rune(desc)) > 500 {
		desc = string([]rune(desc)[:499]) + "…"
	}

	baseAudit := map[string]any{
		"marketplace_id":     item.ID,
		"marketplace_origin": item.Origin,
	}

	var res InstallMarketplaceResult
	switch item.Kind {
	case magpiemarket.KindMCP:
		mode := strings.TrimSpace(in.Mode)
		if mode == "" {
			mode = domain.ModeDefault
		}
		transportChoice := strings.TrimSpace(in.MCPTransport)
		if transportChoice == "" {
			if item.MCPRemote != nil {
				transportChoice = "remote"
			} else {
				transportChoice = "stdio"
			}
		}
		if transportChoice != "remote" && transportChoice != "stdio" {
			return InstallMarketplaceResult{}, invalidArgument("mcp_transport", errors.New("must be remote or stdio"))
		}

		var mcpView McpView
		var err error
		if transportChoice == "remote" {
			if item.MCPRemote == nil {
				return InstallMarketplaceResult{}, invalidArgument("mcp_transport", errors.New("this marketplace MCP server does not offer a remote endpoint"))
			}
			deliveryMode := strings.TrimSpace(in.DeliveryMode)
			if deliveryMode == "" {
				deliveryMode = domain.MCPDeliveryDirect
			}
			if deliveryMode != domain.MCPDeliveryDirect && deliveryMode != domain.MCPDeliveryGateway {
				return InstallMarketplaceResult{}, invalidArgument("delivery_mode", errors.New("must be direct or gateway"))
			}
			headers, herr := buildMarketplaceMCPValues(item.MCPRemote.Headers, in.Bindings, true)
			if herr != nil {
				return InstallMarketplaceResult{}, herr
			}
			mcpIn := McpInput{
				Scope:       scope,
				ProjectID:   projectID,
				Name:        name,
				Kind:        "remote",
				Mode:        mode,
				Description: &desc,
				Agents:      in.ApplicableAgents,
				Remote: &domain.MCPRemote{
					URL:          item.MCPRemote.URL,
					Transport:    item.MCPRemote.Transport,
					DeliveryMode: deliveryMode,
					Headers:      headers,
				},
			}
			if deliveryMode == domain.MCPDeliveryGateway {
				mcpView, err = s.createGatewayMcpServerWithAudit(ctx, mcpIn, "installCapabilityMarketplaceItem", baseAudit)
			} else {
				mcpView, err = s.createDirectMcpServer(ctx, mcpIn, "installCapabilityMarketplaceItem", baseAudit)
			}
		} else {
			if item.MCPStdio == nil {
				return InstallMarketplaceResult{}, invalidArgument("mcp_transport", errors.New("this marketplace MCP server does not offer a stdio package"))
			}
			if dm := strings.TrimSpace(in.DeliveryMode); dm != "" && dm != domain.MCPDeliveryDirect {
				return InstallMarketplaceResult{}, invalidArgument("delivery_mode", errors.New("gateway delivery_mode is only supported for remote MCP servers"))
			}
			envs, eerr := buildMarketplaceMCPValues(item.MCPStdio.Env, in.Bindings, false)
			if eerr != nil {
				return InstallMarketplaceResult{}, eerr
			}
			mcpView, err = s.createDirectMcpServer(ctx, McpInput{
				Scope:       scope,
				ProjectID:   projectID,
				Name:        name,
				Kind:        "stdio",
				Mode:        mode,
				Description: &desc,
				Agents:      in.ApplicableAgents,
				Stdio: &domain.MCPStdio{
					Command: item.MCPStdio.Command,
					Args:    item.MCPStdio.Args,
					Env:     envs,
				},
			}, "installCapabilityMarketplaceItem", baseAudit)
		}
		if err != nil {
			return InstallMarketplaceResult{}, err
		}
		res = InstallMarketplaceResult{
			Kind:             magpiemarket.KindMCP,
			ResourceID:       mcpView.ID,
			Name:             mcpView.Name,
			Status:           "active",
			UncoveredDomains: mcpView.UncoveredDomains,
		}

	case magpiemarket.KindSkill:
		if item.Git == nil || item.Git.URL == "" {
			return InstallMarketplaceResult{}, errs.New(errs.CodeInvalidState, "marketplace skill has no git source")
		}
		mode := strings.TrimSpace(in.Mode)
		if mode == "" {
			mode = domain.ModeDefault
		}
		var tenantID string
		if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
			tenantID = a.tenantID
			return newEntryChecks(ctx, q, a, scope, projectID, name, desc)
		}); err != nil {
			return InstallMarketplaceResult{}, err
		}
		if err := s.allowSkillProbe(ctx, tenantID); err != nil {
			return InstallMarketplaceResult{}, err
		}
		files, src, commit, err := s.loadPackage(ctx, PackageInput{
			Git: &GitPackageInput{
				URL:     item.Git.URL,
				Ref:     item.Git.Ref,
				Commit:  item.Git.Commit,
				Path:    item.Git.Path,
				SkillID: item.SkillID,
			},
		}, "", "", "SKILL.md")
		if err != nil {
			return InstallMarketplaceResult{}, err
		}
		if !files.Has("SKILL.md") {
			return InstallMarketplaceResult{}, invalidArgument("package", errors.New("SKILL.md must be at the root of the package"))
		}
		fm := capability.ParseSkillFrontmatter(files["SKILL.md"].Data)
		if fm.Description != "" && strings.HasPrefix(desc, "Skill from github.com/") {
			desc = fm.Description
			if len([]rune(desc)) > 500 {
				desc = string([]rune(desc)[:499]) + "…"
			}
		}
		if fm.Error != "" || fm.Name != name {
			src.NameOverride = name
		}
		skill, ver, err := s.createSkillWithPackage(ctx, SkillInput{
			Scope:       scope,
			ProjectID:   projectID,
			Name:        name,
			Mode:        mode,
			Description: &desc,
			Agents:      in.ApplicableAgents,
		}, files, src, commit, "installCapabilityMarketplaceItem", baseAudit)
		if err != nil {
			return InstallMarketplaceResult{}, err
		}
		res = InstallMarketplaceResult{
			Kind:       magpiemarket.KindSkill,
			ResourceID: skill.ID,
			Name:       skill.Name,
			Status:     "active",
			VersionID:  ver.ID,
		}

	case magpiemarket.KindPlugin:
		if scope != "tenant" {
			return InstallMarketplaceResult{}, invalidArgument("scope", errors.New("agent plugins are always tenant-scoped"))
		}
		if item.Git == nil || item.Git.URL == "" {
			return InstallMarketplaceResult{}, errs.New(errs.CodeInvalidState, "marketplace plugin has no git source")
		}
		mode := strings.TrimSpace(in.Mode)
		if mode == "" {
			mode = domain.ModeOptional
		}
		plugin, ver, err := s.createAgentPluginWithPackage(ctx, PluginInput{
			Name:        name,
			Agent:       "claude-code",
			Mode:        mode,
			Description: &desc,
		}, PackageInput{
			Git: &GitPackageInput{
				URL:    item.Git.URL,
				Ref:    item.Git.Ref,
				Commit: item.Git.Commit,
				Path:   item.Git.Path,
				Plugin: item.Git.Plugin,
			},
		}, "installCapabilityMarketplaceItem", baseAudit)
		if err != nil {
			return InstallMarketplaceResult{}, err
		}
		res = InstallMarketplaceResult{
			Kind:             magpiemarket.KindPlugin,
			ResourceID:       plugin.ID,
			Name:             plugin.Name,
			Status:           "pending_review",
			VersionID:        ver.ID,
			UncoveredDomains: ver.UncoveredDomains,
		}

	default:
		return InstallMarketplaceResult{}, errs.NotFound("marketplace item")
	}

	return res, nil
}
