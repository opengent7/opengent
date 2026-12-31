package gateway

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/magpieplugin"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
)

const (
	ProviderPluginInstallPath     = "/internal/model-gateway/provider-plugins/install"
	ProviderPluginInspectPath     = "/internal/model-gateway/provider-plugins/inspect"
	ProviderPluginOAuthStartPath  = "/internal/model-gateway/provider-plugins/oauth/start"
	ProviderPluginOAuthFinishPath = "/internal/model-gateway/provider-plugins/oauth/finish"
	ProviderPluginAPIKeyPath      = "/internal/model-gateway/provider-plugins/api-key"
	ProviderPluginEvictPath       = "/internal/model-gateway/provider-plugins/evict"
)

const (
	providerPluginInstallTimeout = 100 * time.Second
	providerPluginRPCTimeout     = 35 * time.Second
)

type AccountCredentialCAS struct {
	SecretID         string
	BoundDestination string
	SecretUpdatedAt  time.Time
}

type ModelCredentialUpdater interface {
	UpdateModelAccountCredential(ctx context.Context, tenantID, providerID, accountID string, cas AccountCredentialCAS, updatedJSON []byte) error
}

type ProviderPluginInstallRequest struct {
	TenantID        string          `json:"tenant_id"`
	Spec            string          `json:"spec"`
	ExpectedDigest  string          `json:"expected_digest,omitempty"`
	ExpectedDigests []string        `json:"expected_digests,omitempty"`
	Options         map[string]bool `json:"options,omitempty"`
}

type ProviderPluginInspectRequest struct {
	TenantID       string          `json:"tenant_id"`
	Spec           string          `json:"spec"`
	PinnedVersion  string          `json:"pinned_version,omitempty"`
	ExpectedDigest string          `json:"expected_digest,omitempty"`
	Options        map[string]bool `json:"options,omitempty"`
}

type ProviderPluginInspectResponse struct {
	OK     bool                        `json:"ok"`
	Result *magpieplugin.InspectResult `json:"result,omitempty"`
	Error  string                      `json:"error,omitempty"`
}

type ProviderPluginOAuthStartRequest struct {
	TenantID       string            `json:"tenant_id"`
	Spec           string            `json:"spec"`
	PinnedVersion  string            `json:"pinned_version,omitempty"`
	ExpectedDigest string            `json:"expected_digest,omitempty"`
	MethodIndex    int               `json:"method_index"`
	Inputs         map[string]string `json:"inputs,omitempty"`
	Options        map[string]bool   `json:"options,omitempty"`
}

type ProviderPluginOAuthFinishRequest struct {
	TenantID                  string `json:"tenant_id"`
	Spec                      string `json:"spec"`
	SessionID                 string `json:"session_id"`
	ExpectedGatewayInstanceID string `json:"expected_gateway_instance_id,omitempty"`
	Code                      string `json:"code,omitempty"`
}

type ProviderPluginAPIKeyRequest struct {
	TenantID       string            `json:"tenant_id"`
	Spec           string            `json:"spec"`
	PinnedVersion  string            `json:"pinned_version,omitempty"`
	ExpectedDigest string            `json:"expected_digest,omitempty"`
	MethodIndex    int               `json:"method_index"`
	Inputs         map[string]string `json:"inputs,omitempty"`
	Key            string            `json:"key,omitempty"`
	Options        map[string]bool   `json:"options,omitempty"`
}

type ProviderPluginEvictRequest struct {
	TenantID string `json:"tenant_id"`
	Spec     string `json:"spec"`
}

func scrubPluginErr(msg string, secrets ...string) string {
	return native.ScrubErrorDetailWithSecrets([]byte(msg), secrets...)
}

func providerPluginAPIKeySecrets(req ProviderPluginAPIKeyRequest) []string {
	vals := []string{req.Key}
	for _, v := range req.Inputs {
		vals = append(vals, v)
	}
	return native.CredentialSecrets(vals...)
}

func providerPluginOAuthStartSecrets(req ProviderPluginOAuthStartRequest) []string {
	vals := make([]string, 0, len(req.Inputs))
	for _, v := range req.Inputs {
		vals = append(vals, v)
	}
	return native.CredentialSecrets(vals...)
}

func (p *CredentialProxy) requireProviderPluginRuntime(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) (*ModelGateway, bool) {
	g := p.ModelGateway
	if g == nil {
		http.NotFound(w, r)
		return nil, false
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return nil, false
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil, false
	}
	if g.MagpiePlugins == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "magpie provider plugin runtime is not configured on gateway"})
		return nil, false
	}
	return g, true
}

func (p *CredentialProxy) serveProviderPluginOp(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate,
	run func(ctx context.Context, mgr *magpieplugin.Manager) (any, int),
) {
	g, ok := p.requireProviderPluginRuntime(w, r, leaf)
	if !ok {
		return
	}
	res, status := run(r.Context(), g.MagpiePlugins)
	w.Header().Set("Content-Type", "application/json")
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(res)
}

func (p *CredentialProxy) serveProviderPluginInstall(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveProviderPluginOp(w, r, leaf, func(ctx context.Context, mgr *magpieplugin.Manager) (any, int) {
		var req ProviderPluginInstallRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Spec == "" || req.TenantID == "" {
			return ProviderPluginInspectResponse{OK: false, Error: "tenant_id and spec are required"}, http.StatusBadRequest
		}
		ctx, cancel := context.WithTimeout(ctx, providerPluginInstallTimeout)
		defer cancel()
		desc, err := mgr.InstallAndInspect(ctx, magpieplugin.Target{
			TenantID:        req.TenantID,
			Spec:            req.Spec,
			ExpectedDigest:  req.ExpectedDigest,
			ExpectedDigests: req.ExpectedDigests,
			Options:         req.Options,
		})
		if err != nil {
			clean := scrubPluginErr(err.Error())
			p.Logger.WarnContext(ctx, "install magpie provider plugin failed", "tenant_id", req.TenantID, "spec", req.Spec, "error", clean)
			return ProviderPluginInspectResponse{OK: false, Error: clean}, http.StatusOK
		}
		p.Logger.InfoContext(ctx, "installed magpie provider plugin", "tenant_id", req.TenantID, "spec", req.Spec,
			"provider_id", desc.ProviderID, "version", desc.Package.ResolvedVersion, "models", len(desc.DiscoveredModels))
		return ProviderPluginInspectResponse{OK: true, Result: &desc}, http.StatusOK
	})
}

func (p *CredentialProxy) serveProviderPluginInspect(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveProviderPluginOp(w, r, leaf, func(ctx context.Context, mgr *magpieplugin.Manager) (any, int) {
		var req ProviderPluginInspectRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Spec == "" || req.TenantID == "" {
			return ProviderPluginInspectResponse{OK: false, Error: "tenant_id and spec are required"}, http.StatusBadRequest
		}
		ctx, cancel := context.WithTimeout(ctx, providerPluginRPCTimeout)
		defer cancel()
		desc, err := mgr.Inspect(ctx, magpieplugin.Target{
			TenantID:       req.TenantID,
			Spec:           req.Spec,
			PinnedVersion:  req.PinnedVersion,
			ExpectedDigest: req.ExpectedDigest,
			Options:        req.Options,
		}, nil)
		if err != nil {
			return ProviderPluginInspectResponse{OK: false, Error: scrubPluginErr(err.Error())}, http.StatusOK
		}
		return ProviderPluginInspectResponse{OK: true, Result: &desc}, http.StatusOK
	})
}

func (p *CredentialProxy) serveProviderPluginOAuthStart(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveProviderPluginOp(w, r, leaf, func(ctx context.Context, mgr *magpieplugin.Manager) (any, int) {
		var req ProviderPluginOAuthStartRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Spec == "" || req.TenantID == "" {
			return magpieplugin.OAuthStartResult{OK: false, Error: "tenant_id and spec are required"}, http.StatusBadRequest
		}
		ctx, cancel := context.WithTimeout(ctx, providerPluginRPCTimeout)
		defer cancel()
		res, err := mgr.StartOAuth(ctx, magpieplugin.Target{
			TenantID:       req.TenantID,
			Spec:           req.Spec,
			PinnedVersion:  req.PinnedVersion,
			ExpectedDigest: req.ExpectedDigest,
			Options:        req.Options,
		}, req.MethodIndex, req.Inputs)
		secrets := providerPluginOAuthStartSecrets(req)
		if err != nil {
			return magpieplugin.OAuthStartResult{OK: false, Error: scrubPluginErr(err.Error(), secrets...)}, http.StatusOK
		}
		if res.Error != "" {
			res.Error = scrubPluginErr(res.Error, secrets...)
		}
		if res.OK {
			res.GatewayInstanceID = p.ModelGateway.instanceID()
		}
		return res, http.StatusOK
	})
}

func (p *CredentialProxy) serveProviderPluginOAuthFinish(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	g, ok := p.requireProviderPluginRuntime(w, r, leaf)
	if !ok {
		return
	}
	var req ProviderPluginOAuthFinishRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.SessionID == "" || req.TenantID == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(magpieplugin.AuthCallbackResult{OK: false, Error: "tenant_id and session_id are required"})
		return
	}
	if req.ExpectedGatewayInstanceID != "" && req.ExpectedGatewayInstanceID != g.instanceID() {
		http.Error(w, gatewayInstanceConflictBody, http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), providerPluginRPCTimeout)
	defer cancel()
	res, err := g.MagpiePlugins.FinishOAuth(ctx, req.TenantID, req.Spec, req.SessionID, req.Code)
	codeSecrets := native.CredentialSecrets(req.Code)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err != nil {
		_ = json.NewEncoder(w).Encode(magpieplugin.AuthCallbackResult{OK: false, Error: scrubPluginErr(err.Error(), codeSecrets...)})
		return
	}
	if res.Error != "" {
		res.Error = scrubPluginErr(res.Error, codeSecrets...)
	}
	_ = json.NewEncoder(w).Encode(res)
}

func (p *CredentialProxy) serveProviderPluginAPIKey(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveProviderPluginOp(w, r, leaf, func(ctx context.Context, mgr *magpieplugin.Manager) (any, int) {
		var req ProviderPluginAPIKeyRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Spec == "" || req.TenantID == "" {
			return magpieplugin.AuthCallbackResult{OK: false, Error: "tenant_id and spec are required"}, http.StatusBadRequest
		}
		ctx, cancel := context.WithTimeout(ctx, providerPluginRPCTimeout)
		defer cancel()
		res, err := mgr.APIKeyAuth(ctx, magpieplugin.Target{
			TenantID:       req.TenantID,
			Spec:           req.Spec,
			PinnedVersion:  req.PinnedVersion,
			ExpectedDigest: req.ExpectedDigest,
			Options:        req.Options,
		}, req.MethodIndex, req.Inputs, req.Key)
		secrets := providerPluginAPIKeySecrets(req)
		if err != nil {
			return magpieplugin.AuthCallbackResult{OK: false, Error: scrubPluginErr(err.Error(), secrets...)}, http.StatusOK
		}
		if res.Error != "" {
			res.Error = scrubPluginErr(res.Error, secrets...)
		}
		return res, http.StatusOK
	})
}

func (p *CredentialProxy) serveProviderPluginEvict(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveProviderPluginOp(w, r, leaf, func(_ context.Context, mgr *magpieplugin.Manager) (any, int) {
		var req ProviderPluginEvictRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || req.Spec == "" || req.TenantID == "" {
			return map[string]any{"ok": false, "error": "tenant_id and spec are required"}, http.StatusBadRequest
		}
		if err := mgr.EvictTenantPlugin(req.TenantID, req.Spec); err != nil {
			return map[string]any{"ok": false, "error": scrubPluginErr(err.Error())}, http.StatusOK
		}
		return map[string]any{"ok": true}, http.StatusOK
	})
}
