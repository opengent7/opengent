package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/capability/magpiemarket"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	defaultMarketplacePageSize = 24
	maxMarketplacePageSize     = 100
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
}

type MarketplaceBindingInput struct {
	Name     string
	SecretID string
	Value    string
}

type InstallMarketplaceInput struct {
	ID           string
	Scope        string
	ProjectID    string
	Name         string
	Mode         string
	MCPTransport string // remote | stdio
	DeliveryMode string // direct | gateway
	Bindings     []MarketplaceBindingInput
}

type InstallMarketplaceResult struct {
	Kind             string
	ResourceID       string
	Name             string
	Status           string // active | pending_review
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

	installed := map[string]string{} // "<kind>:<name>" -> resource ID
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if in.ProjectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, in.ProjectID, a.p); err != nil {
				return err
			}
		}
		if kind == "" || kind == magpiemarket.KindMCP {
			rows, err := q.ListMcpServers(ctx, a.tenantID)
			if err != nil {
				return err
			}
			for _, r := range rows {
				if in.ProjectID == "" || r.Scope == "tenant" || r.ProjectID == in.ProjectID {
					installed[magpiemarket.KindMCP+":"+r.Name] = r.ID
				}
			}
		}
		if kind == "" || kind == magpiemarket.KindSkill {
			rows, err := q.ListSkills(ctx, a.tenantID)
			if err != nil {
				return err
			}
			for _, r := range rows {
				if in.ProjectID == "" || r.Scope == "tenant" || r.ProjectID == in.ProjectID {
					installed[magpiemarket.KindSkill+":"+r.Name] = r.ID
				}
			}
		}
		if kind == "" || kind == magpiemarket.KindPlugin {
			rows, err := q.ListAgentPlugins(ctx, a.tenantID)
			if err != nil {
				return err
			}
			for _, r := range rows {
				installed[magpiemarket.KindPlugin+":"+r.Name] = r.ID
			}
		}
		return nil
	}); err != nil {
		return MarketplaceListView{}, fmt.Errorf("list capability marketplace: %w", err)
	}

	all := magpiemarket.Query(kind, in.Category, in.Query)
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
			// Cursor points past or outside the filtered set -> empty tail page.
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

		// Non-secret parameter.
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

	// Include any extra user bindings not listed in the catalog spec.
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
	item, ok := magpiemarket.Get(in.ID)
	if !ok {
		return InstallMarketplaceResult{}, errs.NotFound("marketplace item")
	}

	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = item.SuggestedName
	}
	if !domain.ValidCapabilityName(name) {
		return InstallMarketplaceResult{}, invalidArgument("name", errors.New("must be 1-64 lowercase letters, digits or hyphens"))
	}

	scope := strings.TrimSpace(in.Scope)
	if scope == "" {
		scope = "tenant"
	}
	if scope != "tenant" && scope != "project" {
		return InstallMarketplaceResult{}, invalidArgument("scope", errors.New("must be tenant or project"))
	}
	if scope == "project" && strings.TrimSpace(in.ProjectID) == "" {
		return InstallMarketplaceResult{}, invalidArgument("project_id", errors.New("project_id is required for project scope"))
	}
	if scope == "tenant" && strings.TrimSpace(in.ProjectID) != "" {
		return InstallMarketplaceResult{}, invalidArgument("project_id", errors.New("project_id must be empty for tenant scope"))
	}

	desc := item.Description
	if len([]rune(desc)) > 500 {
		desc = string([]rune(desc)[:499]) + "…"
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
				ProjectID:   strings.TrimSpace(in.ProjectID),
				Name:        name,
				Kind:        "remote",
				Mode:        mode,
				Description: &desc,
				Remote: &domain.MCPRemote{
					URL:          item.MCPRemote.URL,
					Transport:    item.MCPRemote.Transport,
					DeliveryMode: deliveryMode,
					Headers:      headers,
				},
			}
			if deliveryMode == domain.MCPDeliveryGateway {
				// D-126: gateway-proxied MCP servers must always go through CreateGatewayMcpServer.
				mcpView, err = s.CreateGatewayMcpServer(ctx, mcpIn)
			} else {
				mcpView, err = s.CreateMcpServer(ctx, mcpIn)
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
			mcpView, err = s.CreateMcpServer(ctx, McpInput{
				Scope:       scope,
				ProjectID:   strings.TrimSpace(in.ProjectID),
				Name:        name,
				Kind:        "stdio",
				Mode:        mode,
				Description: &desc,
				Stdio: &domain.MCPStdio{
					Command: item.MCPStdio.Command,
					Args:    item.MCPStdio.Args,
					Env:     envs,
				},
			})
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
		skill, err := s.CreateSkill(ctx, SkillInput{
			Scope:       scope,
			ProjectID:   strings.TrimSpace(in.ProjectID),
			Name:        name,
			Mode:        mode,
			Description: &desc,
		})
		if err != nil {
			return InstallMarketplaceResult{}, err
		}
		ver, err := s.CreateSkillVersion(ctx, skill.ID, PackageInput{
			Git: &GitPackageInput{
				URL:     item.Git.URL,
				Ref:     item.Git.Ref,
				Commit:  item.Git.Commit,
				Path:    item.Git.Path,
				SkillID: item.SkillID,
			},
		})
		if err != nil {
			// Roll back newly-created Skill shell with a detached timeout context so client disconnects don't leave orphans.
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if delErr := s.DeleteSkill(rbCtx, skill.ID); delErr != nil && s.logger != nil {
				s.logger.WarnContext(rbCtx, "rollback failed marketplace skill install", "skill_id", skill.ID, "error", delErr)
			}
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
		plugin, err := s.CreateAgentPlugin(ctx, PluginInput{
			Name:        name,
			Agent:       "claude-code",
			Mode:        mode,
			Description: &desc,
		})
		if err != nil {
			return InstallMarketplaceResult{}, err
		}
		ver, err := s.CreateAgentPluginVersion(ctx, plugin.ID, PackageInput{
			Git: &GitPackageInput{
				URL:    item.Git.URL,
				Ref:    item.Git.Ref,
				Commit: item.Git.Commit,
				Path:   item.Git.Path,
				Plugin: item.Git.Plugin,
			},
		})
		if err != nil {
			// Roll back newly-created Plugin shell with a detached timeout context so client disconnects don't leave orphans.
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if delErr := s.DeleteAgentPlugin(rbCtx, plugin.ID); delErr != nil && s.logger != nil {
				s.logger.WarnContext(rbCtx, "rollback failed marketplace plugin install", "plugin_id", plugin.ID, "error", delErr)
			}
			return InstallMarketplaceResult{}, err
		}
		// Never auto-approve plugins; tenant admin must explicitly review and approve.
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

	// Audit the marketplace install provenance (metadata only, zero secret values).
	if err := s.withAccess(ctx, func(q *sqlc.Queries, _ capAccess) error {
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "installCapabilityMarketplaceItem",
			ResourceType: res.Kind,
			ResourceID:   res.ResourceID,
			Params: map[string]any{
				"marketplace_id": item.ID,
				"kind":           res.Kind,
				"name":           res.Name,
				"scope":          scope,
				"project_id":     strings.TrimSpace(in.ProjectID),
				"status":         res.Status,
				"version_id":     res.VersionID,
			},
		})
	}); err != nil {
		return InstallMarketplaceResult{}, fmt.Errorf("audit marketplace install: %w", err)
	}

	return res, nil
}
