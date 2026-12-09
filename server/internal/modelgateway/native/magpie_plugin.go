package native

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/magpieplugin"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// MagpiePluginRunner 抽象 Magpie / OpenCode v1 供应商插件运行时（生产实现为 *magpieplugin.Manager）。
type MagpiePluginRunner interface {
	Inspect(ctx context.Context, tgt magpieplugin.Target, authJSON json.RawMessage) (magpieplugin.InspectResult, error)
	Check(ctx context.Context, tgt magpieplugin.Target, accountKey string, authJSON json.RawMessage) (magpieplugin.CheckResult, error)
	Fetch(ctx context.Context, req magpieplugin.FetchRequest) (*http.Response, error)
}

func pluginAuthPayload(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	b, _ := json.Marshal(map[string]string{"type": "api", "key": trimmed})
	return b
}

func (p *Plugin) sendMagpiePlugin(
	ctx context.Context,
	method string,
	up modelgateway.Upstream,
	rest, query string,
	in, extra http.Header,
	body []byte,
	stream bool,
) (*http.Response, error) {
	if p.magpie == nil {
		return nil, modelgateway.NewError(modelgateway.ErrorUnsupported, 0, magpieplugin.ErrRuntimeUnavailable)
	}
	spec := strings.TrimSpace(up.CloudConfig.PluginSpec)
	if spec == "" {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, errors.New("missing magpie plugin spec"))
	}
	base := up.BaseURL
	if base == nil {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	target, ok := joinEndpoint(base, up.Protocol, up.PathStyle, rest, query)
	if !ok {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	hdrs := map[string]string{}
	if body != nil {
		hdrs["content-type"] = "application/json"
	}
	if stream {
		hdrs["accept"] = "text/event-stream"
	} else {
		hdrs["accept"] = "application/json"
	}
	for k, v := range extra {
		if len(v) > 0 {
			hdrs[strings.ToLower(k)] = v[0]
		}
	}
	if up.Protocol == wire.Anthropic {
		ver := ""
		if in != nil {
			ver = in.Get("anthropic-version")
			if beta := in.Get("anthropic-beta"); beta != "" {
				hdrs["anthropic-beta"] = beta
			}
		}
		if ver == "" {
			ver = defaultAnthropicVersion
		}
		hdrs["anthropic-version"] = ver
	}
	var onAuthSaved func(json.RawMessage)
	if up.OnCredentialRefresh != nil {
		cb := up.OnCredentialRefresh
		onAuthSaved = func(updated json.RawMessage) {
			cp := append([]byte(nil), updated...)
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			cb(rctx, cp)
		}
	}
	accountKey := strings.TrimSpace(up.AccountID)
	if accountKey == "" {
		accountKey = up.CloudConfig.PluginProviderID
	}
	res, err := p.magpie.Fetch(ctx, magpieplugin.FetchRequest{
		TenantID:       up.TenantID,
		Spec:           spec,
		PinnedVersion:  up.CloudConfig.PluginVersion,
		ExpectedDigest: up.CloudConfig.PluginDigest,
		ProviderID:     up.CloudConfig.PluginProviderID,
		AccountKey:     accountKey,
		Model:          up.Model,
		NPM:            up.CloudConfig.PluginNPM,
		URL:            target.String(),
		Method:         method,
		Headers:        hdrs,
		Body:           body,
		AuthJSON:       pluginAuthPayload(up.Credential.Value),
		Options:        up.CloudConfig.PluginOptions,
		OnAuthSaved:    onAuthSaved,
	})
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, context.Canceled)
		}
		if errors.Is(err, magpieplugin.ErrRuntimeUnavailable) {
			return nil, modelgateway.NewError(modelgateway.ErrorUnsupported, 0, err)
		}
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, unreachable(err))
	}
	return res, nil
}

func (p *Plugin) listMagpiePluginModels(ctx context.Context, up modelgateway.Upstream) ([]modelgateway.UpstreamModel, error) {
	if p.magpie == nil {
		return nil, modelgateway.NewError(modelgateway.ErrorUnsupported, 0, magpieplugin.ErrRuntimeUnavailable)
	}
	spec := strings.TrimSpace(up.CloudConfig.PluginSpec)
	if spec == "" {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, errors.New("missing magpie plugin spec"))
	}
	ctx, cancel := context.WithTimeout(ctx, p.probe)
	defer cancel()
	desc, err := p.magpie.Inspect(ctx, magpieplugin.Target{
		TenantID:       up.TenantID,
		Spec:           spec,
		PinnedVersion:  up.CloudConfig.PluginVersion,
		ExpectedDigest: up.CloudConfig.PluginDigest,
		Options:        up.CloudConfig.PluginOptions,
	}, pluginAuthPayload(up.Credential.Value))
	if err != nil {
		if errors.Is(err, magpieplugin.ErrRuntimeUnavailable) {
			return nil, modelgateway.NewError(modelgateway.ErrorUnsupported, 0, err)
		}
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, unreachable(err))
	}
	models := make([]modelgateway.UpstreamModel, 0, len(desc.DiscoveredModels))
	for _, dm := range desc.DiscoveredModels {
		id := strings.TrimSpace(dm.ID)
		if !modelText(id, maxModelIDLen) {
			continue
		}
		m := modelgateway.UpstreamModel{ID: id}
		if name := strings.TrimSpace(dm.Name); modelText(name, maxModelNameLen) && name != id {
			m.DisplayName = name
		}
		if dm.Context > 0 && dm.Context <= 100_000_000 {
			c := dm.Context
			m.ContextTokens = &c
		}
		for _, pr := range dm.Protocols {
			if wp, ok := wire.ParseProtocol(pr); ok {
				m.SupportedProtocols = append(m.SupportedProtocols, wp)
			}
		}
		if len(m.SupportedProtocols) == 0 {
			if wp, ok := wire.ParseProtocol(domain.InferProtocolFromPluginNPM(dm.NPM)); ok {
				m.SupportedProtocols = []wire.Protocol{wp}
			}
		}
		models = append(models, m)
	}
	return models, nil
}

func (p *Plugin) checkMagpiePlugin(ctx context.Context, up modelgateway.Upstream) (int, error) {
	if p.magpie == nil {
		return 0, modelgateway.NewError(modelgateway.ErrorUnsupported, 0, magpieplugin.ErrRuntimeUnavailable)
	}
	spec := strings.TrimSpace(up.CloudConfig.PluginSpec)
	if spec == "" {
		return 0, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, errors.New("missing magpie plugin spec"))
	}
	ctx, cancel := context.WithTimeout(ctx, p.probe)
	defer cancel()
	accountKey := strings.TrimSpace(up.AccountID)
	if accountKey == "" {
		accountKey = up.CloudConfig.PluginProviderID
	}
	res, err := p.magpie.Check(ctx, magpieplugin.Target{
		TenantID:       up.TenantID,
		Spec:           spec,
		PinnedVersion:  up.CloudConfig.PluginVersion,
		ExpectedDigest: up.CloudConfig.PluginDigest,
		Options:        up.CloudConfig.PluginOptions,
	}, accountKey, pluginAuthPayload(up.Credential.Value))
	if err != nil {
		if errors.Is(err, magpieplugin.ErrRuntimeUnavailable) {
			return 0, modelgateway.NewError(modelgateway.ErrorUnsupported, 0, err)
		}
		return 0, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, unreachable(err))
	}
	if len(res.AuthUpdated) > 0 && up.OnCredentialRefresh != nil {
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer rcancel()
		up.OnCredentialRefresh(rctx, append([]byte(nil), res.AuthUpdated...))
	}
	if !res.OK {
		return http.StatusUnauthorized, modelgateway.NewError(modelgateway.ErrorAuth, http.StatusUnauthorized, nil)
	}
	return http.StatusOK, nil
}
