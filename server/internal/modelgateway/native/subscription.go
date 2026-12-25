// 来源：结合 yetone/magpie internal/provider/codex_request.go、account.go、copilot_ghe.go
// @36f6f507ae873249e3bde3d482147e6a5dc80e01 适配 OpenGent native.Plugin（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。
package native

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/copilot"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func (p *Plugin) sendSubscription(
	ctx context.Context,
	method string,
	up modelgateway.Upstream,
	rest, query string,
	in, extra http.Header,
	body []byte,
	stream bool,
) (*http.Response, error) {
	switch up.UpstreamProvider {
	case domain.UpstreamChatGPT:
		return p.sendChatGPT(ctx, method, up, rest, query, in, extra, body)
	case domain.UpstreamCopilot:
		return p.sendCopilot(ctx, method, up, rest, query, in, extra, body, stream)
	default:
		return nil, modelgateway.ErrUnsupported
	}
}

func (p *Plugin) sendChatGPT(
	ctx context.Context,
	method string,
	up modelgateway.Upstream,
	rest, query string,
	in, extra http.Header,
	body []byte,
) (*http.Response, error) {
	creds, err := chatgpt.ParseCredentials(up.Credential.Value)
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	accountID := creds.AccountID
	if accountID == "" {
		accountID = strings.TrimSpace(up.ExternalAccountRef)
	}
	base := up.BaseURL
	if base == nil {
		baseStr := chatgpt.DefaultCodexBase
		if b := strings.TrimRight(strings.TrimSpace(p.chatgptEndpoints.BackendBase), "/"); b != "" {
			if strings.HasSuffix(b, "/codex") {
				baseStr = b
			} else {
				baseStr = b + "/codex"
			}
		}
		var perr error
		base, perr = url.Parse(baseStr)
		if perr != nil {
			return nil, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
		}
	}
	cleanRest := strings.TrimPrefix(strings.TrimPrefix(rest, "/"), "v1/")
	target, ok := joinUnder(base, cleanRest, query)
	if !ok {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	isResponses := method == http.MethodPost && (cleanRest == "responses" || strings.HasSuffix(cleanRest, "/responses"))
	var (
		codexMeta chatgpt.RequestHeaderMeta
		hasMeta   bool
	)
	if isResponses && body != nil {
		body, codexMeta, hasMeta = chatgpt.RewriteResponsesBodyWithMeta(body, up.Model)
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	r, err := http.NewRequestWithContext(ctx, method, target.String(), rd)
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extra {
		r.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), v...)
	}
	if hasMeta {
		chatgpt.ApplyRequestHeadersWithMeta(r.Header, creds.AccessToken, accountID, true, codexMeta, in, isResponses)
	} else {
		chatgpt.ApplyRequestHeaders(r.Header, creds.AccessToken, accountID, body, in, isResponses)
	}
	if body == nil {
		r.Header.Set("Accept", "application/json")
	}
	res, err := p.client.Do(r)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, context.Canceled)
		}
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, unreachable(err))
	}
	return res, nil
}

func (p *Plugin) sendCopilot(
	ctx context.Context,
	method string,
	up modelgateway.Upstream,
	rest, query string,
	in, extra http.Header,
	body []byte,
	stream bool,
) (*http.Response, error) {
	creds, err := copilot.ParseCredentials(up.Credential.Value)
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	cacheKey := copilotCacheKey(up, creds)
	session, err := p.copilotSessions.GetOrExchange(ctx, cacheKey, p.client, creds.EnterpriseHost, p.copilotEndpoints, creds.GitHubToken, p.clock.Now())
	if err != nil {
		return nil, mapCopilotStatusErr(err)
	}
	base := up.BaseURL
	if base == nil || (p.copilotEndpoints.APIBase == "" && strings.EqualFold(base.String(), copilot.DefaultAPIBase)) {
		if session.APIBase != "" {
			if parsed, perr := url.Parse(session.APIBase); perr == nil {
				base = parsed
			}
		}
	}
	if base == nil {
		var perr error
		base, perr = url.Parse(copilot.DefaultAPIBase)
		if perr != nil {
			return nil, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
		}
	}
	cleanRest := strings.TrimPrefix(rest, "/")
	if up.Protocol != wire.Anthropic {
		cleanRest = strings.TrimPrefix(cleanRest, "v1/")
	}
	target, ok := joinUnder(base, cleanRest, query)
	if !ok {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	r, err := http.NewRequestWithContext(ctx, method, target.String(), rd)
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if stream {
		r.Header.Set("Accept", "text/event-stream")
	} else {
		r.Header.Set("Accept", "application/json")
	}
	for k, v := range extra {
		r.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), v...)
	}
	if up.Protocol == wire.Anthropic {
		v := ""
		if in != nil {
			v = in.Get("anthropic-version")
			if beta := in.Values("anthropic-beta"); len(beta) > 0 {
				r.Header["Anthropic-Beta"] = append([]string(nil), beta...)
			}
		}
		if v == "" {
			v = defaultAnthropicVersion
		}
		r.Header.Set("anthropic-version", v)
	}
	copilot.ApplyRequestHeaders(r.Header, session.Token, body)
	res, err := p.client.Do(r)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, context.Canceled)
		}
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, unreachable(err))
	}
	return res, nil
}

func (p *Plugin) listSubscriptionModels(ctx context.Context, up modelgateway.Upstream) ([]modelgateway.UpstreamModel, error) {
	ctx, cancel := context.WithTimeout(ctx, p.probe)
	defer cancel()
	switch up.UpstreamProvider {
	case domain.UpstreamChatGPT:
		creds, err := chatgpt.ParseCredentials(up.Credential.Value)
		if err != nil {
			return nil, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
		}
		accountID := creds.AccountID
		if accountID == "" {
			accountID = strings.TrimSpace(up.ExternalAccountRef)
		}
		ep := p.chatgptEndpoints
		if up.BaseURL != nil && ep.BackendBase == "" {
			ep.BackendBase = strings.TrimSuffix(strings.TrimRight(up.BaseURL.String(), "/"), "/codex")
		}
		models, err := chatgpt.FetchModels(ctx, p.client, ep, creds.AccessToken, accountID)
		if err != nil {
			return nil, mapChatGPTStatusErr(err)
		}
		return models, nil
	case domain.UpstreamCopilot:
		creds, err := copilot.ParseCredentials(up.Credential.Value)
		if err != nil {
			return nil, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
		}
		session, err := p.copilotSessions.GetOrExchange(ctx, copilotCacheKey(up, creds), p.client, creds.EnterpriseHost, p.copilotEndpoints, creds.GitHubToken, p.clock.Now())
		if err != nil {
			return nil, mapCopilotStatusErr(err)
		}
		apiBase := session.APIBase
		if up.BaseURL != nil && p.copilotEndpoints.APIBase == "" && !strings.EqualFold(up.BaseURL.String(), copilot.DefaultAPIBase) {
			apiBase = up.BaseURL.String()
		}
		plan := strings.TrimSpace(up.PlanType)
		if plan == "" {
			plan = creds.PlanType
		}
		models, err := copilot.FetchModels(ctx, p.client, apiBase, session.Token, plan, creds.AccessSKU)
		if err != nil {
			return nil, mapCopilotStatusErr(err)
		}
		return models, nil
	default:
		return nil, modelgateway.ErrUnsupported
	}
}

func (p *Plugin) probeSubscription(ctx context.Context, up modelgateway.Upstream) (int, error) {
	_, err := p.listSubscriptionModels(ctx, up)
	if err != nil {
		var ge *modelgateway.Error
		if errors.As(err, &ge) && ge.StatusCode > 0 {
			return ge.StatusCode, nil
		}
		return 0, err
	}
	return http.StatusOK, nil
}

func (p *Plugin) InvalidateCopilotSession(tenantID, accountID string, tokenVersion int64) {
	p.copilotSessions.Invalidate(tenantID + ":" + accountID + ":" + strconv.FormatInt(tokenVersion, 10))
}

func copilotCacheKey(up modelgateway.Upstream, creds copilot.Credentials) string {
	if strings.TrimSpace(up.AccountID) != "" {
		return up.TenantID + ":" + up.AccountID + ":" + strconv.FormatInt(up.TokenVersion, 10)
	}
	sum := sha256.Sum256([]byte(creds.EnterpriseHost + "\x00" + creds.GitHubToken))
	return "tok:" + hex.EncodeToString(sum[:12])
}

func mapChatGPTStatusErr(err error) error {
	var se *chatgpt.StatusError
	if errors.As(err, &se) {
		class := modelgateway.ClassifyStatus(se.StatusCode)
		if class == "" {
			class = modelgateway.ErrorUpstreamHTTP
		}
		e := modelgateway.NewError(class, se.StatusCode, nil)
		e.TokenExpired = se.TokenExpired
		e.TokenRevoked = se.TokenRevoked
		return e
	}
	return modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, nil)
}

func mapCopilotStatusErr(err error) error {
	var se *copilot.StatusError
	if errors.As(err, &se) {
		if se.Restricted {
			e := modelgateway.NewError(modelgateway.ErrorRateLimited, se.StatusCode, nil)
			e.Restricted = true
			e.RetryAfter = se.RetryAfter
			return e
		}
		class := modelgateway.ClassifyStatus(se.StatusCode)
		if class == "" {
			class = modelgateway.ErrorUpstreamHTTP
		}
		e := modelgateway.NewError(class, se.StatusCode, nil)
		e.TokenRevoked = se.TokenRevoked
		return e
	}
	return modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, nil)
}

func (p *Plugin) subscriptionMetaInto(out *modelgateway.CallResult, up modelgateway.Upstream, h http.Header) {
	if out == nil || h == nil || up.UpstreamProvider != domain.UpstreamChatGPT {
		return
	}
	windows, creditsActive := chatgpt.ParseRateLimitHeaders(h, p.clock.Now())
	if len(windows) > 0 {
		out.ObservedQuota = windows
	}
	if creditsActive != nil {
		out.ObservedCreditsActive = creditsActive
	}
}

func (p *Plugin) classifyBodyErrorForUpstream(up modelgateway.Upstream, status int, body []byte, retryHdr string, echo bool) *modelgateway.Error {
	var expired, revoked, quota402, restricted bool
	switch up.UpstreamProvider {
	case domain.UpstreamChatGPT:
		expired = chatgpt.IsTokenExpired(status, body)
		revoked = chatgpt.IsTokenRevoked(status, body)
	case domain.UpstreamCopilot:
		quota402 = status == http.StatusPaymentRequired
		restricted = copilot.IsToSRefused(status, body)
	}
	e := classifyBodyErrorWithEcho(status, body, retryHdr, p.clock, echo, up.Credential.Value)
	if expired {
		e.Class = modelgateway.ErrorAuth
		e.TokenExpired = true
	}
	if revoked {
		e.Class = modelgateway.ErrorAuth
		e.TokenRevoked = true
	}
	if quota402 {
		e.Class = modelgateway.ErrorRateLimited
		e.QuotaExhausted = true
	}
	if restricted {
		e.Class = modelgateway.ErrorRateLimited
		e.Restricted = true
	}
	return e
}
