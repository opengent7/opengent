package handler

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

const MCPOAuthCookieName = "__Host-og_mcp_oauth"

func mcpOAuthCookie(value string, maxAge int) string {
	return (&http.Cookie{
		Name:     MCPOAuthCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}).String()
}

func instructionDTO(v service.InstructionView) gen.Instruction {
	return gen.Instruction{
		Id:               v.ID,
		Scope:            gen.InstructionScope(v.Scope),
		ProjectId:        optStr(v.ProjectID),
		Name:             v.Name,
		Description:      v.Description,
		Content:          v.Content,
		ApplicableAgents: typed[gen.AgentKind](v.ApplicableAgents),
		Status:           gen.InstructionStatus(v.Status),
		Mode:             gen.InstructionMode(v.Mode),
		Version:          int(v.Version),
		CreatedBy:        v.CreatedBy,
		CreatedAt:        v.CreatedAt,
		UpdatedAt:        v.UpdatedAt,
	}
}

func (a *API) ListInstructions(ctx context.Context, req gen.ListInstructionsRequestObject) (gen.ListInstructionsResponseObject, error) {
	vs, err := a.Capabilities.ListInstructions(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListInstructions200JSONResponse{Items: mapSlice(vs, instructionDTO)}, nil
}

func (a *API) CreateInstruction(ctx context.Context, req gen.CreateInstructionRequestObject) (gen.CreateInstructionResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateInstructionRequest) (service.InstructionView, error) {
		return a.Capabilities.CreateInstruction(ctx, service.InstructionInput{
			Scope:       string(b.Scope),
			ProjectID:   deref(b.ProjectId),
			Name:        b.Name,
			Mode:        enumStr(b.Mode),
			Description: b.Description,
			Content:     ptr(b.Content),
			Agents:      strsPtr(b.ApplicableAgents),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateInstruction201JSONResponse(instructionDTO(v)), nil
}

func (a *API) GetInstruction(ctx context.Context, req gen.GetInstructionRequestObject) (gen.GetInstructionResponseObject, error) {
	v, err := a.Capabilities.GetInstruction(ctx, req.Instruction)
	if err != nil {
		return nil, err
	}
	return gen.GetInstruction200JSONResponse(instructionDTO(v)), nil
}

func (a *API) UpdateInstruction(ctx context.Context, req gen.UpdateInstructionRequestObject) (gen.UpdateInstructionResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateInstructionRequest) (service.InstructionView, error) {
		return a.Capabilities.UpdateInstruction(ctx, req.Instruction, service.InstructionInput{
			Name:        deref(b.Name),
			Description: b.Description,
			Content:     b.Content,
			Agents:      strsPtr(b.ApplicableAgents),
			Status:      strPtr(b.Status),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateInstruction200JSONResponse(instructionDTO(v)), nil
}

func (a *API) DeleteInstruction(ctx context.Context, req gen.DeleteInstructionRequestObject) (gen.DeleteInstructionResponseObject, error) {
	if err := a.Capabilities.DeleteInstruction(ctx, req.Instruction); err != nil {
		return nil, err
	}
	return gen.DeleteInstruction204Response{}, nil
}

func subagentDTO(v service.SubagentView) gen.Subagent {
	var effort *gen.SubagentEffort
	if v.Effort != "" {
		e := gen.SubagentEffort(v.Effort)
		effort = &e
	}
	return gen.Subagent{
		Id:               v.ID,
		Scope:            gen.SubagentScope(v.Scope),
		ProjectId:        optStr(v.ProjectID),
		Name:             v.Name,
		Description:      v.Description,
		Model:            v.Model,
		Effort:           effort,
		Tools:            nonNil(v.Tools),
		Prompt:           v.Prompt,
		ApplicableAgents: typed[gen.AgentKind](v.ApplicableAgents),
		Status:           gen.SubagentStatus(v.Status),
		Mode:             gen.SubagentMode(v.Mode),
		Version:          int(v.Version),
		CreatedBy:        v.CreatedBy,
		CreatedAt:        v.CreatedAt,
		UpdatedAt:        v.UpdatedAt,
	}
}

func (a *API) ListSubagents(ctx context.Context, req gen.ListSubagentsRequestObject) (gen.ListSubagentsResponseObject, error) {
	vs, err := a.Capabilities.ListSubagents(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListSubagents200JSONResponse{Items: mapSlice(vs, subagentDTO)}, nil
}

func (a *API) CreateSubagent(ctx context.Context, req gen.CreateSubagentRequestObject) (gen.CreateSubagentResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateSubagentRequest) (service.SubagentView, error) {
		return a.Capabilities.CreateSubagent(ctx, service.SubagentInput{
			Scope:       string(b.Scope),
			ProjectID:   deref(b.ProjectId),
			Name:        b.Name,
			Mode:        enumStr(b.Mode),
			Description: b.Description,
			Model:       b.Model,
			Effort:      strPtr(b.Effort),
			Tools:       b.Tools,
			Prompt:      ptr(b.Prompt),
			Agents:      strsPtr(b.ApplicableAgents),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateSubagent201JSONResponse(subagentDTO(v)), nil
}

func (a *API) GetSubagent(ctx context.Context, req gen.GetSubagentRequestObject) (gen.GetSubagentResponseObject, error) {
	v, err := a.Capabilities.GetSubagent(ctx, req.Subagent)
	if err != nil {
		return nil, err
	}
	return gen.GetSubagent200JSONResponse(subagentDTO(v)), nil
}

func (a *API) UpdateSubagent(ctx context.Context, req gen.UpdateSubagentRequestObject) (gen.UpdateSubagentResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateSubagentRequest) (service.SubagentView, error) {
		return a.Capabilities.UpdateSubagent(ctx, req.Subagent, service.SubagentInput{
			Name:        deref(b.Name),
			Description: b.Description,
			Model:       b.Model,
			Effort:      strPtr(b.Effort),
			Tools:       b.Tools,
			Prompt:      b.Prompt,
			Agents:      strsPtr(b.ApplicableAgents),
			Status:      strPtr(b.Status),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSubagent200JSONResponse(subagentDTO(v)), nil
}

func (a *API) DeleteSubagent(ctx context.Context, req gen.DeleteSubagentRequestObject) (gen.DeleteSubagentResponseObject, error) {
	if err := a.Capabilities.DeleteSubagent(ctx, req.Subagent); err != nil {
		return nil, err
	}
	return gen.DeleteSubagent204Response{}, nil
}

func (a *API) DiscoverMcpServerOAuth(ctx context.Context, req gen.DiscoverMcpServerOAuthRequestObject) (gen.DiscoverMcpServerOAuthResponseObject, error) {
	res, err := a.Capabilities.DiscoverMCPOAuth(requestContext(ctx), req.McpServer)
	if err != nil {
		return nil, err
	}
	return gen.DiscoverMcpServerOAuth200JSONResponse{
		IssuerUrl:        optStr(res.IssuerURL),
		AuthorizationUrl: optStr(res.AuthorizationEndpoint),
		TokenUrl:         optStr(res.TokenEndpoint),
		Scopes:           optSliceClone(res.ScopesSupported),
	}, nil
}

func (a *API) AuthorizeMcpServerOAuth(ctx context.Context, req gen.AuthorizeMcpServerOAuthRequestObject) (gen.AuthorizeMcpServerOAuthResponseObject, error) {
	base := strings.TrimRight(strings.TrimSpace(a.PublicURL), "/")
	if base == "" {
		return nil, errs.New(errs.CodeUnavailable, "platform public_url is not configured for OAuth callbacks")
	}
	callbackURL := base + "/api/v1/mcp-oauth/callback"
	res, err := a.Capabilities.AuthorizeMCPOAuth(requestContext(ctx), req.McpServer, callbackURL)
	if err != nil {
		return nil, err
	}
	cookie := mcpOAuthCookie(res.BrowserNonce, 600)
	return gen.AuthorizeMcpServerOAuth200JSONResponse{
		Body: gen.McpOAuthAuthorizeResponse{
			AuthorizationUrl: res.AuthorizationURL,
			ExpiresAt:        res.ExpiresAt,
		},
		Headers: gen.AuthorizeMcpServerOAuth200ResponseHeaders{
			SetCookie: &cookie,
		},
	}, nil
}

func (a *API) GetMcpServerOAuthStatus(ctx context.Context, req gen.GetMcpServerOAuthStatusRequestObject) (gen.GetMcpServerOAuthStatusResponseObject, error) {
	res, err := a.Capabilities.GetMCPOAuthStatus(ctx, req.McpServer)
	if err != nil {
		return nil, err
	}
	return gen.GetMcpServerOAuthStatus200JSONResponse{
		Connected:       res.Connected,
		TokenScope:      gen.McpOAuthTokenStatusTokenScope(res.TokenScope),
		Scope:           optStr(res.Scope),
		HasRefreshToken: res.HasRefreshToken,
		ExpiresAt:       res.ExpiresAt,
		UpdatedAt:       res.UpdatedAt,
	}, nil
}

func (a *API) RevokeMcpServerOAuthToken(ctx context.Context, req gen.RevokeMcpServerOAuthTokenRequestObject) (gen.RevokeMcpServerOAuthTokenResponseObject, error) {
	if err := a.Capabilities.RevokeMCPOAuthToken(ctx, req.McpServer); err != nil {
		return nil, err
	}
	return gen.RevokeMcpServerOAuthToken204Response{}, nil
}

func mcpOAuthCallbackLocation(publicURL string, redir service.MCPOAuthCallbackRedirect, ok bool) string {
	base := strings.TrimRight(publicURL, "/")
	path := "/admin"
	q := url.Values{}
	if redir.TenantSlug != "" && redir.ProjectID != "" {
		path = "/admin/t/" + url.PathEscape(redir.TenantSlug) + "/projects/" + url.PathEscape(redir.ProjectID)
		q.Set("tab", "capabilities")
	} else if redir.TenantSlug != "" {
		path = "/admin/t/" + url.PathEscape(redir.TenantSlug) + "/capabilities"
		q.Set("tab", "mcp")
	}
	if ok {
		q.Set("oauth", "ok")
	} else {
		q.Set("oauth", "error")
	}
	return base + path + "?" + q.Encode()
}

func (a *API) CompleteMcpOAuthCallback(ctx context.Context, req gen.CompleteMcpOAuthCallbackRequestObject) (gen.CompleteMcpOAuthCallbackResponseObject, error) {
	redir, err := a.Capabilities.CompleteMCPOAuthCallback(
		requestContext(ctx),
		deref(req.Params.Code),
		deref(req.Params.State),
		deref(req.Params.Error),
		deref(req.Params.UnderscoreUnderscoreHostOgMcpOauth),
	)
	if err != nil && errs.From(err).Code == errs.CodeRateLimited {
		return nil, err
	}
	if err != nil {
		reason := "internal"
		if msg := err.Error(); len(msg) > 0 && len(msg) <= 48 && !strings.ContainsAny(msg, " \t\r\n:/?=&") {
			reason = msg
		}
		slog.WarnContext(ctx, "mcp oauth callback failed", "reason", reason)
	}
	clearCookie := mcpOAuthCookie("", -1)
	return gen.CompleteMcpOAuthCallback302Response{
		Headers: gen.CompleteMcpOAuthCallback302ResponseHeaders{
			Location:  mcpOAuthCallbackLocation(a.PublicURL, redir, err == nil),
			SetCookie: &clearCookie,
		},
	}, nil
}
