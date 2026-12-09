package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var officialBaseURLs = map[string]string{
	domain.ModelProviderAnthropic: "https://api.anthropic.com",
	domain.ModelProviderOpenAI:    "https://api.openai.com/v1",
}

// 每次请求实时查库校验并在当次请求中解密 Key，绝不缓存。
type CredentialService struct {
	store           Store
	box             *secret.Box
	audit           *audit.Recorder
	failedPlugins   []string
	oauthHTTPClient *http.Client
	oauthRefreshSF  singleflight.Group
	credLocks       sync.Map // account key -> *sync.Mutex (serializes rotated token writes without dropping newer payloads)
}

func (s *CredentialService) lockAccountCred(key string) func() {
	v, _ := s.credLocks.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (s *CredentialService) SetPluginIntegrityFailures(keys []string) {
	s.failedPlugins = slices.Clone(keys)
}

func (s *CredentialService) SetAuditRecorder(rec *audit.Recorder) {
	s.audit = rec
}

func NewCredentialService(st Store, box *secret.Box) *CredentialService {
	return &CredentialService{store: st, box: box}
}

var _ gateway.CredentialResolver = (*CredentialService)(nil)

// 实例身份确定后即使拒绝/出错也返回归属供账本记账（找到供应商才填 ProviderID）；Key 仅成功时填写。
func (s *CredentialService) ResolveCredential(ctx context.Context, instanceID, certSerial, providerID string) (gateway.Upstream, error) {
	meta, inst, err := s.resolveCaller(ctx, instanceID, certSerial)
	if err != nil {
		return meta, err
	}
	var p sqlc.GetModelProviderWithKeyRow
	err = s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		p, err = q.GetModelProviderWithKey(ctx, sqlc.GetModelProviderWithKeyParams{TenantID: inst.TenantID, ID: providerID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return meta, gateway.ErrCredentialDenied
	}
	if err != nil {
		return meta, fmt.Errorf("load model provider %s: %w", providerID, err)
	}
	meta.ProviderID = p.ID
	if !domain.ProjectAllowed(p.AllowedProjectIds, inst.ProjectID) || !domain.ProjectAllowed(p.KeyAllowedProjectIds, inst.ProjectID) {
		return meta, gateway.ErrCredentialDenied
	}
	up, err := s.providerUpstream(p)
	if err != nil {
		return meta, err
	}
	meta.BaseURL, meta.Bearer, meta.Key = up.BaseURL, up.Bearer, up.Key
	return meta, nil
}

func (s *CredentialService) providerUpstream(p sqlc.GetModelProviderWithKeyRow) (gateway.Upstream, error) {
	keyEnc, purpose := p.KeyEnc, secretPurpose(p.TenantID, p.SecretID.String)
	if !p.SecretID.Valid {
		keyEnc, purpose = p.ApiKeyEnc, legacyKeyPurpose(p.TenantID, p.ID)
	}
	key, err := s.box.Open(keyEnc, purpose)
	if err != nil {
		return gateway.Upstream{}, fmt.Errorf("decrypt api key of %s: %w", p.ID, err)
	}
	raw := p.BaseUrl
	if raw == "" {
		raw = officialBaseURLs[p.Type]
	}
	base, err := url.Parse(raw)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return gateway.Upstream{}, fmt.Errorf("model provider %s has an invalid base URL", p.ID)
	}
	// 与 claudecode 适配器一致：Anthropic 官方地址用 x-api-key，兼容接口与 OpenAI 用 Bearer。
	return gateway.Upstream{
		TenantID: p.TenantID, ProviderID: p.ID, BaseURL: base,
		Bearer: p.Type != domain.ModelProviderAnthropic || p.BaseUrl != "", Key: string(key),
	}, nil
}

var _ gateway.ModelProviderProbeResolver = (*CredentialService)(nil)

func (s *CredentialService) ModelProviderProbe(ctx context.Context, tenantID, providerID string) (gateway.Upstream, string, error) {
	var p sqlc.GetModelProviderWithKeyRow
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		p, err = q.GetModelProviderWithKey(ctx, sqlc.GetModelProviderWithKeyParams{TenantID: tenantID, ID: providerID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, "", gateway.ErrModelProviderNotFound
	}
	if err != nil {
		return gateway.Upstream{}, "", fmt.Errorf("load model provider %s: %w", providerID, err)
	}
	up, err := s.providerUpstream(p)
	return up, p.Type, err
}

func (s *CredentialService) ResolveCaller(ctx context.Context, instanceID, certSerial string) (gateway.Upstream, error) {
	meta, _, err := s.resolveCaller(ctx, instanceID, certSerial)
	return meta, err
}

func (s *CredentialService) resolveCaller(ctx context.Context, instanceID, certSerial string) (gateway.Upstream, sqlc.GetInstanceCredentialIdentityRow, error) {
	var inst sqlc.GetInstanceCredentialIdentityRow
	var onPool bool
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if inst, err = q.GetInstanceCredentialIdentity(ctx, instanceID); err != nil || !inst.TargetID.Valid {
			return err
		}
		onPool, err = q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.Upstream{}, inst, gateway.ErrCredentialDenied
	}
	if err != nil {
		return gateway.Upstream{}, inst, fmt.Errorf("load instance %s: %w", instanceID, err)
	}
	meta := gateway.Upstream{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: inst.OwnerID, TargetScope: domain.LLMTargetTenant}
	if onPool {
		meta.TargetScope = domain.LLMTargetPlatform
	}
	if inst.TunnelCertSerial == "" || inst.TunnelCertSerial != certSerial ||
		inst.State == string(domain.StateStopping) || !slices.Contains(domain.RunningStates(), inst.State) || !callerAccessActive(inst) {
		return meta, inst, gateway.ErrCredentialDenied
	}
	return meta, inst, nil
}

// 实例进入 stopping 或成员停用/移出项目后立即拒绝模型请求，不等停止完成。
func callerAccessActive(inst sqlc.GetInstanceCredentialIdentityRow) bool {
	return inst.TenantStatus == "active" && inst.ProjectStatus == "active" && inst.UserStatus == "active" &&
		inst.MembershipStatus == "active" && inst.OwnerInProject
}
