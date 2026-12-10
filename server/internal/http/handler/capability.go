package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"

	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/magpiemarket"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func readZipBytes(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, errInvalidBody
	}
	b, err := io.ReadAll(io.LimitReader(r, capability.MaxPackageBytes+1))
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		return nil, errs.New(errs.CodePayloadTooLarge, "request body too large").WithDetails(map[string]any{"limit_bytes": tooLarge.Limit})
	}
	if err != nil {
		return nil, err
	}
	if len(b) > capability.MaxPackageBytes {
		return nil, errs.New(errs.CodePayloadTooLarge, "package too large").WithDetails(map[string]any{"limit_bytes": capability.MaxPackageBytes})
	}
	return b, nil
}

func readPackage(zipBody io.Reader, git *gen.GitPackageSource) (service.PackageInput, error) {
	if git != nil {
		return service.PackageInput{Git: &service.GitPackageInput{
			URL: git.Url, Ref: deref(git.Ref), Commit: deref(git.Commit), Path: deref(git.Path), Plugin: deref(git.Plugin),
			SkillID: deref(git.SkillId), NameOverride: deref(git.NameOverride), SecretID: deref(git.SecretId),
		}}, nil
	}
	b, err := readZipBytes(zipBody)
	if err != nil {
		return service.PackageInput{}, err
	}
	return service.PackageInput{Zip: b}, nil
}

func packageSourceDTO(s service.PackageSourceView) gen.PackageSource {
	return gen.PackageSource{
		Type: gen.PackageSourceType(s.Type), Url: optStr(s.URL), Ref: optStr(s.Ref), Commit: optStr(s.Commit),
		Path: optStr(s.Path), Plugin: optStr(s.Plugin), SkillId: optStr(s.SkillID), NameOverride: optStr(s.NameOverride),
	}
}

func skillScanReportDTO(r *skillscan.Report) *gen.SkillScanReport {
	if r == nil {
		return nil
	}
	findings := make([]gen.SkillScanFinding, 0, len(r.Findings))
	for _, f := range r.Findings {
		findings = append(findings, gen.SkillScanFinding{
			RuleId:   f.RuleID,
			Severity: gen.SkillScanFindingSeverity(f.Severity),
			Category: gen.SkillScanFindingCategory(f.Category),
			Path:     f.Path,
			Line:     optPos(f.Line),
			Message:  f.Message,
		})
	}
	return &gen.SkillScanReport{
		Status:   gen.SkillScanStatus(r.Status),
		Score:    r.Score,
		Findings: findings,
	}
}

func skillDTO(v service.SkillView) gen.Skill {
	out := gen.Skill{
		Id: v.ID, Scope: gen.SkillScope(v.Scope), ProjectId: optStr(v.ProjectID), Name: v.Name, Description: v.Description,
		ApplicableAgents: typed[gen.AgentKind](v.ApplicableAgents), Status: gen.SkillStatus(v.Status), Mode: gen.SkillMode(v.Mode),
		CurrentVersion: int(v.CurrentVersion), ScanStatus: optEnum[gen.SkillScanStatus](v.ScanStatus),
		CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
	if v.ScanStatus != "" {
		c := v.ScanFindingsCount
		out.ScanFindingsCount = &c
	}
	return out
}

func (a *API) ListSkills(ctx context.Context, req gen.ListSkillsRequestObject) (gen.ListSkillsResponseObject, error) {
	vs, err := a.Capabilities.ListSkills(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListSkills200JSONResponse{Items: mapSlice(vs, skillDTO)}, nil
}

func marketplaceParamDTO(p magpiemarket.ParamSpec) gen.CapabilityMarketplaceParam {
	return gen.CapabilityMarketplaceParam{
		Name:         p.Name,
		Description:  optStr(p.Description),
		Required:     p.Required,
		Secret:       p.Secret,
		Prefix:       optStr(p.Prefix),
		DefaultValue: optStr(p.Default),
	}
}

func marketplaceItemDTO(v service.MarketplaceItemView) gen.CapabilityMarketplaceItem {
	it := v.Item
	out := gen.CapabilityMarketplaceItem{
		Id:            it.ID,
		Kind:          gen.CapabilityType(it.Kind),
		SuggestedName: it.SuggestedName,
		Title:         it.Title,
		Description:   it.Description,
		Author:        optStr(it.Author),
		Category:      optStr(it.Category),
		HomepageUrl:   optStr(it.HomepageURL),
		RepositoryUrl: optStr(it.RepositoryURL),
		SkillId:       optStr(it.SkillID),
		Installed:     v.Installed,
		InstalledId:   optStr(v.InstalledID),
		Origin:        optEnum[gen.CapabilityMarketplaceItemOrigin](it.Origin),
	}
	if it.Match {
		m := true
		out.Match = &m
	}
	if it.Stars > 0 {
		s := it.Stars
		out.Stars = &s
	}
	if it.Installs > 0 {
		n := it.Installs
		out.Installs = &n
	}
	if it.MCPRemote != nil {
		out.McpRemote = &gen.CapabilityMarketplaceMcpRemote{
			Url:       it.MCPRemote.URL,
			Transport: gen.CapabilityMarketplaceMcpRemoteTransport(it.MCPRemote.Transport),
			Headers:   optSlice(mapSlice(it.MCPRemote.Headers, marketplaceParamDTO)),
		}
	}
	if it.MCPStdio != nil {
		out.McpStdio = &gen.CapabilityMarketplaceMcpStdio{
			RegistryType: gen.CapabilityMarketplaceMcpStdioRegistryType(it.MCPStdio.RegistryType),
			Package:      it.MCPStdio.Package,
			Command:      it.MCPStdio.Command,
			Args:         optSliceClone(it.MCPStdio.Args),
			Env:          optSlice(mapSlice(it.MCPStdio.Env, marketplaceParamDTO)),
		}
	}
	if it.Git != nil {
		out.Git = &gen.CapabilityMarketplaceGitSource{
			Url:    it.Git.URL,
			Ref:    optStr(it.Git.Ref),
			Commit: optStr(it.Git.Commit),
			Path:   optStr(it.Git.Path),
			Repo:   optStr(it.Git.Repo),
		}
	}
	return out
}

func (a *API) ListCapabilityMarketplace(ctx context.Context, req gen.ListCapabilityMarketplaceRequestObject) (gen.ListCapabilityMarketplaceResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	res, err := a.Capabilities.ListMarketplace(ctx, service.ListMarketplaceInput{
		Kind:      enumStr(req.Params.Kind),
		Category:  deref(req.Params.Category),
		Query:     deref(req.Params.Q),
		ProjectID: deref(req.Params.ProjectId),
		PageSize:  size,
		PageToken: token,
	})
	if err != nil {
		return nil, err
	}
	resp := gen.ListCapabilityMarketplace200JSONResponse{
		Items:         mapSlice(res.Items, marketplaceItemDTO),
		NextPageToken: optStr(res.NextPageToken),
		Categories:    nonNil(res.Categories),
		Total:         res.Total,
		Counts: gen.CapabilityMarketplaceCounts{
			Mcp:    res.MCPCount,
			Skill:  res.SkillCount,
			Plugin: res.PluginCount,
		},
		Source: optEnum[gen.CapabilityMarketplaceListSource](res.Source),
	}
	if res.Degraded {
		d := true
		resp.Degraded = &d
	}
	if res.Custom != nil {
		resp.Custom = &gen.CapabilityMarketplaceCustomMcp{
			Name:      res.Custom.Name,
			Kind:      gen.CapabilityMarketplaceCustomMcpKind(res.Custom.Kind),
			Url:       optStr(res.Custom.URL),
			Transport: optEnum[gen.CapabilityMarketplaceCustomMcpTransport](res.Custom.Transport),
			Command:   optStr(res.Custom.Command),
			Args:      optSliceClone(res.Custom.Args),
		}
	}
	return resp, nil
}

func (a *API) InstallCapabilityMarketplaceItem(ctx context.Context, req gen.InstallCapabilityMarketplaceItemRequestObject) (gen.InstallCapabilityMarketplaceItemResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.InstallCapabilityMarketplaceRequest) (service.InstallMarketplaceResult, error) {
		var bindings []service.MarketplaceBindingInput
		if b.Bindings != nil {
			bindings = mapSlice(*b.Bindings, func(x gen.CapabilityMarketplaceBindingInput) service.MarketplaceBindingInput {
				return service.MarketplaceBindingInput{
					Name:     x.Name,
					SecretID: deref(x.SecretId),
					Value:    deref(x.Value),
				}
			})
		}
		return a.Capabilities.InstallMarketplaceItem(ctx, service.InstallMarketplaceInput{
			ID:               b.Id,
			Scope:            enumStr(b.Scope),
			ProjectID:        deref(b.ProjectId),
			Name:             deref(b.Name),
			Mode:             enumStr(b.Mode),
			MCPTransport:     enumStr(b.McpTransport),
			DeliveryMode:     enumStr(b.DeliveryMode),
			ApplicableAgents: strsPtr(b.ApplicableAgents),
			Bindings:         bindings,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.InstallCapabilityMarketplaceItem201JSONResponse{
		Kind:             gen.CapabilityType(res.Kind),
		ResourceId:       res.ResourceID,
		Name:             res.Name,
		Status:           gen.InstallCapabilityMarketplaceResponseStatus(res.Status),
		VersionId:        optStr(res.VersionID),
		UncoveredDomains: optSliceClone(res.UncoveredDomains),
	}, nil
}

func (a *API) CreateSkill(ctx context.Context, req gen.CreateSkillRequestObject) (gen.CreateSkillResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateSkillRequest) (service.SkillView, error) {
		return a.Capabilities.CreateSkill(ctx, service.SkillInput{
			Scope: string(b.Scope), ProjectID: deref(b.ProjectId), Name: b.Name, Mode: enumStr(b.Mode),
			Description: b.Description, Content: b.Content, Agents: strsPtr(b.ApplicableAgents),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateSkill201JSONResponse(skillDTO(v)), nil
}

func (a *API) ProbeSkillSource(ctx context.Context, req gen.ProbeSkillSourceRequestObject) (gen.ProbeSkillSourceResponseObject, error) {
	var in service.ProbeSkillInput
	if req.JSONBody != nil {
		in = service.ProbeSkillInput{
			Scope:     string(req.JSONBody.Scope),
			ProjectID: deref(req.JSONBody.ProjectId),
			Input:     req.JSONBody.Input,
			SecretID:  deref(req.JSONBody.SecretId),
		}
	} else {
		b, err := readZipBytes(req.Body)
		if err != nil {
			return nil, err
		}
		in = service.ProbeSkillInput{
			Scope:     enumStr(req.Params.Scope),
			ProjectID: deref(req.Params.ProjectId),
			Zip:       b,
		}
	}
	res, err := a.Capabilities.ProbeSkillSource(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.ProbeSkillSource200JSONResponse{
		Source: gen.ProbeSkillSourceMeta{
			Type:   gen.ProbeSkillSourceMetaType(res.Source.Type),
			Url:    optStr(res.Source.URL),
			Ref:    optStr(res.Source.Ref),
			Commit: optStr(res.Source.Commit),
			Path:   optStr(res.Source.Path),
			Sha256: optStr(res.Source.Sha256),
		},
		Candidates: mapSlice(res.Candidates, func(c service.ProbeSkillCandidateView) gen.ProbeSkillCandidate {
			out := gen.ProbeSkillCandidate{
				Path:             c.Path,
				Name:             c.Name,
				SuggestedName:    c.SuggestedName,
				Description:      c.Description,
				FrontmatterError: optStr(c.FrontmatterError),
				InstalledId:      optStr(c.InstalledID),
				ScanStatus:       optEnum[gen.SkillScanStatus](c.ScanStatus),
				ScanReport:       skillScanReportDTO(c.ScanReport),
			}
			if c.Conflict {
				v := true
				out.Conflict = &v
			}
			return out
		}),
		Truncated: res.Truncated,
	}, nil
}

const maxImportMetaBytes = 64 << 10

func readImportMultipart(mr *multipart.Reader) (service.BatchImportSkillsInput, error) {
	if mr == nil {
		return service.BatchImportSkillsInput{}, errInvalidBody
	}
	var zipBytes []byte
	var metaBytes []byte
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			return service.BatchImportSkillsInput{}, errs.New(errs.CodePayloadTooLarge, "request body too large").WithDetails(map[string]any{"limit_bytes": tooLarge.Limit})
		}
		if err != nil {
			return service.BatchImportSkillsInput{}, errs.New(errs.CodeInvalidArgument, "invalid multipart request")
		}
		switch part.FormName() {
		case "file":
			b, rerr := readZipBytes(part)
			_ = part.Close()
			if rerr != nil {
				return service.BatchImportSkillsInput{}, rerr
			}
			zipBytes = b
		case "meta":
			b, rerr := io.ReadAll(io.LimitReader(part, maxImportMetaBytes+1))
			_ = part.Close()
			if tooLarge := (*http.MaxBytesError)(nil); errors.As(rerr, &tooLarge) {
				return service.BatchImportSkillsInput{}, errs.New(errs.CodePayloadTooLarge, "request body too large").WithDetails(map[string]any{"limit_bytes": tooLarge.Limit})
			}
			if rerr != nil {
				return service.BatchImportSkillsInput{}, rerr
			}
			if len(b) > maxImportMetaBytes {
				return service.BatchImportSkillsInput{}, errs.New(errs.CodeInvalidArgument, "meta part exceeds 64 KiB limit")
			}
			metaBytes = b
		default:
			_ = part.Close()
		}
	}
	if len(zipBytes) == 0 {
		return service.BatchImportSkillsInput{}, errs.New(errs.CodeInvalidArgument, "file part is required")
	}
	if len(metaBytes) == 0 {
		return service.BatchImportSkillsInput{}, errs.New(errs.CodeInvalidArgument, "meta part is required")
	}
	var meta struct {
		Scope            gen.ImportSkillsRequestScope `json:"scope"`
		ProjectID        *string                      `json:"project_id"`
		Mode             *gen.CapabilityMode          `json:"mode"`
		ApplicableAgents *[]gen.AgentKind             `json:"applicable_agents"`
		ExpectedSha256   *string                      `json:"expected_sha256"`
		Items            *[]gen.ImportSkillItemInput  `json:"items"`
	}
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return service.BatchImportSkillsInput{}, errs.New(errs.CodeInvalidArgument, "meta part must be valid JSON")
	}
	var items []service.ImportSkillItemInput
	if meta.Items != nil {
		items = mapSlice(*meta.Items, func(it gen.ImportSkillItemInput) service.ImportSkillItemInput {
			return service.ImportSkillItemInput{Path: it.Path, Name: it.Name, Description: deref(it.Description)}
		})
	}
	return service.BatchImportSkillsInput{
		Scope:          string(meta.Scope),
		ProjectID:      deref(meta.ProjectID),
		Mode:           enumStr(meta.Mode),
		Agents:         strsPtr(meta.ApplicableAgents),
		Zip:            zipBytes,
		ExpectedSha256: deref(meta.ExpectedSha256),
		Items:          items,
	}, nil
}

func (a *API) BatchImportSkills(ctx context.Context, req gen.BatchImportSkillsRequestObject) (gen.BatchImportSkillsResponseObject, error) {
	var in service.BatchImportSkillsInput
	var err error
	if req.JSONBody != nil {
		b := req.JSONBody
		in = service.BatchImportSkillsInput{
			Scope:     string(b.Scope),
			ProjectID: deref(b.ProjectId),
			Mode:      enumStr(b.Mode),
			Agents:    strsPtr(b.ApplicableAgents),
			Git: &service.ImportSkillsGitSourceInput{
				URL:      b.Source.Url,
				Ref:      deref(b.Source.Ref),
				Commit:   b.Source.Commit,
				SecretID: deref(b.Source.SecretId),
			},
			Items: mapSlice(b.Items, func(it gen.ImportSkillItemInput) service.ImportSkillItemInput {
				return service.ImportSkillItemInput{Path: it.Path, Name: it.Name, Description: deref(it.Description)}
			}),
		}
	} else {
		in, err = readImportMultipart(req.MultipartBody)
		if err != nil {
			return nil, err
		}
	}
	results, err := a.Capabilities.BatchImportSkills(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.BatchImportSkills200JSONResponse{
		Items: mapSlice(results, func(r service.ImportSkillItemResult) gen.ImportSkillItemResult {
			return gen.ImportSkillItemResult{
				Path:      r.Path,
				Name:      r.Name,
				Status:    gen.ImportSkillItemResultStatus(r.Status),
				SkillId:   optStr(r.SkillID),
				VersionId: optStr(r.VersionID),
				Error:     optStr(r.Error),
			}
		}),
	}, nil
}

func (a *API) GetSkill(ctx context.Context, req gen.GetSkillRequestObject) (gen.GetSkillResponseObject, error) {
	v, err := a.Capabilities.GetSkill(ctx, req.Skill)
	if err != nil {
		return nil, err
	}
	return gen.GetSkill200JSONResponse(skillDTO(v)), nil
}

func (a *API) UpdateSkill(ctx context.Context, req gen.UpdateSkillRequestObject) (gen.UpdateSkillResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateSkillRequest) (service.SkillView, error) {
		return a.Capabilities.UpdateSkill(ctx, req.Skill, service.SkillInput{
			Description: b.Description, Agents: strsPtr(b.ApplicableAgents), Status: strPtr(b.Status),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSkill200JSONResponse(skillDTO(v)), nil
}

func (a *API) DeleteSkill(ctx context.Context, req gen.DeleteSkillRequestObject) (gen.DeleteSkillResponseObject, error) {
	if err := a.Capabilities.DeleteSkill(ctx, req.Skill); err != nil {
		return nil, err
	}
	return gen.DeleteSkill204Response{}, nil
}

func skillVersionDTO(v service.SkillVersionView) gen.SkillVersion {
	return gen.SkillVersion{
		Id: v.ID, Version: int(v.Version), Sha256: v.Sha256, SizeBytes: v.SizeBytes, Source: packageSourceDTO(v.Source),
		GitCommit: v.GitCommit, ScanStatus: optEnum[gen.SkillScanStatus](v.ScanStatus), ScanReport: skillScanReportDTO(v.ScanReport),
		CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt,
	}
}

func (a *API) ListSkillVersions(ctx context.Context, req gen.ListSkillVersionsRequestObject) (gen.ListSkillVersionsResponseObject, error) {
	vs, err := a.Capabilities.ListSkillVersions(ctx, req.Skill)
	if err != nil {
		return nil, err
	}
	return gen.ListSkillVersions200JSONResponse{Items: mapSlice(vs, skillVersionDTO)}, nil
}

func (a *API) CreateSkillVersion(ctx context.Context, req gen.CreateSkillVersionRequestObject) (gen.CreateSkillVersionResponseObject, error) {
	in, err := readPackage(req.Body, req.JSONBody)
	if err != nil {
		return nil, err
	}
	v, err := a.Capabilities.CreateSkillVersion(ctx, req.Skill, in)
	if err != nil {
		return nil, err
	}
	return gen.CreateSkillVersion201JSONResponse(skillVersionDTO(v)), nil
}

func mcpDTO(v service.McpView) (gen.McpServer, error) {
	stdio, err := remarshalPtr[gen.McpStdio](v.Config.Stdio)
	if err != nil {
		return gen.McpServer{}, err
	}
	remote, err := remarshalPtr[gen.McpRemote](v.Config.Remote)
	if err != nil {
		return gen.McpServer{}, err
	}
	out := gen.McpServer{
		Id: v.ID, Scope: gen.McpServerScope(v.Scope), ProjectId: optStr(v.ProjectID), Name: v.Name, Description: v.Description,
		Kind: gen.McpServerKind(v.Kind), ApplicableAgents: typed[gen.AgentKind](v.ApplicableAgents), Status: gen.McpServerStatus(v.Status),
		Mode: gen.McpServerMode(v.Mode), ConfigVersion: int(v.ConfigVersion), CreatedBy: v.CreatedBy,
		UncoveredDomains: optNonNilSlice(v.UncoveredDomains), Stdio: stdio, Remote: remote,
		DisabledTools: optSliceClone(v.Config.DisabledTools),
		ScanStatus:    optEnum[gen.SkillScanStatus](v.ScanStatus),
		ScanReport:    skillScanReportDTO(v.ScanReport),
		CreatedAt:     v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
	if v.Config.Remote != nil {
		out.DeliveryMode = ptr(gen.McpServerDeliveryMode(v.Config.Remote.EffectiveDeliveryMode()))
	}
	return out, nil
}

func mcpConfigIn(stdio *gen.McpStdio, remote *gen.McpRemote) (*domain.MCPStdio, *domain.MCPRemote, error) {
	s, err := remarshalPtr[domain.MCPStdio](stdio)
	if err != nil {
		return nil, nil, err
	}
	r, err := remarshalPtr[domain.MCPRemote](remote)
	return s, r, err
}

func mcpResp(v service.McpView, err error) (gen.McpServer, error) {
	if err != nil {
		return gen.McpServer{}, err
	}
	return mcpDTO(v)
}

func (a *API) ListMcpServers(ctx context.Context, req gen.ListMcpServersRequestObject) (gen.ListMcpServersResponseObject, error) {
	vs, err := a.Capabilities.ListMcpServers(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	items, err := mapSliceErr(vs, mcpDTO)
	if err != nil {
		return nil, err
	}
	return gen.ListMcpServers200JSONResponse{Items: items}, nil
}

func (a *API) CreateMcpServer(ctx context.Context, req gen.CreateMcpServerRequestObject) (gen.CreateMcpServerResponseObject, error) {
	d, err := requireBody(req.Body, func(b *gen.CreateMcpServerRequest) (gen.McpServer, error) {
		stdio, remote, err := mcpConfigIn(b.Stdio, b.Remote)
		if err != nil {
			return gen.McpServer{}, err
		}
		return mcpResp(a.Capabilities.CreateMcpServer(ctx, service.McpInput{
			Scope: string(b.Scope), ProjectID: deref(b.ProjectId), Name: b.Name, Kind: string(b.Kind), Mode: enumStr(b.Mode),
			Description: b.Description, Agents: strsPtr(b.ApplicableAgents), Stdio: stdio, Remote: remote,
			DisabledTools: b.DisabledTools, DeliveryMode: strPtr(b.DeliveryMode),
		}))
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateMcpServer201JSONResponse(d), nil
}

func (a *API) GetMcpServer(ctx context.Context, req gen.GetMcpServerRequestObject) (gen.GetMcpServerResponseObject, error) {
	d, err := mcpResp(a.Capabilities.GetMcpServer(ctx, req.McpServer))
	if err != nil {
		return nil, err
	}
	return gen.GetMcpServer200JSONResponse(d), nil
}

func (a *API) UpdateMcpServer(ctx context.Context, req gen.UpdateMcpServerRequestObject) (gen.UpdateMcpServerResponseObject, error) {
	d, err := requireBody(req.Body, func(b *gen.UpdateMcpServerRequest) (gen.McpServer, error) {
		stdio, remote, err := mcpConfigIn(b.Stdio, b.Remote)
		if err != nil {
			return gen.McpServer{}, err
		}
		return mcpResp(a.Capabilities.UpdateMcpServer(ctx, req.McpServer, service.McpInput{
			Description: b.Description, Agents: strsPtr(b.ApplicableAgents), Status: strPtr(b.Status),
			Stdio: stdio, Remote: remote, DisabledTools: b.DisabledTools, ExpectedConfigVersion: b.ExpectedConfigVersion, DeliveryMode: strPtr(b.DeliveryMode),
		}))
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateMcpServer200JSONResponse(d), nil
}

// 独立端点确保旧版控制面直接 404，避免静默忽略配置版本乐观锁。
func (a *API) UpdateMcpServerConfig(ctx context.Context, req gen.UpdateMcpServerConfigRequestObject) (gen.UpdateMcpServerConfigResponseObject, error) {
	d, err := requireBody(req.Body, func(b *gen.UpdateMcpServerConfigRequest) (gen.McpServer, error) {
		stdio, remote, err := mcpConfigIn(b.Stdio, b.Remote)
		if err != nil {
			return gen.McpServer{}, err
		}
		return mcpResp(a.Capabilities.UpdateMcpServerConfig(ctx, req.McpServer, service.McpInput{
			Description: b.Description, Agents: strsPtr(b.ApplicableAgents), Status: strPtr(b.Status),
			Stdio: stdio, Remote: remote, DisabledTools: b.DisabledTools, ExpectedConfigVersion: ptr(b.ExpectedConfigVersion), DeliveryMode: strPtr(b.DeliveryMode),
		}))
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateMcpServerConfig200JSONResponse(d), nil
}

// 独立端点确保旧版控制面 404，避免降级创建为直连 MCP。
func (a *API) CreateGatewayMcpServer(ctx context.Context, req gen.CreateGatewayMcpServerRequestObject) (gen.CreateGatewayMcpServerResponseObject, error) {
	d, err := requireBody(req.Body, func(b *gen.CreateGatewayMcpServerRequest) (gen.McpServer, error) {
		remote, err := recast[domain.MCPRemote](b.Remote)
		if err != nil {
			return gen.McpServer{}, err
		}
		return mcpResp(a.Capabilities.CreateGatewayMcpServer(ctx, service.McpInput{
			Scope: string(b.Scope), ProjectID: deref(b.ProjectId), Name: b.Name, Kind: "remote", Mode: enumStr(b.Mode),
			Description: b.Description, Agents: strsPtr(b.ApplicableAgents), Remote: &remote, DisabledTools: b.DisabledTools,
		}))
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateGatewayMcpServer201JSONResponse(d), nil
}

// 独立端点确保旧版控制面 404，避免静默忽略 Gateway 代理模式切换。
func (a *API) UpdateGatewayMcpServer(ctx context.Context, req gen.UpdateGatewayMcpServerRequestObject) (gen.UpdateGatewayMcpServerResponseObject, error) {
	d, err := requireBody(req.Body, func(b *gen.UpdateGatewayMcpServerRequest) (gen.McpServer, error) {
		remote, err := recast[domain.MCPRemote](b.Remote)
		if err != nil {
			return gen.McpServer{}, err
		}
		return mcpResp(a.Capabilities.UpdateGatewayMcpServer(ctx, req.McpServer, service.McpInput{
			Description: b.Description, Agents: strsPtr(b.ApplicableAgents), Status: strPtr(b.Status),
			Remote: &remote, DisabledTools: b.DisabledTools, ExpectedConfigVersion: b.ExpectedConfigVersion,
		}))
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateGatewayMcpServer200JSONResponse(d), nil
}

func (a *API) DeleteMcpServer(ctx context.Context, req gen.DeleteMcpServerRequestObject) (gen.DeleteMcpServerResponseObject, error) {
	if err := a.Capabilities.DeleteMcpServer(ctx, req.McpServer); err != nil {
		return nil, err
	}
	return gen.DeleteMcpServer204Response{}, nil
}

func (a *API) TestMcpServer(ctx context.Context, req gen.TestMcpServerRequestObject) (gen.TestMcpServerResponseObject, error) {
	res, err := a.Capabilities.TestMcpServer(ctx, req.McpServer)
	if err != nil {
		return nil, err
	}
	var tools *[]gen.McpServerTool
	if len(res.Tools) > 0 {
		list := make([]gen.McpServerTool, len(res.Tools))
		for i, t := range res.Tools {
			list[i] = gen.McpServerTool{
				Name:        t.Name,
				Description: optStr(t.Description),
			}
		}
		tools = &list
	}
	var toolsTrunc *bool
	if res.ToolsTruncated {
		toolsTrunc = ptr(true)
	}
	return gen.TestMcpServer200JSONResponse{
		Ok: res.OK, Transport: gen.McpServerTestResultTransport(res.Transport), LatencyMs: res.LatencyMS, CheckedAt: res.CheckedAt,
		ErrorClass: optEnum[gen.McpServerTestResultErrorClass](res.ErrorClass), StatusCode: optPos(res.StatusCode),
		Tools: tools, ToolsTruncated: toolsTrunc,
	}, nil
}

func mcpProxyRequestListDTO(page service.MCPProxyRequestPage) gen.McpProxyRequestList {
	return gen.McpProxyRequestList{
		Items: mapSlice(page.Items, func(it service.MCPProxyRequestView) gen.McpProxyRequest {
			return gen.McpProxyRequest{
				Id: it.ID, ProjectId: it.ProjectID, UserId: it.UserID, InstanceId: it.InstanceID,
				McpServerId: it.MCPServerID, McpServerName: it.MCPServerName,
				Transport: gen.McpProxyRequestTransport(it.Transport), Method: gen.McpProxyRequestMethod(it.Method),
				Status: gen.McpProxyRequestStatus(it.Status), ErrorClass: optStr(it.ErrorClass),
				StatusCode: int(it.StatusCode), LatencyMs: it.LatencyMS, BytesIn: it.BytesIn, BytesOut: it.BytesOut, OccurredAt: it.OccurredAt,
			}
		}),
		NextPageToken: optStr(page.NextPageToken),
	}
}

func (a *API) ListMcpServerRequests(ctx context.Context, req gen.ListMcpServerRequestsRequestObject) (gen.ListMcpServerRequestsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Capabilities.ListMcpServerRequests(ctx, req.McpServer, service.MCPProxyRequestQuery{
		Status: enumStr(req.Params.Status), PageSize: size, PageToken: token,
	})
	if err != nil {
		return nil, err
	}
	return gen.ListMcpServerRequests200JSONResponse(mcpProxyRequestListDTO(page)), nil
}

func (a *API) ListMcpProxyRequests(ctx context.Context, req gen.ListMcpProxyRequestsRequestObject) (gen.ListMcpProxyRequestsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Capabilities.ListMcpProxyRequests(ctx, service.MCPProxyRequestQuery{
		MCPServerID: deref(req.Params.McpServerId), ProjectID: deref(req.Params.ProjectId),
		Status: enumStr(req.Params.Status), PageSize: size, PageToken: token,
	})
	if err != nil {
		return nil, err
	}
	return gen.ListMcpProxyRequests200JSONResponse(mcpProxyRequestListDTO(page)), nil
}

func pluginDTO(v service.PluginView) gen.AgentPlugin {
	return gen.AgentPlugin{
		Id: v.ID, Name: v.Name, Description: v.Description, Agent: gen.AgentPluginAgent(v.Agent), Status: gen.AgentPluginStatus(v.Status),
		Mode: gen.AgentPluginMode(v.Mode), CurrentVersion: int(v.CurrentVersion),
		SecretRefs: mapSlice(v.SecretRefs, func(r service.PluginSecretRef) gen.PluginSecretRef {
			return gen.PluginSecretRef{EnvName: r.EnvName, SecretId: r.SecretID}
		}),
		CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
}

func pluginVersionDTO(v service.PluginVersionView) (gen.AgentPluginVersion, error) {
	manifest, err := recast[gen.PluginManifest](v.Manifest)
	if err != nil {
		return gen.AgentPluginVersion{}, err
	}
	out := gen.AgentPluginVersion{
		Id: v.ID, Version: int(v.Version), Sha256: v.Sha256, SizeBytes: v.SizeBytes, Source: packageSourceDTO(v.Source), GitCommit: v.GitCommit,
		Manifest: manifest, Approved: v.ApprovedAt != nil, CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt,
		UncoveredDomains: optNonNilSlice(v.UncoveredDomains),
	}
	if v.ApprovedAt != nil {
		out.ApprovedAt, out.ApprovedBy = v.ApprovedAt, optStr(v.ApprovedBy)
	}
	return out, nil
}

func (a *API) ListAgentPlugins(ctx context.Context, req gen.ListAgentPluginsRequestObject) (gen.ListAgentPluginsResponseObject, error) {
	vs, err := a.Capabilities.ListAgentPlugins(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListAgentPlugins200JSONResponse{Items: mapSlice(vs, pluginDTO)}, nil
}

func (a *API) CreateAgentPlugin(ctx context.Context, req gen.CreateAgentPluginRequestObject) (gen.CreateAgentPluginResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateAgentPluginRequest) (service.PluginView, error) {
		return a.Capabilities.CreateAgentPlugin(ctx, service.PluginInput{
			Name: b.Name, Agent: string(b.Agent), Mode: enumStr(b.Mode), Description: b.Description,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateAgentPlugin201JSONResponse(pluginDTO(v)), nil
}

func (a *API) GetAgentPlugin(ctx context.Context, req gen.GetAgentPluginRequestObject) (gen.GetAgentPluginResponseObject, error) {
	v, err := a.Capabilities.GetAgentPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.GetAgentPlugin200JSONResponse(pluginDTO(v)), nil
}

func (a *API) UpdateAgentPlugin(ctx context.Context, req gen.UpdateAgentPluginRequestObject) (gen.UpdateAgentPluginResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateAgentPluginRequest) (service.PluginView, error) {
		in := service.PluginInput{Description: b.Description, Status: strPtr(b.Status)}
		if b.SecretRefs != nil {
			refs := mapSlice(*b.SecretRefs, func(r gen.PluginSecretRef) service.PluginSecretRef {
				return service.PluginSecretRef{EnvName: r.EnvName, SecretID: r.SecretId}
			})
			in.SecretRefs = &refs
		}
		return a.Capabilities.UpdateAgentPlugin(ctx, req.Plugin, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateAgentPlugin200JSONResponse(pluginDTO(v)), nil
}

func (a *API) DeleteAgentPlugin(ctx context.Context, req gen.DeleteAgentPluginRequestObject) (gen.DeleteAgentPluginResponseObject, error) {
	if err := a.Capabilities.DeleteAgentPlugin(ctx, req.Plugin); err != nil {
		return nil, err
	}
	return gen.DeleteAgentPlugin204Response{}, nil
}

func (a *API) ListAgentPluginVersions(ctx context.Context, req gen.ListAgentPluginVersionsRequestObject) (gen.ListAgentPluginVersionsResponseObject, error) {
	vs, err := a.Capabilities.ListAgentPluginVersions(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	items, err := mapSliceErr(vs, pluginVersionDTO)
	if err != nil {
		return nil, err
	}
	return gen.ListAgentPluginVersions200JSONResponse{Items: items}, nil
}

func (a *API) CreateAgentPluginVersion(ctx context.Context, req gen.CreateAgentPluginVersionRequestObject) (gen.CreateAgentPluginVersionResponseObject, error) {
	in, err := readPackage(req.Body, req.JSONBody)
	if err != nil {
		return nil, err
	}
	v, err := a.Capabilities.CreateAgentPluginVersion(ctx, req.Plugin, in)
	if err != nil {
		return nil, err
	}
	d, err := pluginVersionDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.CreateAgentPluginVersion201JSONResponse(d), nil
}

func (a *API) ApproveAgentPluginVersion(ctx context.Context, req gen.ApproveAgentPluginVersionRequestObject) (gen.ApproveAgentPluginVersionResponseObject, error) {
	var allow []string
	if req.Body != nil && req.Body.AllowDomains != nil {
		allow = *req.Body.AllowDomains
	}
	v, err := a.Capabilities.ApproveAgentPluginVersion(ctx, req.Plugin, req.Version, allow)
	if err != nil {
		return nil, err
	}
	return gen.ApproveAgentPluginVersion200JSONResponse(pluginDTO(v)), nil
}

func assignmentDTO(v service.AssignmentView) gen.CapabilityAssignment {
	return gen.CapabilityAssignment{
		CapabilityType: gen.CapabilityType(v.Type), CapabilityId: v.ID, Name: v.Name, Scope: gen.CapabilityAssignmentScope(v.Scope),
		TenantMode: v.TenantMode, ProjectMode: v.ProjectMode, Mode: gen.CapabilityAssignmentMode(v.Mode),
	}
}

func (a *API) ListCapabilityAssignments(ctx context.Context, req gen.ListCapabilityAssignmentsRequestObject) (gen.ListCapabilityAssignmentsResponseObject, error) {
	vs, err := a.Capabilities.ListAssignments(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListCapabilityAssignments200JSONResponse{Items: mapSlice(vs, assignmentDTO)}, nil
}

func (a *API) SetCapabilityAssignment(ctx context.Context, req gen.SetCapabilityAssignmentRequestObject) (gen.SetCapabilityAssignmentResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.SetCapabilityAssignmentRequest) (service.AssignmentView, error) {
		return a.Capabilities.SetAssignment(ctx, service.AssignmentInput{
			ProjectID: deref(b.ProjectId), Type: string(b.CapabilityType), ID: b.CapabilityId, Mode: string(b.Mode),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.SetCapabilityAssignment200JSONResponse(assignmentDTO(v)), nil
}

func instanceCapabilitiesDTO(l service.InstanceCapabilityList) gen.InstanceCapabilityList {
	return gen.InstanceCapabilityList{
		Items: mapSlice(l.Items, func(v service.InstanceCapability) gen.InstanceCapability {
			return gen.InstanceCapability{
				CapabilityType: gen.CapabilityType(v.Type), CapabilityId: v.ID, Name: v.Name, Source: gen.InstanceCapabilitySource(v.Source),
				Mode: gen.CapabilityMode(v.Mode), Enabled: v.Enabled, MemberSet: v.MemberSet, Version: int(v.Version),
			}
		}),
		ManagedOnly: l.ManagedOnly,
	}
}

func (a *API) ListInstanceCapabilities(ctx context.Context, req gen.ListInstanceCapabilitiesRequestObject) (gen.ListInstanceCapabilitiesResponseObject, error) {
	vs, err := a.Capabilities.ListInstance(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.ListInstanceCapabilities200JSONResponse(instanceCapabilitiesDTO(vs)), nil
}

func (a *API) SetInstanceCapabilities(ctx context.Context, req gen.SetInstanceCapabilitiesRequestObject) (gen.SetInstanceCapabilitiesResponseObject, error) {
	vs, err := requireBody(req.Body, func(b *gen.SetInstanceCapabilitiesRequest) (service.InstanceCapabilityList, error) {
		toggles := make([]service.InstanceToggle, len(b.Items))
		for i, it := range b.Items {
			toggles[i] = service.InstanceToggle{Type: string(it.CapabilityType), ID: it.CapabilityId, Enabled: it.Enabled}
		}
		return a.Capabilities.SetInstance(ctx, req.Instance, toggles)
	})
	if err != nil {
		return nil, err
	}
	return gen.SetInstanceCapabilities200JSONResponse(instanceCapabilitiesDTO(vs)), nil
}

func egressDTO(items []service.CapabilityEgress) gen.CapabilityEgressList {
	return gen.CapabilityEgressList{
		Items: mapSlice(items, func(it service.CapabilityEgress) gen.CapabilityEgress {
			return gen.CapabilityEgress{Domain: it.Domain, Port: it.Port, Status: gen.CapabilityEgressStatus(it.Status), RequestId: it.RequestID}
		}),
	}
}

func (a *API) GetMcpServerEgress(ctx context.Context, req gen.GetMcpServerEgressRequestObject) (gen.GetMcpServerEgressResponseObject, error) {
	items, err := a.Capabilities.McpEgress(ctx, req.McpServer)
	if err != nil {
		return nil, err
	}
	return gen.GetMcpServerEgress200JSONResponse(egressDTO(items)), nil
}

func (a *API) AllowMcpServerEgress(ctx context.Context, req gen.AllowMcpServerEgressRequestObject) (gen.AllowMcpServerEgressResponseObject, error) {
	items, err := requireBody(req.Body, func(b *gen.AllowCapabilityEgressRequest) ([]service.CapabilityEgress, error) {
		return a.Capabilities.AllowMcpEgress(ctx, req.McpServer, deref(b.Domains))
	})
	if err != nil {
		return nil, err
	}
	return gen.AllowMcpServerEgress200JSONResponse(egressDTO(items)), nil
}

func (a *API) GetAgentPluginEgress(ctx context.Context, req gen.GetAgentPluginEgressRequestObject) (gen.GetAgentPluginEgressResponseObject, error) {
	items, err := a.Capabilities.PluginEgress(ctx, req.Plugin, deref(req.Params.VersionId))
	if err != nil {
		return nil, err
	}
	return gen.GetAgentPluginEgress200JSONResponse(egressDTO(items)), nil
}

func (a *API) AllowAgentPluginEgress(ctx context.Context, req gen.AllowAgentPluginEgressRequestObject) (gen.AllowAgentPluginEgressResponseObject, error) {
	items, err := requireBody(req.Body, func(b *gen.AllowAgentPluginEgressJSONRequestBody) ([]service.CapabilityEgress, error) {
		return a.Capabilities.AllowPluginEgress(ctx, req.Plugin, deref(b.VersionId), deref(b.Domains))
	})
	if err != nil {
		return nil, err
	}
	return gen.AllowAgentPluginEgress200JSONResponse(egressDTO(items)), nil
}
