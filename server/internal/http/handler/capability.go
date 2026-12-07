package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// CapabilityService 是 Skill、MCP 与 Agent 插件接口依赖的用例（M1b S1）。
type CapabilityService interface {
	ListSkills(ctx context.Context, projectID string) ([]service.SkillView, error)
	CreateSkill(ctx context.Context, in service.SkillInput) (service.SkillView, error)
	GetSkill(ctx context.Context, id string) (service.SkillView, error)
	UpdateSkill(ctx context.Context, id string, in service.SkillInput) (service.SkillView, error)
	DeleteSkill(ctx context.Context, id string) error
	ListSkillVersions(ctx context.Context, id string) ([]service.SkillVersionView, error)
	CreateSkillVersion(ctx context.Context, id string, in service.PackageInput) (service.SkillVersionView, error)

	ListMcpServers(ctx context.Context, projectID string) ([]service.McpView, error)
	CreateMcpServer(ctx context.Context, in service.McpInput) (service.McpView, error)
	CreateGatewayMcpServer(ctx context.Context, in service.McpInput) (service.McpView, error)
	GetMcpServer(ctx context.Context, id string) (service.McpView, error)
	UpdateMcpServer(ctx context.Context, id string, in service.McpInput) (service.McpView, error)
	UpdateMcpServerConfig(ctx context.Context, id string, in service.McpInput) (service.McpView, error)
	UpdateGatewayMcpServer(ctx context.Context, id string, in service.McpInput) (service.McpView, error)
	DeleteMcpServer(ctx context.Context, id string) error
	TestMcpServer(ctx context.Context, id string) (gateway.MCPProbeResult, error)
	ListMcpServerRequests(ctx context.Context, mcpID string, query service.MCPProxyRequestQuery) (service.MCPProxyRequestPage, error)
	ListMcpProxyRequests(ctx context.Context, query service.MCPProxyRequestQuery) (service.MCPProxyRequestPage, error)

	ListAgentPlugins(ctx context.Context, projectID string) ([]service.PluginView, error)
	CreateAgentPlugin(ctx context.Context, in service.PluginInput) (service.PluginView, error)
	GetAgentPlugin(ctx context.Context, id string) (service.PluginView, error)
	UpdateAgentPlugin(ctx context.Context, id string, in service.PluginInput) (service.PluginView, error)
	DeleteAgentPlugin(ctx context.Context, id string) error
	ListAgentPluginVersions(ctx context.Context, id string) ([]service.PluginVersionView, error)
	CreateAgentPluginVersion(ctx context.Context, id string, in service.PackageInput) (service.PluginVersionView, error)
	ApproveAgentPluginVersion(ctx context.Context, pluginID, versionID string, allowDomains []string) (service.PluginView, error)
	McpEgress(ctx context.Context, id string) ([]service.CapabilityEgress, error)
	AllowMcpEgress(ctx context.Context, id string, domains []string) ([]service.CapabilityEgress, error)
	PluginEgress(ctx context.Context, id, versionID string) ([]service.CapabilityEgress, error)
	AllowPluginEgress(ctx context.Context, id, versionID string, domains []string) ([]service.CapabilityEgress, error)

	ListAssignments(ctx context.Context, projectID string) ([]service.AssignmentView, error)
	SetAssignment(ctx context.Context, in service.AssignmentInput) (service.AssignmentView, error)
	ListInstance(ctx context.Context, instanceID string) (service.InstanceCapabilityList, error)
	SetInstance(ctx context.Context, instanceID string, toggles []service.InstanceToggle) (service.InstanceCapabilityList, error)
}

// recast 在结构相同（JSON 字段一致）的生成类型与领域类型之间转换。
func recast[T any](v any) (T, error) {
	var out T
	b, err := json.Marshal(v)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(b, &out)
	return out, err
}

func agentStrings(in *[]gen.AgentKind) *[]string {
	if in == nil {
		return nil
	}
	out := make([]string, 0, len(*in))
	for _, a := range *in {
		out = append(out, string(a))
	}
	return &out
}

func agentKinds(in []string) []gen.AgentKind {
	out := make([]gen.AgentKind, 0, len(in))
	for _, a := range in {
		out = append(out, gen.AgentKind(a))
	}
	return out
}

func strPtr[T ~string](v *T) *string {
	if v == nil {
		return nil
	}
	s := string(*v)
	return &s
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// readPackage 把上传的 zip（Body）或 Git 来源（JSONBody）转换为 service.PackageInput。
func readPackage(zipBody io.Reader, git *gen.GitPackageSource) (service.PackageInput, error) {
	if git != nil {
		return service.PackageInput{Git: &service.GitPackageInput{
			URL: git.Url, Ref: deref(git.Ref), Commit: deref(git.Commit), Path: deref(git.Path), Plugin: deref(git.Plugin),
			SecretID: deref(git.SecretId),
		}}, nil
	}
	if zipBody == nil {
		return service.PackageInput{}, errInvalidBody
	}
	b, err := io.ReadAll(io.LimitReader(zipBody, capability.MaxPackageBytes+1))
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		return service.PackageInput{}, errs.New(errs.CodePayloadTooLarge, "request body too large").WithDetails(map[string]any{"limit_bytes": tooLarge.Limit})
	}
	if err != nil {
		return service.PackageInput{}, err
	}
	if len(b) > capability.MaxPackageBytes {
		return service.PackageInput{}, errs.New(errs.CodePayloadTooLarge, "package too large").WithDetails(map[string]any{"limit_bytes": capability.MaxPackageBytes})
	}
	return service.PackageInput{Zip: b}, nil
}

func packageSourceDTO(s service.PackageSourceView) gen.PackageSource {
	return gen.PackageSource{
		Type: gen.PackageSourceType(s.Type), Url: optional(s.URL), Ref: optional(s.Ref), Commit: optional(s.Commit),
		Path: optional(s.Path), Plugin: optional(s.Plugin),
	}
}

// Skill

func skillDTO(v service.SkillView) gen.Skill {
	return gen.Skill{
		Id: v.ID, Scope: gen.SkillScope(v.Scope), ProjectId: optional(v.ProjectID), Name: v.Name, Description: v.Description,
		ApplicableAgents: agentKinds(v.ApplicableAgents), Status: gen.SkillStatus(v.Status), Mode: gen.SkillMode(v.Mode),
		CurrentVersion: int(v.CurrentVersion), CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
}

// ListSkills 返回 Skill。
func (a *API) ListSkills(ctx context.Context, req gen.ListSkillsRequestObject) (gen.ListSkillsResponseObject, error) {
	vs, err := a.Capabilities.ListSkills(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	resp := gen.ListSkills200JSONResponse{Items: make([]gen.Skill, 0, len(vs))}
	for _, v := range vs {
		resp.Items = append(resp.Items, skillDTO(v))
	}
	return resp, nil
}

// CreateSkill 新建 Skill。
func (a *API) CreateSkill(ctx context.Context, req gen.CreateSkillRequestObject) (gen.CreateSkillResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.Capabilities.CreateSkill(ctx, service.SkillInput{
		Scope: string(b.Scope), ProjectID: deref(b.ProjectId), Name: b.Name, Mode: deref(strPtr(b.Mode)),
		Description: b.Description, Agents: agentStrings(b.ApplicableAgents),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateSkill201JSONResponse(skillDTO(v)), nil
}

// GetSkill 返回 Skill。
func (a *API) GetSkill(ctx context.Context, req gen.GetSkillRequestObject) (gen.GetSkillResponseObject, error) {
	v, err := a.Capabilities.GetSkill(ctx, req.Skill)
	if err != nil {
		return nil, err
	}
	return gen.GetSkill200JSONResponse(skillDTO(v)), nil
}

// UpdateSkill 修改 Skill。
func (a *API) UpdateSkill(ctx context.Context, req gen.UpdateSkillRequestObject) (gen.UpdateSkillResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.Capabilities.UpdateSkill(ctx, req.Skill, service.SkillInput{
		Description: b.Description, Agents: agentStrings(b.ApplicableAgents), Status: strPtr(b.Status),
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSkill200JSONResponse(skillDTO(v)), nil
}

// DeleteSkill 删除 Skill。
func (a *API) DeleteSkill(ctx context.Context, req gen.DeleteSkillRequestObject) (gen.DeleteSkillResponseObject, error) {
	if err := a.Capabilities.DeleteSkill(ctx, req.Skill); err != nil {
		return nil, err
	}
	return gen.DeleteSkill204Response{}, nil
}

func skillVersionDTO(v service.SkillVersionView) gen.SkillVersion {
	return gen.SkillVersion{
		Id: v.ID, Version: int(v.Version), Sha256: v.Sha256, SizeBytes: v.SizeBytes, Source: packageSourceDTO(v.Source),
		GitCommit: v.GitCommit, CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt,
	}
}

// ListSkillVersions 返回 Skill 的版本。
func (a *API) ListSkillVersions(ctx context.Context, req gen.ListSkillVersionsRequestObject) (gen.ListSkillVersionsResponseObject, error) {
	vs, err := a.Capabilities.ListSkillVersions(ctx, req.Skill)
	if err != nil {
		return nil, err
	}
	resp := gen.ListSkillVersions200JSONResponse{Items: make([]gen.SkillVersion, 0, len(vs))}
	for _, v := range vs {
		resp.Items = append(resp.Items, skillVersionDTO(v))
	}
	return resp, nil
}

// CreateSkillVersion 上传或从 Git 登记 Skill 的新版本。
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

// MCP Server

func mcpDTO(v service.McpView) (gen.McpServer, error) {
	out := gen.McpServer{
		Id: v.ID, Scope: gen.McpServerScope(v.Scope), ProjectId: optional(v.ProjectID), Name: v.Name, Description: v.Description,
		Kind: gen.McpServerKind(v.Kind), ApplicableAgents: agentKinds(v.ApplicableAgents), Status: gen.McpServerStatus(v.Status),
		Mode: gen.McpServerMode(v.Mode), ConfigVersion: int(v.ConfigVersion), CreatedBy: v.CreatedBy,
		UncoveredDomains: optionalList(v.UncoveredDomains),
		CreatedAt:        v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
	if v.Config.Stdio != nil {
		s, err := recast[gen.McpStdio](v.Config.Stdio)
		if err != nil {
			return out, err
		}
		out.Stdio = &s
	}
	if v.Config.Remote != nil {
		r, err := recast[gen.McpRemote](v.Config.Remote)
		if err != nil {
			return out, err
		}
		out.Remote = &r
		dm := gen.McpServerDeliveryMode(v.Config.Remote.EffectiveDeliveryMode())
		out.DeliveryMode = &dm
	}
	return out, nil
}

func mcpConfigIn(stdio *gen.McpStdio, remote *gen.McpRemote) (*domain.MCPStdio, *domain.MCPRemote, error) {
	var s *domain.MCPStdio
	var r *domain.MCPRemote
	if stdio != nil {
		v, err := recast[domain.MCPStdio](stdio)
		if err != nil {
			return nil, nil, err
		}
		s = &v
	}
	if remote != nil {
		v, err := recast[domain.MCPRemote](remote)
		if err != nil {
			return nil, nil, err
		}
		r = &v
	}
	return s, r, nil
}

// ListMcpServers 返回 MCP Server。
func (a *API) ListMcpServers(ctx context.Context, req gen.ListMcpServersRequestObject) (gen.ListMcpServersResponseObject, error) {
	vs, err := a.Capabilities.ListMcpServers(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	resp := gen.ListMcpServers200JSONResponse{Items: make([]gen.McpServer, 0, len(vs))}
	for _, v := range vs {
		d, err := mcpDTO(v)
		if err != nil {
			return nil, err
		}
		resp.Items = append(resp.Items, d)
	}
	return resp, nil
}

// CreateMcpServer 新建 MCP Server。
func (a *API) CreateMcpServer(ctx context.Context, req gen.CreateMcpServerRequestObject) (gen.CreateMcpServerResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	stdio, remote, err := mcpConfigIn(b.Stdio, b.Remote)
	if err != nil {
		return nil, err
	}
	v, err := a.Capabilities.CreateMcpServer(ctx, service.McpInput{
		Scope: string(b.Scope), ProjectID: deref(b.ProjectId), Name: b.Name, Kind: string(b.Kind), Mode: deref(strPtr(b.Mode)),
		Description: b.Description, Agents: agentStrings(b.ApplicableAgents), Stdio: stdio, Remote: remote,
		DeliveryMode: strPtr(b.DeliveryMode),
	})
	if err != nil {
		return nil, err
	}
	d, err := mcpDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.CreateMcpServer201JSONResponse(d), nil
}

// GetMcpServer 返回 MCP Server。
func (a *API) GetMcpServer(ctx context.Context, req gen.GetMcpServerRequestObject) (gen.GetMcpServerResponseObject, error) {
	v, err := a.Capabilities.GetMcpServer(ctx, req.McpServer)
	if err != nil {
		return nil, err
	}
	d, err := mcpDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.GetMcpServer200JSONResponse(d), nil
}

// UpdateMcpServer 修改 MCP Server。
func (a *API) UpdateMcpServer(ctx context.Context, req gen.UpdateMcpServerRequestObject) (gen.UpdateMcpServerResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	stdio, remote, err := mcpConfigIn(b.Stdio, b.Remote)
	if err != nil {
		return nil, err
	}
	v, err := a.Capabilities.UpdateMcpServer(ctx, req.McpServer, service.McpInput{
		Description: b.Description, Agents: agentStrings(b.ApplicableAgents), Status: strPtr(b.Status),
		Stdio: stdio, Remote: remote, ExpectedConfigVersion: b.ExpectedConfigVersion, DeliveryMode: strPtr(b.DeliveryMode),
	})
	if err != nil {
		return nil, err
	}
	d, err := mcpDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.UpdateMcpServer200JSONResponse(d), nil
}

// UpdateMcpServerConfig 按配置版本乐观锁修改 MCP Server 配置（新增专用端点，旧版控制面直接 404，D-126）。
func (a *API) UpdateMcpServerConfig(ctx context.Context, req gen.UpdateMcpServerConfigRequestObject) (gen.UpdateMcpServerConfigResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	stdio, remote, err := mcpConfigIn(b.Stdio, b.Remote)
	if err != nil {
		return nil, err
	}
	ver := b.ExpectedConfigVersion
	v, err := a.Capabilities.UpdateMcpServerConfig(ctx, req.McpServer, service.McpInput{
		Description: b.Description, Agents: agentStrings(b.ApplicableAgents), Status: strPtr(b.Status),
		Stdio: stdio, Remote: remote, ExpectedConfigVersion: &ver, DeliveryMode: strPtr(b.DeliveryMode),
	})
	if err != nil {
		return nil, err
	}
	d, err := mcpDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.UpdateMcpServerConfig200JSONResponse(d), nil
}

// CreateGatewayMcpServer 创建经 Gateway 代理的远程 MCP Server（专用端点，旧版控制面返回 404，D-126）。
func (a *API) CreateGatewayMcpServer(ctx context.Context, req gen.CreateGatewayMcpServerRequestObject) (gen.CreateGatewayMcpServerResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	remote, err := recast[domain.MCPRemote](b.Remote)
	if err != nil {
		return nil, err
	}
	v, err := a.Capabilities.CreateGatewayMcpServer(ctx, service.McpInput{
		Scope: string(b.Scope), ProjectID: deref(b.ProjectId), Name: b.Name, Kind: "remote", Mode: deref(strPtr(b.Mode)),
		Description: b.Description, Agents: agentStrings(b.ApplicableAgents), Remote: &remote,
	})
	if err != nil {
		return nil, err
	}
	d, err := mcpDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.CreateGatewayMcpServer201JSONResponse(d), nil
}

// UpdateGatewayMcpServer 更新或切换已有远程 MCP Server 为 Gateway 代理模式（专用端点，旧版控制面返回 404，D-126）。
func (a *API) UpdateGatewayMcpServer(ctx context.Context, req gen.UpdateGatewayMcpServerRequestObject) (gen.UpdateGatewayMcpServerResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	remote, err := recast[domain.MCPRemote](b.Remote)
	if err != nil {
		return nil, err
	}
	v, err := a.Capabilities.UpdateGatewayMcpServer(ctx, req.McpServer, service.McpInput{
		Description: b.Description, Agents: agentStrings(b.ApplicableAgents), Status: strPtr(b.Status),
		Remote: &remote, ExpectedConfigVersion: b.ExpectedConfigVersion,
	})
	if err != nil {
		return nil, err
	}
	d, err := mcpDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.UpdateGatewayMcpServer200JSONResponse(d), nil
}

// DeleteMcpServer 删除 MCP Server。
func (a *API) DeleteMcpServer(ctx context.Context, req gen.DeleteMcpServerRequestObject) (gen.DeleteMcpServerResponseObject, error) {
	if err := a.Capabilities.DeleteMcpServer(ctx, req.McpServer); err != nil {
		return nil, err
	}
	return gen.DeleteMcpServer204Response{}, nil
}

// TestMcpServer 测试远程 MCP Server 连通性（经 Gateway mTLS 内部端点，D-126）。
func (a *API) TestMcpServer(ctx context.Context, req gen.TestMcpServerRequestObject) (gen.TestMcpServerResponseObject, error) {
	res, err := a.Capabilities.TestMcpServer(ctx, req.McpServer)
	if err != nil {
		return nil, err
	}
	out := gen.McpServerTestResult{
		Ok:        res.OK,
		Transport: gen.McpServerTestResultTransport(res.Transport),
		LatencyMs: res.LatencyMS,
		CheckedAt: res.CheckedAt,
	}
	if res.ErrorClass != "" {
		ec := gen.McpServerTestResultErrorClass(res.ErrorClass)
		out.ErrorClass = &ec
	}
	if res.StatusCode > 0 {
		sc := res.StatusCode
		out.StatusCode = &sc
	}
	return gen.TestMcpServer200JSONResponse(out), nil
}

func mcpProxyRequestListDTO(page service.MCPProxyRequestPage) gen.McpProxyRequestList {
	out := gen.McpProxyRequestList{
		Items:         make([]gen.McpProxyRequest, 0, len(page.Items)),
		NextPageToken: optional(page.NextPageToken),
	}
	for _, it := range page.Items {
		out.Items = append(out.Items, gen.McpProxyRequest{
			Id:            it.ID,
			ProjectId:     it.ProjectID,
			UserId:        it.UserID,
			InstanceId:    it.InstanceID,
			McpServerId:   it.MCPServerID,
			McpServerName: it.MCPServerName,
			Transport:     gen.McpProxyRequestTransport(it.Transport),
			Method:        gen.McpProxyRequestMethod(it.Method),
			Status:        gen.McpProxyRequestStatus(it.Status),
			ErrorClass:    optional(it.ErrorClass),
			StatusCode:    int(it.StatusCode),
			LatencyMs:     it.LatencyMS,
			BytesIn:       it.BytesIn,
			BytesOut:      it.BytesOut,
			OccurredAt:    it.OccurredAt,
		})
	}
	return out
}

// ListMcpServerRequests 返回单个 MCP Server 的 Gateway 代理请求元数据审计列表。
func (a *API) ListMcpServerRequests(ctx context.Context, req gen.ListMcpServerRequestsRequestObject) (gen.ListMcpServerRequestsResponseObject, error) {
	page, err := a.Capabilities.ListMcpServerRequests(ctx, req.McpServer, service.MCPProxyRequestQuery{
		Status:    deref(strPtr(req.Params.Status)),
		PageSize:  deref(req.Params.PageSize),
		PageToken: deref(req.Params.PageToken),
	})
	if err != nil {
		return nil, err
	}
	return gen.ListMcpServerRequests200JSONResponse(mcpProxyRequestListDTO(page)), nil
}

// ListMcpProxyRequests 返回租户范围的远程 MCP Gateway 代理请求元数据审计列表。
func (a *API) ListMcpProxyRequests(ctx context.Context, req gen.ListMcpProxyRequestsRequestObject) (gen.ListMcpProxyRequestsResponseObject, error) {
	page, err := a.Capabilities.ListMcpProxyRequests(ctx, service.MCPProxyRequestQuery{
		MCPServerID: deref(req.Params.McpServerId),
		ProjectID:   deref(req.Params.ProjectId),
		Status:      deref(strPtr(req.Params.Status)),
		PageSize:    deref(req.Params.PageSize),
		PageToken:   deref(req.Params.PageToken),
	})
	if err != nil {
		return nil, err
	}
	return gen.ListMcpProxyRequests200JSONResponse(mcpProxyRequestListDTO(page)), nil
}

// Agent 插件

func pluginDTO(v service.PluginView) gen.AgentPlugin {
	refs := make([]gen.PluginSecretRef, 0, len(v.SecretRefs))
	for _, r := range v.SecretRefs {
		refs = append(refs, gen.PluginSecretRef{EnvName: r.EnvName, SecretId: r.SecretID})
	}
	return gen.AgentPlugin{
		Id: v.ID, Name: v.Name, Description: v.Description, Agent: gen.AgentPluginAgent(v.Agent), Status: gen.AgentPluginStatus(v.Status),
		Mode: gen.AgentPluginMode(v.Mode), CurrentVersion: int(v.CurrentVersion), SecretRefs: refs, CreatedBy: v.CreatedBy,
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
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
		UncoveredDomains: optionalList(v.UncoveredDomains),
	}
	if v.ApprovedAt != nil {
		out.ApprovedAt, out.ApprovedBy = v.ApprovedAt, optional(v.ApprovedBy)
	}
	return out, nil
}

// ListAgentPlugins 返回 Agent 插件。
func (a *API) ListAgentPlugins(ctx context.Context, req gen.ListAgentPluginsRequestObject) (gen.ListAgentPluginsResponseObject, error) {
	vs, err := a.Capabilities.ListAgentPlugins(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	resp := gen.ListAgentPlugins200JSONResponse{Items: make([]gen.AgentPlugin, 0, len(vs))}
	for _, v := range vs {
		resp.Items = append(resp.Items, pluginDTO(v))
	}
	return resp, nil
}

// CreateAgentPlugin 新建 Agent 插件。
func (a *API) CreateAgentPlugin(ctx context.Context, req gen.CreateAgentPluginRequestObject) (gen.CreateAgentPluginResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.Capabilities.CreateAgentPlugin(ctx, service.PluginInput{
		Name: b.Name, Agent: string(b.Agent), Mode: deref(strPtr(b.Mode)), Description: b.Description,
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateAgentPlugin201JSONResponse(pluginDTO(v)), nil
}

// GetAgentPlugin 返回 Agent 插件。
func (a *API) GetAgentPlugin(ctx context.Context, req gen.GetAgentPluginRequestObject) (gen.GetAgentPluginResponseObject, error) {
	v, err := a.Capabilities.GetAgentPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.GetAgentPlugin200JSONResponse(pluginDTO(v)), nil
}

// UpdateAgentPlugin 修改 Agent 插件。
func (a *API) UpdateAgentPlugin(ctx context.Context, req gen.UpdateAgentPluginRequestObject) (gen.UpdateAgentPluginResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := service.PluginInput{Description: b.Description, Status: strPtr(b.Status)}
	if b.SecretRefs != nil {
		refs := make([]service.PluginSecretRef, 0, len(*b.SecretRefs))
		for _, r := range *b.SecretRefs {
			refs = append(refs, service.PluginSecretRef{EnvName: r.EnvName, SecretID: r.SecretId})
		}
		in.SecretRefs = &refs
	}
	v, err := a.Capabilities.UpdateAgentPlugin(ctx, req.Plugin, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateAgentPlugin200JSONResponse(pluginDTO(v)), nil
}

// DeleteAgentPlugin 删除 Agent 插件。
func (a *API) DeleteAgentPlugin(ctx context.Context, req gen.DeleteAgentPluginRequestObject) (gen.DeleteAgentPluginResponseObject, error) {
	if err := a.Capabilities.DeleteAgentPlugin(ctx, req.Plugin); err != nil {
		return nil, err
	}
	return gen.DeleteAgentPlugin204Response{}, nil
}

// ListAgentPluginVersions 返回插件版本与审查摘要。
func (a *API) ListAgentPluginVersions(ctx context.Context, req gen.ListAgentPluginVersionsRequestObject) (gen.ListAgentPluginVersionsResponseObject, error) {
	vs, err := a.Capabilities.ListAgentPluginVersions(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	resp := gen.ListAgentPluginVersions200JSONResponse{Items: make([]gen.AgentPluginVersion, 0, len(vs))}
	for _, v := range vs {
		d, err := pluginVersionDTO(v)
		if err != nil {
			return nil, err
		}
		resp.Items = append(resp.Items, d)
	}
	return resp, nil
}

// CreateAgentPluginVersion 上传或从 Git 登记插件的新版本。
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

// ApproveAgentPluginVersion 确认发布插件版本。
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

// 下发方式与实例开关

func assignmentDTO(v service.AssignmentView) gen.CapabilityAssignment {
	return gen.CapabilityAssignment{
		CapabilityType: gen.CapabilityType(v.Type), CapabilityId: v.ID, Name: v.Name, Scope: gen.CapabilityAssignmentScope(v.Scope),
		TenantMode: v.TenantMode, ProjectMode: v.ProjectMode, Mode: gen.CapabilityAssignmentMode(v.Mode),
	}
}

// ListCapabilityAssignments 返回下发方式。
func (a *API) ListCapabilityAssignments(ctx context.Context, req gen.ListCapabilityAssignmentsRequestObject) (gen.ListCapabilityAssignmentsResponseObject, error) {
	vs, err := a.Capabilities.ListAssignments(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	resp := gen.ListCapabilityAssignments200JSONResponse{Items: make([]gen.CapabilityAssignment, 0, len(vs))}
	for _, v := range vs {
		resp.Items = append(resp.Items, assignmentDTO(v))
	}
	return resp, nil
}

// SetCapabilityAssignment 设置下发方式。
func (a *API) SetCapabilityAssignment(ctx context.Context, req gen.SetCapabilityAssignmentRequestObject) (gen.SetCapabilityAssignmentResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.Capabilities.SetAssignment(ctx, service.AssignmentInput{
		ProjectID: deref(b.ProjectId), Type: string(b.CapabilityType), ID: b.CapabilityId, Mode: string(b.Mode),
	})
	if err != nil {
		return nil, err
	}
	return gen.SetCapabilityAssignment200JSONResponse(assignmentDTO(v)), nil
}

func instanceCapabilitiesDTO(l service.InstanceCapabilityList) gen.InstanceCapabilityList {
	out := gen.InstanceCapabilityList{Items: make([]gen.InstanceCapability, 0, len(l.Items)), ManagedOnly: l.ManagedOnly}
	for _, v := range l.Items {
		out.Items = append(out.Items, gen.InstanceCapability{
			CapabilityType: gen.CapabilityType(v.Type), CapabilityId: v.ID, Name: v.Name, Source: gen.InstanceCapabilitySource(v.Source),
			Mode: gen.CapabilityMode(v.Mode), Enabled: v.Enabled, MemberSet: v.MemberSet, Version: int(v.Version),
		})
	}
	return out
}

// ListInstanceCapabilities 返回实例上的条目。
func (a *API) ListInstanceCapabilities(ctx context.Context, req gen.ListInstanceCapabilitiesRequestObject) (gen.ListInstanceCapabilitiesResponseObject, error) {
	vs, err := a.Capabilities.ListInstance(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.ListInstanceCapabilities200JSONResponse(instanceCapabilitiesDTO(vs)), nil
}

// SetInstanceCapabilities 开关实例上的条目。
func (a *API) SetInstanceCapabilities(ctx context.Context, req gen.SetInstanceCapabilitiesRequestObject) (gen.SetInstanceCapabilitiesResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	toggles := make([]service.InstanceToggle, 0, len(req.Body.Items))
	for _, it := range req.Body.Items {
		toggles = append(toggles, service.InstanceToggle{Type: string(it.CapabilityType), ID: it.CapabilityId, Enabled: it.Enabled})
	}
	vs, err := a.Capabilities.SetInstance(ctx, req.Instance, toggles)
	if err != nil {
		return nil, err
	}
	return gen.SetInstanceCapabilities200JSONResponse(instanceCapabilitiesDTO(vs)), nil
}

func optionalList(s []string) *[]string {
	if s == nil {
		return nil
	}
	return &s
}

func egressDTO(items []service.CapabilityEgress) gen.CapabilityEgressList {
	out := gen.CapabilityEgressList{Items: make([]gen.CapabilityEgress, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, gen.CapabilityEgress{
			Domain: it.Domain, Port: it.Port, Status: gen.CapabilityEgressStatus(it.Status), RequestId: it.RequestID,
		})
	}
	return out
}

// GetMcpServerEgress 返回远程 MCP 需要的域名及其状态。
func (a *API) GetMcpServerEgress(ctx context.Context, req gen.GetMcpServerEgressRequestObject) (gen.GetMcpServerEgressResponseObject, error) {
	items, err := a.Capabilities.McpEgress(ctx, req.McpServer)
	if err != nil {
		return nil, err
	}
	return gen.GetMcpServerEgress200JSONResponse(egressDTO(items)), nil
}

// AllowMcpServerEgress 确认并放行远程 MCP 需要的域名。
func (a *API) AllowMcpServerEgress(ctx context.Context, req gen.AllowMcpServerEgressRequestObject) (gen.AllowMcpServerEgressResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	items, err := a.Capabilities.AllowMcpEgress(ctx, req.McpServer, deref(req.Body.Domains))
	if err != nil {
		return nil, err
	}
	return gen.AllowMcpServerEgress200JSONResponse(egressDTO(items)), nil
}

// GetAgentPluginEgress 返回插件需要的域名及其状态。
func (a *API) GetAgentPluginEgress(ctx context.Context, req gen.GetAgentPluginEgressRequestObject) (gen.GetAgentPluginEgressResponseObject, error) {
	items, err := a.Capabilities.PluginEgress(ctx, req.Plugin, deref(req.Params.VersionId))
	if err != nil {
		return nil, err
	}
	return gen.GetAgentPluginEgress200JSONResponse(egressDTO(items)), nil
}

// AllowAgentPluginEgress 确认并放行插件需要的域名。
func (a *API) AllowAgentPluginEgress(ctx context.Context, req gen.AllowAgentPluginEgressRequestObject) (gen.AllowAgentPluginEgressResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	items, err := a.Capabilities.AllowPluginEgress(ctx, req.Plugin, deref(req.Body.VersionId), deref(req.Body.Domains))
	if err != nil {
		return nil, err
	}
	return gen.AllowAgentPluginEgress200JSONResponse(egressDTO(items)), nil
}
