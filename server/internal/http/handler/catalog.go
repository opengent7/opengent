package handler

import (
	"context"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ListAgents 返回 Agent 目录。
func (a *API) ListAgents(ctx context.Context, _ gen.ListAgentsRequestObject) (gen.ListAgentsResponseObject, error) {
	agents, err := a.Catalog.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.ListAgents200JSONResponse{Items: make([]gen.AgentDefinition, 0, len(agents))}
	for _, ag := range agents {
		resp.Items = append(resp.Items, agentDTO(ag))
	}
	return resp, nil
}

// GetAgent 返回 Agent 定义。
func (a *API) GetAgent(ctx context.Context, req gen.GetAgentRequestObject) (gen.GetAgentResponseObject, error) {
	ag, err := a.Catalog.GetAgent(ctx, req.Agent)
	if err != nil {
		return nil, err
	}
	return gen.GetAgent200JSONResponse(agentDTO(ag)), nil
}

// UpdateAgent 修改 Agent 定义。
func (a *API) UpdateAgent(ctx context.Context, req gen.UpdateAgentRequestObject) (gen.UpdateAgentResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	ag, err := a.Catalog.UpdateAgent(ctx, req.Agent, service.AgentUpdate{
		DisplayName: req.Body.DisplayName, EnabledByDefault: req.Body.EnabledByDefault,
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateAgent200JSONResponse(agentDTO(ag)), nil
}

// ListAgentVersions 返回 Agent 版本。
func (a *API) ListAgentVersions(ctx context.Context, req gen.ListAgentVersionsRequestObject) (gen.ListAgentVersionsResponseObject, error) {
	vs, err := a.Catalog.ListAgentVersions(ctx, req.Agent)
	if err != nil {
		return nil, err
	}
	resp := gen.ListAgentVersions200JSONResponse{Items: make([]gen.AgentVersion, 0, len(vs))}
	for _, v := range vs {
		resp.Items = append(resp.Items, agentVersionDTO(v))
	}
	return resp, nil
}

// CreateAgentVersion 登记 Agent 版本。
func (a *API) CreateAgentVersion(ctx context.Context, req gen.CreateAgentVersionRequestObject) (gen.CreateAgentVersionResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Catalog.CreateAgentVersion(ctx, req.Agent, req.Body.Version, deref(req.Body.CompatibleRuntime))
	if err != nil {
		return nil, err
	}
	return gen.CreateAgentVersion201JSONResponse(agentVersionDTO(*v)), nil
}

// VerifyAgentVersion 标记为已验证。
func (a *API) VerifyAgentVersion(ctx context.Context, req gen.VerifyAgentVersionRequestObject) (gen.VerifyAgentVersionResponseObject, error) {
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "verify"})
	if err != nil {
		return nil, err
	}
	return gen.VerifyAgentVersion200JSONResponse(agentVersionDTO(*v)), nil
}

// PublishAgentVersion 发布到通道。
func (a *API) PublishAgentVersion(ctx context.Context, req gen.PublishAgentVersionRequestObject) (gen.PublishAgentVersionResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "publish", Channel: string(req.Body.Channel)})
	if err != nil {
		return nil, err
	}
	return gen.PublishAgentVersion200JSONResponse(agentVersionDTO(*v)), nil
}

// DeprecateAgentVersion 弃用版本。
func (a *API) DeprecateAgentVersion(ctx context.Context, req gen.DeprecateAgentVersionRequestObject) (gen.DeprecateAgentVersionResponseObject, error) {
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "deprecate"})
	if err != nil {
		return nil, err
	}
	return gen.DeprecateAgentVersion200JSONResponse(agentVersionDTO(*v)), nil
}

// BlockAgentVersion 拉黑版本。
func (a *API) BlockAgentVersion(ctx context.Context, req gen.BlockAgentVersionRequestObject) (gen.BlockAgentVersionResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "block", Reason: req.Body.Reason})
	if err != nil {
		return nil, err
	}
	return gen.BlockAgentVersion200JSONResponse(agentVersionDTO(*v)), nil
}

// ListRuntimes 返回 Runtime 版本。
func (a *API) ListRuntimes(ctx context.Context, _ gen.ListRuntimesRequestObject) (gen.ListRuntimesResponseObject, error) {
	rs, err := a.Catalog.ListRuntimes(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.ListRuntimes200JSONResponse{Items: make([]gen.RuntimeVersion, 0, len(rs))}
	for _, r := range rs {
		dto, err := runtimeDTO(r)
		if err != nil {
			return nil, err
		}
		resp.Items = append(resp.Items, dto)
	}
	return resp, nil
}

// CreateRuntime 登记 Runtime 版本。
func (a *API) CreateRuntime(ctx context.Context, req gen.CreateRuntimeRequestObject) (gen.CreateRuntimeResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	r, err := a.Catalog.CreateRuntime(ctx, service.CreateRuntimeInput{
		Version: b.Version, Image: b.Image, T3Version: b.T3Version,
		RuntimeAgentVersion: deref(b.RuntimeAgentVersion), MinClientVersion: deref(b.MinClientVersion),
		AgentConstraints: deref(b.AgentConstraints), Features: runtimeFeatures(b.Features),
	})
	if err != nil {
		return nil, err
	}
	dto, err := runtimeDTO(r)
	if err != nil {
		return nil, err
	}
	return gen.CreateRuntime201JSONResponse(dto), nil
}

// PublishRuntime 发布 Runtime 版本。
func (a *API) PublishRuntime(ctx context.Context, req gen.PublishRuntimeRequestObject) (gen.PublishRuntimeResponseObject, error) {
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "publish", "")
	if err != nil {
		return nil, err
	}
	return gen.PublishRuntime200JSONResponse(dto), nil
}

// SetDefaultRuntime 设为默认版本。
func (a *API) SetDefaultRuntime(ctx context.Context, req gen.SetDefaultRuntimeRequestObject) (gen.SetDefaultRuntimeResponseObject, error) {
	override := gen.RuntimeVerificationOverride{}
	if req.Body != nil {
		override = *req.Body
	}
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "set-default", deref(override.Reason), deref(override.Force))
	if err != nil {
		return nil, err
	}
	return gen.SetDefaultRuntime200JSONResponse(dto), nil
}

// DeprecateRuntime 弃用 Runtime 版本。
func (a *API) DeprecateRuntime(ctx context.Context, req gen.DeprecateRuntimeRequestObject) (gen.DeprecateRuntimeResponseObject, error) {
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "deprecate", "")
	if err != nil {
		return nil, err
	}
	return gen.DeprecateRuntime200JSONResponse(dto), nil
}

// BlockRuntime 拉黑 Runtime 版本。
func (a *API) BlockRuntime(ctx context.Context, req gen.BlockRuntimeRequestObject) (gen.BlockRuntimeResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "block", req.Body.Reason)
	if err != nil {
		return nil, err
	}
	return gen.BlockRuntime200JSONResponse(dto), nil
}

func (a *API) changeRuntime(ctx context.Context, ref, op, reason string, force ...bool) (gen.RuntimeVersion, error) {
	r, err := a.Catalog.ChangeRuntime(ctx, ref, op, reason, force...)
	if err != nil {
		return gen.RuntimeVersion{}, err
	}
	return runtimeDTO(r)
}

func agentDTO(a sqlc.AgentDefinition) gen.AgentDefinition {
	return gen.AgentDefinition{
		Id: a.ID, Key: a.Key, DisplayName: a.DisplayName, T3Provider: a.T3Provider, Executable: a.Executable,
		EnvRequirements: a.EnvRequirements, AuthMethods: a.AuthMethods, EnabledByDefault: a.EnabledByDefault,
	}
}

func agentVersionDTO(v service.AgentVersionView) gen.AgentVersion {
	out := gen.AgentVersion{
		Id: v.ID, AgentKey: v.AgentKey, Version: v.Version, Status: gen.AgentVersionStatus(v.Status),
		CompatibleRuntime: v.CompatibleRuntime, BlockedReason: v.BlockedReason, CreatedAt: v.CreatedAt.Time,
	}
	if v.Channel.Valid {
		ch := gen.AgentVersionChannel(v.Channel.String)
		out.Channel = &ch
	}
	if v.ReleasedAt.Valid {
		out.ReleasedAt = &v.ReleasedAt.Time
	}
	return out
}

func runtimeDTO(r service.RuntimeVersionView) (gen.RuntimeVersion, error) {
	constraints := map[string]string{}
	if err := json.Unmarshal(r.AgentConstraints, &constraints); err != nil {
		return gen.RuntimeVersion{}, err
	}
	out := gen.RuntimeVersion{
		Id: r.ID, Version: r.Version, Image: r.ImageRef, T3Version: r.T3Version,
		RuntimeAgentVersion: r.RuntimeAgentVersion, MinClientVersion: r.MinClientVersion, AgentConstraints: constraints,
		Status: gen.RuntimeVersionStatus(r.Status), IsDefault: r.IsDefault, BlockedReason: r.BlockedReason, CreatedAt: r.CreatedAt.Time,
		Features: make([]gen.RuntimeFeature, 0, len(r.Features)),
	}
	for _, f := range r.Features {
		out.Features = append(out.Features, gen.RuntimeFeature(f))
	}
	if v := r.LatestVerification; v != nil {
		out.LatestVerification = &gen.RuntimeVerificationSummary{Id: v.ID, Status: gen.RuntimeVerificationSummaryStatus(v.Status), FinishedAt: timePtr(v.FinishedAt)}
	}
	return out, nil
}

func runtimeFeatures(in *[]gen.RuntimeFeature) []string {
	out := []string{}
	if in != nil {
		for _, f := range *in {
			out = append(out, string(f))
		}
	}
	return out
}
